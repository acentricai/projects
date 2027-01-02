package previews

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/gateway/devices"
	"github.com/acentricai/projects/core/internal/store"
)

const (
	ticketLife = 2 * time.Minute
	accessLife = 12 * time.Hour
	// Exchange is where a browser gives its ticket, on the hostname of the preview.
	Exchange = "/.well-known/projects-preview"
	// The browser accepts this name only from the hostname itself.
	cookieName = "__Host-preview"
)

// Member is one member of a project, or its Manager. Only Core knows whether it exists.
type Member struct{ Project, ID string }

// Core is what previews need of it. device names the browser and gives no rights.
type Core interface {
	// CheckPreview returns the Machine of the member if something listens
	// on the port there, and how much time is left for recording the access.
	CheckPreview(ctx context.Context, device string, m Member, port uint16) (machine string, left time.Duration, err error)
	// ConnectPreview fails if the member has another Machine by now.
	ConnectPreview(ctx context.Context, device string, m Member, machine string, port uint16) (net.Conn, error)
}

// Refusal is an answer of Core that is not a success.
type Refusal struct {
	Status  int
	Code    api.ErrorCode
	Message string
}

func (r *Refusal) Error() string { return r.Message }

type Previews struct {
	db       *store.DB
	devices  *devices.Devices
	core     Core
	origin   *url.URL // Of the web client.
	checkTLS func(context.Context, string) error
}

func New(db *store.DB, d *devices.Devices, core Core, origin *url.URL, caddyPort uint16) *Previews {
	p := &Previews{db: db, devices: d, core: core, origin: origin}
	if caddyPort != 0 {
		p.checkTLS = caddyProbe(caddyPort)
	}
	return p
}

// Label returns the first part of the hostname if host belongs to previews.
func (p *Previews) Label(host string) (string, bool) {
	return p.cut(host, p.origin.Host)
}

func (p *Previews) cut(host, base string) (string, bool) {
	label, ok := strings.CutSuffix(strings.ToLower(host), ".preview."+base)
	return label, ok && label != "" && !strings.Contains(label, ".") && Origins(p.origin) != ""
}

// label is the same whenever the same port is opened again, so that it needs only one
// certificate. Another project or Machine has another one, and with it another origin
// in the browser. No two members have the same Machine.
func label(project, machine string, port uint16) string {
	return fmt.Sprintf("p-%x", digest(fmt.Sprintf("%s/%s/%d", project, machine, port))[:16])
}

func digest(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// Ticket lets the browser that asked for it into one preview, once. The browser sends
// it to Exchange on the origin.
type Ticket struct {
	Origin    string `json:"origin,omitzero"`
	Ticket    string `json:"ticket,omitzero"`
	Preparing string `json:"preparing,omitzero"` // Poll with this handle instead of opening the origin.
}

// Open makes a ticket if something listens on the port.
func (p *Previews) Open(ctx context.Context, device string, m Member, port uint16, preparing string) (Ticket, error) {
	if Origins(p.origin) == "" {
		return Ticket{}, &Refusal{http.StatusServiceUnavailable, api.CodeUnavailable, "previews need Projects to have an https address with a hostname"}
	}
	if preparing != "" {
		return p.prepare(ctx, device, m, port, preparing)
	}
	t, err := p.register(ctx, device, m, port)
	if err != nil || p.checkTLS == nil {
		return t, err
	}
	// Only give the browser a handle to poll with, not the exchange secret.
	return p.prepare(ctx, device, m, port, hex.EncodeToString(digest(t.Ticket)))
}

// Register before the TLS handshake: Caddy asks Allowed before it obtains a
// certificate. Core's deadline only covers checking the port and recording it.
func (p *Previews) register(ctx context.Context, device string, m Member, port uint16) (_ Ticket, err error) {
	machine, left, err := p.core.CheckPreview(ctx, device, m, port)
	if err != nil {
		return Ticket{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	defer func() {
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = &Refusal{http.StatusGatewayTimeout, api.CodeTimeout, "opening the preview took too long"}
		}
	}()
	now, name, secret := time.Now(), label(m.Project, machine, port), rand.Text()
	life := ticketLife
	if p.checkTLS != nil {
		life = prepareLimit
	}
	err = p.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`DELETE FROM previews WHERE expires<=?`, now.UnixMilli()); err != nil {
			return err
		}
		// Fails if the device was removed meanwhile.
		_, err := tx.Exec(`INSERT INTO previews(secret, device, label, project, member, machine, port, pending, expires) VALUES(?, ?, ?, ?, ?, ?, ?, 1, ?)`,
			digest(secret), device, name, m.Project, m.ID, machine, port, now.Add(life).UnixMilli())
		return err
	})
	if err != nil {
		return Ticket{}, err
	}
	return Ticket{Origin: originOf(p.origin, name), Ticket: secret}, nil
}

