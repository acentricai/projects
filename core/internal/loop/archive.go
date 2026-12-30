package loop

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

const (
	archiveTime  = 2 * time.Minute // To write one file, also if the Machine has to start.
	archiveRetry = 5 * time.Minute
)

// ArchivePath is the file with the conversation of an agent on its Machine. Its
// instructions name it, so that it can look up what its session has forgotten.
func ArchivePath(a id.Agent) string { return "~/.agent/transcripts/" + string(a) + ".md" }

// compacted marks the last event as the place where the provider summarized what
// came before. The archive is written up to there once the turn commits.
func (s *Service) compacted(ctx context.Context, run id.Run) error {
	return s.save(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO boundaries(position) SELECT max(position) FROM transcript WHERE run=? HAVING count(*)>0 ON CONFLICT DO NOTHING`, run)
		return err
	})
}

// archiveCompacted asks for the archive after a turn that had a summary commits.
func (s *Service) archiveCompacted(tx *store.Tx, run id.Run) error {
	res, err := tx.Exec(`INSERT INTO archives(agent, through) SELECT e.agent, max(e.position) FROM transcript e JOIN boundaries b ON b.position=e.position WHERE e.run=? GROUP BY e.agent
 ON CONFLICT(agent) DO UPDATE SET through=max(through, excluded.through)`, run)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n > 0 {
		tx.AfterCommit(func() { pulse(s.archives) })
	}
	return nil
}

// archiveHistory writes the archive now. It does so even if it was written before,
// because the file belongs to the Machine and may have been changed.
func (s *Service) archiveHistory(ctx context.Context, a id.Agent, through int64) error {
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO archives(agent, through) VALUES(?, ?) ON CONFLICT(agent) DO UPDATE SET through=max(through, excluded.through), written=0`, a, through)
		return err
	})
	if err != nil {
		return err
	}
	return s.archive(ctx, a)
}

// writeArchives writes the archives that are due, also those that an earlier
// process left. Each agent has a goroutine of its own, so a Machine that does not
// answer delays no turn and no other archive.
func (s *Service) writeArchives(ctx context.Context) {
	type failure struct {
		through int64
		again   time.Time
	}
	failed := map[id.Agent]failure{}
	working := map[id.Agent]bool{}
	type outcome struct {
		agent   id.Agent
		through int64
		err     error
	}
	done := make(chan outcome)
	timer := time.NewTimer(archiveRetry)
	defer timer.Stop()
	for ctx.Err() == nil {
		due, err := s.dueArchives(ctx)
		next := time.Now().Add(archiveRetry)
		if err != nil && ctx.Err() == nil {
			slog.Warn("the archives that are due cannot be read", "error", err)
		}
		for a, through := range due {
			if working[a] {
				continue // It is looked at again when that writer has finished.
			}
			// What failed waits, unless there is more to write now.
			if f, ok := failed[a]; ok && f.through >= through && time.Now().Before(f.again) {
				if f.again.Before(next) {
					next = f.again
				}
				continue
			}
			working[a] = true
			go func() { done <- outcome{a, through, s.archive(ctx, a)} }()
		}
		timer.Reset(time.Until(next))
		select {
		case <-ctx.Done():
		case <-s.archives:
		case <-timer.C:
		case x := <-done:
			delete(working, x.agent)
			delete(failed, x.agent)
			if x.err != nil && ctx.Err() == nil {
				failed[x.agent] = failure{x.through, time.Now().Add(archiveRetry)}
				slog.Warn("the archive of an agent is not written yet", "agent", x.agent, "error", x.err)
			}
		}
	}
	for range working {
		<-done
	}
}

// dueArchives returns up to where the archive of each agent has to be written.
func (s *Service) dueArchives(ctx context.Context) (due map[id.Agent]int64, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		due = map[id.Agent]int64{}
		rows, err := tx.Query(`SELECT agent, through FROM archives WHERE written<through`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var all []id.Agent
		for rows.Next() {
			var a id.Agent
			var through int64
			if err := rows.Scan(&a, &through); err != nil {
				return err
			}
			due[a], all = through, append(all, a)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		active, err := team.Active(tx, all)
		maps.DeleteFunc(due, func(a id.Agent, _ int64) bool { return !slices.Contains(active, a) })
		return err
	})
	return due, err
}

// archive brings the file of an agent up to date. The file is made anew from the
// database each time, so it is safe to repeat this whatever happened before. There
// is one writer for each agent.
func (s *Service) archive(ctx context.Context, a id.Agent) error {
	ctx, cancel := context.WithTimeout(ctx, archiveTime)
	defer cancel()
	mine := make(chan struct{})
	for {
		s.mu.Lock()
		other := s.archivists[a]
		if other == nil {
			s.archivists[a] = mine
		}
		s.mu.Unlock()
		if other == nil {
			break
		}
		select {
		case <-other:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	defer func() {
		s.mu.Lock()
		delete(s.archivists, a)
		s.mu.Unlock()
		close(mine)
	}()

	var through, written int64
	who, done, err := s.exporting(ctx, a, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT through, written FROM archives WHERE agent=?`, a).Scan(&through, &written)
	})
	if err != nil {
		return err
	}
	defer done()
	if written >= through {
		return nil
	}
	err = s.tools.SaveTranscript(ctx, who, func(dst io.Writer) error {
		return s.export(ctx, a, Window{Through: through}, true, Markdown, dst)
	})
	if err != nil {
		return err
	}
	fault.Point("loop/archive/after-save")
	return s.save(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE archives SET written=max(written, ?) WHERE agent=?`, through, a)
		return err
	})
}

// exporting registers that the transcript of an agent is read or written, see
// CheckExports. It reads what the export needs in the same transaction.
func (s *Service) exporting(ctx context.Context, a id.Agent, read func(*store.Tx) error) (who team.Subject, done func(), err error) {
	key := new(team.Subject)
	done = func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.exports, key)
	}
	// A write, so that it is either before a removal, which then sees it, or after,
	// and does not find the agent.
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if who, err = team.Find(tx, a); err != nil {
			return err
		}
		if err := read(tx); err != nil {
			return err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		*key = who
		s.exports[key] = struct{}{}
		return nil
	})
	if err != nil {
		done()
	}
	return who, done, err
}

// CheckExports refuses while a transcript of this member, or of any member of the
// project if member is empty, is written to a Machine or read by somebody. Call it
// in the transaction that removes them.
func (s *Service) CheckExports(_ *store.Tx, p id.Project, member id.Member) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for who := range s.exports {
		if who.Project == p && (member == "" || who.Member == member) {
			return problem.Conflict.Errorf("a transcript is being exported, try again when that has finished")
		}
	}
	return nil
}

var errArchive = errors.New("the history cannot be saved before the conversation moves")
