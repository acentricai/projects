package tools

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/internal/link/protocol"
)

const connectHelp = `Use a shared HOST:PORT on another Machine. Private names resolve through the project proxy.
  curl --noproxy "" --proxy "$PROJECT_PROXY" "http://HOST:PORT/"

For clients without proxy support, run a forward and connect from a second shell.
  tools network forward HOST:PORT --local 9000
  curl http://127.0.0.1:9000/`

func RegisterNetwork(r *Registry, s *network.Service) error {
	for _, cmd := range []Command{
		{Path: "network list", Summary: "List this Machine's exposed TCP ports and private hostname ($PROJECT_HOSTNAME).",
			Details: "Returns JSON with hostname and ports sorted by port number. Each entry has port and an optional ensure script. Only this Machine's exposures are listed.\n\n" + connectHelp},
		{Path: "network expose", Args: "PORT [--ensure /absolute/start.sh]", Summary: "Expose a local TCP port to this project and print HOST:PORT.",
			Details: "Run a service on loopback, then share the printed address. Any Machine in this project with the address can connect. Exposure survives restarts and applies to replacement processes.\n\nOn connection refusal, Core can run a Bash script to start the service. Start it detached and exit within 30 seconds. Exposing again without --ensure clears the script.\n\n  tools network expose 8080 --ensure /opt/start-api.sh\n\n" + connectHelp},
		{Path: "network unexpose", Args: "PORT", Summary: "Withdraw an exposed port and close its active connections. The service keeps running."},
		{Path: "network forward", Args: "HOST:PORT --local PORT", Summary: "Forward a project service to localhost. For curl, use $PROJECT_PROXY directly.",
			Details: connectHelp + "\n\nThe forward runs in the foreground. Other local users can connect. Stop it with Ctrl+C or terminate its process."},
	} {
		cmd.Allowed = s.Allowed
		cmd.Run = func(ctx context.Context, c Call) (protocol.Result, error) {
			return runNetwork(ctx, s, cmd.Path, c)
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func runNetwork(ctx context.Context, s *network.Service, path string, c Call) (protocol.Result, error) {
	invalid := usage("invalid arguments. Run 'tools help " + path + "'.")
	line := func(value string) protocol.Result { return protocol.Result{Stdout: []byte(value + "\n")} }
	if path == "network list" && len(c.Args) == 0 {
		listing, err := s.List(ctx, c.Host)
		if err != nil {
			return protocol.Result{}, err
		}
		data, err := json.Marshal(listing)
		return line(string(data)), err
	}
	if len(c.Args) == 0 {
		return invalid, nil
	}
	raw := c.Args[0]
	number, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || number == 0 || strconv.FormatUint(number, 10) != raw {
		return invalid, nil
	}
	port := uint16(number)
	var hostname string
	switch path {
	case "network expose":
		p := network.Port{Number: port}
		if len(c.Args) == 3 && c.Args[1] == "--ensure" && network.ValidEnsure(c.Args[2]) {
			p.Ensure = c.Args[2]
		} else if len(c.Args) != 1 {
			return invalid, nil
		}
		hostname, err = s.Expose(ctx, c.Host, p)
	case "network unexpose":
		if len(c.Args) != 1 {
			return invalid, nil
		}
		hostname, err = s.Unexpose(ctx, c.Host, port)
	default:
		return invalid, nil
	}
	if err != nil {
		return protocol.Result{}, err
	}
	return line(hostname + ":" + raw), nil
}
