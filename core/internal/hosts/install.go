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

func (r release) prepare(s Spec, key, token string) string {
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

// Install verifies the artifact before transferring it and verifies the
// authenticated running service before retiring the backup.
func (d *Deployer) Install(ctx context.Context, run Run, s Spec) (status Status, err error) {
	return d.InstallBound(ctx, run, s, nil)
}

// InstallBound checkpoints the returned Host identity before Core accepts its
// registration. A rejected binding aborts the installation and rolls it back.
func (d *Deployer) InstallBound(ctx context.Context, run Run, s Spec, bind func(Registration) error) (status Status, err error) {
	if err = s.Validate(); err != nil {
		return status, err
	}
	if run == nil || d.Core == nil || d.Dir == "" {
		return status, problem.Invalid.Errorf("incomplete Host installer")
	}
	slot := [2]string{s.Target, s.Root}
	if _, ok := d.busy.LoadOrStore(slot, true); ok {
		return status, problem.Conflict.Errorf("Host installation in progress")
	}
	defer d.busy.Delete(slot)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	uname, err := run(ctx, "uname -sm", nil)
	if err != nil {
		return status, &Failure{"could not detect Host platform", err}
	}
	platform, err := Platform(string(uname))
	if err != nil {
		return status, problem.Invalid.Errorf("unsupported Host platform")
	}
	if strings.HasPrefix(platform, "darwin-") && s.Scope != "user" {
		return status, problem.Invalid.Errorf("macOS requires a user installation")
	}
	pkg, err := load(d.Dir, s.Version, platform)
	if err != nil {
		return status, &Failure{"could not select or verify Host release", err}
	}
	token := rand.Text()
	finish := func(ctx context.Context, action string) error {
		_, err := run(ctx, fmt.Sprintf("sh -s -- %s %s %s %s %s", action, quote(s.Root), quote(s.Name), quote(s.Scope), quote(token)), pkg.installer)
		return err
	}
	var reg Registration
	var created, accepted bool
	defer func() {
		if err == nil || accepted {
			return
		}
		// Cancellation can happen after the service was replaced. Use an
		// independent deadline and never remove a pre-existing grant.
		recoverCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer stop()
		var revoke error
		if created {
			revoke = d.Core.Revoke(recoverCtx, reg.ID)
		}
		if recovery := errors.Join(revoke, finish(recoverCtx, "rollback")); recovery != nil {
			err = &Failure{"Host rollback could not be confirmed, retry installation", errors.Join(err, recovery)}
		}
	}()
	key := base64.StdEncoding.EncodeToString(d.Core.PublicKey())
	out, err := run(ctx, pkg.prepare(s, key, token), pkg.archive)
	if err != nil {
		return status, &Failure{"Host package installation failed", err}
	}
	if len(out) > 16<<10 || json.Unmarshal(out, &reg, json.RejectUnknownMembers(true)) != nil || reg.Mode != s.Mode || reg.Address != s.Address || reg.Endpoint != "" {
		return status, &Failure{"invalid Host installer registration", nil}
	}
	peer, err := identity.PeerFromKey(reg.PublicKey)
	if err != nil || reg.ID != id.Host(peer.MachineID()) {
		return status, &Failure{"invalid Host identity", nil}
	}
	reg.Endpoint = s.Endpoint
	if bind != nil {
		if err = bind(reg); err != nil {
			return status, &Failure{"could not bind installed Host", err}
		}
	}
	created, err = d.Core.RegisterInstall(ctx, reg)
	if err != nil {
		return status, &Failure{"could not register installed Host", err}
	}
	status, err = d.Core.confirm(ctx, reg.ID, pkg.version, 35*time.Second)
	if err != nil {
		return status, err
	}
	// The commit response can be lost after the backup was retired.
	// Never revoke a healthy Machine on an ambiguous commit. Finalization
	// is idempotent, and a later install can recover a pending journal.
	accepted = true
	if err = finish(ctx, "commit"); err != nil {
		retry, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		if err = finish(retry, "commit"); err != nil {
			return status, &Failure{"Host healthy but commit unconfirmed, retry installation", err}
		}
	}
	return status, nil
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
