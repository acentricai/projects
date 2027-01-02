package claude

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// authority signs the certificates of a test proxy.
type authority struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	c, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return authority{key, c}
}

func (a authority) issue(host string) (*tls.Certificate, error) {
	c := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, c, a.cert, a.key.Public(), a.key)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: a.key}, err
}

// internet answers every request of a program itself. It returns the environment
// that leads there, and all requests so far.
func internet(t *testing.T, h http.HandlerFunc) (env []string, asked func() []string) {
	t.Helper()
	ca := newAuthority(t)
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var all []string
	answer := func(host string, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		all = append(all, r.Method+" "+host+r.URL.Path)
		mu.Unlock()
		h(w, r)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			answer(r.Host, w, r)
			return
		}
		host, _, _ := net.SplitHostPort(r.Host)
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		fmt.Fprint(conn, "HTTP/1.1 200 OK\r\n\r\n")
		secure := tls.Server(conn, &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return ca.issue(host) }})
		in := bufio.NewReader(secure)
		for {
			req, err := http.ReadRequest(in)
			if err != nil {
				return
			}
			io.Copy(io.Discard, req.Body)
			rec := httptest.NewRecorder()
			answer(host, rec, req)
			res := rec.Result()
			res.ContentLength = int64(rec.Body.Len())
			if res.Write(secure) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return []string{"HTTPS_PROXY=" + srv.URL, "HTTP_PROXY=" + srv.URL, "NODE_EXTRA_CA_CERTS=" + file}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(all)
	}
}

// madeUp opens a profile with a login that does not exist.
func madeUp(t *testing.T, env []string) *Provider {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the program keeps logins in the keychain here")
	}
	home := t.TempDir()
	for name, text := range map[string]string{
		".credentials.json": fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"fixture","refreshToken":"fixture","expiresAt":%d,"scopes":["user:inference","user:profile"],"subscriptionType":"max"}}`, time.Now().Add(8*time.Hour).UnixMilli()),
		".claude.json":      `{"oauthAccount":{"accountUuid":"fixture","emailAddress":"person@example.com","organizationUuid":"fixture"}}`,
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := open(t.Context(), Options{SDKDir: os.Getenv("TEST_CLAUDE_SDK"), Profile: provider.Profile{AccountID: "a", Home: home}}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	p.env = append(p.env, env...)
	return p
}

// The real program asks for the usage of a login and reports nothing about us. The
// login is made up, and nothing leaves this computer.
func TestLimitsFromProgram(t *testing.T) {
	needSDK(t)
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	env, asked := internet(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/oauth/usage" {
			fmt.Fprintf(w, `{"five_hour":{"utilization":12,"resets_at":%q},"seven_day":{"utilization":34,"resets_at":null}}`, reset.Format(time.RFC3339))
			return
		}
		w.WriteHeader(404)
		fmt.Fprint(w, `{}`)
	})
	p := madeUp(t, env)
	l, err := p.Limits(t.Context())
	if err != nil || l.Unavailable != "" || len(l.Windows) != 2 || l.Windows[0].UsedPercent != 12 || !l.Windows[0].ResetsAt.Equal(reset) || l.Windows[1].UsedPercent != 34 {
		t.Fatalf("%+v %v", l, err)
	}
	if all := asked(); !slices.Contains(all, "GET api.anthropic.com/api/oauth/usage") || slices.ContainsFunc(all, func(r string) bool { return !strings.HasPrefix(r, "GET api.anthropic.com/api/") }) {
		t.Fatal("unexpected requests", all)
	}
}
