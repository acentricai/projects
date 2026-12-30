package api

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

// Keep Host keys and invocation inputs off status and listing responses.
func commandView(st commands.Status) api.Command {
	c := st.Command
	v := api.Command{
		ID: st.ID, Machine: st.Machine, State: string(c.State),
		SubmittedAt: st.SubmittedAt, StartedAt: c.StartedAt, FinishedAt: st.FinishedAt,
		StopRequested: st.StopRequested, Setup: st.Kind == commands.Setup, Problem: st.Problem,
	}
	if r := c.Result; r != nil {
		v.Result = &api.CommandResult{ExitCode: r.ExitCode, StoppedBy: string(r.StoppedBy), DurationMS: r.Duration.Milliseconds(), Bytes: r.Bytes, Lines: r.Lines, Tail: r.Tail}
		for _, f := range r.Files {
			v.Result.Files = append(v.Result.Files, api.CommandFile{Path: f.Path, Size: f.Size})
		}
	}
	return v
}

func commandDuration(n int64) (time.Duration, bool) {
	return time.Duration(n) * time.Millisecond, n >= 0 && n <= int64((1<<63-1)/time.Millisecond)
}

func Commands(s *commands.Service) Handlers {
	return Handlers{
		"POST /v1/machines/{machine}/commands": func(w http.ResponseWriter, r *http.Request) {
			var body api.StartCommand
			if err := decodeUpTo(w, r, &body, 24<<20); err != nil {
				fail(w, r, err)
				return
			}
			wait, ok := commandDuration(body.WaitMS)
			timeout, valid := commandDuration(body.TimeoutMS)
			if !ok || !valid {
				fail(w, r, problem.Invalid.Errorf("invalid wait_ms or timeout_ms"))
				return
			}
			q := commands.Spec{
				Kind: commands.Owner, Key: r.Header.Get(api.KeyHeader), Machine: id.Machine(r.PathValue("machine")),
				Script: body.Bash, Program: body.Program, Args: body.Args, Cwd: body.Cwd,
				Env: body.Env, Stdin: body.Stdin, Timeout: timeout,
			}
			st, err := s.Start(r.Context(), q, nil)
			if err == nil && !st.Done() && st.Problem != commands.OutcomeUnknown && wait > 0 {
				st, err = s.Wait(r.Context(), st.ID, wait)
			}
			reply(w, r, commandView(st), err)
		},
		"GET /v1/machines/{machine}/commands": func(w http.ResponseWriter, r *http.Request) {
			list, err := s.List(r.Context(), id.Machine(r.PathValue("machine")))
			out := make([]api.Command, 0, len(list))
			for _, st := range list {
				out = append(out, commandView(st))
			}
			reply(w, r, out, err)
		},
		"GET /v1/commands/{command}": func(w http.ResponseWriter, r *http.Request) {
			var ms int64
			var err error
			if raw := r.URL.Query().Get("wait_ms"); raw != "" {
				ms, err = strconv.ParseInt(raw, 10, 64)
			}
			wait, ok := commandDuration(ms)
			if err != nil || !ok {
				fail(w, r, problem.Invalid.Errorf("invalid wait_ms"))
				return
			}
			st, err := s.Wait(r.Context(), id.Command(r.PathValue("command")), wait)
			reply(w, r, commandView(st), err)
		},
		"POST /v1/commands/{command}/stop": func(w http.ResponseWriter, r *http.Request) {
			c := id.Command(r.PathValue("command"))
			if err := s.Stop(r.Context(), c); err != nil {
				fail(w, r, err)
				return
			}
			st, err := s.Wait(r.Context(), c, 0)
			reply(w, r, commandView(st), err)
		},
		"DELETE /v1/commands/{command}": func(w http.ResponseWriter, r *http.Request) {
			reply(w, r, nil, s.Forget(r.Context(), id.Command(r.PathValue("command"))))
		},
		"GET /v1/commands/{command}/output": func(w http.ResponseWriter, r *http.Request) {
			opts, err := outputOptions(r.URL.Query())
			if err != nil {
				fail(w, r, link.ErrInvalid)
				return
			}
			reader, err := s.OpenOutput(r.Context(), id.Command(r.PathValue("command")), opts)
			if err != nil {
				fail(w, r, err)
				return
			}
			defer reader.Close()
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusOK)
			if r.Method == "HEAD" {
				return
			}
			var dest io.Writer = w
			if opts.Follow {
				rc := http.NewResponseController(w)
				if rc.Flush() != nil {
					return
				}
				dest = commandWriter{w, rc}
			}
			if _, err = io.Copy(dest, reader); err != nil {
				// Never turn transport failure into a successful truncated log.
				panic(http.ErrAbortHandler)
			}
		},
	}
}

type commandWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (f commandWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err == nil {
		err = f.rc.Flush()
	}
	return n, err
}

func outputOptions(q url.Values) (link.OutputOptions, error) {
	o := link.OutputOptions{Stream: link.OutputStream(q.Get("stream"))}
	if o.Stream == "combined" {
		o.Stream = link.Combined
	}
	var err error
	if v := q.Get("offset"); v != "" {
		o.Offset, err = strconv.ParseInt(v, 10, 64)
		if err != nil {
			return o, err
		}
	}
	if v := q.Get("follow"); v != "" {
		o.Follow, err = strconv.ParseBool(v)
		if err != nil {
			return o, err
		}
	}
	return o, o.Validate()
}
