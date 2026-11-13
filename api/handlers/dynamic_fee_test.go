package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"core/asset"
	"core/blockchain/chains"
	"core/constants"
)

func TestAdminRecoverDeductsLiveFeeForActualAddresses(t *testing.T) {
	for _, price := range []int{2, 4} {
		t.Run(fmt.Sprint(price), func(t *testing.T) {
			t.Setenv("ETHEREUM_RPC_URLS", "")
			t.Setenv("CHAIN_1_RPC_URLS", "")
			t.Setenv("EVM_MAX_GAS_PRICE_WEI", "")
			estimates := 0
			from, to := "0x1111111111111111111111111111111111111111", "0x2222222222222222222222222222222222222222"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     json.RawMessage   `json:"id"`
					Method string            `json:"method"`
					Params []json.RawMessage `json:"params"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				result := "0x1"
				switch request.Method {
				case "eth_chainId":
				case "eth_gasPrice":
					result = fmt.Sprintf("0x%x", price)
				case "eth_estimateGas":
					estimates++
					var call struct{ From, To string }
					json.Unmarshal(request.Params[0], &call)
					if call.From != from || call.To != to {
						t.Errorf("estimated wrong transfer: %+v", call)
					}
					result = "0xc350"
				default:
					t.Errorf("unexpected RPC method %s", request.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%q}`, request.ID, result)
			}))
			defer server.Close()
			chain := chains.NewEthereumChain()
			chain.RPCHttp = []string{server.URL}
			net, fee, err := adminRecoverNetAmountRaw(context.Background(), chain, asset.NewEVMNative(constants.Ethereum, "ETH", "Ethereum", 18), "18500000", from, to)
			wantFee := 50000 * price
			if err != nil || fee != fmt.Sprint(wantFee) || net != fmt.Sprint(18500000-wantFee) || estimates == 0 {
				t.Fatalf("net=%s fee=%s estimates=%d err=%v", net, fee, estimates, err)
			}
		})
	}
}
