// Command sangh is the whole backend: one program, one Docker image.
//
//	sangh version   print the build version
//
// The api, worker and migrate commands arrive with tasks B3, B4 and B6.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// version is the git commit, set at build time with -ldflags.
var version = "dev"

var errUsage = errors.New("usage: sangh version")

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "sangh:", err)
		os.Exit(1)
	}
}

// run holds the program's logic so tests can call it without starting a process.
func run(args []string, out io.Writer) error {
	if len(args) != 1 {
		return errUsage
	}
	switch args[0] {
	case "version":
		_, err := fmt.Fprintln(out, version)
		return err
	default:
		return fmt.Errorf("unknown command %q: %w", args[0], errUsage)
	}
}
