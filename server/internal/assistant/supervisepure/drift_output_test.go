package supervisepure

import "testing"

func TestSanitizeDriftOutput(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		maxRunes int
		want     string
	}{
		{raw: "", maxRunes: 10, want: ""},
		{raw: "  keep   the goal  ", maxRunes: 0, want: "keep the goal"},
		{raw: "run `rm` <now> | later", maxRunes: 0, want: "run rm now later"},
		{raw: "first line\nsecond line", maxRunes: 0, want: "first line second line"},
		{raw: "abcdef", maxRunes: 4, want: "abc…"},
		{raw: "abcdef", maxRunes: 1, want: "…"},
		{raw: "abc", maxRunes: 3, want: "abc"},
	} {
		if got := SanitizeDriftOutput(tc.raw, tc.maxRunes); got != tc.want {
			t.Errorf("SanitizeDriftOutput(%q, %d) = %q, want %q", tc.raw, tc.maxRunes, got, tc.want)
		}
	}
}

func TestUnwrapSingleCodeFence(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		fails    bool
	}{
		{in: `{"a":1}`, want: `{"a":1}`},
		{in: "```json\n{\"a\":1}\n```", want: `{"a":1}`},
		{in: "```\n{\"a\":1}\n```", want: `{"a":1}`},
		{in: "```JSON\n{\"a\":1}\n```", want: `{"a":1}`},
		{in: "```", fails: true},
		{in: "```yaml\na: 1\n```", fails: true},
		{in: "```json\n{\"a\":1}\n``` and more", fails: true},
		{in: "```json\n{\"a\":1}\n```\n```json\n{}\n```", fails: true},
	} {
		got, err := UnwrapSingleCodeFence(tc.in)
		if tc.fails != (err != nil) || got != tc.want {
			t.Errorf("UnwrapSingleCodeFence(%q) = %q, %v; want %q, fails %v", tc.in, got, err, tc.want, tc.fails)
		}
	}
}
