package hosts

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link/identity"
)

// Registration is printed by host init. The provider, not the Host, supplies
// the private dial target. It must not appear in status or diagnostics.
type Registration struct {
	ID        id.Host `json:"id"`
	PublicKey []byte  `json:"public_key"`
	Mode      string  `json:"mode"`
	Address   string  `json:"address,omitempty"`
	Endpoint  string  `json:"endpoint,omitempty"`
}

// Run executes a provisioning script as the intended service account, with
// binary stdin. The channel must survive stopping the Host being replaced.
type Run func(ctx context.Context, script string, stdin []byte) ([]byte, error)

type Spec struct {
	Target   string `json:"target"` // provider Machine ID
	Root     string `json:"root"`
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Version  string `json:"version,omitempty"`
	Mode     string `json:"mode"`
	Address  string `json:"address"`
	Endpoint string `json:"endpoint,omitempty"`
}

type Deployer struct {
	Dir  string
	Core *Service
	busy sync.Map
}

// Failure exposes a fixed diagnostic to callers. Only the
// provisioner may inspect the cause, which can include private endpoints.
type Failure struct {
	reason string
	cause  error
}

func (f *Failure) Error() string { return f.reason }
func (f *Failure) Unwrap() error { return f.cause }

var (
	rootPattern = regexp.MustCompile(`^/[a-zA-Z0-9_./-]+$`)
	namePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
)

func (s Spec) Validate() error {
	if !rootPattern.MatchString(s.Root) || path.Clean(s.Root) != s.Root || !namePattern.MatchString(s.Name) ||
		(s.Scope != "user" && s.Scope != "system") || (s.Version != "" && s.Version != "latest" && !ValidVersion(s.Version)) {
		return problem.Invalid.Errorf("invalid Host installation settings")
	}
	host, port, err := net.SplitHostPort(s.Address)
	n, perr := strconv.ParseUint(port, 10, 16)
	if s.Mode != "websocket" || err != nil || net.ParseIP(host) == nil || perr != nil || n == 0 || s.Endpoint == "" || !validEndpoint(s.Endpoint) {
		return problem.Invalid.Errorf("invalid Host installation route")
	}
	return nil
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func (r hostPackage) prepare(s Spec, key, token string) string {
	return fmt.Sprintf(`set -eu
umask 077
tmp=$(mktemp -d /tmp/host.XXXXXXXX)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' INT TERM HUP
cd "$tmp"
cat >host.tgz
if command -v sha256sum >/dev/null 2>&1; then
    sum=$(sha256sum host.tgz)
else
    sum=$(shasum -a 256 host.tgz)
fi
test "${sum%%%% *}" = %s
tar xzf host.tgz
test "$(./host version)" = %s
sh ./install-host.sh ./host %s %s %s %s %s %s %s`,
		quote(r.digest), quote(r.version+" "+r.platform), quote(s.Root), quote(s.Name), quote(s.Scope), quote(key), quote(s.Mode), quote(s.Address), quote(token))
}

// Deploy verifies and runs the installer, keeping the previous service
// until accept has checked the new one. It does not enroll the Host.
func (d *Deployer) Deploy(ctx context.Context, run Run, s Spec, accept func(context.Context, Registration) error) (err error) {
	if err = s.Validate(); err != nil {
		return err
	}
	if accept == nil || run == nil || d.Core == nil || d.Dir == "" {
		return problem.Invalid.Errorf("incomplete Host installer")
	}
	slot := [2]string{s.Target, s.Root}
	if _, ok := d.busy.LoadOrStore(slot, true); ok {
		return problem.Conflict.Errorf("Host installation in progress")
	}
	defer d.busy.Delete(slot)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	uname, err := run(ctx, "uname -sm", nil)
	if err != nil {
		return &Failure{"could not detect Host platform", err}
	}
	platform, err := Platform(string(uname))
	if err != nil {
		return problem.Invalid.Errorf("unsupported Host platform")
	}
	if strings.HasPrefix(platform, "darwin-") && s.Scope != "user" {
		return problem.Invalid.Errorf("macOS requires a user installation")
	}
	pkg, err := load(d.Dir, s.Version, platform)
	if err != nil {
		return &Failure{"could not select or verify Host release", err}
	}
	token := rand.Text()
	finish := func(ctx context.Context, action string) error {
		_, err := run(ctx, fmt.Sprintf("sh -s -- %s %s %s %s %s", action, quote(s.Root), quote(s.Name), quote(s.Scope), quote(token)), pkg.installer)
		return err
	}
	var reg Registration
	var accepted bool
	defer func() {
		if err == nil || accepted {
			return
		}
		// Cancellation can happen after the service was replaced. Use an
		// independent deadline and never remove a pre-existing grant.
		recoverCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer stop()
		if recovery := finish(recoverCtx, "rollback"); recovery != nil {
			err = &Failure{"Host rollback could not be confirmed, retry installation", errors.Join(err, recovery)}
		}
	}()
	key := base64.StdEncoding.EncodeToString(d.Core.PublicKey())
	out, err := run(ctx, pkg.prepare(s, key, token), pkg.archive)
	if err != nil {
		return &Failure{"Host package installation failed", err}
	}
	if len(out) > 16<<10 || json.Unmarshal(out, &reg, json.RejectUnknownMembers(true)) != nil || reg.Mode != s.Mode || reg.Address != s.Address || reg.Endpoint != "" {
		return &Failure{"invalid Host installer registration", nil}
	}
	peer, err := identity.PeerFromKey(reg.PublicKey)
	if err != nil || reg.ID != id.Host(peer.MachineID()) {
		return &Failure{"invalid Host identity", nil}
	}
	reg.Endpoint = s.Endpoint
	if err = accept(ctx, reg); err != nil {
		return err
	}
	// The commit response can be lost after the backup was retired.
	// Never revoke a healthy Machine on an ambiguous commit. Finalization
	// is idempotent, and a later install can recover a pending journal.
	accepted = true
	if err = finish(ctx, "commit"); err != nil {
		retry, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		if err = finish(retry, "commit"); err != nil {
			return &Failure{"Host healthy but commit unconfirmed, retry installation", err}
		}
	}
	return nil
}

// Accept registers the new pin and probes the running service. A failed
// probe may undo this registration, never a pre-existing grant.
func (s *Service) Accept(ctx context.Context, reg Registration, version string) (Status, error) {
	created, err := s.RegisterInstall(ctx, reg)
	if err != nil {
		return Status{}, &Failure{"could not register installed Host", err}
	}
	status, err := s.confirm(ctx, reg.ID, version, 35*time.Second)
	if err != nil && created {
		recoverCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer stop()
		if revoke := s.Revoke(recoverCtx, reg.ID); revoke != nil {
			return status, &Failure{"Host rollback could not be confirmed, retry installation", errors.Join(err, revoke)}
		}
	}
	return status, err
}

// confirm requires the requested release to be ready and answer a tools ping
// within one budget, not a separate timeout for each step.
func (s *Service) confirm(ctx context.Context, host id.Host, version string, timeout time.Duration) (status Status, err error) {
	ready, done := context.WithTimeout(ctx, timeout)
	defer done()
	if err = s.Refresh(host); err != nil {
		return status, err
	}
	for {
		status, err = s.Status(host)
		if err != nil {
			return status, err
		}
		if status.Ready && status.Version == version {
			break
		}
		select {
		case <-ready.Done():
			return status, &Failure{"requested Host version did not become ready", ready.Err()}
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err = s.Probe(ready, host); err != nil {
		return status, &Failure{"new Host failed tools ping", err}
	}
	return status, nil
}
