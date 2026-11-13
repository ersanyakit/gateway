package chains

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"core/constants"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethclient"
	solana "github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
)

func TestBitcoinNetworkFeeUsesNodeAndRejectsUnavailableQuotes(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int64
	}{{`{"2":2.1}`, 3}, {`{"2":19.9}`, 20}, {`{}`, 0}, {`{"2":-1}`, 0}, {`{"2":10001}`, 0}} {
		t.Run(tc.body, func(t *testing.T) {
			t.Setenv("BITCOIN_MIN_FEE_RATE_SAT_PER_VBYTE", "1")
			t.Setenv("BITCOIN_MAX_FEE_RATE_SAT_PER_VBYTE", "10000")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/fee-estimates" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			rate, err := btcNetworkFeeRate(context.Background(), []string{server.URL})
			if tc.want == 0 {
				if err == nil {
					t.Fatal("invalid quote accepted")
				}
				return
			}
			if err != nil || rate != tc.want {
				t.Fatalf("rate=%d err=%v", rate, err)
			}
		})
	}
}

func TestSolanaMessageFeeUsesRPCAndRejectsExpiredBlockhash(t *testing.T) {
	for _, quote := range []string{"12345", "null"} {
		t.Run(quote, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
					Params []any           `json:"params"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				if request.Method != "getFeeForMessage" || len(request.Params) == 0 {
					t.Error("message fee was not queried")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"context":{"slot":1},"value":%s}}`, request.ID, quote)
			}))
			defer server.Close()
			from, to := solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()
			tx, err := solana.NewTransaction([]solana.Instruction{system.NewTransferInstruction(100, from, to).Build()}, solana.Hash{}, solana.TransactionPayer(from))
			if err != nil {
				t.Fatal(err)
			}
			fee, err := solanaMessageFee(context.Background(), rpc.New(server.URL), tx)
			if quote == "null" {
				if err == nil {
					t.Fatal("missing quote accepted")
				}
				return
			}
			if err != nil || fee != 12345 {
				t.Fatalf("fee=%d err=%v", fee, err)
			}
		})
	}
}

func TestEVMSweepSubtractsEstimatedContractGasAndRollupFees(t *testing.T) {
	for _, chain := range []constants.ChainID{constants.Ethereum, constants.Base, constants.Unichain} {
		t.Run(fmt.Sprint(chain), func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     json.RawMessage   `json:"id"`
					Method string            `json:"method"`
					Params []json.RawMessage `json:"params"`
				}
				json.NewDecoder(r.Body).Decode(&request)
				result := "0xc350" // 50000 gas, above the old 21000 constant.
				if request.Method == "eth_call" {
					calls++
					result = "0x" + strings.Repeat("0", 62) + "64"
				} else if request.Method != "eth_estimateGas" {
					t.Errorf("unexpected method %s", request.Method)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%q}`, request.ID, result)
			}))
			defer server.Close()
			client, err := ethclient.Dial(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			amount, limit, err := evmSweepAmount(context.Background(), client, common.Address{1}, common.Address{2}, big.NewInt(1000000), big.NewInt(2), chain)
			want := int64(900000)
			if chain != constants.Ethereum {
				want -= 200
				if calls == 0 {
					t.Fatal("rollup fee oracle not queried")
				}
			}
			if err != nil || limit != 50000 || amount.Int64() != want {
				t.Fatalf("amount=%v gas=%d err=%v", amount, limit, err)
			}
		})
	}
}

func TestTronEnergyBudgetUsesSimulationAndChainPrice(t *testing.T) {
	t.Setenv("TRON_TRC20_FEE_LIMIT_SUN", "50000000")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/wallet/estimateenergy":
			fmt.Fprint(w, `{"result":{"result":true},"energy_required":10000}`)
		case "/wallet/getchainparameters":
			fmt.Fprint(w, `{"chainParameter":[{"key":"getTransactionFee","value":1000},{"key":"getEnergyFee","value":280}]}`)
		default:
			t.Errorf("unexpected query %s", r.URL.Path)
		}
	}))
	defer server.Close()
	budget, err := tronEnergyBudget(context.Background(), []string{server.URL}, tronTestAddress, tronTestUSDTContract, tronTestAddress, big.NewInt(123))
	if err != nil || budget != 3360000 {
		t.Fatalf("budget=%d err=%v", budget, err)
	}
	t.Setenv("TRON_TRC20_FEE_LIMIT_SUN", "3000000")
	if _, err := tronEnergyBudget(context.Background(), []string{server.URL}, tronTestAddress, tronTestUSDTContract, tronTestAddress, big.NewInt(123)); err == nil {
		t.Fatal("fee cap ignored")
	}
}
