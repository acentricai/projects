//go:build darwin || linux

package remote

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"
	"testing/iotest"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/conformancetest"
)

type vector struct {
	Name, Type, Hex, Error string
	Value                  json.RawMessage
	DecodeOnly             bool
}

func newValue(t *testing.T, kind string) any {
	t.Helper()
	switch kind {
	case "request":
		return &request{}
	case "ack":
		return &struct{}{}
	case "integer":
		return new(int)
	case "info":
		return &m.Info{}
	case "command":
		return &m.Command{}
	case "file":
		return &m.FileInfo{}
	case "terminal":
		return &m.TerminalInfo{}
	case "attachment":
		return &attachment{}
	case "port":
		return &m.Port{}
	default:
		t.Fatal("unknown vector kind", kind)
		return nil
	}
}

func TestConformanceFrames(t *testing.T) {
	cases := conformancetest.Load[[]vector](t, "frames")
	if len(cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, v := range cases {
		t.Run(v.Name, func(t *testing.T) {
			data := conformancetest.Hex(t, v.Hex)
			input := bytes.NewReader(data)
			reader := iotest.OneByteReader(input)
			var out bytes.Buffer
			var f frameReader
			switch v.Type {
			case "error":
				var want failure
				check(t, json.Unmarshal(v.Value, &want))
				_, _, err := f.reply(reader)
				var remote *remoteError
				if !errors.As(err, &remote) || remote.Error() != want.Message {
					t.Fatal(err)
				}
				for _, c := range categories {
					if c.code == want.Code {
						expect(t, err, c.err)
						check(t, sendError(&out, &remoteError{want.Message, c.err}))
					}
				}
			case "data", "end":
				var want []byte
				check(t, json.Unmarshal(v.Value, &want))
				kind, payload, err := f.read(reader)
				check(t, err)
				if !bytes.Equal(payload, want) {
					t.Fatal("payload mismatch")
				}
				k := dataFrame
				if v.Type == "end" {
					k = endFrame
				}
				if kind != k {
					t.Fatal("wrong frame kind")
				}
				check(t, writeFrame(&out, k, want))
			default:
				got, want := newValue(t, v.Type), newValue(t, v.Type)
				check(t, json.Unmarshal(v.Value, want))
				if q, ok := want.(*request); ok {
					var raw struct{ PathHex string }
					check(t, json.Unmarshal(v.Value, &raw))
					if raw.PathHex != "" {
						q.Path = string(conformancetest.Hex(t, raw.PathHex))
					}
				}
				check(t, readValue(reader, got))
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("got %#v, want %#v", got, want)
				}
				check(t, writeValue(&out, want))
			}
			if input.Len() != 0 {
				t.Fatal("unconsumed input")
			}
			if !v.DecodeOnly && !bytes.Equal(data, out.Bytes()) {
				t.Fatalf("encoded %x, expected %x", out.Bytes(), data)
			}
		})
	}
}

func TestConformanceInvalid(t *testing.T) {
	cases := conformancetest.Load[[]vector](t, "invalid")
	if len(cases) == 0 {
		t.Fatal("empty fixture")
	}
	for _, v := range cases {
		t.Run(v.Name, func(t *testing.T) {
			_, data, err := new(frameReader).reply(bytes.NewReader(conformancetest.Hex(t, v.Hex)))
			if err == nil {
				err = decodeRequest(data, &request{})
			}
			switch v.Error {
			case "invalid":
				expect(t, err, m.ErrInvalid)
			case "truncated":
				expect(t, err, io.ErrUnexpectedEOF)
			default:
				t.Fatal(v.Error)
			}
		})
	}
}

// A newer Host may say more than this version of Core knows.
func TestReplyOfNewerHost(t *testing.T) {
	type newer struct {
		m.TerminalInfo
		Later string
	}
	var buf bytes.Buffer
	check(t, writeValue(&buf, newer{m.TerminalInfo{ID: "one"}, "new"}))
	var got m.TerminalInfo
	check(t, readValue(&buf, &got))
	if got.ID != "one" {
		t.Fatal(got)
	}

	data, err := enc.Marshal(failure{Code: "later", Message: "a new reason"})
	check(t, err)
	check(t, writeFrame(&buf, errorFrame, data))
	err = readValue(&buf, &got)
	expect(t, err, m.ErrUnavailable)
	if err.Error() != "a new reason" {
		t.Fatal(err)
	}
}
