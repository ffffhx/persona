package outboundtext

import "testing"

func TestMarkupFreeLine(t *testing.T) {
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
		if got := MarkupFreeLine(tc.raw, tc.maxRunes); got != tc.want {
			t.Errorf("MarkupFreeLine(%q, %d) = %q, want %q", tc.raw, tc.maxRunes, got, tc.want)
		}
	}
}
