package chains

import (
	"context"
	"core/constants"
	"fmt"
	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"math/big"
)

// Arbitrum includes L1 posting cost in eth_estimateGas. OP Stack chains
// charge L1 data and operator fees separately from execution gas.
func evmAdditionalFee(ctx context.Context, client *ethclient.Client, chainID constants.ChainID, gas uint64, data []byte) (*big.Int, error) {
	if chainID != constants.Base && chainID != constants.Unichain {
		return new(big.Int), nil
	}
	oracle := common.HexToAddress("0x420000000000000000000000000000000000000F")
	query := func(method string, value *big.Int) (*big.Int, error) {
		input := append(crypto.Keccak256([]byte(method))[:4], common.LeftPadBytes(value.Bytes(), 32)...)
		result, err := client.CallContract(ctx, ethereum.CallMsg{To: &oracle, Data: input}, nil)
		if err != nil {
			return nil, fmt.Errorf("rollup fee oracle %s failed: %w", method, err)
		}
		if len(result) != 32 {
			return nil, fmt.Errorf("rollup fee oracle %s returned invalid result", method)
		}
		return new(big.Int).SetBytes(result), nil
	}
	// 256 bytes bounds the RLP envelope of these legacy native/ERC20 sends,
	// with full-width nonce, value, gas and price fields. The oracle adds signatures.
	l1, err := query("getL1FeeUpperBound(uint256)", new(big.Int).SetUint64(uint64(256+len(data))))
	if err != nil {
		return nil, err
	}
	operator, err := query("getOperatorFee(uint256)", new(big.Int).SetUint64(gas))
	if err != nil {
		return nil, err
	}
	return l1.Add(l1, operator), nil
}
