package txrescan

import (
	"context"
	"sync/atomic"
	"testing"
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

func TestCheckoutWatcherFallbackDoesOneLookupAndStopsOnSelectionChange(t *testing.T) {
	var count atomic.Int32
	w, p := watchFixture(t, func(context.Context, models.PaymentSession) error { count.Add(1); return nil })
	waitIdle := func() {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
			w.mu.Lock()
			idle := len(w.active) == 0
			w.mu.Unlock()
			if idle {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("watch still active")
	}
	w.Watch(p, true)
	waitIdle()
	if count.Load() != 1 {
		t.Fatalf("fallback calls=%d", count.Load())
	}
	old := p
	old.DepositAddress = "previous address"
	defer w.Watch(old, false)()
	waitIdle()
	if count.Load() != 1 {
		t.Fatal("queried a stale selection")
	}
}

func TestCheckoutWatchReceiptAge(t *testing.T) {
	start := time.Now().UTC()
	end := start.Add(time.Minute)
	s := Service{checkout: &models.PaymentSession{CreatedAt: start, ExpiresAt: &end}}
	if !s.inCheckoutWindow(start.Unix()) || s.inCheckoutWindow(0) || s.inCheckoutWindow(start.Unix()-1) || s.inCheckoutWindow(end.Unix()+1) {
		t.Fatal("accepted a missing, older, or expired receipt time or excluded the creation second")
	}
}
