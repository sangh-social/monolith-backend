package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const root = "github.com/sangh-social/monolith-backend/"

// uses lists every module and the other modules it may import (topic 6). Usually
// that is none: the caller declares a small interface, and this package passes the
// real service in.
var uses = map[string][]string{
	"authn": {},
}

// mayImport reports whether package from may import package to. Both are paths
// inside this repo. An unlisted module may import nothing.
func mayImport(from, to string) bool {
	owner, target := part(from), part(to)
	if owner == target {
		return true
	}
	switch owner {
	case "app":
		return true
	case "platform":
		return target == "migrations" // the build knows its newest migration
	case "cmd":
		return target == "app" || target == "platform"
	case "api":
		return target == "platform"
	}
	allowed, listed := uses[owner]
	return listed && (target == "platform" || target == "api" || slices.Contains(allowed, target))
}

// part is what a package belongs to: a module, or api, app, platform, cmd.
func part(pkg string) string {
	first, rest, _ := strings.Cut(pkg, "/")
	if first != "internal" {
		return first
	}
	name, _, _ := strings.Cut(rest, "/")
	return name
}

func TestModuleBoundaries(t *testing.T) {
	t.Parallel()
	checked := 0
	for _, dir := range []string{"internal", "cmd"} {
		top := filepath.Join("..", "..", dir)
		require.NoError(t, filepath.WalkDir(top, func(file string, _ fs.DirEntry, err error) error {
			if err != nil || filepath.Ext(file) != ".go" {
				return err
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(filepath.Join("..", ".."), file)
			if err != nil {
				return err
			}
			from := path.Dir(filepath.ToSlash(rel))
			for _, spec := range parsed.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if to, ours := strings.CutPrefix(imported, root); ours {
					checked++
					if !mayImport(from, to) {
						t.Errorf("%s must not import %s (topic 6)", rel, to)
					}
				}
			}
			return nil
		}))
	}
	require.NotZero(t, checked)
}

func TestMayImport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to string
		want     bool
	}{
		{"internal/app", "internal/authn", true},
		{"internal/authn", "internal/authn/internal/store", true},
		{"internal/authn", "internal/platform/db", true},
		{"internal/authn", "internal/api", true},
		{"internal/authn", "internal/group", false},
		{"internal/authn", "internal/app", false},
		{"internal/platform/httpx", "internal/platform/db", true},
		{"internal/platform/httpx", "internal/authn", false},
		{"internal/platform/httpx", "internal/api", false},
		{"internal/api/apitest", "internal/authn", false},
		{"internal/notlisted", "internal/platform/db", false},
		{"cmd/sangh", "internal/authn", false},
	} {
		require.Equal(t, tc.want, mayImport(tc.from, tc.to), "%s -> %s", tc.from, tc.to)
	}
}
