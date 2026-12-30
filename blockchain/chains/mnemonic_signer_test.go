package chains

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"

	"core/blockchain"
	"core/blockchain/walletcore"
	"core/constants"
	"core/services/signer"

	"github.com/ethereum/go-ethereum/common"
	solana "github.com/gagliardetto/solana-go"
	associatedtokenaccount "github.com/gagliardetto/solana-go/programs/associated-token-account"
	"github.com/gagliardetto/solana-go/programs/system"
	spltoken "github.com/gagliardetto/solana-go/programs/token"
	"github.com/gagliardetto/solana-go/rpc"
	tronSDK "github.com/okx/go-wallet-sdk/coins/tron"
)

const (
	// Public BIP-39 test vector. It never holds funds.
	signerTestMnemonic = "test test test test test test test test test test test junk"
	signerTestSecret   = "local-test-secret-0123456789abcdef"
)

// signerFixture runs the real signer behind its HTTP API and points a
// production-mode gateway at it.
func signerFixture(t *testing.T, limits SignerLimits) *int {
	t.Helper()
	if walletcore.IsFallbackBuild() {
		t.Skip("Trust Wallet Core is required")
	}
	keys, err := NewMnemonicSigner(signerTestMnemonic, "first-party", nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	rejected := 0
	handler, err := signer.NewHTTPHandler(keys, signerTestSecret, func(_ string, _ signer.SignTransactionRequest, err error) {
		if err != nil {
			if !errors.Is(err, ErrSignerRejected) {
				t.Errorf("unexpected signer failure: %v", err)
			}
			rejected++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("APP_ENV", "production")
	t.Setenv("SIGNER_MODE", "first-party")
	t.Setenv("MNEMONIC_PHRASE", "")
	silenceSignerAudit(t)
	adapter, err := signer.NewHTTPAdapter(signer.HTTPAdapterConfig{BaseURL: server.URL, HMACSecret: signerTestSecret})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(signer.RegisterCustodyAdapter(adapter))
	return &rejected
}

func signerWallet(t *testing.T, chain blockchain.Chain) blockchain.WalletDetails {
	t.Helper()
	wallet, err := chain.CreateHDWallet(t.Context(), 2, 7)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := walletcore.DeriveWallet(signerTestMnemonic, wallet.DerivationPath, chain.ChainID())
	if err != nil || direct.Address != wallet.Address || !wallet.WatchOnly || wallet.PrivateKey != "" {
		t.Fatalf("watch-only wallet differs from the seed: %v", err)
	}
	return *wallet
}

func TestSignerEVM(t *testing.T) {
	rejected := signerFixture(t, SignerLimits{PerTransaction: map[string]*big.Int{signerAssetKey(constants.Base, ""): big.NewInt(999)}})
	to, contract := common.HexToAddress("0x71C7656EC7ab88b098defB751B7401B5f6d8976F").Hex(), "0xdAC17F958D2ee523a2206206994597C13D831ec7"
	price, value := big.NewInt(7), big.NewInt(1000)
	for _, chain := range []blockchain.Chain{
		NewEthereumChain(), NewArbitrumChain(), NewUnichainChain(), NewAvalancheChain(), NewBinanceChain(), NewChilizChain(), NewChilizSpicyChain(),
	} {
		w := signerWallet(t, chain)
		tx, err := evmSignNativeWithCustody(t.Context(), chain.Name(), chain.ChainID(), w, 3, price, value, to, "transfer.native", 21000)
		if err != nil {
			t.Fatalf("%s native: %v", chain.Name(), err)
		}
		if err := evmValidateSignedFeeAndSender(tx, chain.ChainID(), common.HexToAddress(w.Address), price, 21000); err != nil {
			t.Fatal(err)
		}
		tx, err = evmSignERC20WithCustody(t.Context(), chain.Name(), chain.ChainID(), w, 4, price, contract, value, to, "transfer.token", 60000)
		if err != nil {
			t.Fatalf("%s token: %v", chain.Name(), err)
		}
		if err := evmValidateSignedFeeAndSender(tx, chain.ChainID(), common.HexToAddress(w.Address), price, 60000); err != nil {
			t.Fatal(err)
		}
	}
	base := NewBaseChain()
	if _, err := evmSignNativeWithCustody(t.Context(), base.Name(), base.ChainID(), signerWallet(t, base), 3, price, value, to, "transfer.native", 21000); err == nil || *rejected != 1 {
		t.Fatal("amount above the signer limit was signed")
	}

	// The transaction body, not the description next to it, moves the money.
	eth := NewEthereumChain()
	w := signerWallet(t, eth)
	other := common.HexToAddress("0x000000000000000000000000000000000000dEaD")
	good := map[string]any{"format": "evm_legacy_unsigned_transaction.v1", "nonce": 1, "gas_price": "7", "gas_limit": 21000, "to": to, "value": "1000", "data": "0x"}
	with := func(changes map[string]any) map[string]any {
		out := map[string]any{}
		for _, m := range []map[string]any{good, changes} {
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	for name, tc := range map[string]struct {
		intent  string
		payload map[string]any
	}{
		"destination":       {"transfer.native", with(map[string]any{"to": other.Hex()})},
		"amount":            {"transfer.native", with(map[string]any{"value": "1001"})},
		"calldata":          {"transfer.native", with(map[string]any{"data": "0x095ea7b3"})},
		"intent":            {"approve.token", good},
		"token approval":    {"transfer.token", with(map[string]any{"value": "0", "data": "0x095ea7b3" + hex.EncodeToString(evmERC20TransferData(to, value)[4:])})},
		"token destination": {"transfer.token", with(map[string]any{"value": "0", "data": "0x" + hex.EncodeToString(evmERC20TransferData(other.Hex(), value))})},
		"token amount":      {"transfer.token", with(map[string]any{"value": "0", "data": "0x" + hex.EncodeToString(evmERC20TransferData(to, big.NewInt(1001)))})},
	} {
		before := *rejected
		if _, err := signTransactionWithCustody(t.Context(), eth.Name(), eth.ChainID(), w, tc.intent, "1000", to, tc.payload); err == nil || *rejected != before+1 {
			t.Errorf("signed a transaction with a changed %s", name)
		}
	}
	outside := w
	outside.DerivationPath = "m/44'/60'/0'/1/0"
	if _, err := signTransactionWithCustody(t.Context(), eth.Name(), eth.ChainID(), outside, "transfer.native", "1000", to, good); err == nil {
		t.Error("signed with a key outside the gateway wallet paths")
	}
}

func TestSignerTRON(t *testing.T) {
	rejected := signerFixture(t, SignerLimits{})
	const to, other, contract = "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
	for _, chain := range []*TronChain{NewTronChain(), NewTronTestnetChain()} {
		w := signerWallet(t, chain)
		native, err := tronSDK.NewTransfer(w.Address, to, 1000, "0102", "0102030405060708", 10000, 1)
		if err != nil {
			t.Fatal(err)
		}
		token, err := tronSDK.NewTRC20TokenTransfer(w.Address, to, contract, big.NewInt(1000), 1, "0102", "0102030405060708", 10000, 1)
		if err != nil {
			t.Fatal(err)
		}
		for _, ok := range []struct{ raw, intent, amount string }{{native, "transfer.native", "1000"}, {native, "sweep.native", "max"}, {token, "transfer.token", "1000"}, {token, "sweep.token", "max"}} {
			if _, _, err := chain.signTronRawWithCustody(t.Context(), w, ok.intent, ok.amount, to, ok.raw, nil); err != nil {
				t.Fatalf("%s %s: %v", chain.Name(), ok.intent, err)
			}
		}
		for _, bad := range []struct{ raw, intent, amount, to string }{
			{native, "transfer.native", "1000", other}, {native, "transfer.native", "999", to}, {native, "transfer.token", "1000", to},
			{token, "transfer.token", "1000", other}, {token, "sweep.token", "max", other}, {token, "transfer.token", "999", to}, {token, "transfer.native", "1000", to},
		} {
			before := *rejected
			if _, _, err := chain.signTronRawWithCustody(t.Context(), w, bad.intent, bad.amount, bad.to, bad.raw, nil); err == nil || *rejected != before+1 {
				t.Errorf("signed a mismatched TRON transaction: %+v", bad)
			}
		}
	}
}

func TestSignerBitcoin(t *testing.T) {
	rejected := signerFixture(t, SignerLimits{PerTransaction: map[string]*big.Int{signerAssetKey(constants.Bitcoin, ""): big.NewInt(50_000)}})
	chain := NewBitcoinChain()
	w := signerWallet(t, chain)
	const to = "bc1qpjult34k9spjfym8hss2jrwjgf0xjf40ze0pp8"
	input := btcUTXO{Txid: strings.Repeat("22", 32), Value: 10000}
	input.Status.Confirmed = true
	for amount, max := range map[int64]bool{1000: false, input.Value: true} {
		if _, _, err := chain.signBitcoinWithCustody(t.Context(), w, to, amount, max, []btcUTXO{input}, 2); err != nil {
			t.Fatalf("max=%t: %v", max, err)
		}
	}
	input.Value = 60_000
	if _, _, err := chain.signBitcoinWithCustody(t.Context(), w, to, input.Value, true, []btcUTXO{input}, 2); err == nil || *rejected != 1 {
		t.Fatal("sweep above the signer limit was signed")
	}
	if _, _, err := chain.signBitcoinWithCustody(t.Context(), w, to, 1000, false, []btcUTXO{input}, signerMaxBitcoinFeeRate+1); err == nil {
		t.Fatal("excessive fee rate was signed")
	}
}

func TestSignerSolana(t *testing.T) {
	rejected := signerFixture(t, SignerLimits{})
	chain := NewSolanaChain()
	w := signerWallet(t, chain)
	from, to, other, mint := solana.MustPublicKeyFromBase58(w.Address), solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()
	ata := func(owner solana.PublicKey) solana.PublicKey {
		address, _, err := solana.FindAssociatedTokenAddress(owner, mint)
		if err != nil {
			t.Fatal(err)
		}
		return address
	}
	native := system.NewTransferInstruction(1000, from, to).Build()
	create := associatedtokenaccount.NewCreateInstruction(from, to, mint).Build()
	token := func(owner solana.PublicKey) solana.Instruction {
		return spltoken.NewTransferInstruction(1000, ata(from), ata(owner), from, nil).Build()
	}
	for _, tc := range []struct {
		name, intent, amount string
		mint                 solana.PublicKey
		list                 []solana.Instruction
		ok                   bool
	}{
		{"native", "transfer.native", "1000", solana.PublicKey{}, []solana.Instruction{native}, true},
		{"token", "transfer.token", "1000", mint, []solana.Instruction{token(to)}, true},
		{"token with new account", "sweep.token", "max", mint, []solana.Instruction{create, token(to)}, true},
		{"native amount", "transfer.native", "999", solana.PublicKey{}, []solana.Instruction{native}, false},
		{"extra transfer", "transfer.native", "1000", solana.PublicKey{}, []solana.Instruction{native, system.NewTransferInstruction(1, from, other).Build()}, false},
		{"token destination", "transfer.token", "1000", mint, []solana.Instruction{token(other)}, false},
		{"token mint", "transfer.token", "1000", other, []solana.Instruction{token(to)}, false},
		{"missing mint", "transfer.token", "1000", solana.PublicKey{}, []solana.Instruction{token(to)}, false},
		{"extra instruction", "transfer.token", "1000", mint, []solana.Instruction{native, token(to)}, false},
	} {
		tx, err := solana.NewTransaction(tc.list, solana.Hash{}, solana.TransactionPayer(from))
		if err != nil {
			t.Fatal(err)
		}
		before := *rejected
		// The stub accepts any broadcast, so an error can only be a refusal.
		client := rpc.NewWithCustomRPCClient(signerSolanaRPC{})
		_, err = chain.signAndSendSolanaTransaction(t.Context(), client, tx, w, from, tc.intent, tc.amount, to.String(), tc.mint, nil)
		if (err == nil) != tc.ok || !tc.ok && *rejected != before+1 {
			t.Errorf("%s: err=%v", tc.name, err)
		}
	}
}

type signerSolanaRPC struct{ custodySolanaRPC }

func (r signerSolanaRPC) CallForInto(ctx context.Context, out any, method string, params []any) error {
	if method == "sendTransaction" {
		*out.(*solana.Signature) = solana.Signature{1}
		return nil
	}
	return r.custodySolanaRPC.CallForInto(ctx, out, method, params)
}

func TestSignerSettings(t *testing.T) {
	limits, err := ParseSignerLimits("1=1000, 0=5,1:0xdAC17F958D2ee523a2206206994597C13D831ec7=7")
	if err != nil || limits["1"].Int64() != 1000 || limits["0"].Int64() != 5 || limits["1:0xdac17f958d2ee523a2206206994597c13d831ec7"].Int64() != 7 {
		t.Fatalf("limits = %v, %v", limits, err)
	}
	for _, value := range []string{"1", "1=-5", "x=1", "424242=1", "1=1.5", "1:=5", "1:token=5", "0:abc=5", "1=5,1=6"} {
		if _, err := ParseSignerLimits(value); err == nil {
			t.Errorf("accepted %q", value)
		}
	}
	if walletcore.IsFallbackBuild() {
		return
	}
	if _, err := NewMnemonicSigner("not a mnemonic", "first-party", nil, SignerLimits{}); err == nil {
		t.Error("accepted an invalid mnemonic")
	}
	keys, err := NewMnemonicSigner(signerTestMnemonic, "first-party", []constants.ChainID{constants.Bitcoin}, SignerLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := keys.DeriveAddress(t.Context(), signer.DeriveAddressRequest{Chain: "ethereum", ChainID: 1, DerivationPath: "m/44'/60'/0'/0/1"}); err == nil {
		t.Error("served a chain outside the allowlist")
	}
	body, _ := json.Marshal(keys.Health(t.Context()))
	if bytes.Contains(body, []byte("junk")) {
		t.Error("health response leaks the seed")
	}
}
