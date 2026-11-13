package chains

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"

	"core/blockchain/addrutil"
	"core/services/chainresource"
	proto "github.com/golang/protobuf/proto"
	"github.com/okx/go-wallet-sdk/coins/tron/pb"
)

func tronNodeQuery(ctx context.Context, endpoints []string, method string, input, output any) error {
	payload, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var lastErr error
	for _, endpoint := range endpoints {
		endpoint = strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(endpoint), "/"), "/jsonrpc")
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"/wallet/"+method, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		if key := strings.TrimSpace(os.Getenv("TRON_PRO_API_KEY")); key != "" {
			req.Header.Set("TRON-PRO-API-KEY", key)
		}
		resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			lastErr = fmt.Errorf("tron %s HTTP %d: %v", method, resp.StatusCode, err)
			continue
		}
		var envelope struct {
			Error string `json:"Error"`
		}
		if err = json.Unmarshal(body, &envelope); err != nil {
			lastErr = err
			continue
		}
		if envelope.Error != "" {
			lastErr = fmt.Errorf("tron %s: %s", method, envelope.Error)
			continue
		}
		if err = json.Unmarshal(body, output); err != nil {
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("tron %s unavailable: %v", method, lastErr)
}

func tronChainParameters(ctx context.Context, endpoints []string) (map[string]int64, error) {
	var response struct {
		Parameters []struct {
			Key   string `json:"key"`
			Value int64  `json:"value"`
		} `json:"chainParameter"`
	}
	if err := tronNodeQuery(ctx, endpoints, "getchainparameters", map[string]any{}, &response); err != nil {
		return nil, err
	}
	result := make(map[string]int64)
	for _, param := range response.Parameters {
		result[param.Key] = param.Value
	}
	if result["getTransactionFee"] <= 0 || result["getEnergyFee"] <= 0 {
		return nil, fmt.Errorf("tron node returned incomplete resource prices")
	}
	return result, nil
}

func tronEnergyBudget(ctx context.Context, endpoints []string, owner, contract, to string, amount *big.Int) (int64, error) {
	ownerBytes, err := addrutil.TronAddressHash(owner)
	if err != nil {
		return 0, err
	}
	contractBytes, err := addrutil.TronAddressHash(contract)
	if err != nil {
		return 0, err
	}
	toBytes, err := addrutil.TronAddressHash(to)
	if err != nil {
		return 0, err
	}
	if amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return 0, fmt.Errorf("invalid TRC20 uint256 amount")
	}
	parameters := fmt.Sprintf("%064x%064x", toBytes[len(toBytes)-20:], amount)
	request := map[string]any{"owner_address": hex.EncodeToString(ownerBytes), "contract_address": hex.EncodeToString(contractBytes), "function_selector": "transfer(address,uint256)", "parameter": parameters}
	var result struct {
		Result struct {
			OK bool `json:"result"`
		} `json:"result"`
		Energy int64 `json:"energy_required"`
	}
	err = tronNodeQuery(ctx, endpoints, "estimateenergy", request, &result)
	energy := result.Energy
	if err != nil || !result.Result.OK || energy <= 0 {
		var simulation struct {
			Result struct {
				OK bool `json:"result"`
			} `json:"result"`
			Energy int64 `json:"energy_used"`
		}
		if err := tronNodeQuery(ctx, endpoints, "triggerconstantcontract", request, &simulation); err != nil {
			return 0, err
		}
		if !simulation.Result.OK || simulation.Energy <= 0 {
			return 0, fmt.Errorf("tron token transfer simulation failed")
		}
		energy = simulation.Energy
	}
	prices, err := tronChainParameters(ctx, endpoints)
	if err != nil {
		return 0, err
	}
	// Reserve 20% over simulation for state-dependent Energy changes.
	budget := new(big.Int).Mul(big.NewInt(energy), big.NewInt(prices["getEnergyFee"]))
	budget.Mul(budget, big.NewInt(120))
	budget.Add(budget, big.NewInt(99))
	budget.Div(budget, big.NewInt(100))
	cap, err := chainresource.TronTRC20FeeLimitSUN()
	if err != nil {
		return 0, err
	}
	if !budget.IsInt64() || budget.Int64() > cap {
		return 0, fmt.Errorf("%w: tron simulated energy exceeds fee cap", chainresource.ErrFeePolicyViolation)
	}
	return budget.Int64(), nil
}

