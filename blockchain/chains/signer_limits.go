package chains

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"core/asset"
	"core/blockchain/addrutil"
	"core/constants"

	"github.com/ethereum/go-ethereum/common"
	solana "github.com/gagliardetto/solana-go"
)

const signerDailyHours = 24

// SignerLimits caps what the signer approves, whatever the gateway requests.
// Keys come from ParseSignerLimits: a chain ID, or a chain ID and a token.
type SignerLimits struct {
	PerTransaction map[string]*big.Int
	// Daily covers the last 24 hours and needs StateFile to survive a restart.
	Daily     map[string]*big.Int
	StateFile string
	// RequireLimit rejects assets that have no per-transaction limit.
	RequireLimit bool
}

func signerAssetKey(id constants.ChainID, token string) string {
	key := strconv.FormatInt(int64(id), 10)
	if token = strings.TrimSpace(token); token != "" {
		key += ":" + asset.NormalizeIdentifier(id, token)
	}
	return key
}

// ParseSignerLimits reads "chain_id=raw" and "chain_id:token=raw" pairs
// separated by commas.
func ParseSignerLimits(value string) (map[string]*big.Int, error) {
	limits := make(map[string]*big.Int)
	for _, pair := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
		name, raw, ok := strings.Cut(pair, "=")
		chain, token, hasToken := strings.Cut(name, ":")
		number, err := strconv.ParseInt(chain, 10, 64)
		id := constants.ChainID(number)
		amount, valid := new(big.Int).SetString(raw, 10)
		if !ok || err != nil || !valid || amount.Sign() <= 0 || !constants.IsSupportedChainID(id) || hasToken && !signerTokenValid(id, token) {
			return nil, errors.New("signer limits must look like 1=1000000000000000000,1:0xTokenAddress=5000000")
		}
		key := signerAssetKey(id, token)
		if limits[key] != nil {
			return nil, fmt.Errorf("signer limit for %s is listed twice", name)
		}
		limits[key] = amount
	}
	return limits, nil
}

// signerLedger keeps hourly totals. An hour counts until it is a full day old,
// so the real window is between 24 and 25 hours.
type signerLedger struct {
	mu     sync.Mutex
	limits SignerLimits
	now    func() time.Time
	totals map[string]map[int64]*big.Int
}

func newSignerLedger(limits SignerLimits) (*signerLedger, error) {
	l := &signerLedger{limits: limits, now: time.Now, totals: make(map[string]map[int64]*big.Int)}
	if len(limits.Daily) == 0 {
		return l, nil
	}
	if strings.TrimSpace(limits.StateFile) == "" {
		return nil, errors.New("daily signer limits require a state file")
	}
	raw, err := os.ReadFile(limits.StateFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read signer state: %w", err)
	default:
		if err := json.Unmarshal(raw, &l.totals); err != nil || l.totals == nil {
			return nil, errors.New("signer state is damaged, restore it or remove it after reviewing recent transfers")
		}
		for _, hours := range l.totals {
			for _, amount := range hours {
				if amount == nil || amount.Sign() < 0 {
					return nil, errors.New("signer state is damaged, restore it or remove it after reviewing recent transfers")
				}
			}
		}
	}
	// Fail at startup, not on the first payout.
	return l, l.save()
}

// reserve counts the amount before a signature exists. A signature that then
// fails stays counted, which can only make the limit stricter.
func (l *signerLedger) reserve(key string, amount *big.Int) error {
	limit := l.limits.PerTransaction[key]
	if limit == nil && l.limits.RequireLimit {
		return fmt.Errorf("%w: asset has no signer limit", ErrSignerRejected)
	}
	if limit != nil && amount.Cmp(limit) > 0 {
		return fmt.Errorf("%w: amount is above the signer limit", ErrSignerRejected)
	}
	daily := l.limits.Daily[key]
	if daily == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	hour := l.now().Unix() / 3600
	total := new(big.Int).Set(amount)
	for at, spent := range l.totals[key] {
		if at < hour-signerDailyHours {
			delete(l.totals[key], at)
			continue
		}
		total.Add(total, spent) // includes later hours if the clock moved back
	}
	if total.Cmp(daily) > 0 {
		return fmt.Errorf("%w: amount is above the daily signer limit", ErrSignerRejected)
	}
	if l.totals[key] == nil {
		l.totals[key] = make(map[int64]*big.Int)
	}
	previous := l.totals[key][hour]
	next := new(big.Int).Set(amount)
	if previous != nil {
		next.Add(next, previous)
	}
	l.totals[key][hour] = next
	if err := l.save(); err != nil {
		if previous == nil {
			delete(l.totals[key], hour)
		} else {
			l.totals[key][hour] = previous
		}
		return err
	}
	return nil
}

func (l *signerLedger) save() error {
	raw, err := json.Marshal(l.totals)
	if err != nil {
		return err
	}
	directory := filepath.Dir(l.limits.StateFile)
	file, err := os.CreateTemp(directory, ".signer-state-*")
	if err != nil {
		return fmt.Errorf("write signer state: %w", err)
	}
	defer os.Remove(file.Name())
	_, err = file.Write(raw)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = os.Rename(file.Name(), l.limits.StateFile)
	}
	if err == nil {
		err = syncDirectory(directory)
	}
	if err != nil {
		return fmt.Errorf("write signer state: %w", err)
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(directory.Sync(), directory.Close())
}

// A mistyped token would leave the real one without a limit.
func signerTokenValid(id constants.ChainID, token string) bool {
	switch {
	case id == constants.Bitcoin:
		return false
	case id == constants.Solana:
		_, err := solana.PublicKeyFromBase58(token)
		return err == nil
	case constants.IsTRONChain(id):
		_, err := addrutil.TronAddressHash(token)
		return err == nil
	default:
		return common.IsHexAddress(token)
	}
}
