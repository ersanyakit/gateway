package txrescan

import (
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

	"github.com/google/uuid"
)

// A checkout watcher follows open pay pages closely and checks every other
// address that can still receive money at a slower pace in the background.
// The session, not a browser-supplied address or asset, selects the RPC target.
type CheckoutWatcher struct {
	parent   context.Context
	chainID  constants.ChainID
	fetch    func(context.Context, uuid.UUID) (*models.PaymentSession, error)
	check    func(context.Context, models.PaymentSession) error
	interval time.Duration
	targets  func(context.Context, time.Time) ([]backgroundTarget, error)
	mu       sync.Mutex
	ctx      context.Context
	stop     context.CancelFunc
	lastOK   time.Time // guarded by mu, see LastBackgroundCheck
	active   map[watchKey]*addressWatch
	slots    chan struct{}
}

type watchKey struct {
	id                     uuid.UUID
	address, token, symbol string
}
type addressWatch struct {
	refs   int
	cancel context.CancelFunc
}

func NewCheckoutWatcher(parent context.Context, chain blockchain.Chain, svc *Service) *CheckoutWatcher {
	return &CheckoutWatcher{
		parent: parent, chainID: chain.ChainID(), interval: 5 * time.Second,
		active: make(map[watchKey]*addressWatch), slots: make(chan struct{}, 6),
		fetch:   svc.PaymentRepo.FindByID,
		targets: svc.backgroundTargets(chain),
		check: func(ctx context.Context, p models.PaymentSession) error {
			return svc.checkCheckout(ctx, chain, p)
		},
	}
}

func (w *CheckoutWatcher) Start() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil {
		return errors.New("checkout watcher already running")
	}
	w.ctx, w.stop = context.WithCancel(w.parent)
	w.lastOK = time.Now()
	if ctx := w.ctx; w.targets != nil {
		helpers.GoSafelyRestarting("checkout.background."+constants.ChainName(w.chainID), ctx.Done(), time.Second, func() { w.runBackground(ctx) })
	}
	return nil
}

func (w *CheckoutWatcher) Stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil {
		w.stop()
		w.stop = nil
	}
	clear(w.active)
	return nil
}

// Events are published only after a deposit commits through OnPaymentChanged.
func (*CheckoutWatcher) Events() <-chan interface{} { return nil }

func checkoutKey(p models.PaymentSession) watchKey {
	return watchKey{id: p.ID, address: p.DepositAddress, token: txRescanPtrString(p.SelectedToken), symbol: p.SelectedSymbol}
}
func checkoutOpen(p models.PaymentSession, chainID constants.ChainID) bool {
	if p.ID == uuid.Nil || p.SelectedChainID == nil || *p.SelectedChainID != chainID || strings.TrimSpace(p.DepositAddress) == "" || p.SelectedSymbol == "" || p.PaidAt != nil || p.TxUniqueHash != nil || txRescanPtrString(p.TxHash) != "" {
		return false
	}
	now := time.Now()
	if checkoutDeadlinePassed(p, now) && !p.AwaitingCheckoutConfirmations(now) {
		return false
	}
	// ConfirmedAt records the latest finalized contribution, even when more is due.
	if p.Status == models.PaymentStatusPartialPaid && p.PaymentOutcome == models.PaymentOutcomePartialAggregating {
		return p.ConfirmedAt == nil || p.SettlementPolicy == models.PaymentSettlementPolicyAggregate
	}
	return p.Status == models.PaymentStatusAwaitingPayment && p.ConfirmedAt == nil
}

// Watch joins an existing subscription across tabs. A disconnected browser's
// explicit fallback poll requests just one check without creating a lease.
func (w *CheckoutWatcher) Watch(p models.PaymentSession, once bool) func() {
	noop := func() {}
	if !checkoutOpen(p, w.chainID) {
		return noop
	}
	key := checkoutKey(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop == nil || w.ctx.Err() != nil {
		return noop
	}
	job := w.active[key]
	if job == nil {
		ctx, cancel := context.WithCancel(w.ctx)
		job = &addressWatch{cancel: cancel}
		w.active[key] = job
		helpers.GoSafely("checkout.watch", func() { w.run(ctx, key, job) })
	}
	if once {
		return noop
	}
	job.refs++
	return sync.OnceFunc(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		job.refs--
		if job.refs == 0 && w.active[key] == job {
			delete(w.active, key)
			job.cancel()
		}
	})
}

