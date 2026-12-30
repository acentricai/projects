package commands

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// Notice is ready to persist as a loop input. Store the images with it, not
// as ordinary message files; Paths are presentation names, not Host paths.
type Notice struct {
	Key, Ref, Output, Duration, Exit, Status string
	Images                                   []Image
	Paths                                    []string
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// One in flight per agent. A disconnected Machine delays only its own
// agent. Re-scan on either half of the finish/detach race and after restart.
func (s *Service) deliveries() {
	var tasks sync.WaitGroup
	defer tasks.Wait()
	active := map[id.Agent]bool{}
	finished := make(chan id.Agent)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for s.ctx.Err() == nil {
		var agents []id.Agent
		err := s.db.Read(s.ctx, func(tx *store.Tx) error {
			rows, err := tx.Query(`SELECT DISTINCT agent FROM commands WHERE ` + pending)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var a id.Agent
				if err := rows.Scan(&a); err != nil {
					return err
				}
				agents = append(agents, a)
			}
			return rows.Err()
		})
		if err == nil {
			for _, a := range agents {
				if active[a] {
					continue
				}
				active[a] = true
				tasks.Go(func() {
					if err := s.deliver(a); err != nil {
						s.pause(time.Second)
					}
					select {
					case finished <- a:
					case <-s.ctx.Done():
					}
				})
			}
		}
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
		case a := <-finished:
			delete(active, a)
		}
	}
}

const pending = `kind='bash' AND delivery NOT IN ('','inline') AND acked=0 AND finished>0`

func (s *Service) deliver(a id.Agent) error {
	var st Status
	err := s.db.Read(s.ctx, func(tx *store.Tx) error {
		var err error
		st, err = scan(tx.QueryRow(columns+`WHERE agent=? AND `+pending+` ORDER BY finished,number LIMIT 1`, a))
		return err
	})
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	read, cancel := context.WithTimeout(s.ctx, 45*time.Second)
	result := s.Finished(read, st)
	cancel()
	n := Notice{Key: "bash-result:" + string(st.ID), Ref: result.Ref, Output: result.Output, Status: result.Outcome, Images: result.Result.Images}
	if c := st.Command.Result; c != nil {
		n.Duration = c.Duration.Round(time.Millisecond).String()
		if c.ExitCode != nil && st.Command.State == link.Exited {
			n.Exit = fmt.Sprint(*c.ExitCode)
			n.Status = ""
		}
	}
	for i, image := range n.Images {
		n.Paths = append(n.Paths, fmt.Sprintf("show:%s/image-%d.%s", n.Ref, i+1, strings.TrimPrefix(image.MIMEType, "image/")))
	}
	fault.Point("commands/deliver/before-commit")
	err = s.db.Write(s.ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`UPDATE commands SET acked=1 WHERE id=? AND `+pending, st.ID)
		if err != nil {
			return err
		}
		if count, _ := r.RowsAffected(); count == 0 {
			return nil
		}
		return s.handlers.Deliver(tx, st, n)
	})
	if err == nil {
		fault.Point("commands/deliver/after-commit")
	}
	return err
}
