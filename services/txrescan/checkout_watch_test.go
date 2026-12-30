package txrescan

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"core/constants"
	"core/models"

	"github.com/google/uuid"
)

func watchFixture(t *testing.T, check func(context.Context, models.PaymentSession) error) (*CheckoutWatcher, models.PaymentSession) {
	t.Helper()
	chain := constants.Ethereum
	p := models.PaymentSession{ID: uuid.New(), WalletID: uuid.New(), Status: models.PaymentStatusAwaitingPayment, SelectedChainID: &chain, SelectedSymbol: "ETH", DepositAddress: "0x12345", CreatedAt: time.Now()}
	w := &CheckoutWatcher{parent: t.Context(), chainID: chain, interval: 15 * time.Millisecond, active: make(map[watchKey]*addressWatch), slots: make(chan struct{}, 1),
		fetch: func(ctx context.Context, id uuid.UUID) (*models.PaymentSession, error) { return &p, nil }, check: check}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Stop() })
	return w, p
}

func TestCheckoutWatcherSharesTabsAndCancelsInFlight(t *testing.T) {
	calls := make(chan context.Context, 3)
	w, p := watchFixture(t, func(ctx context.Context, _ models.PaymentSession) error {
		calls <- ctx
		<-ctx.Done()
		return ctx.Err()
	})
	invalid := p
	invalid.Status = models.PaymentStatusCanceled
	w.Watch(invalid, false)()
	invalid = p
	invalid.SelectedChainID = nil
	w.Watch(invalid, true)
	w.mu.Lock()
	if len(w.active) != 0 {
		t.Error("idle scanner or invalid checkout created work")
	}
	w.mu.Unlock()
	a := w.Watch(p, false)
	b := w.Watch(p, false)
	w.Watch(p, true)
	var ctx context.Context
	select {
	case ctx = <-calls:
	case <-time.After(2 * time.Second):
		t.Fatal("no checkout check")
	}
	a()
	a()
	select {
	case <-ctx.Done():
		t.Fatal("other tab still open")
	case <-time.After(35 * time.Millisecond):
	}
	b()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("last tab failed to cancel the request")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.active) != 0 || len(calls) != 0 {
		t.Fatal("watch is still active after last tab closed")
	}
}

func TestCheckoutWatcherOnlyPollsAnOpenSelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		w, p := watchFixture(t, func(context.Context, models.PaymentSession) error {
			calls++
			return nil
		})
		var current atomic.Pointer[models.PaymentSession]
		current.Store(&p)
		w.fetch = func(context.Context, uuid.UUID) (*models.PaymentSession, error) { return current.Load(), nil }
		idle := func(want int) {
			t.Helper()
			time.Sleep(time.Minute)
			synctest.Wait()
			if calls != want || len(w.active) != 0 {
				t.Fatalf("calls=%d want %d, active=%d", calls, want, len(w.active))
			}
		}
		idle(0)
		w.Watch(p, true)
		idle(1)
		release := w.Watch(p, false)
		synctest.Wait()
		release()
		idle(2)
		// A delayed subscription must not query an obsolete address.
		old := p
		old.DepositAddress = "previous address"
		defer w.Watch(old, false)()
		idle(2)
		old = p
		old.ExpectedAmountRaw = "4200"
		defer w.Watch(old, false)()
		idle(2)
		// A change on a different server is detected before the next RPC.
		defer w.Watch(p, false)()
		synctest.Wait()
		changed := p
		changed.SelectedSymbol = "USDT"
		current.Store(&changed)
		idle(3)
		defer w.Watch(changed, false)()
		synctest.Wait()
		paid := changed
		paid.Status = models.PaymentStatusPaid
		current.Store(&paid)
		idle(4)
		w.Watch(paid, true)
		idle(4)
	})
}

func TestCheckoutWatcherCancelOnlyStopsOldSelection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var request context.Context
		w, p := watchFixture(t, func(ctx context.Context, _ models.PaymentSession) error {
			request = ctx
			<-ctx.Done()
			return ctx.Err()
		})
		current := p
		w.fetch = func(context.Context, uuid.UUID) (*models.PaymentSession, error) { return &current, nil }
		first := w.Watch(p, false)
		second := w.Watch(p, false)
		synctest.Wait()
		w.Cancel(p)
		synctest.Wait()
		if request == nil || request.Err() == nil || len(w.active) != 0 {
			t.Fatal("asset change did not cancel the in-flight request for both tabs")
		}
		current.SelectedSymbol = "USDT"
		stop := w.Watch(current, false)
		synctest.Wait()
		w.Cancel(p)
		first()
		second()
		if request.Err() != nil || len(w.active) != 1 {
			t.Fatal("stale cleanup canceled the new selection")
		}
		stop()
		synctest.Wait()
	})
}

func TestCheckoutWatchReceiptAge(t *testing.T) {
	start := time.Now().UTC()
	end := start.Add(time.Minute)
	s := Service{checkout: &models.PaymentSession{CreatedAt: start, ExpiresAt: &end}}
	if !s.inCheckoutWindow(start.Unix()) || s.inCheckoutWindow(0) || s.inCheckoutWindow(start.Unix()-1) || s.inCheckoutWindow(end.Unix()+1) {
		t.Fatal("accepted a missing, older, or expired receipt time or excluded the creation second")
	}
}
