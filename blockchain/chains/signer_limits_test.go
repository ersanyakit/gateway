package chains

import (
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"core/blockchain"
	"core/constants"

	solana "github.com/gagliardetto/solana-go"
	spltoken "github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"
	tronSDK "github.com/okx/go-wallet-sdk/coins/tron"
)

func TestSignerDailyLimitSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	limits := SignerLimits{Daily: map[string]*big.Int{"1": big.NewInt(100)}, StateFile: path}
	now := time.Unix(1_800_000_000, 0)
	open := func() *signerLedger {
		t.Helper()
		ledger, err := newSignerLedger(limits)
		if err != nil {
			t.Fatal(err)
		}
		ledger.now = func() time.Time { return now }
		return ledger
	}
	reserve := func(l *signerLedger, amount int64, ok bool) {
		t.Helper()
		err := l.reserve("1", big.NewInt(amount))
		if ok && err != nil || !ok && !errors.Is(err, ErrSignerRejected) {
			t.Fatalf("reserve %d = %v, want allowed %t", amount, err, ok)
		}
	}
	l := open()
	reserve(l, 60, true)
	reserve(l, 41, false)
	now = now.Add(2 * time.Hour)
	l = open()
	reserve(l, 41, false)
	reserve(l, 40, true)
	reserve(l, 1, false)
	now = now.Add(23 * time.Hour) // only the first hour has left the window
	reserve(l, 61, false)
	reserve(l, 60, true)
	now = now.Add(-10 * time.Hour) // a clock change never frees the budget
	reserve(l, 1, false)
	if err := l.reserve("10", big.NewInt(1_000_000)); err != nil {
		t.Fatalf("asset without a limit = %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v, %v", info, err)
	}

	// Without a durable record there must be no signature.
	l.limits.StateFile = filepath.Join(t.TempDir(), "missing", "state.json")
	now = now.Add(100 * time.Hour)
	if err := l.reserve("1", big.NewInt(1)); err == nil {
		t.Fatal("approved an amount that could not be recorded")
	}
	l.limits.StateFile = path
	reserve(l, 100, true)

	for _, damaged := range []string{"{", "null", `{"1":{"5":-4}}`, `{"1":{"5":null}}`} {
		if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := newSignerLedger(limits); err == nil {
			t.Fatalf("started with state %q", damaged)
		}
	}
	limits.StateFile = ""
	if _, err := newSignerLedger(limits); err == nil {
		t.Fatal("daily limits started without a state file")
	}
}

func TestSignerTokenLimitsOnEveryChain(t *testing.T) {
	const evmToken, tronToken = "0xdAC17F958D2ee523a2206206994597C13D831ec7", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
	mint, recipient := solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()
	eth, tron, sol := NewEthereumChain(), NewTronChain(), NewSolanaChain()
	per := map[string]*big.Int{}
	daily := map[string]*big.Int{}
	for _, key := range []string{signerAssetKey(constants.Ethereum, evmToken), signerAssetKey(constants.TRON, tronToken), signerAssetKey(constants.Solana, mint.String())} {
		per[key], daily[key] = big.NewInt(1000), big.NewInt(1500)
	}
	rejected := signerFixture(t, SignerLimits{PerTransaction: per, Daily: daily, StateFile: filepath.Join(t.TempDir(), "state.json"), RequireLimit: true})

	const evmTo, tronTo = "0x71C7656EC7ab88b098defB751B7401B5f6d8976F", "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8"
	sendEVM := func(token string, amount int64) error {
		_, err := evmSignERC20WithCustody(t.Context(), eth.Name(), eth.ChainID(), signerWallet(t, eth), 1, big.NewInt(7), token, big.NewInt(amount), evmTo, "transfer.token", 60000)
		return err
	}
	send := map[string]func(int64) error{
		"evm": func(amount int64) error { return sendEVM(evmToken, amount) },
		"tron": func(amount int64) error {
			w := signerWallet(t, tron)
			raw, err := tronSDK.NewTRC20TokenTransfer(w.Address, tronTo, tronToken, big.NewInt(amount), 1, "0102", "0102030405060708", 10000, 1)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = tron.signTronRawWithCustody(t.Context(), w, "sweep.token", "max", tronTo, raw, nil)
			return err
		},
		"solana": func(amount int64) error {
			w := signerWallet(t, sol)
			from := solana.MustPublicKeyFromBase58(w.Address)
			source, _, _ := solana.FindAssociatedTokenAddress(from, mint)
			target, _, _ := solana.FindAssociatedTokenAddress(recipient, mint)
			tx, err := solana.NewTransaction([]solana.Instruction{spltoken.NewTransferInstruction(uint64(amount), source, target, from, nil).Build()}, solana.Hash{}, solana.TransactionPayer(from))
			if err != nil {
				t.Fatal(err)
			}
			_, err = sol.signAndSendSolanaTransaction(t.Context(), rpc.NewWithCustomRPCClient(signerSolanaRPC{}), tx, w, from, "sweep.token", "max", recipient.String(), mint, nil)
			return err
		},
	}
	for name, transfer := range send {
		for _, step := range []struct {
			amount int64
			ok     bool
		}{{1001, false}, {1000, true}, {501, false}, {500, true}, {1, false}} {
			before := *rejected
			if err := transfer(step.amount); (err == nil) != step.ok || !step.ok && *rejected != before+1 {
				t.Errorf("%s %d: err=%v, want signed %t", name, step.amount, err, step.ok)
			}
		}
	}
	if err := sendEVM("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48", 1); err == nil {
		t.Error("signed a token that has no limit")
	}
	var chain blockchain.Chain = eth
	if _, err := evmSignNativeWithCustody(t.Context(), chain.Name(), chain.ChainID(), signerWallet(t, chain), 1, big.NewInt(7), big.NewInt(1), evmTo, "transfer.native", 21000); err == nil {
		t.Error("signed a native coin that has no limit")
	}
}
