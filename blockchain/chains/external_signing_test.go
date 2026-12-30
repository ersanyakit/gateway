package chains

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"

	"core/blockchain"
	"core/blockchain/addrutil"
	"core/blockchain/walletcore"
	"core/services/signer"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	solana "github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
	tronSDK "github.com/okx/go-wallet-sdk/coins/tron"
)

func TestExternalSignedPayloadPreservesRawTransactionBytes(t *testing.T) {
	for _, tc := range []struct {
		input, want []byte
	}{
		{[]byte{0x0a, 0x03, 0x80, 0x01, 0x20}, []byte{0x0a, 0x03, 0x80, 0x01, 0x20}},
		{[]byte{0xf8, 0x01, 0x0d}, []byte{0xf8, 0x01, 0x0d}},
		{[]byte("0x0a80ff09"), []byte{0x0a, 0x80, 0xff, 0x09}},
	} {
		response := signer.SignTransactionResponse{SignedPayload: tc.input}
		got, err := signedPayloadBytes(response)
		if err != nil || !bytes.Equal(got, tc.want) {
			t.Errorf("byte payload changed, want %x got %x err=%v", tc.want, got, err)
		}
		encoded, err := signedPayloadHex(response)
		if err != nil || encoded != hex.EncodeToString(tc.want) {
			t.Errorf("hex payload changed, want %x got %s err=%v", tc.want, encoded, err)
		}
	}
	// A binary payload can also happen to be ASCII that looks like hex.
	wire := []byte("deadbeef")
	result, err := signedPayloadBytes(signer.SignTransactionResponse{SignedPayload: wire, BinaryPayload: true})
	if err != nil || !bytes.Equal(result, wire) {
		t.Fatal("binary payload was interpreted as text")
	}
}

// Handle every HTTP call in memory. No provider, customer key, persisted
// wallet or real transaction is used, including on the simulated RPC path.
type custodyTransport func(*http.Request) (*http.Response, error)

