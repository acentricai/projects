// Package netstream is the wire contract between a local application and
// Core. Only SOCKS5 CONNECT with a project hostname is supported.
package netstream

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var hostPattern = regexp.MustCompile(`^[a-z2-7]{26}\.project\.internal$`)
var errInvalid = errors.New("invalid project connection")

func ValidHostname(host string) bool { return hostPattern.MatchString(host) }

// This is an ASCII wire name, not a Unicode label. Case folding must not
// turn unrelated code points (for example the Kelvin sign) into base32.
func normalize(host string) string {
	for i := range len(host) {
		if host[i] >= 128 {
			return ""
		}
	}
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

func Parse(address string) (string, uint16, error) {
	host, port, err := net.SplitHostPort(address)
	n, e := strconv.ParseUint(port, 10, 16)
	host = normalize(host)
	if err != nil || e != nil || n == 0 || !ValidHostname(host) {
		return "", 0, errInvalid
	}
	return host, uint16(n), nil
}

// Request consumes exactly the handshake. Payload may already follow it.
func Request(c net.Conn) (string, uint16, error) {
	var buf [256]byte
	read := func(n int) bool { _, err := io.ReadFull(c, buf[:n]); return err == nil }
	if !read(2) || buf[0] != 5 {
		return "", 0, errInvalid
	}
	count := int(buf[1])
	if !read(count) || !bytes.Contains(buf[:count], []byte{0}) {
		_, _ = c.Write([]byte{5, 255})
		return "", 0, errInvalid
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return "", 0, err
	}
	if !read(4) || buf[0] != 5 || buf[2] != 0 {
		return "", 0, errInvalid
	}
	if buf[1] != 1 {
		_ = Reply(c, 7)
		return "", 0, errInvalid
	}
	if buf[3] != 3 {
		_ = Reply(c, 8)
		return "", 0, errInvalid
	}
	if !read(1) {
		return "", 0, errInvalid
	}
	length := int(buf[0])
	if !read(length) {
		return "", 0, errInvalid
	}
	host := normalize(string(buf[:length]))
	if !read(2) {
		return "", 0, errInvalid
	}
	port := binary.BigEndian.Uint16(buf[:2])
	if port == 0 || !ValidHostname(host) {
		_ = Reply(c, 2)
		return "", 0, errInvalid
	}
	return host, port, nil
}

func Reply(c net.Conn, status byte) error {
	_, err := c.Write([]byte{5, status, 0, 1, 0, 0, 0, 0, 0, 0})
	return err
}

// Dial never resolves the requested name on the public network.
func Dial(ctx context.Context, socket, address string) (net.Conn, error) {
	host, port, err := Parse(address)
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(3 * time.Minute))
	var reply [10]byte
	exchange := func(msg []byte, n int) bool {
		if _, err := c.Write(msg); err != nil {
			return false
		}
		_, err := io.ReadFull(c, reply[:n])
		return err == nil && reply[0] == 5 && reply[1] == 0
	}
	request := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	if !exchange([]byte{5, 1, 0}, 2) || !exchange(binary.BigEndian.AppendUint16(request, port), 10) || reply[2] != 0 || reply[3] != 1 {
		c.Close()
		return nil, errors.New("project connection failed")
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}

// Bridge preserves half-closes, including request protocols that read
// to EOF before responding. Cancellation closes both ends immediately.
func Bridge(ctx context.Context, a, b net.Conn) {
	closeBoth := sync.OnceFunc(func() { a.Close(); b.Close() })
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	defer closeBoth()
	pump := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err == nil {
			if wc, ok := dst.(interface{ CloseWrite() error }); ok && wc.CloseWrite() == nil {
				return
			}
		}
		closeBoth()
	}
	var wg sync.WaitGroup
	wg.Go(func() { pump(a, b) })
	pump(b, a)
	wg.Wait()
}
