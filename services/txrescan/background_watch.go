package txrescan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"core/blockchain"
	"core/constants"
	"core/helpers"
	"core/models"
	"core/repositories"
)

const (
	backgroundTick    = 10 * time.Second
	backgroundTimeout = 25 * time.Second
	// A slow provider must not take the slots that open pay pages use.
	backgroundParallel = 2
	backgroundBatch    = 20
	backgroundLimit    = 2000

	backgroundPayableFor = 7 * 24 * time.Hour
	backgroundClosedFor  = 24 * time.Hour
	backgroundRecheckFor = 24 * time.Hour
)

// backgroundTarget is one address that can receive money with no pay page
// open: a checkout or a static wallet.
type backgroundTarget struct {
	id    string
	since time.Time // when the address was last handed out
	// watched is set for checkouts. An open pay page already covers them.
	watched *watchKey
	check   func(context.Context) error
}

// backgroundInterval slows down as an address ages. EVM lookups cover at most
// 10,000 blocks, about half an hour on the fastest chain, so the slowest
// interval has to stay well below that.
func backgroundInterval(age time.Duration) time.Duration {
	switch {
	case age < time.Hour:
		return 30 * time.Second
	case age < 24*time.Hour:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

func (w *CheckoutWatcher) runBackground(ctx context.Context) {
	next := make(map[string]time.Time)
	ticker := time.NewTicker(backgroundTick)
	defer ticker.Stop()
	for {
		if err := w.sweepBackground(ctx, next, time.Now()); err != nil && ctx.Err() == nil {
			// Never log provider URLs, wallet addresses or session tokens.
			log.Printf("background deposit watch chain=%s error_type=%T", constants.ChainName(w.chainID), err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweepBackground checks the most overdue targets once. next holds the time
// each target is due and is only used by the calling goroutine.
func (w *CheckoutWatcher) sweepBackground(ctx context.Context, next map[string]time.Time, now time.Time) error {
	targets, err := w.targets(ctx, now)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(targets))
	due := make([]backgroundTarget, 0, len(targets))
	for _, target := range targets {
		known[target.id] = true
		if !next[target.id].After(now) && !w.watching(target.watched) {
			due = append(due, target)
		}
	}
	for id := range next {
		if !known[id] {
			delete(next, id)
		}
	}
	// A target that was never checked has a zero time and goes first.
	slices.SortStableFunc(due, func(a, b backgroundTarget) int {
		return cmp.Or(next[a.id].Compare(next[b.id]), b.since.Compare(a.since))
	})
	due = due[:min(len(due), backgroundBatch)]

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		failed   error
		failures int
	)
	slots := make(chan struct{}, backgroundParallel)
	for _, target := range due {
		next[target.id] = now.Add(backgroundInterval(now.Sub(target.since)))
		slots <- struct{}{}
		wg.Add(1)
		helpers.GoSafely("checkout.background", func() {
			defer wg.Done()
			defer func() { <-slots }()
			checkCtx, cancel := context.WithTimeout(ctx, backgroundTimeout)
			defer cancel()
			if err := target.check(checkCtx); err != nil {
				mu.Lock()
				failed = err
				failures++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(due) == 0 || failures < len(due) {
		w.mu.Lock()
		w.lastOK = now
		w.mu.Unlock()
	}
	return failed
}

// LastBackgroundCheck is the last time the background could look up deposits.
// It stops advancing while the database or every address lookup fails.
func (w *CheckoutWatcher) LastBackgroundCheck() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastOK
}

func (w *CheckoutWatcher) watching(key *watchKey) bool {
	if key == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.active[*key] != nil
}

// backgroundTargets lists what one chain has to check without a browser.
func (s *Service) backgroundTargets(chain blockchain.Chain) func(context.Context, time.Time) ([]backgroundTarget, error) {
	chainID := chain.ChainID()
	seen := &recheckedHashes{first: make(map[string]time.Time)}
	return func(ctx context.Context, now time.Time) ([]backgroundTarget, error) {
		seen.prune(now)
		sessions, err := s.PaymentRepo.ListBackgroundCheckouts(ctx, chainID, now.Add(-backgroundPayableFor), now.Add(-backgroundClosedFor), backgroundLimit)
		if err != nil {
			return nil, err
		}
		wallets, err := s.WalletRepo.ListStaticForChain(ctx, fmt.Sprintf("static:%d:", chainID), backgroundLimit)
		if err != nil {
			return nil, err
		}
		if len(sessions) == backgroundLimit || len(wallets) == backgroundLimit {
			log.Printf("background deposit watch chain=%s reached its limit of %d addresses; older ones are not checked", constants.ChainName(chainID), backgroundLimit)
		}
		// An address can serve a new checkout after an old one closed. Leave
		// its transfers to the open one, which settles the payment.
		inUse := make(map[string]bool)
		for _, session := range sessions {
			if checkoutOpen(session, chainID) {
				inUse[session.DepositAddress] = true
			}
		}
		targets := make([]backgroundTarget, 0, len(sessions)+len(wallets))
		for _, session := range sessions {
			if checkoutOpen(session, chainID) {
				key := checkoutKey(session)
				targets = append(targets, backgroundTarget{id: "open:" + session.ID.String(), since: session.UpdatedAt, watched: &key, check: func(ctx context.Context) error {
					current, err := s.PaymentRepo.FindByID(ctx, session.ID)
					if err != nil || !checkoutOpen(*current, chainID) || checkoutKey(*current) != key {
						return err
					}
					return s.checkCheckout(ctx, chain, *current)
				}})
				continue
			}
			if inUse[session.DepositAddress] {
				continue
			}
			// The payment can no longer be completed automatically, but the
			// money still has to reach the merchant's records.
			session.ExpiresAt = nil
			targets = append(targets, backgroundTarget{id: "closed:" + session.ID.String(), since: session.UpdatedAt, check: func(ctx context.Context) error {
				return s.recordArrivals(ctx, chain, session, seen)
			}})
		}
		for _, wallet := range wallets {
			if probe, ok := s.staticProbe(wallet, chainID); ok {
				targets = append(targets, backgroundTarget{id: "static:" + wallet.ID.String(), since: wallet.CreatedAt, check: func(ctx context.Context) error {
					return s.recordArrivals(ctx, chain, probe, seen)
				}})
			}
		}
		return targets, nil
	}
}

// recordArrivals runs the same verified single-transaction recovery that an
// operator can start by hand for every transfer found at the address.
func (s *Service) recordArrivals(ctx context.Context, chain blockchain.Chain, probe models.PaymentSession, seen *recheckedHashes) error {
	hashes, err := s.discoverCheckoutTransfers(ctx, chain, probe)
	if err != nil {
		return err
	}
	// Verification looks for transfers to this address, so a plain transfer
	// needs no transaction traces, which most public EVM nodes do not offer.
	scoped := *s
	scoped.checkout = &probe
	var failed error
	for _, hash := range hashes {
		key := probe.WalletID.String() + ":" + hash
		if !seen.wanted(key) {
			continue
		}
		result, err := scoped.RescanForMerchant(ctx, chain.ChainID(), hash, probe.MerchantID)
		switch {
		case errors.Is(err, ErrTransactionNotFound), errors.Is(err, ErrUnauthorizedTx):
			// An index can be ahead of the node, and transfers between the
			// merchant's own wallets are not deposits. Both stop with age.
			seen.mark(key, false)
		case err != nil:
			failed = err // one bad transfer must not hide the next
		default:
			seen.mark(key, result.DepositsFinalized > 0)
		}
	}
	return failed
}

// staticProbe describes a static wallet's single asset in the shape the
// address lookups accept. It is never stored.
func (s *Service) staticProbe(wallet models.Wallet, chainID constants.ChainID) (models.PaymentSession, bool) {
	parts := strings.Split(strings.TrimSpace(wallet.ProductID), ":")
	address := strings.TrimSpace(repositories.WalletAddressForChainID(wallet, chainID))
	if s.Registry == nil || len(parts) < 3 || address == "" {
		return models.PaymentSession{}, false
	}
	symbol, token := parts[2], ""
	if len(parts) >= 5 && strings.EqualFold(parts[3], "token") {
		token = strings.TrimSpace(parts[4])
	}
	probe := models.PaymentSession{
		MerchantID: wallet.MerchantID, DomainID: wallet.DomainID, WalletID: wallet.ID,
		SelectedChainID: &chainID, DepositAddress: address, CreatedAt: wallet.CreatedAt,
	}
	matches := 0
	for _, item := range s.Registry.ListByChain(chainID) {
		if !strings.EqualFold(item.GetSymbol(), symbol) || item.IsNative() != (token == "") {
			continue
		}
		// Older wallets stored the identifier in lower case.
		if token != "" {
			identifier := item.GetIdentifier()
			if !strings.EqualFold(identifier, token) {
				continue
			}
			probe.SelectedToken = &identifier
		}
		probe.SelectedSymbol, probe.SelectedDecimals = item.GetSymbol(), item.GetDecimals()
		matches++
	}
	return probe, matches == 1
}

// recheckedHashes remembers which transfers need no further lookups. Losing it
// on restart only repeats idempotent work.
type recheckedHashes struct {
	mu    sync.Mutex
	first map[string]time.Time
	done  map[string]time.Time
}

func (h *recheckedHashes) wanted(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.done[key]; ok {
		return false
	}
	first, ok := h.first[key]
	return !ok || time.Since(first) < backgroundRecheckFor
}

func (h *recheckedHashes) mark(key string, finished bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.first[key]; !ok {
		h.first[key] = time.Now()
	}
	if finished {
		if h.done == nil {
			h.done = make(map[string]time.Time)
		}
		h.done[key] = time.Now()
	}
}

// prune keeps entries far longer than any address index returns them for.
func (h *recheckedHashes) prune(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, first := range h.first {
		if now.Sub(first) > 30*24*time.Hour {
			delete(h.first, key)
			delete(h.done, key)
		}
	}
}
