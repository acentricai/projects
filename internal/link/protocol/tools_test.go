package protocol

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestRequest(t *testing.T) {
	for _, input := range [][]byte{nil, {}, {0, 0xff}} {
		req := Request{Invocation: strings.Repeat("a", 256), Args: []string{"", "🔥", "--", "a b\n"}, Stdin: input}
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		var got Request
		if !Decode(bytes.NewReader(data), &got) || !got.Valid() || !reflect.DeepEqual(got, req) {
			t.Errorf("request changed: %#v", got)
		}
	}
	for _, req := range []Request{
		{}, {Args: []string{"\x00"}}, {Args: []string{"\xff"}},
		{Args: []string{}, Invocation: strings.Repeat("a", 257)},
		{Args: []string{}, Invocation: "\xff"},
	} {
		if req.Valid() {
			t.Errorf("accepted %#v", req)
		}
	}
}

func TestDecode(t *testing.T) {
	for _, data := range []string{``, `null true`, `{}`, `{"args":null}`, `{"args":[],"user":"a"}`, "{\"args\":[\"\xff\"]}", `{"args":[],"stdin":"?"}`} {
		var req Request
		if Decode(strings.NewReader(data), &req) && req.Valid() {
			t.Errorf("accepted %q", data)
		}
	}
}

func TestResult(t *testing.T) {
	result := Result{ExitCode: 255, Stdout: make([]byte, MaxData-1), Stderr: []byte{0xff}}
	if !result.Valid() {
		t.Error("refused result at limit")
	}
	var got Result
	if !DecodeResult(strings.NewReader(`{"exit_code":3,"later":true}`), &got) || got.ExitCode != 3 {
		t.Error("a field of a newer Core was refused")
	}
	result.Stderr = append(result.Stderr, 0)
	if result.Valid() || (Result{ExitCode: -1}).Valid() || (Result{ExitCode: 256}).Valid() {
		t.Error("accepted excess output or invalid exit code")
	}
}
