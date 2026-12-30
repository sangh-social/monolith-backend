// Package clock is the only place that reads the real time. Everything else is
// given a Clock, so tests can set the time instead of waiting.
package clock

import "time"

// Clock returns the current time.
type Clock func() time.Time

// System is the real clock, in UTC.
func System() time.Time { return time.Now().UTC() }
