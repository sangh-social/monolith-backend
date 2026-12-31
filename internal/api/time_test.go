package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTime(t *testing.T) {
	t.Parallel()
	india := time.FixedZone("IST", 5*3600+1800)
	for want, in := range map[string]time.Time{
		`"2026-12-03T10:00:00.000Z"`: time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		`"2026-12-03T10:00:00.120Z"`: time.Date(2026, 12, 3, 15, 30, 0, 120_999_999, india),
	} {
		got, err := json.Marshal(struct{ T *Time }{&Time{in}})
		require.NoError(t, err)
		require.JSONEq(t, `{"T":`+want+`}`, string(got))
	}

	var back Time
	require.NoError(t, json.Unmarshal([]byte(`"2026-12-03T10:00:00.123Z"`), &back))
	require.Equal(t, time.Date(2026, 12, 3, 10, 0, 0, 123_000_000, time.UTC), back.Time)
}
