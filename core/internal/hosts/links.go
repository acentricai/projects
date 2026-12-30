package hosts

import (
	"context"
	"crypto"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Links is configured only with the public installer origin, never a request's
// Host or forwarding headers. Empty configuration disables personal installs.
type Links struct {
	core                  *Service
	origin, callback, dir string
}

func NewLinks(s *Service, origin, dir string) (*Links, error) {
	l := &Links{core: s, origin: origin, dir: dir}
	if origin == "" {
		return l, nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.Path != "" || strings.ContainsAny(origin, "?#") || strings.HasSuffix(origin, ":") ||
		!(u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("machine origin must be an HTTPS origin (HTTP only for loopback)")
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid machine origin port")
		}
	}
	l.callback = "ws" + strings.TrimPrefix(u.Scheme, "http") + "://" + u.Host + "/machine/connect"
	return l, nil
}

type MachineLink struct {
	ID        id.Machine
	Command   string
	ExpiresAt time.Time
}

// The random reservation ID and the original installation's signing key let
// the issuing client recover the command after reload. SQLite only holds its
// digest, not a usable bearer credential. Never expose the signature itself.
func (l *Links) link(label string, m id.Machine, expiry int64) (MachineLink, []byte, error) {
	sig, err := l.core.key.Sign(nil, []byte("projects:install:v1\x00"+label+"\x00"+string(m)), crypto.Hash(0))
	if err != nil {
		return MachineLink{}, nil, err
	}
	code := sha256.Sum256(sig)
	token := "mh_" + base64.RawURLEncoding.EncodeToString(code[:])
	digest := sha256.Sum256([]byte(token))
	cmd := "(script=$(curl -qfsS --location --max-redirs 0 -H 'Authorization: Bearer " + token + "' " + quote(l.origin+"/machine/install") + ") && printf '%s\\n' \"$script\" | sh)"
	return MachineLink{m, cmd, time.UnixMilli(expiry).UTC()}, digest[:], nil
}

func (l *Links) Issue(ctx context.Context, label, key string) (MachineLink, error) {
	var result MachineLink
	if label == "" {
		return result, problem.Invalid.Errorf("a client label is required")
	}
	if l.origin == "" || l.dir == "" {
		return result, problem.Unavailable.Errorf("personal installation is not configured")
	}
	version, err := ResolveVersion(l.dir, "latest")
	if err != nil {
		return result, problem.Unavailable.Errorf("no Host release is available")
	}
	req := store.Request{Actor: label, Operation: "hosts/issue", Key: key}
	err = l.core.db.Write(ctx, func(tx *store.Tx) error {
		saved, replay, err := store.Replay(tx, req)
		if err != nil {
			return err
		}
		if replay {
			var expiry int64
			err = tx.QueryRow(`SELECT expires FROM install_links WHERE label=? AND id=? AND expires>?`, label, saved, time.Now().UnixMilli()).Scan(&expiry)
			if errors.Is(err, sql.ErrNoRows) {
				return problem.NotFound.Errorf("this link is no longer available")
			}
			if err != nil {
				return err
			}
			result, _, err = l.link(label, id.Machine(saved), expiry)
			return err
		}
		now := time.Now()
		var digest []byte
		result, digest, err = l.link(label, id.New[id.Machine](), now.Add(10*time.Minute).UnixMilli())
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM install_links WHERE label=? OR expires<=?`, label, now.UnixMilli()); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO install_links(id,label,digest,version,expires) VALUES(?,?,?,?,?)`, result.ID, label, digest, version, result.ExpiresAt.UnixMilli()); err != nil {
			return err
		}
		return store.Save(tx, req, string(result.ID))
	})
	return result, err
}

func (l *Links) Current(ctx context.Context, label string) ([]MachineLink, error) {
	if label == "" || l.origin == "" {
		return nil, nil
	}
	var m id.Machine
	var expiry int64
	err := l.core.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT id,expires FROM install_links WHERE label=? AND expires>?`, label, time.Now().UnixMilli()).Scan(&m, &expiry)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	link, _, err := l.link(label, m, expiry)
	return []MachineLink{link}, err
}

func (l *Links) Cancel(ctx context.Context, label string, m id.Machine) error {
	return l.core.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM install_links WHERE label=? AND id=?`, label, m)
		return err
	})
}
func (l *Links) DropClient(ctx context.Context, label string) error {
	return l.core.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM install_links WHERE label=?`, label)
		return err
	})
}

var ErrInvitation = errors.New("invalid or expired install link")

type Invitation struct {
	ID      id.Machine
	Version string
}

// Downloads may be repeated. Completion checks the same digest and expiry
// again under the single writer before spending the invitation.
func (l *Links) Authorize(ctx context.Context, token string) (Invitation, error) {
	var a Invitation
	if l.origin == "" || l.dir == "" || len(token) != 46 || !strings.HasPrefix(token, "mh_") {
		return a, ErrInvitation
	}
	d := sha256.Sum256([]byte(token))
	err := l.core.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT id,version FROM install_links WHERE digest=? AND expires>?`, d[:], time.Now().UnixMilli()).Scan(&a.ID, &a.Version)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrInvitation
	}
	return a, err
}

//go:embed personal_install.sh
var installer string

func (l *Links) Script(a Invitation, token string) string {
	return strings.NewReplacer("@origin@", quote(l.origin), "@address@", quote(l.callback), "@public@", quote(base64.StdEncoding.EncodeToString(l.core.PublicKey())), "@version@", a.Version, "@token@", token, "@transaction@", string(a.ID)).Replace(installer)
}
func (l *Links) Archive(a Invitation, version, platform string) ([]byte, error) {
	if version != a.Version {
		return nil, ErrInvitation
	}
	return Package(l.dir, a.Version, platform)
}
