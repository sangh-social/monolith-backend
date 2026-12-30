package appversion

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"1.4.0": "1.4.0", "1.4.0+12": "1.4.0", "0.1.0-staging": "0.1.0", "10.20.30": "10.20.30"} {
		v, err := Parse(in)
		require.NoError(t, err, in)
		require.Equal(t, want, v.String())
	}
	for _, in := range []string{"", "1", "1.4", "1.4.0.1", "v1.4.0", "1.x.0", "1.-4.0", "99999999999.0.0"} {
		_, err := Parse(in)
		require.Error(t, err, in)
	}
}

func TestLess(t *testing.T) {
	t.Parallel()
	ordered := []string{"0.0.0", "0.0.9", "0.1.0", "1.0.0", "1.9.0", "1.10.0", "1.10.1", "2.0.0"}
	for i, a := range ordered {
		for j, b := range ordered {
			va, err := Parse(a)
			require.NoError(t, err)
			vb, err := Parse(b)
			require.NoError(t, err)
			require.Equal(t, i < j, va.Less(vb), "%s < %s", a, b)
		}
	}
}
