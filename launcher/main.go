// Command projects supervises Core and the connection on this computer.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/acentricai/projects/internal/launcher"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	home, err := os.UserHomeDir()
	if err == nil {
		if len(os.Args) != 2 || os.Args[1] != "serve" {
			err = errors.New("usage: projects serve")
		} else {
			err = serve(ctx, filepath.Join(home, ".acentric"))
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Only the process holding the installation lock can replace the socket or
// start children. Do not let a second launcher steal the first one's address.
func serve(ctx context.Context, root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("Projects needs a private installation directory.")
	}
	lock, err := os.OpenFile(filepath.Join(root, "launcher.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock launcher: %w", err)
	}
	s, err := newService(root)
	if err != nil {
		return err
	}
	path := filepath.Join(root, launcher.Socket)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer ln.Close()
	life, cancel := context.WithCancel(ctx)
	defer cancel()
	server := http.Server{Handler: launcher.Handler(s), ReadHeaderTimeout: 5 * time.Second, BaseContext: func(net.Listener) context.Context { return life }}
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("launcher socket", "error", err)
			cancel()
		}
	}()
	stop := context.AfterFunc(life, func() { server.Close() })
	defer stop()
	s.supervise(life)
	return server.Close()
}
