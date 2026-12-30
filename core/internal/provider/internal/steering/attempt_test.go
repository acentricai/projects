package steering

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
)

var req = provider.SteerRequest{Run: provider.RunRef{SessionID: "s", RunID: "r", AttemptID: "attempt"}, MessageID: "m", Text: "direction"}

func TestRacingEvidence(t *testing.T) {
	ctx := t.Context()
	entered, release := make(chan string, 1), make(chan struct{})
	var journal []checkpoint.SteerIntent
	a := New(ctx, req.Run, func(v []checkpoint.SteerIntent) error { journal = v; return nil }, func(ctx context.Context, id, text string, _ []provider.Image, _ provider.InputLayout) error {
		entered <- id
		<-release
		return context.DeadlineExceeded
	})
	done := make(chan provider.SteerReceipt, 1)
	go func() {
		r, err := a.Steer(ctx, req)
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	id := <-entered
	if len(journal) != 1 || journal[0].ClientID != id || journal[0].Receipt.State != provider.SteerPending || journal[0].Digest != checkpoint.TextDigest(req.Text) {
		t.Fatal(journal)
	}
	if r, err := a.Steer(ctx, req); err != nil || r.State != provider.SteerPending {
		t.Fatal(r, err)
	}
	if _, err := a.Record("other", req.Text, "", nil); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal(err)
	}
	if _, err := a.Record(id, "other", "", nil); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal(err)
	}
	if m, err := a.Record(id, req.Text, "", nil); err != nil || m.MessageID != req.MessageID {
		t.Fatal(m, err)
	}
	if _, err := a.Record(id, req.Text, "", nil); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal(err)
	}
	close(release)
	if r := <-done; r.State != provider.SteerRecorded || r != journal[0].Receipt {
		t.Fatal(r)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Steer(ctx, req); !errors.Is(err, provider.ErrStaleRun) {
		t.Fatal(err)
	}
}

func TestDispatchAndCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rpc      error
		want     provider.SteerState
		closeErr error
	}{
		{"rejected", provider.ErrSteerRejected, provider.SteerRejected, nil},
		{"lost", context.DeadlineExceeded, provider.SteerUncertain, provider.ErrSteerUncertain},
		{"accepted without evidence", nil, provider.SteerAccepted, provider.ErrSteerUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			entered, release := make(chan struct{}), make(chan struct{})
			a := New(ctx, req.Run, func([]checkpoint.SteerIntent) error { return nil }, func(context.Context, string, string, []provider.Image, provider.InputLayout) error {
				close(entered)
				<-release
				return tc.rpc
			})
			done := make(chan struct{})
			go func() {
				defer close(done)
				r, err := a.Steer(ctx, req)
				if r.State != tc.want || !errors.Is(err, tc.rpc) {
					t.Error(r, err)
				}
			}()
			<-entered
			closed := make(chan error, 1)
			go func() { closed <- a.Close() }()
			close(release)
			<-done
			if err := <-closed; !errors.Is(err, tc.closeErr) {
				t.Fatal(err)
			}
		})
	}
}

func TestSaveFailures(t *testing.T) {
	failed := errors.New("storage failed")
	for failAt := 1; failAt <= 3; failAt++ {
		saves, sends := 0, 0
		var client string
		a := New(t.Context(), req.Run, func([]checkpoint.SteerIntent) error {
			saves++
			if saves == failAt {
				return failed
			}
			return nil
		}, func(_ context.Context, id, text string, _ []provider.Image, _ provider.InputLayout) error {
			sends++
			client = id
			return nil
		})
		r, err := a.Steer(t.Context(), req)
		switch failAt {
		case 1:
			if sends != 0 || r.State != provider.SteerUnsent {
				t.Fatal(r, sends)
			}
		case 2:
			if r.State != provider.SteerUncertain {
				t.Fatal(r)
			}
		case 3:
			_, err = a.Record(client, req.Text, "", nil)
		}
		if !errors.Is(err, failed) || !errors.Is(a.Close(), failed) {
			t.Fatal(failAt, err)
		}
	}
}

func TestImageIdentity(t *testing.T) {
	calls := 0
	a := New(t.Context(), req.Run, func([]checkpoint.SteerIntent) error { return nil }, func(context.Context, string, string, []provider.Image, provider.InputLayout) error {
		calls++
		return Queued
	})
	r := req
	r.Images = []provider.Image{{MIMEType: "image/png", Data: []byte("not png")}}
	if receipt, err := a.Steer(t.Context(), r); !errors.Is(err, provider.ErrInvalidRequest) || receipt.State != provider.SteerUnsent {
		t.Fatal(receipt, err)
	}
	r.Images = []provider.Image{adaptertest.Swatches(true)}
	original, err := a.Steer(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, err := a.Steer(t.Context(), r); err != nil || original != duplicate {
		t.Fatal(duplicate, err)
	}
	r.Images[0] = adaptertest.Swatches(false)
	if _, err := a.Steer(t.Context(), r); !errors.Is(err, provider.ErrSteerConflict) || calls != 1 {
		t.Fatal(calls, err)
	}
	if _, err := a.Record(a.log[0].ClientID, r.Text, provider.DigestImages(r.Images), nil); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal(err)
	}
}

func TestSteerLayoutIsPartOfIdentity(t *testing.T) {
	calls := 0
	a := New(t.Context(), req.Run, func([]checkpoint.SteerIntent) error { return nil }, func(context.Context, string, string, []provider.Image, provider.InputLayout) error {
		calls++
		return Queued
	})
	r := req
	r.Text, r.Images, r.Layout = provider.PackInput([]provider.InputBlock{{Text: "one"}, {Text: "two"}})
	if _, err := a.Steer(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	flat := r
	flat.Layout = nil
	if _, err := a.Steer(t.Context(), flat); !errors.Is(err, provider.ErrSteerConflict) || calls != 1 {
		t.Fatal(calls, err)
	}
	if _, err := a.Record(a.log[0].ClientID, r.Text, "", nil); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal(err)
	}
	if _, err := a.Record(a.log[0].ClientID, r.Text, "", r.Layout); err != nil {
		t.Fatal(err)
	}
}
