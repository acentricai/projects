package remote

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/fxamacker/cbor/v2"

	m "github.com/acentricai/projects/internal/link"
)

// Direct and reverse sessions share this wire format after admission.
// One request, followed by typed replies or a streaming exchange.
type request struct {
	Op        string
	ID        m.CommandID       `cbor:",omitempty"`
	Program   string            `cbor:",omitempty"`
	Args      []string          `cbor:",omitempty"`
	Run       m.RunOptions      `cbor:",omitzero"`
	Wait      time.Duration     `cbor:",omitempty"`
	Output    m.OutputOptions   `cbor:",omitzero"`
	Path      string            `cbor:",omitempty"`
	To        string            `cbor:",omitempty"`
	Offset    int64             `cbor:",omitempty"`
	Terminal  m.TerminalID      `cbor:",omitempty"`
	Options   m.TerminalOptions `cbor:",omitzero"`
	Handle    string            `cbor:",omitempty"`
	Size      m.TerminalSize    `cbor:",omitzero"`
	Input     []byte            `cbor:",omitempty"`
	Port      uint16            `cbor:",omitempty"`
	Name      string            `cbor:",omitempty"`
	Unchanged *fileVersion      `cbor:",omitempty"`
}

// fileVersion is what a conditional write expects the file to still be.
type fileVersion struct {
	Size    int64
	ModTime time.Time
}

const (
	valueFrame byte = 1
	errorFrame byte = 2
	dataFrame  byte = 3
	endFrame   byte = 4
	headerSize      = 5 // kind and a big-endian uint32 payload length
	maxValue        = 32 << 20
	chunkSize       = 64 << 10
)

// Byte strings preserve non-UTF-8 Unix names and arguments. Keep times at
// nanosecond precision. Disallow duplicate fields and indefinite-length items.
// See transport.HostProtocol for unknown fields.
var enc = mustMode(cbor.EncOptions{Time: cbor.TimeRFC3339Nano, String: cbor.StringToByteString}.UserBufferEncMode())
var (
	requests = decoder(cbor.ExtraDecErrorUnknownField)
	replies  = decoder(cbor.ExtraDecErrorNone)
)

func decoder(extra cbor.ExtraDecErrorCond) cbor.DecMode {
	return mustMode(cbor.DecOptions{
		ByteStringToString: cbor.ByteStringToStringAllowed,
		ByteStringToTime:   cbor.ByteStringToTimeAllowed,
		DupMapKey:          cbor.DupMapKeyEnforcedAPF,
		IndefLength:        cbor.IndefLengthForbidden,
		TagsMd:             cbor.TagsForbidden,
		MaxNestedLevels:    16,
		MaxArrayElements:   131072,
		MaxMapPairs:        65536,
		ExtraReturnErrors:  extra,
	}.DecMode())
}

func mustMode[T any](mode T, err error) T {
	if err != nil {
		panic(err)
	}
	return mode
}

func invalid(reason string) error { return fmt.Errorf("%w: %s", m.ErrInvalid, reason) }

func frameLimit(kind byte) int {
	switch kind {
	case valueFrame:
		return maxValue
	case dataFrame, errorFrame:
		return chunkSize
	case endFrame:
		return 0
	default:
		return -1
	}
}

func putHeader(dst []byte, kind byte, n int) {
	dst[0] = kind
	binary.BigEndian.PutUint32(dst[1:headerSize], uint32(n))
}

func writeFrame(w io.Writer, kind byte, data []byte) error {
	if len(data) > frameLimit(kind) || len(data) == 0 && kind != endFrame {
		return invalid("invalid or oversized frame")
	}
	// In one write. A proxy may hold a second small one back until the first arrived.
	frame := make([]byte, headerSize, headerSize+len(data))
	putHeader(frame, kind, len(data))
	_, err := w.Write(append(frame, data...))
	return err
}

// A stream owns its scratch space. Small frame data is valid until the
// next read on this reader. Large metadata frames are never retained.
type frameReader struct {
	header [headerSize]byte
	buf    []byte
}

