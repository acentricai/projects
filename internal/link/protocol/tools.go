// Package protocol holds the wire contract shared by Core and the Machine CLI.
package protocol

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	ToolsPath = "/v1/tools"
	Pong      = "pong\n"
	MaxData   = 16 << 20
	// Allow room for base64 encoding and the argument vector.
	MaxWire = 24 << 20
)

// InvocationEnv correlates an agent CLI process with its live Bash command.
const InvocationEnv = "TOOLS_CONTEXT"

// Request carries no agent ID or permissions. A nil Stdin means the caller
// supplied no input. An explicitly empty stream is a non-nil empty slice.
type Request struct {
	Invocation string   `json:"invocation,omitempty"`
	Args       []string `json:"args"`
	Stdin      []byte   `json:"stdin"`
}

func (r Request) Valid() bool {
	if len(r.Invocation) > 256 || !utf8.ValidString(r.Invocation) || r.Args == nil || len(r.Stdin) > MaxData {
		return false
	}
	for _, arg := range r.Args {
		if !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
			return false
		}
	}
	return true
}

// Result is the complete process result. Byte slices keep both streams
// independent and preserve binary data and missing final newlines.
type Result struct {
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
}

func (r Result) Valid() bool {
	return r.ExitCode >= 0 && r.ExitCode <= 255 && len(r.Stdout)+len(r.Stderr) <= MaxData
}

// Decode reads a request: exactly one bounded JSON document, without unknown fields.
func Decode(body io.Reader, r *Request) bool { return decode(body, r, true) }

// DecodeResult ignores fields that this version does not know, because Core can be newer.
func DecodeResult(body io.Reader, r *Result) bool { return decode(body, r, false) }

func decode(body io.Reader, value any, strict bool) bool {
	data, err := io.ReadAll(io.LimitReader(body, MaxWire+1))
	if err != nil || len(data) > MaxWire || !utf8.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if strict {
		d.DisallowUnknownFields()
	}
	return d.Decode(value) == nil && d.Decode(new(any)) == io.EOF
}
