package txrescan

import (
	"context"
	"fmt"
	"math/big"
	"strings"

	"core/blockchain"
	"core/constants"

	"github.com/ethereum/go-ethereum/crypto"
)

const rollupGasOracle = "0x420000000000000000000000000000000000000F"

// evmNetworkFee returns nil when the node reports no gas price. Finality must
// not wait for a cost figure, so the caller handles that case separately.
func (s *Service) evmNetworkFee(ctx context.Context, chain blockchain.Chain, tx evmTx, receipt evmReceipt) (*big.Int, error) {
	price := receipt.EffectiveGasPrice
	if strings.TrimSpace(price) == "" {
		price = tx.GasPrice
	}
	if strings.TrimSpace(price) == "" || strings.TrimSpace(receipt.GasUsed) == "" {
		return nil, nil
	}
	gas, err := parseHexBigStrict(receipt.GasUsed)
	if err != nil {
		return nil, fmt.Errorf("%w: EVM gas used: %v", ErrIncompleteProviderResponse, err)
	}
	fee, err := parseHexBigStrict(price)
	if err != nil {
		return nil, fmt.Errorf("%w: EVM gas price: %v", ErrIncompleteProviderResponse, err)
	}
	fee.Mul(fee, gas)
	if chain.ChainID() != constants.Base && chain.ChainID() != constants.Unichain {
		return fee, nil
	}
	if strings.TrimSpace(receipt.L1Fee) == "" {
		return nil, nil
	}
	l1, err := parseHexBigStrict(receipt.L1Fee)
	if err != nil {
		return nil, fmt.Errorf("%w: rollup L1 fee: %v", ErrIncompleteProviderResponse, err)
	}
	fee.Add(fee, l1)
	if zeroOrMissingHex(receipt.OperatorFeeScalar) && zeroOrMissingHex(receipt.OperatorFeeConstant) {
		return fee, nil
	}
	// The formula has changed between upgrades. The oracle knows the one that
	// applied in the transaction's block.
	var raw string
	data := fmt.Sprintf("0x%x%064x", crypto.Keccak256([]byte("getOperatorFee(uint256)"))[:4], gas)
	if err := s.evmRPC(ctx, chain, "eth_call", []any{map[string]string{"to": rollupGasOracle, "data": data}, receipt.BlockNumber}, &raw); err != nil {
		return nil, fmt.Errorf("rollup operator fee: %w", err)
	}
	operator, err := parseHexBigStrict(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: rollup operator fee: %v", ErrIncompleteProviderResponse, err)
	}
	return fee.Add(fee, operator), nil
}

func zeroOrMissingHex(value string) bool {
	return strings.Trim(strings.TrimPrefix(strings.TrimSpace(value), "0x"), "0") == ""
}

// solanaCost is everything the payer lost beyond the transfer itself. It
// includes the rent for a recipient token account created by the transfer.
func (o *outboundTransfer) solanaCost(meta *solanaTxMeta, failed bool) *big.Int {
	cost := new(big.Int).SetUint64(meta.PreBalances[0])
	cost.Sub(cost, new(big.Int).SetUint64(meta.PostBalances[0]))
	if o.token == "" && !failed && o.from != o.to {
		cost.Sub(cost, o.amount)
	}
	if cost.Sign() < 0 {
		return nil
	}
	return cost
}

func bitcoinNetworkFee(tx btcTx) *big.Int {
	if tx.Fee == nil || *tx.Fee < 0 {
		return nil
	}
	return big.NewInt(*tx.Fee)
}
