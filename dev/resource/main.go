// Command resource is a standalone example of the project resource protocol.
// It only listens on loopback. Run with go run ./dev/resource.
package main

import (
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	port := flag.Int("port", 8400, "loopback port (0 selects an available port)")
	flag.Parse()
	token := os.Getenv("RESOURCE_TOKEN")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"tools":[
			{"name":"whoami","summary":"Print the caller identity"},
			{"name":"copy","summary":"Copy stdin to stdout or return the supplied arguments as JSON","args":"[ARG ...]","stdin":true}
		]}`)
	})
	mux.HandleFunc("POST /call", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Caller json.RawMessage `json:"caller"`
			Tool   string          `json:"tool"`
			Args   []string        `json:"args"`
			Stdin  *string         `json:"stdin"`
			Binary *string         `json:"stdin_base64"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<20)).Decode(&in) != nil {
			w.WriteHeader(400)
			return
		}
		out := map[string]any{"exit_code": 0}
		switch in.Tool {
		case "whoami":
			out["stdout"] = string(in.Caller)
		case "copy":
			switch {
			case in.Stdin != nil:
				out["stdout"] = *in.Stdin
			case in.Binary != nil:
				out["stdout_base64"] = *in.Binary
			default:
				args, _ := json.Marshal(in.Args)
				out["stdout"] = string(args)
			}
		default:
			out["stderr"] = "unknown command\n"
			out["exit_code"] = 2
		}
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		// This example keeps no open sessions or exclusive leases.
		w.WriteHeader(http.StatusNoContent)
	})
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ln.Addr())
	srv := http.Server{ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mux.ServeHTTP(w, r)
	})}
	log.Fatal(srv.Serve(ln))
}
