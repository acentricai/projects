package checkpoint

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/acentricai/projects/core/internal/provider"
)

// Write replaces the entire binding in one rename. A directory sync failure
// after publication is ambiguous and must not invite an automatic retry.
func Write(path string, v any) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	data, err := encode(path, payload)
	if err != nil {
		return err
	}
	return WriteBytes(path, data)
}

// Bind the checksum to the filename so exchanging two session files also
// fails validation. This detects accidental corruption, not hostile edits.
type envelope struct {
	Version  int
	Checksum string
	Payload  json.RawMessage
}

func encode(path string, payload []byte) ([]byte, error) {
	h := sha256.New()
	h.Write([]byte(filepath.Base(path) + "\x00"))
	h.Write(payload)
	return json.Marshal(envelope{Version: 1, Checksum: fmt.Sprintf("%x", h.Sum(nil)), Payload: payload})
}

// Decode accepts legacy unwrapped checkpoints. The caller still validates
// the decoded binding, including its owner and native coordinates.
func Decode(path string, data []byte, v any) error {
	return decode(path, data, v, true)
}

// DecodeStrict requires a checksummed envelope for new file formats.
func DecodeStrict(path string, data []byte, v any) error { return decode(path, data, v, false) }

func decode(path string, data []byte, v any, legacy bool) error {
	var file envelope
	if err := json.Unmarshal(data, &file); err != nil {
		return err
	}
	if legacy && file.Version == 0 && file.Checksum == "" && file.Payload == nil {
		return json.Unmarshal(data, v)
	}
	expected, err := encode(path, file.Payload)
	if err != nil || !bytes.Equal(expected, data) {
		return provider.ErrSessionLost
	}
	return json.Unmarshal(file.Payload, v)
}

func WriteBytes(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".checkpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	publicationPoint("before")
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	publicationPoint("after")
	return syncParent(path)
}

func Remove(path string) error {
	if err := os.Remove(path); err != nil {
		return err
	}
	return syncParent(path)
}

func syncParent(path string) error {
	d, err := os.Open(filepath.Dir(path))
	if err == nil {
		err = d.Sync()
		if e := d.Close(); err == nil {
			err = e
		}
	}
	if err != nil {
		return errors.Join(provider.ErrSessionLost, err)
	}
	return nil
}
