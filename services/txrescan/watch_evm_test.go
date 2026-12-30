package txrescan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	configurations "core/application/configuration"
	"core/blockchain/chains"
	"core/constants"
	"core/models"
)

const evmWatchAddress = "0x1111111111111111111111111111111111111111"
const evmWatchToken = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const evmWatchTopic = "0x0000000000000000000000001111111111111111111111111111111111111111"

func evmWatchHash(id int) string { return fmt.Sprintf("0x%064x", id) }

func TestWatchEVMNativeIndexesOnlySelectedWallet(t *testing.T) {
	factory := configurations.NewChainFactory()
	for _, id := range []constants.ChainID{constants.Ethereum, constants.Avalanche, constants.Binance, constants.Base, constants.Arbitrum, constants.Unichain, constants.Chiliz, constants.ChilizSpicy} {
		t.Run(constants.ChainName(id), func(t *testing.T) {
			chain, err := factory.GetChainByID(id)
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv(fmt.Sprintf("CHAIN_%d_WATCH_INDEX_URL", id), "")
			end := time.Unix(200, 0)
			p := models.PaymentSession{SelectedChainID: &id, DepositAddress: evmWatchAddress, CreatedAt: time.Unix(100, 0), ExpiresAt: &end, CheckoutIP: "192.0.2.1"}
			requests := 0
			serve := addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if strings.Contains(r.URL.String(), p.CheckoutIP) || r.Header.Get("X-Forwarded-For") != "" {
					t.Fatal("checkout identity leaked")
				}
				if id == constants.Chiliz || id == constants.ChilizSpicy {
					q := r.URL.Query()
					if r.Method != "GET" || r.URL.Path != "/api" || q.Get("action") != "txlist" || q.Get("address") != p.DepositAddress || q.Get("offset") != "10" || q.Get("sort") != "desc" {
						t.Fatalf("unexpected address query: %s", r.URL)
					}
					row := func(i, ts int, to, failed, value string) any {
						return map[string]string{"hash": evmWatchHash(i), "timeStamp": fmt.Sprint(ts), "to": to, "isError": failed, "value": value}
					}
					json.NewEncoder(w).Encode(map[string]any{"status": "1", "result": []any{
						row(1, 201, p.DepositAddress, "0", "4"), row(2, 200, evmWatchToken, "0", "4"),
						row(3, 190, p.DepositAddress, "1", "4"), row(4, 180, p.DepositAddress, "0", "0"),
						row(5, 110, p.DepositAddress, "0", "2"), row(6, 99, p.DepositAddress, "0", "1"),
					}})
					return
				}
				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/head") {
					fmt.Fprint(w, `{"number":12000}`)
					return
				}
				var query struct {
					FromBlock, ToBlock int
					Transactions       []struct{ To []string }
					Logs               []any
				}
				if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/stream") || json.NewDecoder(r.Body).Decode(&query) != nil ||
					query.FromBlock < 2001 || query.ToBlock != 12000 || len(query.Transactions) != 1 ||
					!slices.Equal(query.Transactions[0].To, []string{p.DepositAddress}) || len(query.Logs) != 0 {
					t.Fatalf("unscoped query: %+v", query)
				}
				row := func(block, ts, status, hash int, to, value string) {
					fmt.Fprintf(w, `{"header":{"number":%d,"timestamp":%d},"transactions":[{"hash":%q,"to":%q,"value":%q,"status":%d}]}`+"\n",
						block, ts, evmWatchHash(hash), to, value, status)
				}
				row(11995, 99, 1, 1, p.DepositAddress, "0x1")
				row(11996, 100, 1, 2, evmWatchToken, "0x1")
				row(11997, 110, 0, 3, p.DepositAddress, "0x1")
				row(11998, 111, 1, 4, p.DepositAddress, "0x0")
				row(11999, 112, 1, 5, p.DepositAddress, "0x2")
				row(12000, 201, 1, 6, p.DepositAddress, "0x1")
			})
			s := &Service{client: &http.Client{Transport: serve}}
			hashes, err := s.watchEVM(t.Context(), chain, p)
			if err != nil || !slices.Equal(hashes, []string{evmWatchHash(5)}) || requests > 2 {
				t.Fatalf("hashes %v, requests %d, err %v", hashes, requests, err)
			}
		})
	}
}

