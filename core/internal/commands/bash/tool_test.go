package bash

import (
	"encoding/json"

	"testing"
	"time"
)

func TestArguments(t *testing.T) {
	scope := Scope{Run: "run", Machine: "m", Agent: "agent", Cwd: "~/repo"}
	q, wait, err := parse(scope, "run-1/call-1", []byte(`{"command":"echo hi"}`))
	if err != nil || q.Cwd != "~/repo" || q.Script != "echo hi" || wait != 10*time.Second || q.Timeout.Milliseconds() != 1800000 {
		t.Fatalf("incorrect defaults: %+v, %v %v", q, wait, err)
	}
	q2, w, err := parse(scope, "run-1/call-1", []byte(`{"command":"echo hi","cwd":"sub dir","wait":0,"timeout":0.0001}`))
	if err != nil || q.Key != q2.Key || q2.Cwd != "~/repo/sub dir" || w != 0 || q2.Timeout.Milliseconds() != 1 {
		t.Fatalf("incorrect overrides: %+v, %v %v", q2, w, err)
	}
	q3, _, err := parse(scope, "run-2/call-1", []byte(`{"command":"echo hi","cwd":"/tmp","timeout":0}`))
	if err != nil || q3.Cwd != "/tmp" || q3.Key == q.Key || q3.Timeout.Milliseconds() != 0 {
		t.Fatal("wrong override or key reuse")
	}
	for _, data := range []string{`{"command":" "}`, `{"command":"first","command":"second"}`, `{"command":"true","notify":false}`, `{"command":"true","notify":true}`, `{"command":"echo"}{}`, `{"command":"echo","wait":1e25}`, `{"command":"echo","agent":"other"}`, `{"command":"echo","timeout":-1}`} {
		if _, _, err := parse(scope, "call", []byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	if !json.Valid([]byte(InputSchema)) {
		t.Fatal("invalid schema")
	}
}
