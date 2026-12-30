package txrescan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"core/blockchain"
	"core/blockchain/addrutil"
	"core/blockchain/chains"
	"core/models"
)

// Serve even production-shaped URLs in memory. No configured RPC can be reached.
type addressWatchServer func(http.ResponseWriter, *http.Request)

func (serve addressWatchServer) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	serve(w, r)
	return w.Result(), nil
}

type indexedChain struct {
	blockchain.Chain
	base string
}

func (c indexedChain) RPCs() []string { return []string{c.base} }

func TestWatchBitcoinOnlyRecentIncomingOutputs(t *testing.T) {
	address, err := addrutil.EncodeSegWitAddress("bc", 1, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Unix(200, 0)
	p := models.PaymentSession{DepositAddress: address, CreatedAt: time.Unix(100, 0), ExpiresAt: &expires}
	chain := indexedChain{chains.NewBitcoinChain(), "https://index.test/api"}
	t.Setenv(fmt.Sprintf("CHAIN_%d_WATCH_INDEX_URL", chain.ChainID()), "")
	hash := func(i int) string { return fmt.Sprintf("%064x", i) }
	row := func(id string, at int, from, to string, value int, confirmed bool) any {
		return map[string]any{
			"txid": id, "status": map[string]any{"confirmed": confirmed, "block_time": at},
			"vin":  []any{map[string]any{"prevout": map[string]string{"scriptpubkey_address": from}}},
			"vout": []any{map[string]any{"scriptpubkey_address": to, "value": value}},
		}
	}
	rows := []any{
		row(hash(1), 99, "payer", address, 10, true),
		row(hash(2), 201, "payer", address, 10, true),
		row(hash(3), 150, "payer", address, 10, false),
		row(hash(4), 150, address, address, 10, true),
		row(hash(5), 150, "payer", "another", 10, true),
		row(hash(6), 150, "payer", address, 0, true),
		row(strings.Repeat("z", 64), 150, "payer", address, 10, true),
		row(strings.ToUpper(hash(10)), 100, "payer", address, 10, true),
	}
	var want []string
	for i := 10; i < 22; i++ {
		rows = append(rows, row(hash(i), 200, "payer", address, 1, true))
		want = append(want, hash(i))
	}
	calls := 0
	server := addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.String() != chain.base+"/address/"+address+"/txs" {
			t.Fatalf("unexpected request: %v", r.URL)
		}
		if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Fatal("address query must be bounded")
		}
		_ = json.NewEncoder(w).Encode(rows)
	})
	s := &Service{client: &http.Client{Transport: server}}
	got, err := s.watchBitcoin(t.Context(), chain, p)
	if err != nil || calls != 1 || !slices.Equal(got, want[:10]) {
		t.Fatalf("calls=%d candidates=%v err=%v", calls, got, err)
	}
	p.LinkType = models.PaymentLinkTypeDonation
	got, err = s.watchBitcoin(t.Context(), chain, p)
	if err != nil || calls != 2 || !slices.Equal(got, append([]string{hash(2)}, want[:9]...)) {
		t.Fatalf("donation candidates=%v err=%v", got, err)
	}
}

