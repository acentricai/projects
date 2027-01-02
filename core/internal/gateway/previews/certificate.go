package previews

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"syscall"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/store"
)

const prepareLimit = 3 * time.Minute

// Only the installer-configured loopback listener is ever dialed. A verified
// handshake with this SNI both triggers on-demand issuance and proves readiness.
func caddyProbe(port uint16) func(context.Context, string) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	return func(ctx context.Context, hostname string) error {
		d := tls.Dialer{Config: &tls.Config{ServerName: hostname}}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	}
}

// A long poll does not keep a Machine awake or redial its application. The
// existing pending ticket authorizes Caddy until issuance or the fixed deadline.
func (p *Previews) prepare(ctx context.Context, device string, m Member, port uint16, handle string) (Ticket, error) {
	expired := &Refusal{http.StatusGatewayTimeout, api.CodeTimeout, "the preview certificate was not ready in time. Check Caddy’s log for issuance errors or limits"}
	key, err := hex.DecodeString(handle)
	if err != nil || len(key) != 32 || p.checkTLS == nil {
		return Ticket{}, expired
	}
	var name string
	var expires int64
	err = p.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT label, expires FROM previews WHERE secret=? AND device=? AND project=? AND member=? AND port=? AND pending=1`, key, device, m.Project, m.ID, port).Scan(&name, &expires)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Ticket{}, expired
	}
	if err != nil {
		return Ticket{}, err
	}
	deadline := time.UnixMilli(expires)
	if !time.Now().Before(deadline) {
		return Ticket{}, expired
	}
	probe, cancel := context.WithTimeout(ctx, min(time.Until(deadline), 15*time.Second))
	defer cancel()
	err = p.checkTLS(probe, name+".preview."+p.origin.Hostname())
	if ctx.Err() != nil {
		return Ticket{}, ctx.Err()
	}
	if err != nil {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return Ticket{}, &Refusal{http.StatusBadGateway, api.CodeUnavailable, "the local HTTPS service is not accepting connections"}
		}
		var verify *tls.CertificateVerificationError
		if errors.As(err, &verify) {
			msg := "the preview certificate is not trusted"
			var invalid x509.CertificateInvalidError
			var mismatch x509.HostnameError
			if errors.As(err, &invalid) && invalid.Reason == x509.Expired {
				msg = "the preview certificate is expired or not yet valid"
			} else if errors.As(err, &mismatch) {
				msg = "the preview certificate does not cover this address"
			}
			return Ticket{}, &Refusal{http.StatusBadGateway, api.CodeUnavailable, msg}
		}
		if !time.Now().Before(deadline) {
			return Ticket{}, expired
		}
		return Ticket{Preparing: handle}, nil
	}
	secret := rand.Text()
	now := time.Now()
	n, err := p.change(ctx, `UPDATE previews SET secret=?, expires=? WHERE secret=? AND pending=1 AND expires>?`, digest(secret), now.Add(ticketLife).UnixMilli(), key, now.UnixMilli())
	if err != nil {
		return Ticket{}, err
	}
	if n != 1 {
		return Ticket{}, expired
	}
	return Ticket{Origin: originOf(p.origin, name), Ticket: secret}, nil
}
