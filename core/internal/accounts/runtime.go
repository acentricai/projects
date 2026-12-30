package accounts

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
)

// instance is the shared runtime of one account. The first borrower starts it,
// and ready publishes p and err. refs counts borrowers, including those that wait
// for the startup. Service.mu protects all fields until ready closes.
type instance struct {
	ready    chan struct{}
	cancel   context.CancelFunc
	p        provider.Provider
	err      error
	refs     int
	retiring bool // Accepts no new borrowers. The last one to leave closes it.
}

// with lends the runtime for the duration of use, also after ctx has ended. An
// error that use returns can retire the runtime, so pass provider errors on as
// they are. Nothing is ever repeated here.
func (s *Service) with(ctx context.Context, account id.Account, use func(context.Context, provider.Provider) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a, err := s.get(ctx, account)
	if err != nil {
		return err
	}
	l, err := s.borrow(a)
	if err != nil {
		return err
	}
	err = l.use(ctx, s.life, use)
	s.giveBack(a.ID, l, err)
	return err
}

func (s *Service) borrow(a Account) (*instance, error) {
	open := s.providers[a.Provider]
	if open == nil {
		return nil, provider.ErrUnsupported
	}
	if !private(s.home(a.ID)) || s.dir != "" && !private(s.dir) {
		return nil, errProfile
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, provider.ErrClosed
	}
	if s.exclusive[a.ID] {
		return nil, ErrBusy
	}
	l := s.live[a.ID]
	if l != nil && l.retiring {
		return nil, ErrBusy
	}
	if l == nil {
		// The startup belongs to all who wait for it, not to the first one.
		ctx, cancel := context.WithTimeout(s.life, time.Minute)
		l = &instance{ready: make(chan struct{}), cancel: cancel}
		s.live[a.ID] = l
		s.ops.Add(1)
		go s.launch(ctx, a, l, open)
	}
	s.ops.Add(1)
	l.refs++
	return l, nil
}

func (s *Service) launch(ctx context.Context, a Account, l *instance, open Factory) {
	defer s.ops.Done()
	defer l.cancel()
	// Removal may have finished between the first read and borrow. Check
	// again with the runtime reserved, before the adapter touches its home.
	var p provider.Provider
	_, err := s.get(ctx, a.ID)
	if err == nil {
		p, err = open(ctx, s.profile(a))
	}
	var info provider.Account
	if err == nil {
		// Opening may only check the installation. Look at the login as well.
		if info, err = p.Account(ctx); err == nil && (info.ID != string(a.ID) || info.Provider != a.Provider) {
			err = provider.ErrLogin
		}
	}
	if s.dir != "" && (err == nil || errors.Is(err, provider.ErrLogin)) {
		if e := s.observe(a.ID, observation(a, info, err)); err == nil {
			err = e
		}
	}
	s.mu.Lock()
	if err == nil {
		err = ctx.Err() // Decided under the lock, against the last waiter leaving.
	}
	if err == nil {
		l.p = p
		close(l.ready)
		s.mu.Unlock()
		return
	}
	l.retiring = true
	s.mu.Unlock()
	if p != nil {
		p.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, a.ID)
	l.err = err
	close(l.ready)
}

func (l *instance) use(ctx, life context.Context, use func(context.Context, provider.Provider) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-life.Done():
		return provider.ErrClosed
	case <-l.ready:
	}
	if l.err != nil {
		return l.err
	}
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(life, cancel)()
	return use(call, l.p)
}

func (s *Service) giveBack(account id.Account, l *instance, err error) {
	defer s.ops.Done()
	s.mu.Lock()
	l.refs--
	if l.refs == 0 && l.p == nil && l.err == nil {
		l.retiring = true // Nobody waits for the startup any more.
		l.cancel()
	}
	for _, broken := range []error{provider.ErrClosed, provider.ErrRuntimeLost, provider.ErrLogin, provider.ErrLoginRefused, provider.ErrLoginServer, provider.ErrIsolation} {
		l.retiring = l.retiring || errors.Is(err, broken)
	}
	last := l.retiring && l.refs == 0 && l.p != nil
	s.mu.Unlock()
	if last {
		s.retire(account, l)
	}
}

// retire closes a runtime without borrowers. Until that is done, the account is
// busy, because the runtime holds the lock of its profile.
func (s *Service) retire(account id.Account, l *instance) error {
	err := l.p.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, account)
	return err
}

// Unload closes the runtime of an account that nobody uses. The login and the
// sessions stay.
func (s *Service) Unload(account id.Account) error {
	s.mu.Lock()
	l := s.live[account]
	if l == nil || s.closed {
		s.mu.Unlock()
		return nil
	}
	if l.p == nil || l.refs != 0 || l.retiring {
		s.mu.Unlock()
		return ErrBusy
	}
	l.retiring = true
	s.ops.Add(1)
	defer s.ops.Done()
	s.mu.Unlock()
	return s.retire(account, l)
}

// Close cancels all borrowers, waits until they have settled their turns, and
// closes the runtimes.
func (s *Service) Close() { s.close() }

func (s *Service) shut() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.stop()
	s.ops.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for account, l := range s.live {
		l.p.Close()
		delete(s.live, account)
	}
}
