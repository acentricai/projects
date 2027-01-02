package app

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/api"
)

// Pair is the command "core pair". It asks the running Core for a pairing key. Only the
// user of Core and root can reach its socket.
func Pair(args []string) error {
	flags := flag.NewFlagSet("core pair", flag.ExitOnError)
	dir := flags.String("state", "/var/lib/projects-core", "state directory of the running Core")
	keyOnly := flags.Bool("key-only", false, "print only the key")
	_ = flags.Parse(args)
	if flags.NArg() > 0 {
		return errors.New("unexpected argument " + flags.Arg(0))
	}
	client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(*dir, operatorSocket))
	}}}
	res, err := client.Post("http://core/v1/pairing-keys", "", nil)
	if err != nil {
		return fmt.Errorf("Core must be running, and this needs root or the user of Core: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e api.Error
		_ = json.UnmarshalRead(res.Body, &e)
		return fmt.Errorf("Core answered %s: %s", res.Status, e.Message)
	}
	var k api.PairingKey
	if err := json.UnmarshalRead(res.Body, &k); err != nil {
		return err
	}
	if *keyOnly {
		fmt.Println(k.Key)
		return nil
	}
	fmt.Printf("Open this link in the browser to pair, before %s:\n\n%s\n\nOr enter this key there:\n\n%s\n",
		k.Expires.Local().Format("15:04"), k.Link, k.Key)
	return nil
}
