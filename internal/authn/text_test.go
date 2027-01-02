package authn

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCleanLine(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Asha\nRao":                 "Asha Rao",
		" Asha \t\r\n  Rao\u2028":   "Asha Rao",
		"Asha\u00a0\u3000Rao":       "Asha Rao",
		"\u202eevil\u202c":          "evil",
		"\u2067A\u2069\u200f\u061c": "A",
		"As\u200bh\u00ad\ufeffa":    "Asha",
		"Asha \u200b Rao":           "Asha Rao",
		"A\x00s\x1bha":              "Asha",
		"Jose\u0301":                "José",
	} {
		require.Equal(t, want, cleanLine(in), "%q", in)
	}
}

// Without their joiners these would be spelled or drawn differently.
func TestJoinersStay(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"लक्ष्मी", "क्\u200dष", "राजेश्\u200cवर", // Hindi
		"শ্রী র\u200d্যাম",                                                       // Bengali
		"ಶ್ರೀನಿವಾಸ್\u200c ರಾವ್",                                                  // Kannada
		"നന്ദന്\u200d",                                                           // Malayalam, as older keyboards write it
		"\U0001F468\u200d\U0001F469\u200d\U0001F467",                             // family
		"\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F", // flag of England
	} {
		require.Equal(t, name, cleanLine(name), "%+q", name)
		require.True(t, visible(name), "%+q", name)
	}
}

func TestCleanParagraph(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		" Hi\r\nthere\rall\u2028of\u2029you ": "Hi\nthere\nall\nof\nyou",
		"a\tb  c\x07":                         "a b  c",
		"\u202eevil\n\u200b":                  "evil",
	} {
		require.Equal(t, want, cleanParagraph(in), "%q", in)
	}
}

func TestVisible(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"", " ", "\u200d", "\u200c\u200d", "\u0301", "\u093f", "\u3164", "\uffa0 \u115f\u1160", "\u2800", "\ufe0f"} {
		require.False(t, visible(s), "%+q", s)
	}
	for _, s := range []string{"A", "7", "आ", "💐", "한", "."} {
		require.True(t, visible(s), "%+q", s)
	}
}
