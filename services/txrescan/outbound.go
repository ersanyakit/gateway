package txrescan

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"core/asset"
	"core/blockchain/addrutil"
	"core/constants"
	"core/helpers"
	"core/models"
	"core/types"

	"github.com/ethereum/go-ethereum/common"
	"github.com/gagliardetto/solana-go"
)

var errOutboundMismatch = fmt.Errorf("%w: transaction does not match the outbound transfer", ErrIncompleteProviderResponse)

type outboundTransfer struct {
	hash, from, to, token string
	amount                *big.Int
	asset                 asset.Asset
	networkFee            *big.Int // nil when the provider did not report it
}

func transactionHashesEqual(chainID constants.ChainID, left, right string) bool {
	left, right = strings.TrimSpace(left), strings.TrimSpace(right)
	if chainID == constants.Solana {
		return left == right
	}
	return strings.ToLower(left) == strings.ToLower(right)
}

// VerifyOutbound checks the signed transfer and its canonical execution without
// creating a deposit or dispatching events. Missing and unconfirmed transactions
// have no terminal result. A mismatch is never evidence of a failed transfer.
func (s *Service) VerifyOutbound(ctx context.Context, chainID constants.ChainID, hash, from, to, amountRaw, symbol, token string) (*models.Transaction, error) {
	if s == nil || s.Chains == nil || s.Registry == nil || s.client == nil {
		return nil, errors.New("outbound verification service is not ready")
	}
	if !constants.IsSupportedChainID(chainID) {
		return nil, ErrUnsupportedChain
	}
	chain, err := s.Chains.GetChainByID(chainID)
	if err != nil {
		return nil, err
	}
	hash, from, to = strings.TrimSpace(hash), strings.TrimSpace(from), strings.TrimSpace(to)
	token, amountRaw = strings.TrimSpace(token), strings.TrimSpace(amountRaw)
	if hash == "" || from == "" || to == "" || !positiveRawAmount(amountRaw) {
		return nil, errors.New("incomplete outbound transfer")
	}
	amount, _ := new(big.Int).SetString(amountRaw, 10)
	info, ok := s.Registry.GetNative(chainID)
	if token != "" {
		info, ok = s.Registry.Get(chainID, token)
	}
	if !ok || info.IsNative() != (token == "") || !strings.EqualFold(info.GetSymbol(), strings.TrimSpace(symbol)) || amount.BitLen() > 256 {
		return nil, errOutboundMismatch
	}
	want := &outboundTransfer{hash: hash, from: from, to: to, token: token, amount: amount, asset: info}
	var events []eventCandidate
	switch chainID {
	case constants.Bitcoin:
		if raw, err := hex.DecodeString(hash); err != nil || len(raw) != 32 {
			return nil, errors.New("invalid outbound bitcoin txid")
		}
		events, err = s.scanBitcoin(ctx, chain, hash)
	case constants.Solana:
		events, err = s.scanSolanaTransaction(ctx, chain, hash, want)
	case constants.TRON, constants.TRONTestnet:
		events, err = s.scanTronTransaction(ctx, chain, hash, want)
	default:
		events, err = s.scanEVMTransaction(ctx, chain, hash, want)
	}
	if errors.Is(err, ErrTransactionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var match *models.Transaction
	for _, event := range events {
		tx := event.Tx
		if tx == nil || tx.ChainID != chainID || !transactionHashesEqual(chainID, txRescanPtrString(tx.Hash), hash) {
			return nil, errOutboundMismatch
		}
		if chainID == constants.Bitcoin {
			// Our signer spends only this wallet's UTXOs, with optional change.
			for _, input := range tx.FromAddresses {
				if input != from {
					return nil, errOutboundMismatch
				}
			}
			if txRescanPtrString(tx.To) == from && from != to {
				continue
			}
		}
		if asset.NormalizeIdentifier(chainID, txRescanPtrString(tx.From)) != asset.NormalizeIdentifier(chainID, from) ||
			asset.NormalizeIdentifier(chainID, txRescanPtrString(tx.To)) != asset.NormalizeIdentifier(chainID, to) ||
			asset.NormalizeIdentifier(chainID, txRescanPtrString(tx.Token)) != asset.NormalizeIdentifier(chainID, token) ||
			txRescanPtrString(tx.Amount) != amount.String() || txRescanPtrString(tx.Symbol) != info.GetSymbol() {
			if chainID == constants.Bitcoin {
				return nil, errOutboundMismatch
			}
			continue
		}
		if event.Confirmations < s.confirmationsRequired(chainID) {
			return nil, nil
		}
		status := txRescanPtrString(tx.Status)
		if match != nil || (status != models.TransactionStatusConfirmed && status != models.TransactionStatusFailed) {
			return nil, errOutboundMismatch
		}
		now := time.Now().UTC()
		match = &models.Transaction{
			ChainID: chainID, Hash: hash, BlockNumber: txRescanPtrString(tx.Block), BlockHash: txRescanPtrString(tx.BlockHash),
			FromAddress: from, ToAddress: to, Amount: amount.String(), Symbol: info.GetSymbol(), Token: tx.Token,
			Decimals: info.GetDecimals(), LogIndex: tx.LogIndex, Status: status, FinalizedAt: &now,
			EventType: event.Type, Confirmations: event.Confirmations, ConfirmationsRequired: event.ConfirmationsRequired,
		}
		fee := want.networkFee
		if chainID == constants.Bitcoin {
			fee = event.NetworkFee
		}
		if native, ok := s.Registry.GetNative(chainID); ok && fee != nil {
			match.NetworkFee = &models.NetworkFee{AmountRaw: fee.String(), Symbol: native.GetSymbol(), Decimals: native.GetDecimals()}
		}
	}
	if match == nil {
		return nil, errOutboundMismatch
	}
	if chainID == constants.Bitcoin {
		if raw, err := hex.DecodeString(match.BlockHash); err != nil || len(raw) != 32 {
			return nil, errOutboundMismatch
		}
		body, err := s.bitcoinGet(ctx, chain, "/block/"+match.BlockHash+"/txids")
		if err != nil {
			return nil, err
		}
		var ids []string
		if err := json.Unmarshal(body, &ids); err != nil {
			return nil, fmt.Errorf("%w: malformed Bitcoin block txids: %v", ErrIncompleteProviderResponse, err)
		}
		for _, id := range ids {
			if strings.EqualFold(hash, id) {
				return match, nil
			}
		}
		return nil, errOutboundMismatch
	}
	return match, nil
}

// Reverted transactions have no transfer log or recipient credit. Only use the
// original call after validating its sender, asset, recipient and exact amount.
func (o *outboundTransfer) failure(block, blockHash string, confirmations, required uint) []eventCandidate {
	tx := &types.TransactionParam{
		ChainID: o.asset.GetChainID(), Hash: &o.hash, Block: &block, BlockHash: &blockHash,
		From: &o.from, To: &o.to, Amount: helpers.StrPtr(o.amount.String()), Symbol: helpers.StrPtr(o.asset.GetSymbol()),
		Status: helpers.StrPtr(models.TransactionStatusFailed),
	}
	if o.token != "" {
		tx.Token = &o.token
	}
	return []eventCandidate{{Type: "failed_transfer", Tx: tx, Confirmations: confirmations, ConfirmationsRequired: required}}
}

func (o *outboundTransfer) tokenCall(data string, destination []byte) bool {
	expected := fmt.Sprintf("a9059cbb%064x%064x", destination, o.amount)
	return strings.EqualFold(strings.TrimPrefix(data, "0x"), expected)
}

func (o *outboundTransfer) checkEVM(tx evmTx, value *big.Int) error {
	if hexToDec(tx.ChainID) != fmt.Sprint(o.asset.GetChainID()) || !strings.EqualFold(tx.From, o.from) || !common.IsHexAddress(o.to) {
		return errOutboundMismatch
	}
	if o.token == "" {
		if !strings.EqualFold(tx.To, o.to) || value.Cmp(o.amount) != 0 || isContractInput(tx.Input) {
			return errOutboundMismatch
		}
	} else if !strings.EqualFold(tx.To, o.token) || value.Sign() != 0 || !o.tokenCall(tx.Input, common.HexToAddress(o.to).Bytes()) {
		return errOutboundMismatch
	}
	return nil
}

func (o *outboundTransfer) checkTron(tx tronTx, info tronInfo, status string) error {
	if len(tx.RawData.Contract) != 1 || len(tx.Ret) > 1 || (status == models.TransactionStatusFailed && len(info.Log) != 0) {
		return errOutboundMismatch
	}
	contract := tx.RawData.Contract[0]
	call := contract.Parameter.Value
	if !validTronHexAddress(call.OwnerAddress) || tronHexToBase58(call.OwnerAddress) != o.from {
		return errOutboundMismatch
	}
	if o.token == "" {
		if contract.Type != "TransferContract" || !validTronHexAddress(call.ToAddress) || tronHexToBase58(call.ToAddress) != o.to || big.NewInt(call.Amount).Cmp(o.amount) != 0 {
			return errOutboundMismatch
		}
	} else {
		to, err := addrutil.TronAddressHash(o.to)
		if err != nil || contract.Type != "TriggerSmartContract" || call.CallValue != 0 || !validTronHexAddress(call.ContractAddress) || tronHexToBase58(call.ContractAddress) != o.token {
			return errOutboundMismatch
		}
		// The TRON SDK includes 0x41 in its padded recipient. Other signers
		// use the 20-byte ABI address. Both must name the exact same account.
		if !o.tokenCall(call.Data, to) && !o.tokenCall(call.Data, to[1:]) {
			return errOutboundMismatch
		}
	}
	return nil
}

func (o *outboundTransfer) checkSolana(tx *solanaBlockTx, keys []solanaAccountKey) error {
	if len(keys) == 0 || !keys[0].Signer || keys[0].Pubkey != o.from || !o.amount.IsUint64() {
		return errOutboundMismatch
	}
	status := bytes.TrimSpace(tx.Meta.Err)
	failed := !bytes.Equal(status, []byte("null"))
	if failed {
		var code string
		var failure map[string]json.RawMessage
		if (json.Unmarshal(status, &code) != nil || code == "") && (json.Unmarshal(status, &failure) != nil || len(failure) != 1) {
			return errOutboundMismatch
		}
		for i := 1; i < len(keys); i++ {
			if tx.Meta.PreBalances[i] != tx.Meta.PostBalances[i] {
				return errOutboundMismatch
			}
		}
	}
	instructions := tx.Transaction.Message.Instructions
	if len(instructions) == 0 {
		return errOutboundMismatch
	}
	// The gateway signs a single transfer, optionally preceded by ATA creation.
	ix := instructions[len(instructions)-1]
	parsed, ok := parseSolanaInstruction(ix)
	if !ok || parsed.Type != "transfer" {
		return errOutboundMismatch
	}
	source, destination := rawString(parsed.Info, "source"), rawString(parsed.Info, "destination")
	if o.token == "" {
		if len(instructions) != 1 || ix.ProgramID != solanaSystemProgram || source != o.from || destination != o.to || rawString(parsed.Info, "lamports") != o.amount.String() {
			return errOutboundMismatch
		}
		before, after := tx.Meta.PreBalances[0], tx.Meta.PostBalances[0]
		if !failed && (before < after || before-after < o.amount.Uint64()) {
			return errOutboundMismatch
		}
		return nil
	}
	if (len(instructions) != 1 && (len(instructions) != 2 || instructions[0].ProgramID != solana.SPLAssociatedTokenAccountProgramID.String())) ||
		ix.ProgramID != solanaTokenProgram || rawString(parsed.Info, "authority") != o.from || rawString(parsed.Info, "amount") != o.amount.String() {
		return errOutboundMismatch
	}
	mint, err := solana.PublicKeyFromBase58(o.token)
	if err != nil {
		return errOutboundMismatch
	}
	for _, account := range []struct{ owner, address string }{{o.from, source}, {o.to, destination}} {
		key, err := solana.PublicKeyFromBase58(account.owner)
		if err != nil {
			return errOutboundMismatch
		}
		ata, _, err := solana.FindAssociatedTokenAddress(key, mint)
		if err != nil || ata.String() != account.address {
			return errOutboundMismatch
		}
		before, hadBefore, err := outboundTokenBalance(keys, tx.Meta.PreTokenBalances, account.address)
		if err != nil {
			return err
		}
		after, hadAfter, err := outboundTokenBalance(keys, tx.Meta.PostTokenBalances, account.address)
		if err != nil {
			return err
		}
		if failed {
			if before != after || hadBefore != hadAfter {
				return errOutboundMismatch
			}
			continue
		}
		created := account.address == destination && len(instructions) == 2
		if !hadAfter || (!hadBefore && !created) {
			return errOutboundMismatch
		}
		if account.address == source {
			before, after = after, before
		}
		if after < before || after-before != o.amount.Uint64() {
			return errOutboundMismatch
		}
	}
	return nil
}

func outboundTokenBalance(keys []solanaAccountKey, balances []solanaTokenBalance, address string) (uint64, bool, error) {
	var amount uint64
	var found bool
	for _, balance := range balances {
		if int(balance.AccountIndex) >= len(keys) {
			return 0, false, errOutboundMismatch
		}
		if keys[balance.AccountIndex].Pubkey != address {
			continue
		}
		if found || balance.UITokenAmount == nil {
			return 0, false, errOutboundMismatch
		}
		n, err := strconv.ParseUint(balance.UITokenAmount.Amount, 10, 64)
		if err != nil {
			return 0, false, errOutboundMismatch
		}
		amount, found = n, true
	}
	return amount, found, nil
}
