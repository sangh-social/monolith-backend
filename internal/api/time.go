package api

import "time"

// timeLayout always writes three decimals; Go drops trailing zeros by default.
const timeLayout = `"2006-01-02T15:04:05.000Z"`

// Time is a time in the API: UTC, with exactly three decimals. The generated
// types use it for every date-time.
type Time struct{ time.Time }

// MarshalJSON implements json.Marshaler.
func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(t.UTC().Format(timeLayout)), nil
}
