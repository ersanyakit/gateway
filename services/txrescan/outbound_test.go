package txrescan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	configuration "core/application/configuration"
	"core/asset"
	"core/constants"
	"core/models"

	"github.com/gagliardetto/solana-go"
)

// Intercept every HTTP request in memory, including provider failover.
type outboundResponses map[string]string

func (responses outboundResponses) RoundTrip(req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	var call struct {
		ID     int64
		Method string
	}
	if req.Method == http.MethodPost {
		if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
			return nil, err
		}
		if call.Method != "" {
			path = call.Method
		}
	}
	result, ok := responses[path]
	if !ok {
		return nil, fmt.Errorf("unexpected outbound verification request: %s", path)
	}
	if call.Method != "" {
		result = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%s}`, call.ID, result)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(result))}, nil
}

func newOutboundVerifier(responses outboundResponses) *Service {
	s := New(configuration.NewChainFactory(), configuration.NewAssetRegistry(), nil, nil, nil)
	s.Confirmations = func(constants.ChainID) uint { return 3 }
	s.client = &http.Client{Transport: responses}
	return s
}

type outboundCase struct {
	chain                         constants.ChainID
	hash, from, to, symbol, token string
}

func (c outboundCase) check(t *testing.T, s *Service, expected string) {
	t.Helper()
	got, err := s.VerifyOutbound(context.Background(), c.chain, c.hash, c.from, c.to, "42", c.symbol, c.token)
	switch expected {
	case "mismatch":
		if got != nil || !errors.Is(err, ErrIncompleteProviderResponse) {
			t.Fatalf("expected mismatch, got %+v, %v", got, err)
		}
	case "pending":
		if got != nil || err != nil {
			t.Fatalf("expected pending, got %+v, %v", got, err)
		}
	default:
		if err != nil || got == nil || got.Status != expected || got.Hash != c.hash || got.ChainID != c.chain ||
			got.FinalizedAt == nil || got.BlockHash == "" || got.Confirmations < 3 || got.ConfirmationsRequired != 3 ||
			got.Amount != "42" || got.FromAddress != c.from || got.ToAddress != c.to || got.Symbol != c.symbol ||
			asset.NormalizeIdentifier(c.chain, txRescanPtrString(got.Token)) != asset.NormalizeIdentifier(c.chain, c.token) {
			t.Fatalf("expected %s, got %+v, %v", expected, got, err)
		}
	}
}

func TestVerifyOutboundEVM(t *testing.T) {
	const from = "0x0000000000000000000000000000000000000001"
	const to = "0x0000000000000000000000000000000000000002"
	const token = "0x0000000000000000000000000000000000000003"
	hash := "0x" + strings.Repeat("a", 64)
	for _, id := range constants.AllChainIDs() {
		if constants.IsTRONChain(id) || id == constants.Bitcoin || id == constants.Solana {
			continue
		}
		t.Run(constants.ChainName(id), func(t *testing.T) {
			identity := `"blockNumber":"0x64","blockHash":"0xabc","transactionIndex":"0x0"`
			receiptID := fmt.Sprintf(`"transactionHash":%q,%s`, hash, identity)
			rpc := outboundResponses{
				"eth_getTransactionByHash":  fmt.Sprintf(`{"hash":%q,"from":%q,"to":%q,"value":"0x2a","input":"0x",%s}`, hash, from, to, identity),
				"eth_getTransactionReceipt": `{` + receiptID + `,"status":"0x1","logs":[]}`,
				"eth_getBlockByNumber":      fmt.Sprintf(`{"number":"0x64","hash":"0xabc","parentHash":"0x123","transactions":[%q]}`, hash),
				"eth_chainId":               fmt.Sprintf(`"0x%x"`, id),
				"eth_blockNumber":           `"0x66"`,
			}
			s := newOutboundVerifier(rpc)
			native, ok := s.Registry.GetNative(id)
			if !ok {
				t.Fatal("native asset missing")
			}
			request := outboundCase{id, hash, from, to, native.GetSymbol(), ""}
			request.check(t, s, models.TransactionStatusConfirmed)
			rpc["eth_blockNumber"] = `"0x65"`
			request.check(t, s, "pending")
			rpc["eth_getTransactionReceipt"] = `{` + receiptID + `,"status":"0x0","logs":[]}`
			request.check(t, s, "pending")
			rpc["eth_blockNumber"] = `"0x66"`
			request.check(t, s, models.TransactionStatusFailed)
			s.Registry.Register(asset.NewERC20(id, token, "TEST", "Test", 6))
			request.symbol, request.token = "TEST", token
			request.check(t, s, "mismatch")
			rpc["eth_getTransactionByHash"] = fmt.Sprintf(`{"hash":%q,"from":%q,"to":%q,"value":"0x0","input":"0xa9059cbb%064x%064x",%s}`, hash, from, token, 2, 42, identity)
			request.check(t, s, models.TransactionStatusFailed)
			rpc["eth_getTransactionReceipt"] = `{` + receiptID + `,"status":"0x1","logs":[]}`
			request.check(t, s, "mismatch")
			log := fmt.Sprintf(`{%s,"logIndex":"0x0","address":%q,"topics":[%q,"0x%064x","0x%064x"],"data":"0x%064x"}`, receiptID, token, erc20TransferTopic, 1, 2, 42)
			rpc["eth_getTransactionReceipt"] = `{` + receiptID + `,"status":"0x1","logs":[` + log + `]}`
			request.check(t, s, models.TransactionStatusConfirmed)
			rpc["eth_chainId"] = `"0xffff"`
			request.check(t, s, "mismatch")
			rpc["eth_getTransactionReceipt"] = "null"
			request.check(t, s, "pending")
		})
	}
}

func TestVerifyOutboundBitcoin(t *testing.T) {
	hash := strings.Repeat("b", 64)
	block := strings.Repeat("a", 64)
	tx := fmt.Sprintf(`{"txid":%q,"status":{"confirmed":true,"block_height":100,"block_hash":%q},"vin":[{"prevout":{"scriptpubkey_address":"source"}}],"vout":[{"scriptpubkey_address":"source","value":42},{"scriptpubkey_address":"recipient","value":42}]}`, hash, block)
	// Both default Esplora providers mount their REST API at /api.
	txPath, idsPath := "/api/tx/"+hash, "/api/block/"+block+"/txids"
	const blockPath, heightPath = "/api/block-height/100", "/api/blocks/tip/height"
	rpc := outboundResponses{txPath: tx, blockPath: block, heightPath: "102", idsPath: fmt.Sprintf("[%q]", hash)}
	s := newOutboundVerifier(rpc)
	request := outboundCase{constants.Bitcoin, hash, "source", "recipient", "BTC", ""}
	request.check(t, s, models.TransactionStatusConfirmed)
	rpc[idsPath] = "[]"
	request.check(t, s, "mismatch")
	rpc[idsPath] = fmt.Sprintf("[%q]", hash)
	rpc[blockPath] = "reorg"
	request.check(t, s, "mismatch")
	rpc[blockPath] = block
	rpc[heightPath] = "101"
	request.check(t, s, "pending")
	rpc[txPath] = strings.Replace(tx, `"confirmed":true`, `"confirmed":false`, 1)
	request.check(t, s, "pending")
	rpc[txPath] = strings.Replace(tx, "source", "other", 1)
	request.check(t, s, "mismatch")
}

func TestVerifyOutboundTron(t *testing.T) {
	for _, id := range []constants.ChainID{constants.TRON, constants.TRONTestnet} {
		t.Run(constants.ChainName(id), func(t *testing.T) {
			hash := strings.Repeat("c", 64)
			from, to, token := fmt.Sprintf("41%040x", 1), fmt.Sprintf("41%040x", 2), fmt.Sprintf("41%040x", 3)
			rpc := outboundResponses{
				"/wallet/gettransactionbyid":     fmt.Sprintf(`{"txID":%q,"raw_data":{"contract":[{"type":"TransferContract","parameter":{"value":{"owner_address":%q,"to_address":%q,"amount":42}}}]}}`, hash, from, to),
				"/wallet/gettransactioninfobyid": fmt.Sprintf(`{"id":%q,"blockNumber":100,"receipt":{"result":"SUCCESS"}}`, hash),
				"/wallet/getblockbynum":          fmt.Sprintf(`{"blockID":"block","transactions":[{"txID":%q}],"block_header":{"raw_data":{"number":100}}}`, hash),
				"/wallet/getnowblock":            `{"block_header":{"raw_data":{"number":102}}}`,
			}
			s := newOutboundVerifier(rpc)
			request := outboundCase{id, hash, tronHexToBase58(from), tronHexToBase58(to), "TRX", ""}
			request.check(t, s, models.TransactionStatusConfirmed)
			rpc["/wallet/gettransactioninfobyid"] = fmt.Sprintf(`{"id":%q,"blockNumber":100,"result":"SUCCESS","receipt":{"result":"OUT_OF_ENERGY"}}`, hash)
			request.check(t, s, "mismatch")
			chain, err := s.Chains.GetChainByID(id)
			if err != nil {
				t.Fatal(err)
			}
			for _, result := range []string{"REVERT", "OUT_OF_ENERGY", "OUT_OF_TIME", "STACK_OVERFLOW", "PRECOMPILED_CONTRACT"} {
				rpc["/wallet/gettransactioninfobyid"] = fmt.Sprintf(`{"id":%q,"blockNumber":100,"internal_transactions":[],"receipt":{"result":%q}}`, hash, result)
				request.check(t, s, models.TransactionStatusFailed)
				events, err := s.scanTron(context.Background(), chain, hash)
				if err != nil || len(events) != 1 || txRescanPtrString(events[0].Tx.Status) != models.TransactionStatusFailed {
					t.Fatalf("manual TRON rescan %s = %+v, %v", result, events, err)
				}
			}
			request.token, request.symbol = tronHexToBase58(token), "TEST"
			s.Registry.Register(asset.NewTRC20(id, request.token, "TEST", "Test", 6))
			rpc["/wallet/gettransactionbyid"] = fmt.Sprintf(`{"txID":%q,"raw_data":{"contract":[{"type":"TriggerSmartContract","parameter":{"value":{"owner_address":%q,"contract_address":%q,"data":"a9059cbb%064s%064x"}}}]}}`, hash, from, token, to, 42)
			request.check(t, s, models.TransactionStatusFailed)
			rpc["/wallet/gettransactioninfobyid"] = fmt.Sprintf(`{"id":%q,"blockNumber":100,"receipt":{"result":"SUCCESS"},"log":[{"address":%q,"topics":[%q,"%064x","%064x"],"data":"%064x"}]}`, hash, token[2:], erc20TransferTopic[2:], 1, 2, 42)
			request.check(t, s, models.TransactionStatusConfirmed)
			rpc["/wallet/getnowblock"] = `{"block_header":{"raw_data":{"number":101}}}`
			request.check(t, s, "pending")
			request.to = request.from
			request.check(t, s, "mismatch")
		})
	}
}

func TestVerifyOutboundSolana(t *testing.T) {
	from, to, mint := solana.PublicKey{1}, solana.PublicKey{2}, solana.PublicKey{3}
	hash := solana.Signature{4}.String()
	rpc := outboundResponses{
		"getTransaction": fmt.Sprintf(`{"slot":12,"meta":{"err":null,"preBalances":[100,0],"postBalances":[53,42]},"transaction":{"signatures":[%q],"message":{"accountKeys":[{"pubkey":%q,"signer":true},{"pubkey":%q,"signer":false}],"instructions":[{"programId":%q,"parsed":{"type":"transfer","info":{"source":%q,"destination":%q,"lamports":42}}}]}}}`, hash, from, to, solanaSystemProgram, from, to),
		"getBlock":       fmt.Sprintf(`{"blockhash":"block","signatures":[%q]}`, hash),
	}
	s := newOutboundVerifier(rpc)
	request := outboundCase{constants.Solana, hash, from.String(), to.String(), "SOL", ""}
	request.check(t, s, models.TransactionStatusConfirmed)
	rpc["getTransaction"] = strings.Replace(rpc["getTransaction"], "53,42", "95,0", 1)
	request.check(t, s, "mismatch")
	rpc["getTransaction"] = strings.Replace(rpc["getTransaction"], "null", `{"InstructionError":[0,"InsufficientFunds"]}`, 1)
	request.check(t, s, models.TransactionStatusFailed)

	src, _, err := solana.FindAssociatedTokenAddress(from, mint)
	if err != nil {
		t.Fatal(err)
	}
	dst, _, err := solana.FindAssociatedTokenAddress(to, mint)
	if err != nil {
		t.Fatal(err)
	}
	s.Registry.Register(asset.NewSPL(constants.Solana, mint.String(), "TEST", "Test", 6))
	request.symbol, request.token = "TEST", mint.String()
	balances := func(srcAmount, dstAmount int) string {
		return fmt.Sprintf(`[{"accountIndex":1,"owner":%q,"mint":%q,"uiTokenAmount":{"decimals":6,"amount":"%d"}},
		{"accountIndex":2,"owner":%q,"mint":%q,"uiTokenAmount":{"decimals":6,"amount":"%d"}}]`, from, mint, srcAmount, to, mint, dstAmount)
	}
	rpc["getTransaction"] = fmt.Sprintf(`{"slot":12,"meta":{"err":null,"preBalances":[100,1,1],"postBalances":[95,1,1],
	"preTokenBalances":%s, "postTokenBalances":%s},
	"transaction":{"signatures":[%q],"message":{"accountKeys":[{"pubkey":%q,"signer":true},{"pubkey":%q,"signer":false},{"pubkey":%q,"signer":false}],
	"instructions":[{"programId":%q,"parsed":{"type":"transfer","info":{"source":%q,"destination":%q,"authority":%q,"amount":"42"}}}]}}}`, balances(50, 1), balances(8, 43), hash, from, src, dst, solanaTokenProgram, src, dst, from)
	request.check(t, s, models.TransactionStatusConfirmed)
	rpc["getTransaction"] = strings.Replace(rpc["getTransaction"], "null", `"InsufficientFundsForRent"`, 1)
	request.check(t, s, "mismatch")
	rpc["getTransaction"] = strings.Replace(rpc["getTransaction"], balances(8, 43), balances(50, 1), 1)
	request.check(t, s, models.TransactionStatusFailed)
	rpc["getTransaction"] = strings.Replace(rpc["getTransaction"], `"InsufficientFundsForRent"`, "null", 1)
	request.check(t, s, "mismatch")
	request.to = from.String()
	request.check(t, s, "mismatch")
}
