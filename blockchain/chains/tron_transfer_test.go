package chains

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"core/blockchain"
)

const (
	tronTestAddress      = "TLa2f6VPqDgRE67v1736s7bJ8Ray5wYjU7"
	tronTestUSDTContract = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
)

func TestTronGetTRXBalanceFromRPCsFallsBack(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"code":-32000,"message":"down"}}`))
	}))
	defer bad.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"balance":42}`))
	}))
	defer good.Close()

	got, err := tronGetTRXBalanceFromRPCs(context.Background(), []string{" ", bad.URL, good.URL}, tronTestAddress)
	if err != nil {
		t.Fatal(err)
	}
	if got != 42 {
		t.Fatalf("balance = %d, want 42", got)
	}
}

func TestTronGetBlockRefRejectsMalformedBlockMetadata(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "negative block number", body: `{"blockID":"00000000000000000000000000000000","block_header":{"raw_data":{"number":-1}}}`, want: "must not be negative"},
		{name: "short block id", body: `{"blockID":"0011","block_header":{"raw_data":{"number":1}}}`, want: "too short"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()

			_, err := tronGetBlockRef(context.Background(), server.URL)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestTronGetTRXBalanceUsesFullNodeGetAccount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/wallet/getaccount" {
			t.Fatalf("path = %q, want /wallet/getaccount", r.URL.Path)
		}
		var payload struct {
			Address string `json:"address"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(payload.Address, "41") {
			t.Fatalf("address = %q, want tron hex address with 41 prefix", payload.Address)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"balance":18500000}`))
	}))
	defer server.Close()

	got, err := tronGetTRXBalance(context.Background(), server.URL+"/jsonrpc", tronTestAddress)
	if err != nil {
		t.Fatal(err)
	}
	if got != 18_500_000 {
		t.Fatalf("balance = %d, want 18500000", got)
	}
}

func TestTronGetTRXBalanceFromRPCsAnnotatesEndpoint(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`bad gateway`))
	}))
	defer bad.Close()

	_, err := tronGetTRXBalanceFromRPCs(context.Background(), []string{bad.URL}, tronTestAddress)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), bad.URL) {
		t.Fatalf("error %q does not include endpoint %q", err.Error(), bad.URL)
	}
}

func TestTronEstimateBandwidthFeeSUNUsesAvailableResources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wallet/getchainparameters" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"chainParameter":[{"key":"getTransactionFee","value":2000},{"key":"getEnergyFee","value":100}]}`))
			return
		}
		if r.URL.Path != "/wallet/getaccountresource" {
			t.Fatalf("path = %q, want /wallet/getaccountresource", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"freeNetLimit":80,"freeNetUsed":30,"NetLimit":100,"NetUsed":50}`))
	}))
	defer server.Close()

	fee, err := tronEstimateBandwidthFeeSUN(context.Background(), []string{server.URL}, tronTestAddress, strings.Repeat("ab", 180))
	if err != nil {
		t.Fatal(err)
	}
	if fee != 488_000 {
		t.Fatalf("fee = %d, want 488000", fee)
	}
}

func TestTronEstimateBandwidthFeeSUNReturnsZeroWhenBandwidthCoversTx(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/wallet/getchainparameters" {
			w.Write([]byte(`{"chainParameter":[{"key":"getTransactionFee","value":2000},{"key":"getEnergyFee","value":100}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"NetLimit":500,"NetUsed":0}`))
	}))
	defer server.Close()

	fee, err := tronEstimateBandwidthFeeSUN(context.Background(), []string{server.URL}, tronTestAddress, strings.Repeat("ab", 180))
	if err != nil {
		t.Fatal(err)
	}
	if fee != 0 {
		t.Fatalf("fee = %d, want 0", fee)
	}
}

func TestTronEstimateBandwidthFeeSUNDoesNotUseMainnetHTTPEnv(t *testing.T) {
	var mainnetHits int32
	mainnet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&mainnetHits, 1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer mainnet.Close()

	shasta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wallet/getchainparameters" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"chainParameter":[{"key":"getTransactionFee","value":2000},{"key":"getEnergyFee","value":100}]}`))
			return
		}
		if r.URL.Path != "/wallet/getaccountresource" {
			t.Fatalf("path = %q, want /wallet/getaccountresource", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"freeNetLimit":80,"freeNetUsed":30}`))
	}))
	defer shasta.Close()

	t.Setenv("TRON_HTTP_ENDPOINTS", mainnet.URL)
	fee, err := tronEstimateBandwidthFeeSUN(context.Background(), []string{shasta.URL + "/jsonrpc"}, tronTestAddress, strings.Repeat("ab", 180))
	if err != nil {
		t.Fatal(err)
	}
	if fee != 488_000 {
		t.Fatalf("fee = %d, want 488000", fee)
	}
	if hits := atomic.LoadInt32(&mainnetHits); hits != 0 {
		t.Fatalf("mainnet endpoint was called %d times", hits)
	}
}

func TestTronGasPrefundDefaultsToTRC20FeeLimit(t *testing.T) {
	t.Setenv("TRON_TRC20_FEE_LIMIT_SUN", "42000000")
	t.Setenv("TRON_GAS_THRESHOLD_SUN", "")
	t.Setenv("TRON_GAS_PREFUND_SUN", "")

	if got := tronGasThresholdSUN(); got != 42_000_000 {
		t.Fatalf("threshold = %d, want 42000000", got)
	}
	if got := tronGasPrefundSUN(); got != 42_000_000 {
		t.Fatalf("prefund = %d, want 42000000", got)
	}
}

func TestTronTestnetSweepAddressEnvKeysPreferTestnet(t *testing.T) {
	got := tronSweepAddressEnvKeys("tron-testnet")
	wantPrefix := []string{"TRON_TESTNET_SWEEP_ADDRESS", "TRX_TESTNET_SWEEP_ADDRESS", "NILE_SWEEP_ADDRESS", "TRON_NILE_SWEEP_ADDRESS"}
	if len(got) < len(wantPrefix) {
		t.Fatalf("keys = %#v, want testnet prefix", got)
	}
	for i, want := range wantPrefix {
		if got[i] != want {
			t.Fatalf("key[%d] = %q, want %q in %#v", i, got[i], want, got)
		}
	}
}

func TestTronGetTRC20BalanceFromRPCsFallsBack(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"code":-32000,"message":"down"}}`))
	}))
	defer bad.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":"0x2a"}`))
	}))
	defer good.Close()

	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":"0x"}`))
	}))
	defer empty.Close()

	got, err := tronGetTRC20BalanceFromRPCs(context.Background(), []string{bad.URL, empty.URL, good.URL}, tronTestUSDTContract, tronTestAddress)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cmp(big.NewInt(42)) != 0 {
		t.Fatalf("balance = %s, want 42", got)
	}
}