func (w *CheckoutWatcher) run(ctx context.Context, key watchKey, job *addressWatch) {
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.active[key] == job {
			delete(w.active, key)
		}
		job.cancel()
	}()
	delay := w.interval
	var lastWarning time.Time
	for ctx.Err() == nil {
		select {
		case w.slots <- struct{}{}:
		case <-ctx.Done():
			return
		}
		active, err := func() (bool, error) {
			defer func() { <-w.slots }()
			checkCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
			defer cancel()
			p, err := w.fetch(checkCtx, key.id)
			if err != nil {
				return true, err
			}
			if p == nil || !checkoutOpen(*p, w.chainID) || checkoutKey(*p) != key || checkCtx.Err() != nil {
				return false, nil
			}
			return true, w.check(checkCtx, *p)
		}()
		if !active || ctx.Err() != nil {
			return
		}
		if err != nil {
			if time.Since(lastWarning) >= time.Minute {
				// Never log provider URLs, wallet addresses or session tokens.
				log.Printf("checkout address lookup chain=%s error_type=%T", constants.ChainName(w.chainID), err)
				lastWarning = time.Now()
			}
			delay = min(delay*2, 30*time.Second)
		} else {
			delay = w.interval
		}
		w.mu.Lock()
		if job.refs == 0 {
			if w.active[key] == job {
				delete(w.active, key)
			}
			w.mu.Unlock()
			return
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func checkoutDeadlinePassed(p models.PaymentSession, now time.Time) bool {
	return !models.IsDonationLinkType(p.LinkType) && p.ExpiresAt != nil && !p.ExpiresAt.After(now)
}

func (s *Service) discoverCheckoutTransfers(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) ([]string, error) {
	switch chain.ChainID() {
	case constants.Bitcoin:
		return s.watchBitcoin(ctx, chain, p)
	case constants.TRON, constants.TRONTestnet:
		return s.watchTron(ctx, chain, p)
	case constants.Solana:
		return s.watchSolana(ctx, chain, p)
	default:
		return s.watchEVM(ctx, chain, p)
	}
}

func (s *Service) checkCheckout(ctx context.Context, chain blockchain.Chain, p models.PaymentSession) error {
	if !checkoutOpen(p, chain.ChainID()) {
		return nil
	}
	now := time.Now()
	held := p.AwaitingCheckoutConfirmations(now)
	pinnedOnly := checkoutDeadlinePassed(p, now) || held && p.SettlementPolicy != models.PaymentSettlementPolicyAggregate
	seen := make(map[string]bool)
	var pendingErr error
	// Reverify known hashes directly. A slow index, pagination or a burst
	// of other transfers must not displace an already verified receipt.
	if held {
		var hashes []string
		for _, item := range p.CheckoutPendingTransfers {
			hashes = append(hashes, item.TxHash)
		}
		done, err := s.checkCheckoutHashes(ctx, chain, p, hashes, true, seen)
		if done || pinnedOnly || len(seen) >= addressWatchLimit || ctx.Err() != nil {
			return err
		}
		// A failed proof for one installment must not prevent discovery of
		// another before expiry. Both phases share the same request budget.
		pendingErr = err
	}
	if pinnedOnly || checkoutDeadlinePassed(p, time.Now()) {
		return pendingErr
	}
	hashes, err := s.discoverCheckoutTransfers(ctx, chain, p)
	if err != nil {
		return errors.Join(pendingErr, err)
	}
	_, err = s.checkCheckoutHashes(ctx, chain, p, hashes, false, seen)
	return errors.Join(pendingErr, err)
}

func (s *Service) checkCheckoutHashes(ctx context.Context, chain blockchain.Chain, p models.PaymentSession, hashes []string, pinned bool, seen map[string]bool) (bool, error) {
	var failed error
	for _, hash := range hashes {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if hash == "" || seen[hash] {
			continue
		}
		if len(seen) >= addressWatchLimit {
			break
		}
		seen[hash] = true
		events, err := s.checkoutCandidates(ctx, chain, hash, p)
		if err != nil {
			if !errors.Is(err, ErrTransactionNotFound) {
				failed = err
			}
			continue
		}
		for _, candidate := range events {
			if !matchesCheckout(p, candidate) {
				continue
			}
			s.ensureCandidateFinalityMetadata(&candidate)
			candidate.ConfirmationsRequired = max(candidate.ConfirmationsRequired, p.ConfirmationsRequired)
			if pinned {
				match := slices.IndexFunc(p.CheckoutPendingTransfers, func(item models.CheckoutPendingTransfer) bool {
					return item.TxHash == hash && item.AmountRaw == txRescanPtrString(candidate.Tx.Amount) &&
						repositories.ChainFactEventID(chain.ChainID(), hash, item.LogIndex) == repositories.ChainFactEventID(chain.ChainID(), hash, txRescanPtrString(candidate.Tx.LogIndex))
				})
				if match < 0 {
					continue
				}
				candidate.ConfirmationsRequired = max(candidate.ConfirmationsRequired, p.CheckoutPendingTransfers[match].ConfirmationsRequired)
				if candidate.Confirmations < candidate.ConfirmationsRequired {
					continue
				}
			}
			wallet, err := s.ownedInboundWallet(ctx, chain.ChainID(), candidate)
			if err != nil {
				return false, err
			}
			if wallet == nil || wallet.ID != p.WalletID || wallet.MerchantID != p.MerchantID || wallet.DomainID != p.DomainID {
				continue
			}
			fact, err := repositories.BuildChainFact(repositories.ChainFactBuildParams{EventType: candidate.Type, Transaction: *candidate.Tx, Confirmations: candidate.Confirmations, ConfirmationsRequired: candidate.ConfirmationsRequired})
			if err != nil {
				return false, err
			}
			if candidate.Confirmations < candidate.ConfirmationsRequired {
				fact.Finalized = false
				updated, err := s.PaymentRepo.TrackCheckoutConfirmation(ctx, p, fact)
				if err != nil {
					return false, err
				}
				if updated != nil {
					if s.OnPaymentChanged != nil {
						s.OnPaymentChanged(updated)
					}
					if s.NotifyMerchant != nil {
						s.NotifyMerchant(updated.MerchantID)
					}
					if updated.SettlementPolicy != models.PaymentSettlementPolicyAggregate {
						return true, nil
					}
				}
				continue
			}
			processor := s.depositProcessor()
			if processor == nil {
				return false, errors.New("checkout deposit processor unavailable")
			}
			summary, err := processor.ProcessCheckoutDeposit(ctx, p, fact)
			if err != nil {
				return false, fmt.Errorf("checkout settlement: %w", err)
			}
			s.notifyChanges(summary.ChangedMerchants)
			if summary.PaymentsSettled > 0 {
				return true, nil
			}
		}
	}
	return false, failed
}

func matchesCheckout(p models.PaymentSession, e eventCandidate) bool {
	t := e.Tx
	if t == nil || p.SelectedChainID == nil || t.ChainID != *p.SelectedChainID ||
		txRescanPtrString(t.Status) != models.TransactionStatusConfirmed || !positiveRawAmount(txRescanPtrString(t.Amount)) ||
		!strings.EqualFold(txRescanPtrString(t.Symbol), p.SelectedSymbol) || t.Decimals != p.SelectedDecimals {
		return false
	}
	norm := func(v string) string { return repositories.NormalizeWalletLookupAddress(t.ChainID, v) }
	return norm(txRescanPtrString(t.To)) == norm(p.DepositAddress) && norm(txRescanPtrString(t.Token)) == norm(txRescanPtrString(p.SelectedToken))
}

func (s *Service) inCheckoutWindow(seconds int64) bool {
	p := s.checkout
	if p == nil {
		return true
	}
	if seconds <= 0 || p.CreatedAt.IsZero() || seconds < p.CreatedAt.Unix() {
		return false
	}
	return models.IsDonationLinkType(p.LinkType) || p.ExpiresAt == nil || seconds <= p.ExpiresAt.Unix()
}

func (s Service) checkoutCandidates(ctx context.Context, chain blockchain.Chain, hash string, p models.PaymentSession) ([]eventCandidate, error) {
	s.checkout = &p
	switch chain.ChainID() {
	case constants.Bitcoin:
		return s.scanBitcoin(ctx, chain, hash)
	case constants.TRON, constants.TRONTestnet:
		return s.scanTron(ctx, chain, hash)
	case constants.Solana:
		return s.scanSolana(ctx, chain, hash)
	default:
		return s.scanEVM(ctx, chain, hash)
	}
}
