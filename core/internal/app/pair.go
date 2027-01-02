package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/acentricai/projects/gateway/internal/server"
)

// pairHandler answers "gateway pair". Only the user of Gateway and root can
// reach its socket.
func pairHandler(s *server.Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /pair", func(w http.ResponseWriter, _ *http.Request) {
		in, err := s.Invite("")
		if err != nil {
			slog.Error("cannot make a pairing key", "error", err)
			http.Error(w, "cannot make a pairing key", http.StatusInternalServerError)
			return
		}
		_ = json.MarshalWrite(w, in)
	})
	return mux
}

func pair(args []string) error {
	flags := flag.NewFlagSet("gateway pair", flag.ExitOnError)
	dir := flags.String("state", "/var/lib/projects-gateway", "state directory of the running Gateway")
	keyOnly := flags.Bool("key-only", false, "print only the key")
	_ = flags.Parse(args)
	if flags.NArg() > 0 {
		return errors.New("unexpected argument " + flags.Arg(0))
	}
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket(*dir))
	}}}
	res, err := client.Post("http://gateway/pair", "", nil)
	if err != nil {
		return fmt.Errorf("Gateway must be running, and this needs root or the user of Gateway: %w", err)
	}
	defer res.Body.Close()
	var in server.Invitation
	if res.StatusCode != http.StatusOK {
		return errors.New("Gateway answered " + res.Status)
	}
	if err := json.UnmarshalRead(res.Body, &in); err != nil {
		return err
	}
	if *keyOnly {
		fmt.Println(in.Key.Key)
		return nil
	}
	fmt.Printf("Open this link in the browser to pair, before %s:\n\n%s\n\nOr enter this key there:\n\n%s\n",
		time.UnixMilli(in.Expires).Format("15:04"), in.Link, in.Key.Key)
	return nil
}