func tronNativeFee(ctx context.Context, endpoints []string, owner, to, signed string) (int64, error) {
	bandwidth, err := tronEstimateBandwidthFeeSUN(ctx, endpoints, owner, signed)
	if err != nil {
		return 0, err
	}
	var account struct {
		Address string `json:"address"`
	}
	if err := tronNodeQuery(ctx, endpoints, "getaccount", map[string]any{"address": to, "visible": true}, &account); err != nil {
		return 0, err
	}
	if account.Address != "" {
		return bandwidth, nil
	}
	prices, err := tronChainParameters(ctx, endpoints)
	if err != nil {
		return 0, err
	}
	resource, err := tronGetAccountResourceFromRPCs(ctx, endpoints, owner)
	if err != nil {
		return 0, err
	}
	size := int64(len(signed)/2 + 64)
	rate, ok := prices["getCreateNewAccountBandwidthRate"]
	if !ok || rate <= 0 || size > math.MaxInt64/rate {
		return 0, fmt.Errorf("tron account creation bandwidth price unavailable")
	}
	bandwidth = 0
	if tronJSONNumberInt64(resource.NetLimit)-tronJSONNumberInt64(resource.NetUsed) < size*rate {
		var ok bool
		bandwidth, ok = prices["getCreateAccountFee"]
		if !ok || bandwidth < 0 {
			return 0, fmt.Errorf("tron account creation fee unavailable")
		}
	}
	creation, ok := prices["getCreateNewAccountFeeInSystemContract"]
	if !ok || creation < 0 || creation > math.MaxInt64-bandwidth {
		return 0, fmt.Errorf("tron activation fee unavailable")
	}
	return bandwidth + creation, nil
}

// Validate the signed transaction's full resource cost before any broadcast.
func tronEnsureTransactionFunds(ctx context.Context, endpoint, signed string) error {
	raw, err := hex.DecodeString(strings.TrimPrefix(signed, "0x"))
	if err != nil {
		return err
	}
	var tx pb.Transaction
	if err := proto.Unmarshal(raw, &tx); err != nil {
		return err
	}
	if tx.RawData == nil || len(tx.RawData.Contract) != 1 {
		return fmt.Errorf("unsupported tron transaction")
	}
	c := tx.RawData.Contract[0]
	if c.Parameter == nil {
		return fmt.Errorf("missing tron contract")
	}
	endpoints := []string{endpoint}
	var owner string
	var amount, fee int64
	switch c.Type {
	case pb.Transaction_Contract_TransferContract:
		var transfer pb.TransferContract
		if err := proto.Unmarshal(c.Parameter.Value, &transfer); err != nil {
			return err
		}
		if len(transfer.OwnerAddress) != 21 || len(transfer.ToAddress) != 21 {
			return fmt.Errorf("invalid tron transfer addresses")
		}
		owner = addrutil.Base58CheckEncode(transfer.OwnerAddress[0], transfer.OwnerAddress[1:])
		to := addrutil.Base58CheckEncode(transfer.ToAddress[0], transfer.ToAddress[1:])
		amount = transfer.Amount
		fee, err = tronNativeFee(ctx, endpoints, owner, to, signed)
	case pb.Transaction_Contract_TriggerSmartContract:
		var call pb.TriggerSmartContract
		if err := proto.Unmarshal(c.Parameter.Value, &call); err != nil {
			return err
		}
		if len(call.OwnerAddress) != 21 {
			return fmt.Errorf("invalid tron sender")
		}
		owner = addrutil.Base58CheckEncode(call.OwnerAddress[0], call.OwnerAddress[1:])
		amount = call.CallValue
		// fee_limit is a burn ceiling; reserve it plus Bandwidth conservatively.
		fee, err = tronEstimateBandwidthFeeSUN(ctx, endpoints, owner, signed)
		if tx.RawData.FeeLimit <= 0 || tx.RawData.FeeLimit > math.MaxInt64-fee {
			return fmt.Errorf("invalid tron energy fee limit")
		}
		fee += tx.RawData.FeeLimit
	default:
		return fmt.Errorf("unsupported tron contract type")
	}
	if err != nil {
		return err
	}
	if amount < 0 || fee < 0 || amount > math.MaxInt64-fee {
		return fmt.Errorf("tron amount plus fee overflow")
	}
	balance, err := tronGetTRXBalanceFromRPCs(ctx, endpoints, owner)
	if err != nil {
		return err
	}
	if balance < amount+fee {
		return fmt.Errorf("tron balance not enough including on-chain fee: balance=%d required=%d", balance, amount+fee)
	}
	return nil
}