func TestTronTokenTransfersKeepJSONRPCPath(t *testing.T) {
	silenceSignerAudit(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("SIGNER_MODE", "software")
	for _, chain := range []*TronChain{NewTronChain(), NewTronTestnetChain()} {
		t.Run(chain.Name(), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Method string }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Method != "eth_call" || r.URL.Path != "/jsonrpc" {
					t.Errorf("unexpected request %s %s (%v)", r.URL.Path, req.Method, err)
				}
				calls.Add(1)
				_, _ = w.Write([]byte(`{"result":"0x0"}`))
			}))
			defer server.Close()
			prefix := strings.ToUpper(strings.ReplaceAll(chain.Name(), "-", "_"))
			t.Setenv(prefix+"_HTTP_ENDPOINTS", server.URL)
			t.Setenv(prefix+"_RPC_URLS", "")
			t.Setenv(prefix+"_JSONRPC_URLS", server.URL+"/jsonrpc")
			t.Setenv(fmt.Sprintf("CHAIN_%d_RPC_URLS", chain.ChainID()), "")
			chain.RPCHttp = nil
			ctx := context.Background()
			wallet := blockchain.WalletDetails{Address: tronTestAddress}
			if _, err := chain.WithdrawToken(ctx, wallet, tronTestUSDTContract, "42", tronTestAddress); err == nil || !strings.Contains(err.Error(), "balance is not enough") {
				t.Fatalf("withdraw error = %v", err)
			}
			if _, err := chain.SweepERC20To(ctx, wallet, tronTestUSDTContract, tronTestAddress); err == nil || !strings.Contains(err.Error(), "balance is zero") {
				t.Fatalf("sweep error = %v", err)
			}
			if calls.Load() != 2 {
				t.Fatalf("eth_call count = %d, want 2", calls.Load())
			}
		})
	}
}

func TestTronGetTRC20BalanceFromRPCsAnnotatesEndpoint(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`bad gateway`))
	}))
	defer bad.Close()

	_, err := tronGetTRC20BalanceFromRPCs(context.Background(), []string{bad.URL}, tronTestUSDTContract, tronTestAddress)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), bad.URL) {
		t.Fatalf("error %q does not include endpoint %q", err.Error(), bad.URL)
	}
}
