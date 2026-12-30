package netstream

import (
	"bytes"
	"encoding/binary"
	"net"
	"strings"
	"testing"
)

type handshake struct {
	net.Conn
	input  *bytes.Reader
	output bytes.Buffer
}

func (h *handshake) Read(p []byte) (int, error)  { return h.input.Read(p) }
func (h *handshake) Write(p []byte) (int, error) { return h.output.Write(p) }

func TestRequest(t *testing.T) {
	host := strings.Repeat("a", 26) + ".project.internal"
	connect := func(name string, port uint16) []byte {
		msg := append([]byte{5, 2, 2, 0, 5, 1, 0, 3, byte(len(name))}, name...)
		return binary.BigEndian.AppendUint16(msg, port)
	}
	valid := connect(strings.ToUpper(host)+".", 443)
	payload := []byte{0, 99, 255}
	h := &handshake{input: bytes.NewReader(append(valid, payload...))}
	got, port, err := Request(h)
	if err != nil || got != host || port != 443 || h.input.Len() != len(payload) || !bytes.Equal(h.output.Bytes(), []byte{5, 0}) {
		t.Fatal("invalid handshake or consumed application data")
	}
	for i := range valid {
		if _, _, err := Request(&handshake{input: bytes.NewReader(valid[:i])}); err == nil {
			t.Fatalf("accepted truncated request with %d bytes", i)
		}
	}
	for _, tc := range []struct {
		name  string
		input []byte
		reply []byte
	}{
		{"version", []byte{4, 1}, nil},
		{"empty-methods", []byte{5, 0}, []byte{5, 255}},
		{"bad-reserved", []byte{5, 1, 0, 5, 1, 1, 3}, []byte{5, 0}},
		{"no-method", []byte{5, 1, 2}, []byte{5, 255}},
		{"udp", []byte{5, 1, 0, 5, 3, 0, 3}, []byte{5, 0, 5, 7}},
		{"ip", []byte{5, 1, 0, 5, 1, 0, 1}, []byte{5, 0, 5, 8}},
		{"internet", connect("example.org", 80), []byte{5, 0, 5, 2}},
		{"zero", connect(host, 0), []byte{5, 0, 5, 2}},
		{"suffix", connect(host+".example.org", 80), []byte{5, 0, 5, 2}},
		{"unicode", connect("K"+host[1:], 80), []byte{5, 0, 5, 2}},
		{"double-dot", connect(host+"..", 80), []byte{5, 0, 5, 2}},
		{"nul", connect(host+"\x00", 80), []byte{5, 0, 5, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &handshake{input: bytes.NewReader(tc.input)}
			if _, _, err := Request(h); err == nil || !bytes.HasPrefix(h.output.Bytes(), tc.reply) {
				t.Fatalf("expected rejection, got %v and %v", err, h.output.Bytes())
			}
		})
	}
}
