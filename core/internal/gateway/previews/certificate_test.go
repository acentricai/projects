package previews

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/api"
)

func TestDelayedCertificate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, origin, nil)
		ctx := t.Context()
		expected := label("pr-a", "m-1", 3000) + ".preview.projects.example.test"
		start := time.Now()
		attempts := 0
		f.checkTLS = func(ctx context.Context, name string) error {
			attempts++
			ok, err := f.Allowed(ctx, name)
			check(t, err)
			if !ok || name != expected {
				t.Fatal("wrong name or Caddy not authorized")
			}
			if time.Since(start) >= 90*time.Second {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
		if _, err := f.Open(ctx, f.device.ID, ada, 1, ""); err == nil || attempts != 0 {
			t.Fatal("requested a certificate for a closed port")
		}
		poll := func(handle string) Ticket {
			r, err := f.Open(ctx, f.device.ID, ada, 3000, handle)
			check(t, err)
			return r
		}
		pending := poll("")
		if pending.Preparing == "" || pending.Ticket != "" || pending.Origin != "" {
			t.Fatal("expected only a polling handle")
		}
		f.do(403, "POST", "https://"+expected+Exchange, "Origin", origin, "body", pending.Preparing)
		for _, wrong := range []struct {
			device string
			member Member
			port   uint16
		}{{f.pair().ID, ada, 3000}, {f.device.ID, ben, 3000}, {f.device.ID, Member{ada.Project, "mb-other"}, 3000}, {f.device.ID, ada, 3001}} {
			if _, err := f.Open(ctx, wrong.device, wrong.member, wrong.port, pending.Preparing); err == nil || attempts != 1 {
				t.Fatal("reused a handle outside its scope")
			}
		}
		f.core.left = 0 // Checking the port again would time out.
		for range 5 {
			if poll(pending.Preparing) != pending {
				t.Fatal("unexpected polling result")
			}
		}
		ticket := poll(pending.Preparing)
		if ticket.Ticket == "" || ticket.Origin != "https://"+expected || ticket.Preparing != "" {
			t.Fatal("missing ticket after TLS confirmation")
		}
		if _, err := f.Open(ctx, f.device.ID, ada, 3000, pending.Preparing); err == nil {
			t.Fatal("handle issued two tickets")
		}
		time.Sleep(ticketLife - time.Second)
		f.do(204, "POST", ticket.Origin+Exchange, "Origin", origin, "body", ticket.Ticket)
	})
}

func TestCertificateDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, origin, nil)
		f.checkTLS = func(ctx context.Context, _ string) error { <-ctx.Done(); return ctx.Err() }
		pending, err := f.Open(t.Context(), f.device.ID, ada, 3000, "")
		check(t, err)
		time.Sleep(prepareLimit - 16*time.Second)
		_, err = f.Open(t.Context(), f.device.ID, ada, 3000, pending.Preparing)
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != api.CodeTimeout {
			t.Fatal(err)
		}
		allowed, err := f.Allowed(t.Context(), label("pr-a", "m-1", 3000)+".preview.projects.example.test")
		check(t, err)
		if allowed {
			t.Fatal("expired handle still authorizes a certificate")
		}
	})
}

func TestCaddyProbe(t *testing.T) {
	srv := httptest.NewUnstartedServer(nil)
	names := make(chan string, 1)
	srv.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) { names <- hello.ServerName; return nil, nil }}
	srv.StartTLS()
	defer srv.Close()
	f := newFixture(t, origin, nil)
	f.checkTLS = caddyProbe(uint16(srv.Listener.Addr().(*net.TCPAddr).Port))
	_, err := f.Open(t.Context(), f.device.ID, ada, 3000, "")
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Status != 502 {
		t.Fatal("untrusted certificate was not reported", err)
	}
	if <-names != label("pr-a", "m-1", 3000)+".preview.projects.example.test" {
		t.Fatal("wrong SNI")
	}
}
