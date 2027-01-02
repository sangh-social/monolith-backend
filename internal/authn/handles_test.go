package authn

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseHandle(t *testing.T) {
	t.Parallel()
	for typed, want := range map[string]string{
		"priya":                "priya",
		"  Priya.K ":           "priya.k",
		"a_1":                  "a_1",
		"_a_":                  "_a_",
		"a.b.c":                "a.b.c",
		"12345678901234567890": "12345678901234567890",
	} {
		got, valid := parseHandle(typed)
		require.True(t, valid, typed)
		require.Equal(t, want, got)
	}
	for _, typed := range []string{
		"", "  ", "ab", "123456789012345678901", ".priya", "priya.", "pri..ya", "...", "pri ya", "pri-ya", "@priya",
		"प्रिया", "pri\x00ya", "priya\n.", "José",
	} {
		_, valid := parseHandle(typed)
		require.False(t, valid, "%q", typed)
	}
}

func TestReservedHandles(t *testing.T) {
	t.Parallel()
	for name := range reservedHandles {
		require.Regexp(t, `^[a-z0-9]+$`, name, "isReserved would never find it")
	}
	for _, handle := range []string{"admin", "support", "help", "sangh", "official", "security", "moderator", "api", "m.e", "no_reply", "everyone", "s.upport", "sangh_support"} {
		require.True(t, isReserved(handle), handle)
	}
	for _, handle := range []string{"sanghamitra", "helpful", "adminder", "priya"} {
		require.False(t, isReserved(handle), handle)
	}
}

func TestCheckHandle(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	owner, other, gone := f.signedIn(t), f.signedIn(t), f.signedIn(t)
	f.update(t, owner, ProfileChange{Handle: new("priya")})
	f.update(t, gone, ProfileChange{Handle: new("ravi")})
	f.exec(t, "UPDATE authn.users SET status = 'deleted', deleted_at = $1 WHERE handle = 'ravi'", noon)

	for handle, want := range map[string][2]bool{ // valid, available
		"asha": {true, true}, "priya": {true, false}, " PRIYA ": {true, false}, "support": {true, false},
		"ravi": {true, false}, "a..b": {false, false}, "x": {false, false},
	} {
		valid, available, err := f.CheckHandle(other, handle)
		require.NoError(t, err)
		require.Equal(t, want, [2]bool{valid, available}, handle)
	}
	_, available, err := f.CheckHandle(owner, "Priya")
	require.NoError(t, err)
	require.True(t, available, "keeping your own is allowed")
}

func TestCheckHandleLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.limiter.Rules.HandleCheck.Limit = 1
	ctx := f.signedIn(t)
	for _, handle := range []string{"a..b", "support", "asha"} { // only the last one reads the database
		_, _, err := f.CheckHandle(ctx, handle)
		require.NoError(t, err)
	}
	_, _, err := f.CheckHandle(ctx, "asha")
	requireLimited(t, err, time.Minute, 1, "1m")
	_, _, err = f.CheckHandle(f.signedIn(t), "asha")
	require.NoError(t, err, "each user has their own limit")
}

func TestHandleRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.update(t, f.signedIn(t), ProfileChange{Handle: new("priya")})
	ctx := f.signedIn(t)
	for handle, want := range map[string]error{
		"Priya": errHandleTaken, "support": errHandleTaken, "sangh.support": errHandleTaken,
		".asha": invalidFields(), "as": invalidFields(),
	} {
		_, err := f.UpdateMe(ctx, ProfileChange{Name: new("Asha"), Handle: &handle})
		require.ErrorIs(t, err, want, handle)
	}
	me, err := f.GetMe(ctx)
	require.NoError(t, err)
	require.Nil(t, me.Handle)
	require.Nil(t, me.Name, "a refused change changes nothing")
}

func TestHandleChangeWait(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	for _, handle := range []string{"asha1", "asha2"} { // during onboarding they are free
		f.update(t, ctx, ProfileChange{Handle: &handle})
	}
	me := f.onboard(t, ctx, "asha")
	require.Nil(t, me.HandleChangeableAt, "choosing one does not start the wait")
	me = f.update(t, ctx, ProfileChange{Handle: new(" ASHA ")})
	require.Nil(t, me.HandleChangeableAt, "the same one is not a change")

	me = f.update(t, ctx, ProfileChange{Handle: new("asha.rao")})
	require.Equal(t, "asha.rao", *me.Handle)
	require.True(t, me.HandleChangeableAt.Equal(noon.Add(30*24*time.Hour)))

	f.wait(30*24*time.Hour - time.Second)
	_, err := f.UpdateMe(ctx, ProfileChange{Name: new("New"), Handle: new("asha")})
	require.ErrorIs(t, err, errHandleChangeTooSoon)
	me = f.update(t, ctx, ProfileChange{Handle: new("Asha.Rao"), Bio: new("Hi")})
	require.Equal(t, "Asha", *me.Name)
	require.True(t, me.HandleChangeableAt.Equal(noon.Add(30*24*time.Hour)), "the wait does not start again")

	f.wait(time.Second)
	me = f.update(t, ctx, ProfileChange{Handle: new("asha")})
	require.True(t, me.HandleChangeableAt.Equal(f.time.Add(30*24*time.Hour)))
}

func TestOldHandleIsFree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first, second := f.signedIn(t), f.signedIn(t)
	f.onboard(t, first, "asha")
	f.update(t, first, ProfileChange{Handle: new("asha.rao")})
	require.Equal(t, "asha", *f.update(t, second, ProfileChange{Handle: new("asha")}).Handle)
}

// together runs f n times at the same moment and returns the errors.
func together(n int, f func(i int) error) []error {
	errs := make([]error, n)
	ready := make(chan struct{})
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() {
			<-ready
			errs[i] = f(i)
		})
	}
	close(ready)
	wg.Wait()
	return errs
}

func TestOneHandleAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	users := make([]context.Context, 6)
	for i := range users {
		users[i] = f.signedIn(t)
	}
	won := 0
	for _, err := range together(len(users), func(i int) error {
		_, err := f.UpdateMe(users[i], ProfileChange{Handle: new("asha")})
		return err
	}) {
		if err == nil {
			won++
			continue
		}
		require.ErrorIs(t, err, errHandleTaken)
	}
	require.Equal(t, 1, won)
}

func TestTwoHandleChangesAtTheSameTime(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := f.signedIn(t)
	f.onboard(t, ctx, "asha")
	handles := []string{"asha1", "asha2", "asha3"}
	won := 0
	for _, err := range together(len(handles), func(i int) error {
		_, err := f.UpdateMe(ctx, ProfileChange{Handle: &handles[i]})
		return err
	}) {
		if err == nil {
			won++
			continue
		}
		require.ErrorIs(t, err, errHandleChangeTooSoon)
	}
	require.Equal(t, 1, won)
}
