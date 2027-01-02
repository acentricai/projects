package server

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/gateway/devices"
)

const heartbeat = 30 * time.Second // Finds out when a browser has left without saying so.

// The name with __Host- makes browsers insist on a cookie of exactly this host.
func (s *Server) cookieName() string {
	if s.origin.Scheme == "https" {
		return "__Host-projects"
	}
	return "projects-dev"
}

func (s *Server) token(r *http.Request) string {
	c, err := r.Cookie(s.cookieName())
	if err != nil {
		return ""
	}
	return c.Value
}

// setCookie deletes the cookie if token is empty.
func (s *Server) setCookie(w http.ResponseWriter, token string) {
	age := int(devices.IdleLimit.Seconds())
	if token == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(), Value: token, Path: "/", MaxAge: age,
		HttpOnly: true, Secure: s.origin.Scheme == "https", SameSite: http.SameSiteStrictMode})
}

func (s *Server) pair(w http.ResponseWriter, r *http.Request) {
	if !s.limits.allow(r, time.Now()) {
		w.Header().Set("Retry-After", "60")
		fail(w, http.StatusTooManyRequests, codeTooManyTries, "too many attempts")
		return
	}
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, api.CodeInvalid, "JSON is expected")
		return
	}
	var in struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 2048), &in, json.RejectUnknownMembers(true)) != nil {
		failed(w, devices.ErrInvalidKey)
		return
	}
	// Before the key is used up.
	if session, err := s.devices.Enter(r.Context(), s.token(r)); err == nil {
		session.Leave()
		fail(w, http.StatusConflict, codeAlreadyPaired, "this browser is already paired")
		return
	} else if !errors.Is(err, devices.ErrSignedOut) {
		failed(w, err)
		return
	}
	device, token, err := s.devices.Pair(in.Key, in.Name)
	if err != nil {
		failed(w, err)
		return
	}
	s.setCookie(w, token)
	reply(w, http.StatusCreated, device)
}

func (s *Server) session(w http.ResponseWriter, r *http.Request, d devices.Device) {
	s.setCookie(w, s.token(r))
	reply(w, http.StatusOK, d)
}

func (s *Server) signOut(w http.ResponseWriter, _ *http.Request, d devices.Device) {
	if err := s.devices.Remove(d.ID); err != nil {
		failed(w, err)
		return
	}
	s.setCookie(w, "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) list(w http.ResponseWriter, _ *http.Request, d devices.Device) {
	list, err := s.devices.List(d.ID)
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusOK, list)
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request, d devices.Device) {
	id := r.PathValue("id")
	if id == d.ID {
		s.signOut(w, r, d)
		return
	}
	if err := s.devices.Remove(id); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Invitation is a pairing key with the link that carries it. The part after #
// stays in the browser.
type Invitation struct {
	devices.Key
	Link string `json:"link"`
}

// Invite makes a pairing key. The empty issuer is the server itself.
func (s *Server) Invite(issuer string) (Invitation, error) {
	key, err := s.devices.NewKey(issuer)
	return Invitation{key, s.origin.String() + "/pair#" + key.Key}, err
}

// PairingKey is for an administrator on the server.
func (s *Server) PairingKey() (api.PairingKey, error) {
	in, err := s.Invite("")
	return api.PairingKey{Key: in.Key.Key, Link: in.Link, Expires: time.UnixMilli(in.Expires).UTC()}, err
}

func (s *Server) newKey(w http.ResponseWriter, _ *http.Request, d devices.Device) {
	in, err := s.Invite(d.ID)
	if err != nil {
		failed(w, err)
		return
	}
	reply(w, http.StatusCreated, in)
}

func (s *Server) cancelKey(w http.ResponseWriter, r *http.Request, d devices.Device) {
	if err := s.devices.CancelKey(d.ID, r.PathValue("id")); err != nil {
		failed(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// events tells open tabs that the devices or keys have changed, and at the end
// that this browser was removed. It never says what has changed.
func (s *Server) events(w http.ResponseWriter, r *http.Request, d devices.Device) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(text string) bool {
		_, err := fmt.Fprint(w, text)
		return err == nil && http.NewResponseController(w).Flush() == nil
	}
	beat := time.NewTicker(heartbeat)
	defer beat.Stop()
	text := fmt.Sprintf("id: %s\ndata: changed\n\n", d.ID)
	for {
		changed := s.devices.Changed()
		if !send(text) {
			return
		}
		select {
		case <-r.Context().Done():
			if errors.Is(context.Cause(r.Context()), devices.ErrSignedOut) {
				send("data: signed_out\n\n")
			}
			return
		case <-changed:
			text = "data: changed\n\n"
		case <-beat.C:
			text = ": keepalive\n\n"
		}
	}
}

const (
	maxTries     = 12 // Per address and minute.
	maxAddresses = 8192
)

// limiter counts the pairing attempts of the current minute.
type limiter struct {
	mu     sync.Mutex
	minute int64
	tries  map[netip.Addr]int
}

func (l *limiter) allow(r *http.Request, now time.Time) bool {
	from := address(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	if minute := now.Unix() / 60; l.tries == nil || minute != l.minute {
		l.minute, l.tries = minute, map[netip.Addr]int{}
	}
	if l.tries[from] >= maxTries || l.tries[from] == 0 && len(l.tries) >= maxAddresses {
		return false
	}
	l.tries[from]++
	return true
}

// address returns who is asking. Only the proxy on this server is believed, and
// only the last address, which it has added itself.
func address(r *http.Request) netip.Addr {
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	ip := peer.Addr().Unmap()
	if v := r.Header.Values("X-Forwarded-For"); ip.IsLoopback() && len(v) > 0 {
		last := v[len(v)-1]
		if a, err := netip.ParseAddr(strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])); err == nil {
			ip = a.Unmap()
		}
	}
	if ip.Is6() { // One customer usually has all of a /64.
		ip = netip.PrefixFrom(ip.WithZone(""), 64).Masked().Addr()
	}
	return ip
}
