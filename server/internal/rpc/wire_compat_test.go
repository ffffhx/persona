package rpc

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// legacyMessage is the wire envelope before its ID and payload fields gained named types.
type legacyMessage struct {
	ID     string          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Event  string          `json:"event,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// The named envelope types keep both the decoded values and the encoded lines of the original wire shapes.
func TestMessageWireJSONCompatibility(t *testing.T) {
	for _, line := range []string{
		`{"id":"h1","method":"m","params":{"html":"<b>&amp;</b>","n":1}}`,
		`{"id":"h2","result":[1,{"text":"  ","ok":true}]}`,
		`{"id":"h3","result":null}`,
		`{"event":"e","params":"raw"}`,
		`{"event":"e","params":[1,2,3]}`,
		`{"id":"h4","error":{"message":"no","code":"refused","data":{"why":[1,2]}}}`,
		`{"method":"m"}`,
	} {
		var old legacyMessage
		if err := json.Unmarshal([]byte(line), &old); err != nil {
			t.Fatalf("legacy unmarshal of %s: %v", line, err)
		}
		var got message
		if err := json.Unmarshal([]byte(line), &got); err != nil {
			t.Fatalf("message unmarshal of %s: %v", line, err)
		}
		if string(got.ID) != old.ID || got.Method != old.Method || got.Event != old.Event ||
			!bytes.Equal([]byte(got.Params), []byte(old.Params)) || !bytes.Equal([]byte(got.Result), []byte(old.Result)) ||
			!reflect.DeepEqual(got.Error, old.Error) {
			t.Errorf("%s decoded differently:\nnew: %+v\nold: %+v", line, got, old)
		}
		var want bytes.Buffer
		if err := plainEncoder(&want).Encode(old); err != nil {
			t.Fatalf("legacy encode of %s: %v", line, err)
		}
		encoded, err := encodeLine(got)
		if err != nil {
			t.Fatalf("message encode of %s: %v", line, err)
		}
		if !bytes.Equal(encoded, want.Bytes()) {
			t.Errorf("%s encoded differently:\nnew: %s\nold: %s", line, encoded, want.Bytes())
		}
	}
}
