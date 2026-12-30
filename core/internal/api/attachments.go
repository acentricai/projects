package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
)

// uploadLimit is how long a file may take to arrive. Gateway allows the same.
const uploadLimit = 200 * time.Second

func Attachments(mail *messages.Service) Handlers {
	return Handlers{
		"POST /v1/projects/{project}/attachments": func(w http.ResponseWriter, r *http.Request) {
			// The server's limit for reading a request is too short for a large file.
			if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadLimit)); err != nil {
				fail(w, r, err)
				return
			}
			body := &upload{r: r.Body}
			a, err := mail.Upload(r.Context(), id.Project(r.PathValue("project")), r.URL.Query().Get("name"), body)
			if body.err != nil {
				err = body.err
			}
			reply(w, r, attachmentView(a), err)
		},
		"GET /v1/projects/{project}/attachments/{attachment}": func(w http.ResponseWriter, r *http.Request) {
			a, content, err := mail.Download(r.Context(), id.Project(r.PathValue("project")), id.Attachment(r.PathValue("attachment")))
			if err != nil {
				fail(w, r, err)
				return
			}
			defer content.Close()
			name := a.Name
			if a.Kind == messages.Directory {
				name += ".tar"
			}
			h := w.Header()
			h.Set("Content-Type", "application/octet-stream")
			h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			h.Set("Content-Length", strconv.FormatInt(a.Size, 10))
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Cache-Control", "no-store")
			_, _ = io.Copy(w, content)
		},
	}
}

// upload remembers that the client, and not Core, failed.
type upload struct {
	r   io.Reader
	err error
}

func (u *upload) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	switch {
	case err == nil || err == io.EOF:
	case errors.Is(err, os.ErrDeadlineExceeded):
		u.err = problem.Invalid.Errorf("the file took too long to arrive")
	default:
		u.err = problem.Invalid.Errorf("the file did not arrive completely")
	}
	return n, err
}

func attachmentView(a messages.Attachment) api.Attachment {
	return api.Attachment{ID: a.ID, Name: a.Name, Kind: api.AttachmentKind(a.Kind), Size: a.Size}
}
