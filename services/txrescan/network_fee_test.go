package txrescan

import (
	"fmt"
	"math/big"
	"strings"
	"testing"

	"core/constants"

	"github.com/gagliardetto/solana-go"
)

func (c outboundCase) wantFee(t *testing.T, s *Service, want string) {
	t.Helper()
	got, err := s.VerifyOutbound(t.Context(), c.chain, c.hash, c.from, c.to, "42", c.symbol, c.token)
	if err != nil || got == nil {
		t.Fatalf("verification = %+v, %v", got, err)
	}
	if want == "" {
		if got.NetworkFee != nil {
			t.Fatalf("unexpected network fee %+v", got.NetworkFee)
		}
		return
	}
	native, _ := s.Registry.GetNative(c.chain)
	if got.NetworkFee == nil || got.NetworkFee.AmountRaw != want || got.NetworkFee.Symbol != native.GetSymbol() || got.NetworkFee.Decimals != native.GetDecimals() {
		t.Fatalf("network fee = %+v, want %s %s", got.NetworkFee, want, native.GetSymbol())
	}
}

func TestOutboundNetworkFeeEVM(t *testing.T) {
	const from, to = "0x0000000000000000000000000000000000000001", "0x0000000000000000000000000000000000000002"
	hash := "0x" + strings.Repeat("a", 64)
	for _, id := range []constants.ChainID{constants.Ethereum, constants.Chiliz, constants.Arbitrum, constants.Base, constants.Unichain} {
		t.Run(constants.ChainName(id), func(t *testing.T) {
			rollup := id == constants.Base || id == constants.Unichain
			identity := `"blockNumber":"0x64","blockHash":"0xabc","transactionIndex":"0x0"`
			receipt := func(extra string) string {
				return fmt.Sprintf(`{"transactionHash":%q,%s,"logs":[],"gasUsed":"0x5208"%s}`, hash, identity, extra)
			}
			rpc := outboundResponses{
				"eth_getTransactionByHash": fmt.Sprintf(`{"hash":%q,"from":%q,"to":%q,"value":"0x2a","input":"0x","gasPrice":"0x3",%s}`, hash, from, to, identity),
				"eth_getBlockByNumber":     fmt.Sprintf(`{"number":"0x64","hash":"0xabc","parentHash":"0x123","transactions":[%q]}`, hash),
				"eth_chainId":              fmt.Sprintf(`"0x%x"`, id),
				"eth_blockNumber":          `"0x66"`,
			}
			s := newOutboundVerifier(rpc)
			native, _ := s.Registry.GetNative(id)
			request := outboundCase{id, hash, from, to, native.GetSymbol(), ""}
			for _, status := range []string{"0x1", "0x0"} { // a reverted transfer costs gas too
				state := fmt.Sprintf(`,"status":%q`, status)
				rpc["eth_getTransactionReceipt"] = receipt(state + `,"effectiveGasPrice":"0x2","l1Fee":"0x64","operatorFeeScalar":"0x0"`)
				if rollup {
					request.wantFee(t, s, "42100")
				} else {
					request.wantFee(t, s, "42000")
				}
				rpc["eth_getTransactionReceipt"] = receipt(state)
				if rollup {
					request.wantFee(t, s, "") // the L1 share is unknown
				} else {
					request.wantFee(t, s, "63000")
				}
			}
			if rollup {
				rpc["eth_getTransactionReceipt"] = receipt(`,"status":"0x1","effectiveGasPrice":"0x2","l1Fee":"0x64","operatorFeeConstant":"0x1"`)
				rpc["eth_call"] = fmt.Sprintf(`"0x%064x"`, 7)
				request.wantFee(t, s, "42107")
			}
		})
	}
}

func TestOutboundNetworkFeeOtherChains(t *testing.T) {
	t.Run("bitcoin", func(t *testing.T) {
		hash, block := strings.Repeat("b", 64), strings.Repeat("a", 64)
		tx := fmt.Sprintf(`{"txid":%q,"fee":9,"status":{"confirmed":true,"block_height":100,"block_hash":%q},"vin":[{"prevout":{"scriptpubkey_address":"source"}}],"vout":[{"scriptpubkey_address":"recipient","value":42}]}`, hash, block)
		rpc := outboundResponses{"/api/tx/" + hash: tx, "/api/block-height/100": block, "/api/blocks/tip/height": "102", "/api/block/" + block + "/txids": fmt.Sprintf("[%q]", hash)}
		request := outboundCase{constants.Bitcoin, hash, "source", "recipient", "BTC", ""}
		request.wantFee(t, newOutboundVerifier(rpc), "9")
		rpc["/api/tx/"+hash] = strings.Replace(tx, `"fee":9,`, "", 1)
		request.wantFee(t, newOutboundVerifier(rpc), "")
	})
	t.Run("tron", func(t *testing.T) {
		hash, from, to := strings.Repeat("c", 64), fmt.Sprintf("41%040x", 1), fmt.Sprintf("41%040x", 2)
		rpc := outboundResponses{
			"/wallet/gettransactionbyid":     fmt.Sprintf(`{"txID":%q,"raw_data":{"contract":[{"type":"TransferContract","parameter":{"value":{"owner_address":%q,"to_address":%q,"amount":42}}}]}}`, hash, from, to),
			"/wallet/gettransactioninfobyid": fmt.Sprintf(`{"id":%q,"blockNumber":100,"fee":1100000,"receipt":{"result":"SUCCESS"}}`, hash),
			"/wallet/getblockbynum":          fmt.Sprintf(`{"blockID":"block","transactions":[{"txID":%q}],"block_header":{"raw_data":{"number":100}}}`, hash),
			"/wallet/getnowblock":            `{"block_header":{"raw_data":{"number":102}}}`,
		}
		request := outboundCase{constants.TRON, hash, tronHexToBase58(from), tronHexToBase58(to), "TRX", ""}
		request.wantFee(t, newOutboundVerifier(rpc), "1100000")
		rpc["/wallet/gettransactioninfobyid"] = strings.Replace(rpc["/wallet/gettransactioninfobyid"], `"fee":1100000,`, "", 1)
		request.wantFee(t, newOutboundVerifier(rpc), "0") // free bandwidth covers the transfer
	})
	t.Run("solana", func(t *testing.T) {
		from, to, hash := solana.PublicKey{1}, solana.PublicKey{2}, solana.Signature{4}.String()
		rpc := outboundResponses{
			"getTransaction": fmt.Sprintf(`{"slot":12,"meta":{"err":null,"preBalances":[100,0],"postBalances":[53,42]},"transaction":{"signatures":[%q],"message":{"accountKeys":[{"pubkey":%q,"signer":true},{"pubkey":%q,"signer":false}],"instructions":[{"programId":%q,"parsed":{"type":"transfer","info":{"source":%q,"destination":%q,"lamports":42}}}]}}}`, hash, from, to, solanaSystemProgram, from, to),
			"getBlock":       fmt.Sprintf(`{"blockhash":"block","signatures":[%q]}`, hash),
		}
		outboundCase{constants.Solana, hash, from.String(), to.String(), "SOL", ""}.wantFee(t, newOutboundVerifier(rpc), "5")
		// Creating the recipient's token account costs rent as well.
		token := &outboundTransfer{token: "mint", amount: big.NewInt(42)}
		if cost := token.solanaCost(&solanaTxMeta{PreBalances: []uint64{3_000_000, 0}, PostBalances: []uint64{955_720, 2_039_280}}, false); cost.String() != "2044280" {
			t.Fatalf("token transfer cost = %s", cost)
		}
	})
}
