package accounts

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
)

// WithEnded calls use once it is certain that nothing of the interrupted turn of a
// session runs any more. Otherwise it returns an error, usually ErrBusy. The caller
// makes sure that nobody else uses the session.
//
// Without other borrowers it closes the runtime, which ends everything in it, and
// nobody can start a new one until use returns. This also works for an account that
// is signed out. With other borrowers the provider has to say that the turn is over.
// A turn that an earlier Core has started ended with it: its guard has seen to that.
func (s *Service) WithEnded(ctx context.Context, account id.Account, session string, use func(context.Context) error) error {
	err := s.reserve(account)
	if err == nil {
		defer s.release(account)
		return use(ctx)
	}
	if !errors.Is(err, ErrBusy) {
		return err
	}
	return s.WithRecovery(ctx, account, session, func(ctx context.Context, r Repair) error {
		report, err := r.InspectRecovery(ctx)
		if err != nil && !errors.Is(err, provider.ErrNoRecoveryRequired) {
			return err
		}
		if err == nil && !report.Ended {
			return ErrBusy
		}
		return use(ctx)
	})
}
