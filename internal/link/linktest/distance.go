package linktest

import (
	"net"
	"testing"
	"time"
)

// Distance puts a network between two programs: whatever connects to the address that it
// returns reaches target, and every byte takes delay in each direction. So an answer
// takes twice the delay. What is sent meanwhile is not held up, as on a real network.
func Distance(t testing.TB, target string, delay time.Duration) (address string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			near, err := ln.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", target)
			if err != nil {
				near.Close()
				continue
			}
			go carry(far, near, delay)
			go carry(near, far, delay)
		}
	}()
	return ln.Addr().String()
}

// carry ends both connections when one does, which also ends the other direction.
func carry(to, from net.Conn, delay time.Duration) {
	type packet struct {
		data []byte
		due  time.Time
	}
	way := make(chan packet, 4096)
	go func() {
		defer to.Close()
		for p := range way {
			time.Sleep(time.Until(p.due))
			if _, err := to.Write(p.data); err != nil {
				from.Close()
				for range way { // Until the reader notices.
				}
				return
			}
		}
	}()
	defer close(way)
	for {
		data := make([]byte, 32<<10)
		n, err := from.Read(data)
		if n > 0 {
			way <- packet{data[:n], time.Now().Add(delay)}
		}
		if err != nil {
			return
		}
	}
}
