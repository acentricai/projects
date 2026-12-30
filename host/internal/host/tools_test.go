package host

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/internal/link/protocol"
)

func TestInvokeRequiresSocket(t *testing.T) {
	if _, err := Invoke(t.Context(), "", protocol.Request{Args: []string{"ping"}}); err == nil {
		t.Fatal("ping accepted an empty socket path")
	}
}

func TestInvokeRejectsUnexpectedReply(t *testing.T) {
	// A deeply nested t.TempDir can exceed the Darwin socket path limit.
	dir, err := os.MkdirTemp("/tmp", "tools-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "test.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			http.Redirect(w, r, "http://local/private", http.StatusTemporaryRedirect)
		case 2:
			w.Write([]byte(`{"stdout":"cHJpdmF0ZQ=="}`))
		case 3:
			w.Write([]byte(`{"exit_code":0}{}`))
		case 4:
			w.Write([]byte(`{"exit_code":0,"stdout":`))
		case 5:
			http.Error(w, "private", 500)
		default:
			w.Write([]byte(`{"exit_code":0}`))
		}
	})}
	defer srv.Close()
	go srv.Serve(ln)
	for i := 1; i <= 5; i++ {
		result, err := Invoke(t.Context(), path, protocol.Request{Args: []string{"ping"}})
		if err == nil || strings.Contains(err.Error(), "private") || len(result.Stdout) != 0 || int(calls.Load()) != i {
			t.Fatalf("invalid response %d accepted, leaked or replayed: %v", i, err)
		}
	}
}
