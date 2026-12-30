package accounts

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Remove reserves a profile through the native sign-out check and retirement.
// A workflow supplies the checks on other modules. Only the writer's check is
// authoritative: assignments and turns can change during the native call.
func (s *Service) Remove(ctx context.Context, k id.Account, inUse func(*store.Tx, id.Account) (bool, error)) error {
	if inUse == nil {
		return problem.Invalid.Errorf("missing account checks")
	}
	guard := func(tx *store.Tx) error {
		used, err := inUse(tx, k)
		if err == nil && used {
			return ErrBusy
		}
		return err
	}
	// Don't disturb a runtime or contact a provider for a known refusal.
	if err := s.db.Read(ctx, guard); err != nil {
		return err
	}
	if err := s.reserve(k); err != nil {
		return err
	}
	defer s.release(k)
	a, err := s.get(ctx, k)
	if errors.Is(err, ErrMissing) {
		return nil
	}
	if err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if !s.signedOut(probe, a) {
		return problem.Conflict.Errorf("confirm the account is signed out before removing it")
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if err := guard(tx); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE accounts SET lifecycle='removed' WHERE id=?`, k); err != nil {
			return err
		}
		return s.log.Touch(tx, events.Account, string(k))
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.observed, k)
	s.mu.Unlock()
	// The account is gone. Startup retries interrupted directory cleanup.
	return s.erase(context.WithoutCancel(ctx), k)
}
