package idempotency

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/sangh-social/monolith-backend/internal/platform/db"
	"github.com/sangh-social/monolith-backend/internal/platform/testdb"
)

var errBoom = errors.New("boom")

// thing is what the test endpoint creates: a row in authn.login_codes, a table
// that needs no other rows.
type thing struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type fixture struct {
	*db.DB
	user uuid.UUID
}

func setup(t *testing.T) fixture {
	t.Helper()
	f := fixture{testdb.New(t), uuid.New()}
	f.addUser(t, f.user)
	return f
}

func (f fixture) addUser(t *testing.T, id uuid.UUID) {
	t.Helper()
	_, err := f.Exec(t.Context(), "INSERT INTO authn.users (id) VALUES ($1)", id)
	require.NoError(t, err)
}

// create makes a thing as a Service would. during runs before it returns.
func (f fixture) create(t *testing.T, user uuid.UUID, key, name string, during func() error) (thing, error) {
	hash, err := Hash("createThing", name)
	if err != nil {
		return thing{}, err
	}
	var made thing
	err = f.InTx(t.Context(), func(tx *db.Tx) error {
		var err error
		made, err = Run(t.Context(), tx, user, key, hash, func() (thing, error) {
			created := thing{uuid.New(), name}
			_, err := tx.Exec(t.Context(), `
				INSERT INTO authn.login_codes (id, email_hash, code_hash, expires_at) VALUES ($1, '', '', now())`, created.ID)
			if err == nil && during != nil {
				err = during()
			}
			return created, err
		})
		return err
	})
	return made, err
}

func (f fixture) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	require.NoError(t, f.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&n))
	return n
}

func (f fixture) things(t *testing.T) int { t.Helper(); return f.count(t, "authn.login_codes") }

func TestRepeatReturnsTheFirstResult(t *testing.T) {
	t.Parallel()
	f := setup(t)
	first, err := f.create(t, f.user, "k", "tea", nil)
	require.NoError(t, err)
	again, err := f.create(t, f.user, "k", "tea", nil)
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.Equal(t, 1, f.things(t))

	_, err = f.create(t, f.user, "k", "coffee", nil)
	require.ErrorIs(t, err, ErrKeyReused)
	require.Equal(t, 1, f.things(t))

	_, err = f.create(t, f.user, "k2", "tea", nil)
	require.NoError(t, err, "another key is another request")
	other := uuid.New()
	f.addUser(t, other)
	_, err = f.create(t, other, "k", "coffee", nil)
	require.NoError(t, err, "keys belong to one user")
	require.Equal(t, 3, f.things(t))
}

func TestSimultaneousDuplicatesCreateOneThing(t *testing.T) {
	t.Parallel()
	f := setup(t)
	const requests = 8
	type outcome struct {
		thing thing
		err   error
	}
	results := make(chan outcome, requests)
	start := make(chan struct{})
	var runs atomic.Int32
	for range requests {
		go func() {
			<-start
			made, err := f.create(t, f.user, "k", "tea", func() error {
				runs.Add(1)
				time.Sleep(100 * time.Millisecond) // so the others arrive while it runs
				return nil
			})
			results <- outcome{made, err}
		}()
	}
	close(start)
	first := <-results
	require.NoError(t, first.err)
	for range requests - 1 {
		require.Equal(t, first, <-results)
	}
	require.Equal(t, int32(1), runs.Load())
	require.Equal(t, 1, f.things(t))
}

func TestFailureIsNotSaved(t *testing.T) {
	t.Parallel()
	f := setup(t)
	_, err := f.create(t, f.user, "k", "tea", func() error { return errBoom })
	require.ErrorIs(t, err, errBoom)
	require.Zero(t, f.things(t))
	require.Zero(t, f.count(t, "platform.idempotency_keys"))

	_, err = f.create(t, f.user, "k", "tea", nil)
	require.NoError(t, err, "a retry runs again")
	require.Equal(t, 1, f.things(t))
}

func TestWaitingTooLong(t *testing.T) {
	t.Parallel()
	f := setup(t)
	running, finish, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := f.create(t, f.user, "k", "tea", func() error {
			close(running)
			<-finish
			return nil
		})
		done <- err
	}()
	<-running
	_, err := f.create(t, f.user, "k", "tea", nil) // gives up at the 3 s lock timeout
	close(finish)
	require.ErrorIs(t, err, ErrInProgress)
	require.NoError(t, <-done, "the first one is not disturbed")
	require.Equal(t, 1, f.things(t))
}

func TestKey(t *testing.T) {
	t.Parallel()
	f := setup(t)
	for _, key := range []string{"", strings.Repeat("k", 65), strings.Repeat("e\u0301", 32), "\xff", "a\x00"} {
		_, err := f.create(t, f.user, key, "tea", nil)
		require.ErrorIs(t, err, ErrBadKey, "%q", key)
	}
	_, err := f.create(t, f.user, strings.Repeat("k", 64), "tea", nil)
	require.NoError(t, err)
}

func TestHash(t *testing.T) {
	t.Parallel()
	hash := func(operation string, input ...any) string {
		b, err := Hash(operation, input...)
		require.NoError(t, err)
		return string(b)
	}
	same := hash("createPost", "group1", thing{Name: "tea"})
	require.Equal(t, same, hash("createPost", "group1", thing{Name: "tea"}))
	require.NotEqual(t, same, hash("createPost", "group2", thing{Name: "tea"}), "another group")
	require.NotEqual(t, same, hash("createEvent", "group1", thing{Name: "tea"}), "another operation")
	require.NotEqual(t, same, hash("createPost", "group1", thing{Name: "coffee"}), "another body")
	require.NotEqual(t, hash("x", "ab", "c"), hash("x", "a", "bc"))
	_, err := Hash("x", func() {})
	require.Error(t, err)
}

func TestClean(t *testing.T) {
	t.Parallel()
	f := setup(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	_, err := f.Exec(t.Context(), `
		INSERT INTO platform.idempotency_keys (user_id, key, request_hash, result, created_at)
		SELECT $1::uuid, 'old' || n, ''::bytea, '{}'::jsonb, $2::timestamptz - interval '25 hours' FROM generate_series(1, $3::int) n
		UNION ALL SELECT $1::uuid, 'new', '', '{}', $2::timestamptz - interval '23 hours'`, f.user, now, sweepPage+1)
	require.NoError(t, err)
	n, err := Clean(t.Context(), f.DB, now)
	require.NoError(t, err)
	require.Equal(t, sweepPage+1, n, "more than one page")
	require.Equal(t, 1, f.count(t, "platform.idempotency_keys"))
}
