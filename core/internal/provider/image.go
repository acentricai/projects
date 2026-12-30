package provider

import (
	"crypto/sha256"
	"encoding/hex"
)

// Image contains one encoded PNG, JPEG or WebP file. Supply the original
// bytes, without a data URL or base64 wrapper. Keep them stable until the
// call returns. Native providers may retain attachments in their transcripts.
type Image struct {
	MIMEType string
	Data     []byte
}

// ImageDigest identifies the ordered attachments on one message or tool result.
// The empty value means no attachments. Applications retain the actual files.
type ImageDigest string

func (d ImageDigest) Valid() bool {
	if d == "" {
		return true
	}
	if len(d) != sha256.Size*2 {
		return false
	}
	for _, c := range d {
		if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// DigestImages binds MIME types, file contents and order without embedding
// attachment data in events. The Claude inspection worker uses the same format.
func DigestImages(images []Image) ImageDigest {
	if len(images) == 0 {
		return ""
	}
	h := sha256.New()
	for _, im := range images {
		sum := sha256.Sum256(im.Data)
		h.Write([]byte(im.MIMEType))
		h.Write([]byte{0})
		h.Write(sum[:])
	}
	return ImageDigest(hex.EncodeToString(h.Sum(nil)))
}

// UserMessage returns the sequence-zero item for the application's event log.
func (r RunRequest) UserMessage() UserMessage {
	return UserMessage{Text: r.Input, ImageDigest: DigestImages(r.Images)}
}