func TestWatchEVMLogsOnlySelectedRecipientAndContract(t *testing.T) {
	t.Setenv("CHAIN_1_WATCH_RPC_URL", "https://rpc.test")
	token := evmWatchToken
	p := models.PaymentSession{DepositAddress: evmWatchAddress, SelectedToken: &token, CreatedAt: time.Unix(100, 0)}
	calls := 0
	serve := addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Method string
			Params []struct {
				FromBlock, ToBlock, Address string
				Topics                      []any
			}
		}
		if r.URL.Host != "rpc.test" || json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Fatalf("unexpected RPC: %s", r.URL)
		}
		if request.Method == "eth_blockNumber" {
			fmt.Fprint(w, `{"id":1,"jsonrpc":"2.0","result":"0x4e20"}`)
			return
		}
		if request.Method != "eth_getLogs" || len(request.Params) != 1 {
			t.Fatalf("unexpected RPC method: %s", request.Method)
		}
		filter := request.Params[0]
		if filter.FromBlock != "0x2711" || filter.ToBlock != "0x4e20" || filter.Address != token || !slices.Equal(filter.Topics, []any{erc20TransferTopic, nil, evmWatchTopic}) {
			t.Fatalf("incorrect log filter: %+v", filter)
		}
		log := func(i int) map[string]any {
			return map[string]any{"address": token, "topics": []string{erc20TransferTopic, evmWatchHash(1), evmWatchTopic}, "data": evmWatchHash(2),
				"transactionHash": evmWatchHash(i), "blockNumber": "0x4e20"}
		}
		var logs []map[string]any
		for i := 1; i <= 18; i++ {
			logs = append(logs, log(i))
		}
		logs[11]["removed"] = true
		logs[12]["address"] = evmWatchAddress
		logs[13]["topics"].([]string)[2] = evmWatchHash(14)
		logs[14]["blockTimestamp"] = "0x63"
		logs[15]["transactionHash"] = "broken"
		logs[16]["data"] = evmWatchHash(0)
		logs[17] = log(11)
		json.NewEncoder(w).Encode(map[string]any{"id": 1, "jsonrpc": "2.0", "result": logs})
	})
	s := &Service{client: &http.Client{Transport: serve}}
	hashes, err := s.watchEVM(t.Context(), chains.NewEthereumChain(), p)
	if err != nil || len(hashes) != 10 || calls != 2 {
		t.Fatalf("hashes %v, calls %d, err %v", hashes, calls, err)
	}
	for n, hash := range hashes {
		if hash != evmWatchHash(11-n) {
			t.Fatalf("unexpected candidate %s", hash)
		}
	}
}

func TestWatchEVMRejectsUnusableResponses(t *testing.T) {
	t.Setenv("CHAIN_1_WATCH_INDEX_URL", "https://index.test/secret")
	s := &Service{client: &http.Client{Transport: addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "index.test" || r.URL.Path != "/secret/head" {
			t.Fatalf("unexpected provider: %s", r.URL)
		}
		fmt.Fprint(w, `{"number":0}`)
	})}}
	chain := chains.NewEthereumChain()
	p := models.PaymentSession{DepositAddress: evmWatchAddress}
	if _, err := s.watchEVM(t.Context(), chain, p); !errors.Is(err, ErrIncompleteProviderResponse) {
		t.Fatalf("invalid index head: %v", err)
	}
	token := "invalid"
	p.SelectedToken = &token
	if _, err := s.watchEVM(t.Context(), chain, p); err == nil {
		t.Fatal("invalid token accepted")
	}
	p.SelectedToken = nil
	p.DepositAddress = ""
	if _, err := s.watchEVM(t.Context(), chain, p); err == nil {
		t.Fatal("empty recipient accepted")
	}
}

