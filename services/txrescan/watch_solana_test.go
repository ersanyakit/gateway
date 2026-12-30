package txrescan

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"core/asset"
	"core/blockchain/chains"
	"core/constants"
	"core/models"

	"github.com/gagliardetto/solana-go"
)

// Handle every endpoint in memory, including any configured provider failover.
type solanaWatchRPC func(string, []any) any

func (rpc solanaWatchRPC) RoundTrip(req *http.Request) (*http.Response, error) {
	var call struct {
		ID     json.RawMessage
		Method string
		Params []any
	}
	if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": rpc(call.Method, call.Params)})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func solanaCandidate(i byte) map[string]any {
	return map[string]any{
		"signature": solana.Signature{i}.String(), "slot": int(i) + 100,
		"blockTime": 1000 + int(i), "confirmationStatus": "finalized", "err": nil,
	}
}

func TestWatchSolanaNativeOnlyReturnsFinalizedSessionSignatures(t *testing.T) {
	expires := time.Unix(1010, 0)
	p := models.PaymentSession{DepositAddress: solana.PublicKey{1}.String(), CreatedAt: time.Unix(1001, 0), ExpiresAt: &expires}
	rpc := solanaWatchRPC(func(method string, params []any) any {
		if method != "getSignaturesForAddress" || len(params) != 2 || params[0] != p.DepositAddress {
			t.Fatalf("unexpected RPC %s %v", method, params)
		}
		cfg := params[1].(map[string]any)
		if cfg["commitment"] != "finalized" || cfg["limit"] != float64(10) {
			t.Fatalf("bad signature lookup options: %v", cfg)
		}
		rows := make([]map[string]any, 10)
		for i := range rows {
			rows[i] = solanaCandidate(byte(10 - i))
		}
		rows[1]["blockTime"] = nil
		rows[2]["blockTime"] = 1000
		rows[3]["blockTime"] = 1011
		rows[4]["err"] = "failed"
		delete(rows[5], "err")
		rows[6]["confirmationStatus"] = "confirmed"
		rows[7]["signature"] = "invalid"
		rows[8]["slot"] = 0
		return rows
	})
	s := &Service{client: &http.Client{Transport: rpc}}
	got, err := s.watchSolana(t.Context(), chains.NewSolanaChain(), p)
	if err != nil || !slices.Equal(got, []string{solana.Signature{10}.String(), solana.Signature{1}.String()}) {
		t.Fatalf("unexpected candidates %v, err=%v", got, err)
	}
	p.LinkType = models.PaymentLinkTypeDonation
	got, err = s.watchSolana(t.Context(), chains.NewSolanaChain(), p)
	if err != nil || !slices.Equal(got, []string{solana.Signature{10}.String(), solana.Signature{7}.String(), solana.Signature{1}.String()}) {
		t.Fatalf("donation should ignore expiry but respect creation time: %v, err=%v", got, err)
	}
}

func TestWatchSolanaTokenLimitsLookupsToSelectedOwnerAndMint(t *testing.T) {
	owner, mint := solana.PublicKey{1}.String(), solana.PublicKey{2}.String()
	first, second := solana.PublicKey{3}.String(), solana.PublicKey{4}.String()
	p := models.PaymentSession{DepositAddress: owner, SelectedToken: &mint, CreatedAt: time.Unix(1000, 0)}
	account := func(key, program, address, token string) map[string]any {
		return map[string]any{"pubkey": key, "account": map[string]any{
			"owner": program, "data": map[string]any{"parsed": map[string]any{
				"type": "account", "info": map[string]string{"owner": address, "mint": token},
			}},
		}}
	}
	var lookups []string
	rpc := solanaWatchRPC(func(method string, params []any) any {
		switch method {
		case "getTokenAccountsByOwner":
			if len(params) != 3 || params[0] != owner || params[1].(map[string]any)["mint"] != mint {
				t.Fatalf("incorrect SPL filter %v", params)
			}
			return map[string]any{"value": []any{
				account(first, solanaTokenProgram, owner, mint),
				account(first, solanaTokenProgram, owner, mint),
				account(owner, solanaTokenProgram, second, mint),
				account(mint, solanaTokenProgram, owner, first),
				account(second, solanaToken2022, owner, mint),
			}}
		case "getSignaturesForAddress":
			address := params[0].(string)
			lookups = append(lookups, address)
			if address == second {
				return []any{solanaCandidate(12), solanaCandidate(11), solanaCandidate(10)}
			}
			var rows []any
			for i := byte(10); i > 0; i-- {
				rows = append(rows, solanaCandidate(i))
			}
			return rows
		default:
			t.Fatalf("unexpected RPC %s", method)
			return nil
		}
	})
	s := &Service{client: &http.Client{Transport: rpc}}
	got, err := s.watchSolana(t.Context(), chains.NewSolanaChain(), p)
	if err != nil || len(got) != 10 || !slices.Equal(lookups, []string{first, second}) {
		t.Fatalf("unexpected lookups %v, signatures %v, err=%v", lookups, got, err)
	}
	for i, hash := range got {
		if hash != (solana.Signature{byte(12 - i)}).String() {
			t.Fatalf("signature %d out of order or duplicated: %s", i, hash)
		}
	}
}

