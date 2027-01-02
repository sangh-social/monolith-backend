package ratelimit

import (
	"strconv"
	"time"
)

const day = 24 * time.Hour

// Rule allows Limit hits in each Window. Windows are fixed and start on the
// minute, the hour or the UTC day; none may be longer than a day, or the daily
// sweep would delete it while it still counts.
type Rule struct {
	Name   string // the first part of the bucket; never reuse one
	Limit  int
	Window time.Duration
}

// Rules is every limit there is. A feature adds its own here.
type Rules struct {
	Write          Rule // per user: every request that is not a read
	LoginCodeEmail Rule // per email
	HandleCheck    Rule // per user: the only read that counts so far

	// Backstops only: thousands of mobile users can share one address.
	LoginCodeIP      Rule
	CodeVerifyIP     Rule
	ProviderSignInIP Rule // Google and Apple together
}

// DefaultRules returns the limits agreed in topic 13. Tests change the copy.
func DefaultRules() Rules {
	return Rules{
		Write:            Rule{"write", 60, time.Minute},
		LoginCodeEmail:   Rule{"login_code_email", 5, time.Hour},
		HandleCheck:      Rule{"handle_check", 60, time.Minute},
		LoginCodeIP:      Rule{"login_code_ip", 200, time.Hour},
		CodeVerifyIP:     Rule{"code_verify_ip", 300, time.Hour},
		ProviderSignInIP: Rule{"provider_sign_in_ip", 300, time.Hour},
	}
}

// window returns the length as the client sees it: 1m, 1h or 1d.
func (r Rule) window() string {
	switch {
	case r.Window%day == 0:
		return strconv.Itoa(int(r.Window/day)) + "d"
	case r.Window%time.Hour == 0:
		return strconv.Itoa(int(r.Window/time.Hour)) + "h"
	default:
		return strconv.Itoa(int(r.Window/time.Minute)) + "m"
	}
}
