package chains

import (
	"context"
	"core/blockchain"
	"core/constants"
	"core/services/chainresource"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	solana "github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/gagliardetto/solana-go/rpc"
	tronSDK "github.com/okx/go-wallet-sdk/coins/tron"
	"math/big"
	"strings"
)

// EstimateNativeTransferFee quotes a gross native transfer without signing or
// broadcasting. The sender and recipient are required for state-dependent costs.
func EstimateNativeTransferFee(ctx context.Context, chain blockchain.Chain, from, to, grossRaw string) (*big.Int, error) {
	if chain == nil || !chain.ValidateAddress(from) || !chain.ValidateAddress(to) {
		return nil, fmt.Errorf("valid source and destination are required for an on-chain fee quote")
	}
	gross, err := nativeAmountRaw(grossRaw)
	if err != nil {
		return nil, err
	}
	switch chain.ChainID() {
	case constants.Bitcoin:
		rate, err := btcNetworkFeeRate(ctx, chain.RPCs())
		if err != nil {
			return nil, err
		}
		utxos, err := btcFetchUTXOs(ctx, chain.RPCs(), from)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, u := range utxos {
			if u.Status.Confirmed && u.Value > 0 {
				count++
			}
		}
		fee, err := btcEstimateFeeAtRate(count, 2, rate)
		return big.NewInt(fee), err
	case constants.Solana:
		endpoints := chain.RPCs()
		if len(endpoints) == 0 {
			return nil, fmt.Errorf("solana RPC unavailable")
		}
		client := rpc.New(endpoints[0])
		defer client.Close()
		recent, err := client.GetLatestBlockhash(ctx, rpc.CommitmentFinalized)
		if err != nil {
			return nil, err
		}
		if recent == nil || recent.Value == nil {
			return nil, fmt.Errorf("solana blockhash unavailable")
		}
		if !gross.IsUint64() {
			return nil, fmt.Errorf("solana amount exceeds uint64")
		}
		fromKey, _ := solana.PublicKeyFromBase58(from)
		toKey, _ := solana.PublicKeyFromBase58(to)
		tx, err := solana.NewTransaction([]solana.Instruction{system.NewTransferInstruction(gross.Uint64(), fromKey, toKey).Build()}, recent.Value.Blockhash, solana.TransactionPayer(fromKey))
		if err != nil {
			return nil, err
		}
		fee, err := solanaMessageFee(ctx, client, tx)
		return new(big.Int).SetUint64(fee), err
	case constants.TRON, constants.TRONTestnet:
		endpoints := chain.RPCs()
		if tron, ok := chain.(*TronChain); ok {
			endpoints = tron.httpAPIEndpoints()
		}
		if len(endpoints) == 0 {
			return nil, fmt.Errorf("tron RPC unavailable")
		}
		if !gross.IsInt64() {
			return nil, fmt.Errorf("tron amount exceeds int64")
		}
		ref, err := tronGetBlockRef(ctx, tronAPIBase(endpoints))
		if err != nil {
			return nil, err
		}
		raw, err := tronSDK.NewTransfer(from, to, gross.Int64(), ref.refBlockBytes, ref.refBlockHash, ref.expiration, ref.timestamp)
		if err != nil {
			return nil, err
		}
		// Dummy signature only for the serialized byte count, never broadcast.
		sized, err := tronSDK.SignEnd(raw, "1b"+strings.Repeat("00", 64))
		if err != nil {
			return nil, err
		}
		fee, err := tronNativeFee(ctx, endpoints, from, to, sized)
		return big.NewInt(fee), err
	default:
		client, err := dialFirstEVMRPC(ctx, chain.RPCs())
		if err != nil {
			return nil, err
		}
		defer client.Close()
		if err := evmVerifyChainID(ctx, client, chain.Name(), chain.ChainID()); err != nil {
			return nil, err
		}
		price, err := client.SuggestGasPrice(ctx)
		if err != nil {
			return nil, err
		}
		net, gas, err := evmSweepAmount(ctx, client, common.HexToAddress(from), common.HexToAddress(to), gross, price, chain.ChainID())
		if err != nil {
			return nil, err
		}
		if err := chainresource.ValidateEVMGasPolicy(chain.Name(), "fee.quote", price, gas); err != nil {
			return nil, err
		}
		return new(big.Int).Sub(gross, net), nil
	}
}