func TestWatchSolanaNoTokenAccountsDoesNotFallBackToNative(t *testing.T) {
	owner, mint := solana.PublicKey{1}.String(), solana.PublicKey{2}.String()
	p := models.PaymentSession{DepositAddress: owner, SelectedToken: &mint, CreatedAt: time.Unix(1000, 0)}
	calls := 0
	rpc := solanaWatchRPC(func(method string, params []any) any {
		calls++
		if method != "getTokenAccountsByOwner" {
			t.Fatalf("unexpected method %s", method)
		}
		return map[string]any{"value": []any{}}
	})
	s := &Service{client: &http.Client{Transport: rpc}}
	chain := chains.NewSolanaChain()
	if got, err := s.watchSolana(t.Context(), chain, p); err != nil || len(got) != 0 || calls != 1 {
		t.Fatalf("empty token accounts returned %v, err=%v, calls=%d", got, err, calls)
	}
	mint = "invalid"
	if _, err := s.watchSolana(t.Context(), chain, p); err == nil || calls != 1 {
		t.Fatalf("invalid mint: err=%v, calls=%d", err, calls)
	}
	p.DepositAddress, p.SelectedToken = "", nil
	if _, err := s.watchSolana(t.Context(), chain, p); err == nil || calls != 1 {
		t.Fatalf("empty address: err=%v, calls=%d", err, calls)
	}
	p.DepositAddress, p.CreatedAt = owner, time.Time{}
	if _, err := s.watchSolana(t.Context(), chain, p); err == nil || calls != 1 {
		t.Fatalf("missing checkout start: err=%v, calls=%d", err, calls)
	}
}

func TestSolanaV1VerificationUsesParsedTransfers(t *testing.T) {
	fixture, err := os.ReadFile("testdata/solana_transaction_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	const signature = "test-v1-signature"
	rpc := solanaWatchRPC(func(method string, params []any) any {
		config := params[1].(map[string]any)
		if config["commitment"] != "finalized" || config["maxSupportedTransactionVersion"] != float64(1) {
			t.Fatalf("%s did not request finalized v1 transactions: %v", method, config)
		}
		switch method {
		case "getTransaction":
			if params[0] != signature || config["encoding"] != "jsonParsed" {
				t.Fatalf("unexpected transaction request %v", params)
			}
			return json.RawMessage(fixture)
		case "getBlock":
			if params[0] != float64(487562116) || config["transactionDetails"] != "signatures" {
				t.Fatalf("unexpected canonical slot check %v", params)
			}
			return map[string]any{"blockhash": "test-block", "signatures": []string{signature}}
		default:
			t.Fatalf("unexpected RPC %s", method)
			return nil
		}
	})
	registry := asset.NewRegistry()
	registry.Register(asset.NewSOL(constants.Solana))
	registry.Register(asset.NewSPL(constants.Solana, "test-mint", "TEST", "Test", 6))
	s := &Service{Registry: registry, client: &http.Client{Transport: rpc}}
	chain := chains.NewSolanaChain()
	events, err := s.scanSolana(t.Context(), chain, signature)
	if err != nil || len(events) != 2 {
		t.Fatalf("expected SOL and SPL events, got %+v, err=%v", events, err)
	}
	for i, want := range []struct{ index, amount string }{{"balance:1", "42"}, {"ix:1", "75"}} {
		tx := events[i].Tx
		if tx == nil || txRescanPtrString(tx.Hash) != signature || txRescanPtrString(tx.LogIndex) != want.index ||
			txRescanPtrString(tx.BlockHash) != "test-block" || txRescanPtrString(tx.Amount) != want.amount ||
			txRescanPtrString(tx.From) != "sender" || txRescanPtrString(tx.To) != "recipient" {
			t.Fatalf("unexpected v1 event: %+v", events[i])
		}
	}
	fixture = []byte(`{"version":2}`)
	if events, err := s.scanSolana(t.Context(), chain, signature); !errors.Is(err, ErrIncompleteProviderResponse) || len(events) != 0 {
		t.Fatalf("unknown version returned events=%v err=%v", events, err)
	}
}

func TestSolanaTransactionVersion(t *testing.T) {
	for raw, valid := range map[string]bool{`"legacy"`: true, "0": true, "1": true, "2": false, "-1": false, `"1"`: false, "null": false} {
		var version solanaTransactionVersion
		if err := json.Unmarshal([]byte(raw), &version); (err == nil) != valid {
			t.Fatalf("version %s: valid=%v err=%v", raw, valid, err)
		}
	}
}