func (f custodyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func custodyFixture(t *testing.T, chain blockchain.Chain, from, to, format string, signed []byte) blockchain.WalletDetails {
	t.Helper()
	t.Setenv("APP_ENV", "production")
	t.Setenv("SIGNER_MODE", "first-party")
	t.Setenv("MNEMONIC_PHRASE", "")
	silenceSignerAudit(t)
	count := 0
	path := ""
	transport := custodyTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("X-Gateway-Signer-Signature") == "" {
			t.Fatal("missing HTTP request authentication")
		}
		var result any
		switch r.URL.Path {
		case "/v1/health":
			result = signer.AdapterHealth{Ready: true, Mode: "first-party"}
		case "/v1/derive-address":
			var q signer.DeriveAddressRequest
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.ChainID != int(chain.ChainID()) || q.Chain != chain.Name() || q.DerivationPath == "" {
				t.Fatalf("invalid derive request: %v", err)
			}
			path = q.DerivationPath
			result = map[string]string{"address": from, "key_reference": "fixture-ref", "derivation_path": path}
		case "/v1/sign-transaction":
			count++
			var q signer.SignTransactionRequest
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Fatal(err)
			}
			if q.KeyReference != "fixture-ref" || q.DerivationPath != path || q.ChainID != int(chain.ChainID()) ||
				q.Chain != chain.Name() || q.Destination != to || q.AmountRaw != "1000" || q.Intent != "transfer.native" ||
				q.PolicyMetadata[signer.MetadataBoundary] != signer.BoundaryExternalCustodySigning {
				t.Fatal("external signer request differs from the authorized transfer")
			}
			var envelope externalSigningEnvelope
			if err := json.Unmarshal(q.UnsignedPayload, &envelope); err != nil {
				t.Fatal(err)
			}
			if envelope.Format != "gateway.external_signing.v1" || envelope.Payload["format"] != format ||
				envelope.KeyReference != q.KeyReference || envelope.DerivationPath != path ||
				envelope.ChainID != q.ChainID || envelope.AmountRaw != q.AmountRaw || envelope.Destination != q.Destination {
				t.Fatal("incorrect external signing envelope")
			}
			result = map[string]string{"signed_payload_base64": base64.StdEncoding.EncodeToString(signed), "key_reference": "fixture-ref"}
		default:
			t.Fatal("unexpected custody endpoint")
		}
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	adapter, err := signer.NewHTTPAdapter(signer.HTTPAdapterConfig{
		BaseURL: "https://custody.example.test", HMACSecret: "fixture", Client: &http.Client{Transport: transport},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(signer.RegisterCustodyAdapter(adapter))
	t.Cleanup(func() {
		if count != 1 {
			t.Errorf("signing requests = %d, want 1", count)
		}
	})
	wallet, err := chain.CreateHDWallet(t.Context(), 2, 7)
	if err != nil {
		t.Fatal(err)
	}
	if !wallet.WatchOnly || wallet.Address != from || wallet.MnemonicPhrase != "" || wallet.PrivateKey != "" {
		t.Fatal("expected external watch-only derivation")
	}
	if err := authorizeWalletSigning(t.Context(), chain.Name(), chain.ChainID(), *wallet, "transfer.native", "1000", to); err != nil {
		t.Fatal(err)
	}
	return *wallet
}

func TestCustodyEVMNative(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	from := crypto.PubkeyToAddress(key.PublicKey)
	to := common.Address{2}
	price, value := big.NewInt(7), big.NewInt(1000)
	for _, chain := range []blockchain.Chain{
		NewEthereumChain(), NewArbitrumChain(), NewBaseChain(), NewUnichainChain(),
		NewAvalancheChain(), NewBinanceChain(), NewChilizChain(), NewChilizSpicyChain(),
	} {
		t.Run(chain.Name(), func(t *testing.T) {
			id := chain.ChainID()
			tx := types.NewTransaction(3, to, value, 21000, price, nil)
			signed, err := types.SignTx(tx, types.LatestSignerForChainID(big.NewInt(int64(id))), key)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := signed.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}
			w := custodyFixture(t, chain, from.Hex(), to.Hex(), "evm_legacy_unsigned_transaction.v1", wire)
			got, err := evmSignNativeWithCustody(t.Context(), chain.Name(), id, w, 3, price, value, to.Hex(), "transfer.native", 21000)
			if err != nil {
				t.Fatal(err)
			}
			if err := evmValidateSignedFeeAndSender(got, id, from, price, 21000); err != nil || got.Hash() != signed.Hash() {
				t.Fatalf("signed EVM transaction mismatch: %v", err)
			}
		})
	}
}

func TestCustodyTronNative(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	from, err := addrutil.TronAddressFromUncompressedPublicKey(crypto.FromECDSAPub(&key.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	const to = "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8"
	raw, err := tronSDK.NewTransfer(from, to, 1000, "0102", "0102030405060708", 10000, 1)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := tronSignRawTransaction(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := hex.DecodeString(signed)
	if err != nil || len(wire) == 0 || wire[0] != 0x0a {
		t.Fatalf("fixture must start with the TRON raw_data tag: %v", err)
	}
	other, err := tronSDK.NewTransfer(from, to, 1001, "0102", "0102030405060708", 10000, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []struct{ unsigned, signed, source string }{
		{raw, raw, from}, {other, signed, from}, {raw, signed, to},
	} {
		if _, err := verifyTronCustodyTransaction(invalid.unsigned, invalid.signed, invalid.source); err == nil {
			t.Fatal("accepted mismatched TRON custody response")
		}
	}
	for _, chain := range []*TronChain{NewTronChain(), NewTronTestnetChain()} {
		t.Run(chain.Name(), func(t *testing.T) {
			w := custodyFixture(t, chain, from, to, "tron_raw_transaction.v1", wire)
			got, _, err := chain.signTronRawWithCustody(t.Context(), w, "transfer.native", "1000", to, raw, nil)
			if err != nil || got != signed {
				t.Fatalf("signed TRON transaction mismatch: %v", err)
			}
		})
	}
}

func TestCustodyBitcoinNative(t *testing.T) {
	chain := NewBitcoinChain()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	from, err := chain.NewAddress(hex.EncodeToString(crypto.FromECDSA(key)))
	if err != nil {
		t.Fatal(err)
	}
	const to = "bc1qpjult34k9spjfym8hss2jrwjgf0xjf40ze0pp8"
	input := btcUTXO{Txid: strings.Repeat("22", 32), Value: 10000}
	input.Status.Confirmed = true
	// Build a signed fixture with a nonexistent input.
	if walletcore.IsFallbackBuild() {
		t.Skip("Trust Wallet Core is required to build the Bitcoin signing fixture")
	}
	raw, _, err := chain.signBitcoinWithTrustWallet(blockchain.WalletDetails{Address: from}, crypto.FromECDSA(key), to, 1000, false, []btcUTXO{input}, 2)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := hex.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	w := custodyFixture(t, chain, from, to, "bitcoin_unsigned_transaction.v1", wire)
	got, id, err := chain.signBitcoinWithCustody(t.Context(), w, to, 1000, false, []btcUTXO{input}, 2)
	if err != nil || got != raw || len(id) != 64 {
		t.Fatalf("bitcoin signing response changed: %v", err)
	}
	other := input
	other.Vout++
	tampered := bytes.Clone(wire)
	tampered[len(tampered)-5] ^= 1
	for _, invalid := range []struct {
		wire   []byte
		to     string
		amount int64
		input  btcUTXO
	}{
		{tampered, to, 1000, input}, {wire, from, 1000, input},
		{wire, to, 1001, input}, {wire, to, 1000, other},
	} {
		if _, err := verifyBitcoinCustodyTransaction(invalid.wire, from, invalid.to, invalid.amount, false, []btcUTXO{invalid.input}, 2); err == nil {
			t.Fatal("accepted mismatched Bitcoin custody response")
		}
	}
}

type custodySolanaRPC struct {
	rpc.JSONRPCClient
	wire []byte
	sig  solana.Signature
}

func (r custodySolanaRPC) CallForInto(_ context.Context, out any, method string, params []any) error {
	switch method {
	case "getFeeForMessage":
		return json.Unmarshal([]byte(`{"value":5000}`), out)
	case "getBalance":
		return json.Unmarshal([]byte(`{"value":10000}`), out)
	case "sendTransaction":
		if params[0] != base64.StdEncoding.EncodeToString(r.wire) {
			return fmt.Errorf("signed Solana transaction changed before broadcast")
		}
		*out.(*solana.Signature) = r.sig
		return nil
	}
	return fmt.Errorf("unexpected Solana method %s", method)
}

func TestCustodySolanaNative(t *testing.T) {
	chain := NewSolanaChain()
	payer := solana.NewWallet()
	from, to := payer.PublicKey(), solana.PublicKey{2}
	tx, err := solana.NewTransaction([]solana.Instruction{system.NewTransferInstruction(1000, from, to).Build()}, solana.Hash{}, solana.TransactionPayer(from))
	if err != nil {
		t.Fatal(err)
	}
	signed := *tx
	if _, err := signed.Sign(func(solana.PublicKey) *solana.PrivateKey { return &payer.PrivateKey }); err != nil {
		t.Fatal(err)
	}
	wire, err := signed.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprintf("valid=%t", valid), func(t *testing.T) {
			payload := bytes.Clone(wire)
			if !valid {
				payload[1] ^= 1
			}
			w := custodyFixture(t, chain, from.String(), to.String(), "solana_unsigned_transaction.v1", payload)
			client := rpc.NewWithCustomRPCClient(custodySolanaRPC{wire: payload, sig: signed.Signatures[0]})
			sig, err := chain.signAndSendSolanaTransaction(t.Context(), client, tx, w, from, "transfer.native", "1000", to.String(), solana.PublicKey{}, nil)
			if valid && (err != nil || sig != signed.Signatures[0]) {
				t.Fatalf("signed Solana transaction mismatch: %v", err)
			}
			if !valid && (err == nil || !strings.Contains(err.Error(), "invalid signatures")) {
				t.Fatal("invalid signature not rejected before broadcast")
			}
		})
	}
}
