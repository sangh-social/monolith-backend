// Package appversion compares versions of the mobile app, such as 1.10.0.
package appversion

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// Version is an app version. The zero value is 0.0.0, which is below every other.
type Version struct{ major, minor, patch uint32 }

// Parse reads X.Y.Z. It ignores a suffix, as in 1.4.0+12 or 1.4.0-staging.
func Parse(s string) (Version, error) {
	number := s
	if i := strings.IndexAny(s, "+-"); i >= 0 {
		number = s[:i]
	}
	parts := strings.Split(number, ".")
	if len(parts) != 3 {
		return Version{}, fmt.Errorf("%q is not a version such as 1.4.0", s)
	}
	var n [3]uint32
	for i, part := range parts {
		v, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return Version{}, fmt.Errorf("%q is not a version such as 1.4.0", s)
		}
		n[i] = uint32(v)
	}
	return Version{n[0], n[1], n[2]}, nil
}

// Less reports whether v is older than other. It compares numbers, not text, so
// 1.9.0 is older than 1.10.0.
func (v Version) Less(other Version) bool {
	return cmp.Or(
		cmp.Compare(v.major, other.major),
		cmp.Compare(v.minor, other.minor),
		cmp.Compare(v.patch, other.patch),
	) < 0
}

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch) }

// UnmarshalText reads a version from a setting.
func (v *Version) UnmarshalText(text []byte) error {
	parsed, err := Parse(string(text))
	if err != nil {
		return err
	}
	*v = parsed
	return nil
}