func TestWatchEVMTokenFallbackKeepsBothFilters(t *testing.T) {
	t.Setenv("CHAIN_1_WATCH_INDEX_URL", "")
	t.Setenv("CHAIN_1_WATCH_RPC_URL", "")
	token := evmWatchToken
	p := models.PaymentSession{DepositAddress: evmWatchAddress, SelectedToken: &token, CreatedAt: time.Unix(100, 0)}
	chain := indexedChain{chains.NewEthereumChain(), "https://rpc.test"}
	calls := 0
	s := &Service{client: &http.Client{Transport: addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			if r.URL.Host != "rpc.test" {
				t.Fatal("expected selected RPC first")
			}
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			if !strings.HasSuffix(r.URL.Path, "/head") {
				t.Fatal("expected index head")
			}
			fmt.Fprint(w, `{"number":20000}`)
		default:
			var query struct {
				FromBlock, ToBlock int
				Transactions       []any
				Logs               []struct{ Address, Topic0, Topic2 []string }
			}
			if !strings.HasSuffix(r.URL.Path, "/stream") || json.NewDecoder(r.Body).Decode(&query) != nil ||
				len(query.Transactions) != 0 || len(query.Logs) != 1 || query.ToBlock != 20000 ||
				!slices.Equal(query.Logs[0].Address, []string{token}) || !slices.Equal(query.Logs[0].Topic0, []string{erc20TransferTopic}) ||
				!slices.Equal(query.Logs[0].Topic2, []string{evmWatchTopic}) {
				t.Fatalf("missing token or recipient filter: %+v", query)
			}
			if calls == 3 {
				fmt.Fprint(w, `{"header":{"number":10001,"timestamp":98}}`)
				return
			}
			if query.FromBlock != 19905 {
				t.Fatalf("incomplete page must still check the tip: %+v", query)
			}
			fmt.Fprintf(w, `{"header":{"number":20000,"timestamp":110},"logs":[{"transactionHash":%q,"address":%q,"topics":[%q,%q,%q],"data":%q}]}`,
				evmWatchHash(1), token, erc20TransferTopic, evmWatchHash(2), evmWatchTopic, evmWatchHash(3))
		}
	})}}
	got, err := s.watchEVM(t.Context(), chain, p)
	if err != nil || !slices.Equal(got, []string{evmWatchHash(1)}) || calls != 4 {
		t.Fatalf("hashes %v, requests %d, err %v", got, calls, err)
	}
}

func TestWatchEVMPrivateEndpointNeverFollowsRedirectsOrLeaksSecrets(t *testing.T) {
	t.Setenv("CHAIN_1_WATCH_RPC_URL", "https://private.test/key")
	token := evmWatchToken
	p := models.PaymentSession{DepositAddress: evmWatchAddress, SelectedToken: &token}
	calls := 0
	s := &Service{client: &http.Client{Transport: addressWatchServer(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if _, ok := r.Context().Deadline(); !ok || r.URL.Host != "private.test" {
			t.Fatal("unexpected address lookup")
		}
		w.Header().Set("Location", "https://other.test/")
		w.WriteHeader(http.StatusTemporaryRedirect)
		fmt.Fprint(w, p.DepositAddress)
	})}}
	chain := chains.NewEthereumChain()
	if _, err := s.watchEVM(t.Context(), chain, p); err == nil || strings.Contains(err.Error(), "private.test") || strings.Contains(err.Error(), p.DepositAddress) {
		t.Fatalf("unsafe or missing error: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.watchEVM(ctx, chain, p); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled watch: %v, requests %d", err, calls)
	}
}