// Allowed says whether a hostname needs a certificate now.
func (p *Previews) Allowed(ctx context.Context, hostname string) (bool, error) {
	name, ok := p.cut(hostname, p.origin.Hostname())
	if !ok {
		return false, nil
	}
	err := p.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM previews WHERE label=? AND expires>?)`, name, time.Now().UnixMilli()).Scan(&ok)
	})
	return ok, err
}

// Serve answers every request to the hostname with this label.
func (p *Previews) Serve(w http.ResponseWriter, r *http.Request, label string) {
	if r.URL.Path == Exchange {
		p.exchange(w, r, label)
		return
	}
	if !p.acceptable(r) {
		p.refuse(w, http.StatusForbidden, "This request is not allowed in a preview.")
		return
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		p.refuse(w, http.StatusUnauthorized, signIn)
		return
	}
	var a access
	var expires int64
	err = p.db.Read(r.Context(), func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT device, project, member, machine, port, expires FROM previews WHERE secret=? AND label=? AND pending=0 AND expires>?`,
			digest(c.Value), label, time.Now().UnixMilli()).Scan(&a.device, &a.member.Project, &a.member.ID, &a.machine, &a.port, &expires)
	})
	if errors.Is(err, sql.ErrNoRows) {
		p.refuse(w, http.StatusUnauthorized, signIn)
		return
	}
	if err != nil {
		p.refuse(w, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	// Ends with the ticket's time, and when the device is removed.
	ctx, cancel := context.WithDeadline(r.Context(), time.UnixMilli(expires))
	defer cancel()
	session, err := p.devices.EnterDevice(ctx, a.device)
	if err != nil {
		p.refuse(w, http.StatusUnauthorized, signIn)
		return
	}
	defer session.Leave()
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{}) // The short limit of the HTTP server.
	p.proxy(w, r.WithContext(session.Context), a)
}

const signIn = "This preview is not open any more. Open it again in Projects."

type access struct {
	device  string
	member  Member
	machine string
	port    uint16
}

// acceptable refuses what other sites send, also other previews, which are the same
// site for a browser. They may only be navigated here, as the web client does with its
// frame. It also refuses service workers. One would stay in the browser and answer
// for whatever runs on the port later.
func (p *Previews) acceptable(r *http.Request) bool {
	h := r.Header
	site, dest := h.Get("Sec-Fetch-Site"), h.Get("Sec-Fetch-Dest")
	if r.Method == http.MethodConnect || h.Get("Service-Worker") != "" || dest == "serviceworker" {
		return false
	}
	if u := h.Get("Upgrade"); u != "" && !strings.EqualFold(u, "websocket") {
		return false
	}
	for _, o := range h.Values("Origin") {
		// Forms of a page with the policy "no-referrer" send null, also to their own origin.
		if o != "https://"+r.Host && !(o == "null" && site == "same-origin") {
			return false
		}
	}
	switch site {
	case "", "same-origin":
		return true
	case "same-site", "none":
		return r.Method == http.MethodGet && (dest == "iframe" || dest == "document")
	}
	return false
}

func (p *Previews) exchange(w http.ResponseWriter, r *http.Request, label string) {
	if o := r.Header.Values("Origin"); r.Method != http.MethodPost || len(o) != 1 || o[0] != p.origin.String() {
		p.refuse(w, http.StatusForbidden, "Only Projects can open a preview.")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", p.origin.String())
	w.Header().Set("Access-Control-Allow-Credentials", "true")
	ticket, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128))
	if err != nil {
		p.refuse(w, http.StatusBadRequest, "This is not a ticket.")
		return
	}
	secret, now := rand.Text(), time.Now()
	n, err := p.change(r.Context(), `UPDATE previews SET secret=?, pending=0, expires=? WHERE secret=? AND label=? AND pending=1 AND expires>?`,
		digest(secret), now.Add(accessLife).UnixMilli(), digest(string(ticket)), label, now.UnixMilli())
	if err != nil {
		p.refuse(w, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	if n != 1 {
		p.refuse(w, http.StatusForbidden, "This ticket is not valid any more.")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: secret, Path: "/", MaxAge: int(accessLife.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// change runs one statement and returns how many rows it has changed.
func (p *Previews) change(ctx context.Context, query string, args ...any) (n int64, err error) {
	err = p.db.Write(ctx, func(tx *store.Tx) error {
		res, err := tx.Exec(query, args...)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	return n, err
}

// refuse answers in Gateway's own words. People see them in the frame.
func (p *Previews) refuse(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; "+p.frames())
	h.Set("Cache-Control", "no-store")
	http.Error(w, text, status)
}

// frames lets only the web client and the preview itself show a preview.
func (p *Previews) frames() string { return "frame-ancestors 'self' " + p.origin.String() }
