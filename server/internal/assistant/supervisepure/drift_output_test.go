package supervisepure

import "testing"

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
