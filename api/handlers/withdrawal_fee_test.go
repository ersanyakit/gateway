package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	configuration "core/application/configuration"
	"core/blockchain"
	"core/constants"
)

// Override RPCs rather than changing a provider list that might be merged
// with environment settings. The fee calculator sees only the loopback node.
type withdrawalFeeChain struct {
	blockchain.Chain
	endpoint string
}

func (c withdrawalFeeChain) RPCs() []string { return []string{c.endpoint} }

func TestWithdrawalRecoveryFeesForRegisteredChains(t *testing.T) {
	t.Setenv("EVM_MAX_GAS_PRICE_WEI", "")
	t.Setenv("BITCOIN_MIN_FEE_RATE_SAT_PER_VBYTE", "1")
	t.Setenv("BITCOIN_MAX_FEE_RATE_SAT_PER_VBYTE", "10")
	t.Setenv("TRON_PRO_API_KEY", "")
	factory, registry := configuration.NewChainFactory(), configuration.NewAssetRegistry()
	for _, id := range constants.AllChainIDs() {
		t.Run(constants.ChainName(id), func(t *testing.T) {
			chain, err := factory.GetChainByID(id)
			if err != nil {
				t.Fatal(err)
			}
			native, ok := registry.GetNative(id)
			if !ok {
				t.Fatal("missing native asset")
			}
			from, to := withdrawalTestAddresses(id)
			const gross = 20_000_000
			fee := 50_000 * 2 // gas limit and gas price
			switch id {
			case constants.Base, constants.Unichain:
				fee += 2 * 100 // L1 posting and operator fees
			case constants.Bitcoin:
				fee = (11 + 68 + 2*43) * 3 // one confirmed input, two outputs, rounded fee rate
			case constants.Solana:
				fee = 5_000
			case constants.TRON, constants.TRONTestnet:
				fee = 1_000_000 + 100_000 // new recipient activation and bandwidth
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/fee-estimates":
					fmt.Fprint(w, `{"2":2.1}`)
				case "/address/" + from + "/utxo":
					fmt.Fprint(w, `[{"value":20000000,"status":{"confirmed":true}},{"value":1000000,"status":{"confirmed":false}}]`)
				case "/wallet/getnowblock":
					fmt.Fprintf(w, `{"blockID":%q,"block_header":{"raw_data":{"number":42}}}`, strings.Repeat("ab", 32))
				case "/wallet/getaccountresource", "/wallet/getaccount":
					fmt.Fprint(w, `{}`)
				case "/wallet/getchainparameters":
					fmt.Fprint(w, `{"chainParameter":[{"key":"getTransactionFee","value":1000},{"key":"getEnergyFee","value":100},
						{"key":"getCreateNewAccountBandwidthRate","value":1},{"key":"getCreateAccountFee","value":100000},
						{"key":"getCreateNewAccountFeeInSystemContract","value":1000000}]}`)
				case "/":
					var call struct {
						ID     json.RawMessage
						Method string
					}
					if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
						t.Error(err)
						return
					}
					var result string
					switch call.Method {
					case "eth_chainId":
						result = fmt.Sprintf(`"0x%x"`, id)
					case "eth_gasPrice":
						result = `"0x2"`
					case "eth_estimateGas":
						result = `"0xc350"`
					case "eth_call":
						result = fmt.Sprintf(`"0x%064x"`, 100)
					case "getLatestBlockhash":
						result = `{"context":{"slot":1},"value":{"blockhash":"11111111111111111111111111111111","lastValidBlockHeight":100}}`
					case "getFeeForMessage":
						result = `{"context":{"slot":1},"value":5000}`
					default:
						t.Errorf("unexpected RPC call: %s", call.Method)
						return
					}
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, call.ID, result)
				default:
					t.Errorf("unexpected RPC path: %s", r.URL.Path)
				}
			}))
			defer server.Close()
			node := withdrawalFeeChain{chain, server.URL}
			net, quoted, err := adminRecoverNetAmountRaw(t.Context(), node, native, fmt.Sprint(gross), from, to)
			if err != nil || net != fmt.Sprint(gross-fee) || quoted != fmt.Sprint(fee) {
				t.Fatalf("net=%s fee=%s want %d and %d, err=%v", net, quoted, gross-fee, fee, err)
			}
			if _, _, err := adminRecoverNetAmountRaw(t.Context(), node, native, fmt.Sprint(fee), from, to); err == nil {
				t.Fatal("recovery accepted when fees consume the entire amount")
			}
			for _, token := range registry.ListByChain(id) {
				if token.IsNative() {
					continue
				}
				net, quoted, err := adminRecoverNetAmountRaw(t.Context(), node, token, "42", from, to)
				if err != nil || net != "42" || quoted != "0" {
					t.Fatalf("native fee was deducted from %s: net=%s fee=%s err=%v", token.GetSymbol(), net, quoted, err)
				}
			}
		})
	}
}
