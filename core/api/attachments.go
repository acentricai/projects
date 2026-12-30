package api

import "github.com/acentricai/projects/core/internal/id"

var attachmentRoutes = []Route{
	// ?name= is the name of the file, up to 255 bytes. The file has up to 64 MiB.
	{Method: "POST", Path: "/v1/projects/{project}/attachments", For: Browser, Request: Upload{}, Response: Attachment{}},
	// Always a download, never shown as a page. A directory comes as a tar file.
	{Method: "GET", Path: "/v1/projects/{project}/attachments/{attachment}", For: Browser},
}

// Upload is a body that is the file itself, not JSON.
type Upload struct{}

// Attachment is a file or directory in a message. One that no message has used
// disappears after 24 hours.
type Attachment struct {
	ID   id.Attachment  `json:"id"`
	Name string         `json:"name"`
	Kind AttachmentKind `json:"kind"`
	Size int64          `json:"size"` // Bytes. Of the tar file, for a directory.
}

type AttachmentKind string

const (
	AttachmentFile      AttachmentKind = "file"
	AttachmentDirectory AttachmentKind = "directory" // Only agents can send one.
)