func TestWatchTronOnlySelectedAccountAndAsset(t *testing.T) {
	const addressHex = "410000000000000000000000000000000000000001"
	const senderHex = "410000000000000000000000000000000000000002"
	address := tronHexToBase58(addressHex)
	sender := tronHexToBase58(senderHex)
	token := tronHexToBase58("410000000000000000000000000000000000000003")
	for _, key := range []string{"TRON_HTTP_ENDPOINTS", "TRON_HTTP_ENDPOINT", "TRON_TESTNET_HTTP_ENDPOINTS", "TRON_TESTNET_HTTP_ENDPOINT"} {
		t.Setenv(key, "")
	}
	t.Setenv("TRON_PRO_API_KEY", "fake-key")
	for _, chain := range []indexedChain{
		{chains.NewTronChain(), "https://api.trongrid.io/jsonrpc"},
		{chains.NewTronTestnetChain(), "https://nile.trongrid.io/jsonrpc"},
	} {
		t.Setenv(fmt.Sprintf("CHAIN_%d_WATCH_INDEX_URL", chain.ChainID()), "")
		for _, asset := range []string{"TRX", "TRC20"} {
			t.Run(chain.Name()+"/"+asset, func(t *testing.T) {
				expires := time.UnixMilli(200123)
				p := models.PaymentSession{DepositAddress: address, CreatedAt: time.UnixMilli(100123), ExpiresAt: &expires}
				path := "/v1/accounts/" + address + "/transactions"
				if asset == "TRC20" {
					path += "/trc20"
					p.SelectedToken = &token
				}
				id := strings.Repeat("a", 64)
				calls := 0
				server := addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
					calls++
					query := r.URL.Query()
					maxTime := "200123"
					if p.LinkType == models.PaymentLinkTypeDonation {
						maxTime = ""
					}
					if r.Method != http.MethodGet || r.URL.Path != path || "https://"+r.URL.Host+"/jsonrpc" != chain.base ||
						query.Get("limit") != "10" || query.Get("only_to") != "true" || query.Get("only_confirmed") != "true" ||
						query.Get("min_timestamp") != "100123" || query.Get("max_timestamp") != maxTime ||
						query.Get("contract_address") != txRescanPtrString(p.SelectedToken) || r.Header.Get("TRON-PRO-API-KEY") != "fake-key" {
						t.Fatalf("unexpected request: %v", r.URL)
					}
					var rows []any
					for i, change := range []string{"old", "expired", "wrong recipient", "self", "zero", "wrong asset", "failed", "valid", "valid"} {
						txID := fmt.Sprintf("%064x", i+1)
						at, from, to, amount := 100123, senderHex, addressHex, 42
						kind, result, contract := "TransferContract", "SUCCESS", token
						switch change {
						case "old":
							at--
						case "expired":
							at = 200124
						case "wrong recipient":
							to = senderHex
						case "self":
							from = addressHex
						case "zero":
							amount = 0
						case "wrong asset":
							kind, contract = "TransferAssetContract", sender
						case "failed":
							result = "OUT_OF_ENERGY"
						case "valid":
							txID = id
						}
						row := map[string]any{"block_timestamp": at}
						if asset == "TRC20" {
							row["transaction_id"], row["type"], row["value"] = txID, "Transfer", fmt.Sprint(amount)
							row["token_info"] = map[string]string{"address": contract}
							row["from"], row["to"] = tronHexToBase58(from), tronHexToBase58(to)
							if change == "failed" {
								row["type"] = "Approval"
							}
						} else {
							value := map[string]any{"amount": amount, "owner_address": from, "to_address": to}
							entry := map[string]any{"type": kind, "parameter": map[string]any{"value": value}}
							row["txID"] = txID
							row["ret"] = []any{map[string]string{"contractRet": result}}
							row["raw_data"] = map[string]any{"contract": []any{entry}}
						}
						rows = append(rows, row)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": rows})
				})
				s := &Service{client: &http.Client{Transport: server}}
				got, err := s.watchTron(t.Context(), chain, p)
				if err != nil || calls != 1 || !slices.Equal(got, []string{id}) {
					t.Fatalf("calls=%d candidates=%v err=%v", calls, got, err)
				}
				p.LinkType = models.PaymentLinkTypeDonation
				got, err = s.watchTron(t.Context(), chain, p)
				if err != nil || calls != 2 || !slices.Equal(got, []string{fmt.Sprintf("%064x", 2), id}) {
					t.Fatalf("donation candidates=%v err=%v", got, err)
				}
			})
		}
	}
}

func TestWatchAddressRejectsUnsafeInputsAndRedirects(t *testing.T) {
	btc := indexedChain{chains.NewBitcoinChain(), "https://index.test"}
	tron := indexedChain{chains.NewTronChain(), "https://api.trongrid.io/jsonrpc"}
	t.Setenv(fmt.Sprintf("CHAIN_%d_WATCH_INDEX_URL", btc.ChainID()), "https://private.test/")
	calls := 0
	server := addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Host != "private.test" {
			t.Fatalf("unexpected provider fallback: %v", r.URL)
		}
		http.Redirect(w, r, "https://other.test/blocks", http.StatusFound)
	})
	s := &Service{client: &http.Client{Transport: server}}
	bad := "../blocks?limit=9999"
	p := models.PaymentSession{DepositAddress: bad, CreatedAt: time.Unix(1, 0)}
	if _, err := s.watchBitcoin(t.Context(), btc, p); err == nil {
		t.Fatal("accepted malformed Bitcoin address")
	}
	if _, err := s.watchTron(t.Context(), tron, p); err == nil {
		t.Fatal("accepted malformed TRON address")
	}
	p.DepositAddress = addrutil.Base58CheckEncode(0x41, bytes.Repeat([]byte{2}, 20))
	p.SelectedToken = &bad
	if _, err := s.watchTron(t.Context(), tron, p); err == nil {
		t.Fatal("accepted malformed TRC20 token")
	}
	p.DepositAddress = addrutil.Base58CheckEncode(0, bytes.Repeat([]byte{2}, 20))
	p.SelectedToken = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.watchBitcoin(ctx, btc, p); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("invalid or canceled request used provider: calls=%d err=%v", calls, err)
	}
	if _, err := s.watchBitcoin(t.Context(), btc, p); !errors.Is(err, ErrIncompleteProviderResponse) || calls != 1 {
		t.Fatalf("unexpected redirect handling: calls=%d err=%v", calls, err)
	}
}
