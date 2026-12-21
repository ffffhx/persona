package modelretry

import "testing"

func TestTransientCodexGateway698020001(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		wantMatch bool
		wantTemp  bool
		wantPerm  bool
	}{
		{
			name:      "exact Team Plan 698020001 JSON",
			text:      `{"error":{"code":"698020001","message":"GPT Responses API request failed","type":"invalid_request_error"}}`,
			wantMatch: true,
			wantTemp:  true,
			wantPerm:  false,
		},
		{
			name:      "prefixed HTTP 400 wrapper around 698020001",
			text:      `unexpected status 400 Bad Request: {"error":{"code":"698020001","message":"GPT Responses API request failed","type":"invalid_request_error"}}`,
			wantMatch: true,
			wantTemp:  true,
			wantPerm:  false,
		},
		{
			name:      "numeric 698020001 code",
			text:      `{"error":{"code":698020001,"message":"GPT Responses API request failed","type":"invalid_request_error"}}`,
			wantMatch: true,
			wantTemp:  true,
			wantPerm:  false,
		},
		{
			name:      "non-698020001 invalid_request_error 400 remains permanent",
			text:      `{"error":{"code":"context_length_exceeded","message":"context window exceeded","type":"invalid_request_error"}}`,
			wantMatch: false,
			wantTemp:  false,
			wantPerm:  true,
		},
		{
			name:      "other numeric error code 400 remains permanent",
			text:      `unexpected status 400 Bad Request: {"error":{"code":"698020002","message":"Bad request","type":"invalid_request_error"}}`,
			wantMatch: false,
			wantTemp:  false,
			wantPerm:  true,
		},
		{
			name:      "plain text mentioning 698020001 without error JSON does not match",
			text:      `400 invalid_request_error 698020001`,
			wantMatch: false,
			wantTemp:  false,
			wantPerm:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TransientCodexGateway698020001(tc.text); got != tc.wantMatch {
				t.Errorf("TransientCodexGateway698020001(%q) = %v, want %v", tc.text, got, tc.wantMatch)
			}
			if got := Temporary(tc.text); got != tc.wantTemp {
				t.Errorf("Temporary(%q) = %v, want %v", tc.text, got, tc.wantTemp)
			}
			if got := Permanent(tc.text); got != tc.wantPerm {
				t.Errorf("Permanent(%q) = %v, want %v", tc.text, got, tc.wantPerm)
			}
		})
	}
}
