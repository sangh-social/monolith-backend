package app

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/sangh-social/monolith-backend/internal/api/apitest"
)

// TestMain fails when an operation in the API spec has no test here that calls it
// with success (topic 14). Only a full run can tell.
func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 && fullRun() {
		missing, err := apitest.Untested()
		if err != nil || len(missing) > 0 {
			fmt.Fprintln(os.Stderr, "FAIL: operations without an API test:", missing, err)
			code = 1
		}
	}
	os.Exit(code)
}

func fullRun() bool {
	for _, name := range []string{"test.run", "test.skip", "test.list"} {
		if flag.Lookup(name).Value.String() != "" {
			return false
		}
	}
	return !testing.Short()
}
