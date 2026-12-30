package auth

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// loginOutput only retains a partial line and the first matching HTTPS link.
// Never include raw CLI output in errors. It can contain codes and login URLs.
type loginOutput struct {
	provider string
	line     []byte
	link     chan string
	retry    chan struct{}
}

func (o *loginOutput) Write(b []byte) (int, error) {
	for _, ch := range b {
		if ch == '\n' || ch == '\r' {
			// Claude keeps reading after this message without a new prompt.
			if o.provider == "claude" && bytes.Contains(o.line, []byte("doesn't look like the full code")) {
				o.again()
			}
			for _, raw := range strings.Fields(string(o.line)) {
				u, err := url.Parse(raw)
				if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery == "" {
					continue
				}
				if (o.provider == "claude" && u.Host == "claude.ai" && u.Path == "/oauth/authorize") ||
					(o.provider == "antigravity" && u.Host == "accounts.google.com") {
					select {
					case o.link <- raw:
					default:
					}
				}
			}
			o.line = o.line[:0]
		} else if len(o.line) < 64<<10 {
			o.line = append(o.line, ch)
			if bytes.HasSuffix(o.line, []byte("Paste code here")) {
				o.again()
			}
		}
	}
	return len(b), nil
}

func (o *loginOutput) again() {
	select {
	case o.retry <- struct{}{}:
	default:
	}
}

func Login(life context.Context, name string, cmd *exec.Cmd, read func(context.Context) (provider.Account, error)) (Challenge, error) {
	challenge := Challenge{Flow: provider.SignInCode}
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return challenge, err
	}
	output := &loginOutput{provider: name, link: make(chan string, 1), retry: make(chan struct{}, 1)}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		return challenge, err
	}
	exited := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(exited) }()
	challenge.Cleanup = func() {
		stdin.Close()
		<-exited
	}
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	select {
	case challenge.URL = <-output.link:
	case <-life.Done():
		return challenge, life.Err()
	case <-timeout.C:
		return challenge, fmt.Errorf("%s login did not provide an authorization URL", name)
	case <-exited:
		return challenge, fmt.Errorf("%s login exited before authorization", name)
	}
	if name == "claude" {
		// Consume the initial prompt before listening for a retry prompt.
		select {
		case <-output.retry:
		case <-time.After(2 * time.Second):
		case <-life.Done():
			return challenge, life.Err()
		case <-exited:
		}
	}
	challenge.Finish = func(ctx context.Context, input provider.SignInInput) (provider.Account, error) {
		select {
		case <-exited: // A local browser may have completed the CLI flow.
		default:
			code := strings.TrimSpace(input.Code)
			if code == "" || len(code) > 4096 || strings.ContainsAny(code, "\r\n\x00") {
				return provider.Account{}, fmt.Errorf("%w: expected one authorization code", provider.ErrSignInInput)
			}
			select {
			case <-output.retry: // It was about an earlier code.
			default:
			}
			if _, err := io.WriteString(stdin, code+"\n"); err != nil {
				return provider.Account{}, provider.ErrAuth
			}
			select {
			case <-ctx.Done():
				return provider.Account{}, ctx.Err()
			case <-output.retry:
				return provider.Account{}, fmt.Errorf("%w: enter the code again", provider.ErrSignInInput)
			case <-exited:
			}
		}
		if exitErr != nil {
			return provider.Account{}, fmt.Errorf("%w: %s login exited unsuccessfully", provider.ErrAuth, name)
		}
		return read(ctx)
	}
	return challenge, nil
}