func (f *frameReader) read(r io.Reader) (byte, []byte, error) {
	header := f.header[:]
	if _, err := io.ReadFull(r, header); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	kind := header[0]
	n := int64(binary.BigEndian.Uint32(header[1:]))
	if n > int64(frameLimit(kind)) || n == 0 && kind != endFrame {
		return 0, nil, invalid("invalid frame header")
	}
	if n <= chunkSize {
		if n > int64(cap(f.buf)) {
			f.buf = make([]byte, n)
		}
		payload := f.buf[:n]
		_, err := io.ReadFull(r, payload)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return kind, payload, err
	}
	// Grow with received bytes rather than reserving a maximum-sized frame
	// for each peer that sent only a length prefix.
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, r, n); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return kind, buf.Bytes(), nil
}

var valueBuffers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// Encode directly behind the header for a single write. Avoid retaining
// oversized buffers after requests with large inputs or image results.
func writeValue(w io.Writer, v any) error {
	buf := valueBuffers.Get().(*bytes.Buffer)
	defer func() {
		if buf.Cap() <= chunkSize {
			buf.Reset()
			valueBuffers.Put(buf)
		}
	}()
	var header [headerSize]byte
	buf.Write(header[:])
	if err := enc.MarshalToBuffer(v, buf); err != nil {
		return invalid("cannot encode value")
	}
	n := buf.Len() - headerSize
	if n == 0 || n > maxValue {
		return invalid("invalid or oversized frame")
	}
	putHeader(buf.Bytes(), valueFrame, n)
	_, err := w.Write(buf.Bytes())
	return err
}

func decode(data []byte, dst any) error        { return decodeAs(replies, data, dst) }
func decodeRequest(data []byte, dst any) error { return decodeAs(requests, data, dst) }

func decodeAs(mode cbor.DecMode, data []byte, dst any) error {
	// A top-level null or undefined would silently leave a zero-valued
	// destination, including a false acknowledgment of success.
	if len(data) == 0 || data[0] == 0xf6 || data[0] == 0xf7 || mode.Unmarshal(data, dst) != nil {
		return invalid("malformed value")
	}
	return nil
}

func readValue(r io.Reader, dst any) error {
	var reader frameReader
	kind, data, err := reader.reply(r)
	if err != nil {
		return err
	}
	if kind != valueFrame {
		return invalid("expected value")
	}
	return decode(data, dst)
}

type failure struct {
	Code    string
	Message string
}

var categories = []struct {
	code string
	err  error
}{
	{"invalid", m.ErrInvalid}, {"notFound", m.ErrNotFound}, {"conflict", m.ErrConflict},
	{"denied", m.ErrDenied}, {"offline", m.ErrOffline}, {"detached", m.ErrDetached},
	{"canceled", context.Canceled}, {"deadline", context.DeadlineExceeded},
	{"closed", io.ErrClosedPipe}, {"unavailable", m.ErrUnavailable},
	{"missing", fs.ErrNotExist}, {"permission", fs.ErrPermission},
}

type remoteError struct {
	message string
	cause   error
}

func (e *remoteError) Error() string { return e.message }
func (e *remoteError) Unwrap() error { return e.cause }

// ErrorCode reports the v1 protocol category of a machine error. It
// returns an empty string for success and "unavailable" for unknown errors.
// Prefer errors.Is for control flow within Go.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	for _, c := range categories {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return "unavailable"
}

func sendError(w io.Writer, err error) error {
	f := failure{Code: ErrorCode(err), Message: err.Error()}
	if len(f.Message) > 4096 {
		f.Message = f.Message[:4096]
	}
	data, e := enc.Marshal(f)
	if e != nil {
		return e
	}
	return writeFrame(w, errorFrame, data)
}

func (reader *frameReader) reply(r io.Reader) (byte, []byte, error) {
	kind, data, err := reader.read(r)
	if err != nil || kind != errorFrame {
		return kind, data, err
	}
	var f failure
	if err := decode(data, &f); err != nil {
		return 0, nil, err
	}
	for _, c := range categories {
		if f.Code == c.code {
			return 0, nil, &remoteError{f.Message, c.err}
		}
	}
	return 0, nil, &remoteError{f.Message, m.ErrUnavailable}
}
