package chains

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"core/blockchain"
	"core/blockchain/walletcore"
	"core/constants"
	"core/services/signer"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	solana "github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/programs/system"
	"github.com/golang/protobuf/proto"
	tronSDK "github.com/okx/go-wallet-sdk/coins/tron"
	"github.com/okx/go-wallet-sdk/coins/tron/pb"
)

const (
	signerMaxEVMGasLimit    = 5_000_000
	signerMaxBitcoinFeeRate = 2_000
	signerProvider          = "gateway-signer"
)

// ErrSignerRejected marks requests whose transaction does not do what the
// request says, or which fall outside the signer's own limits.
var ErrSignerRejected = errors.New("signing request rejected")

var signerPaths = map[constants.ChainID]*regexp.Regexp{
	constants.Bitcoin: regexp.MustCompile(`^m/86'/0'/0'/\d{1,10}/\d{1,10}$`),
	constants.Solana:  regexp.MustCompile(`^m/44'/501'/\d{1,10}'/\d{1,10}'$`),
	constants.TRON:    regexp.MustCompile(`^m/44'/195'/0'/\d{1,10}/\d{1,10}$`),
	constants.Ethereum: regexp.MustCompile(
		`^m/44'/60'/\d{1,10}'/0/\d{1,10}$`),
}

// MnemonicSigner holds the wallet seed in the standalone signer process. It
// decodes every transaction and signs only a plain transfer of the stated
// asset to the stated destination, so a gateway bug or a changed payload
// cannot obtain a signature for anything else. It cannot tell a legitimate
// withdrawal from one requested by an attacker who controls the gateway.
type MnemonicSigner struct {
	mnemonic string
	mode     string
	allowed  map[constants.ChainID]bool
	limits   map[constants.ChainID]*big.Int
}

// NewMnemonicSigner accepts an optional chain allowlist and optional native
// amount limits in raw units.
func NewMnemonicSigner(mnemonic, mode string, allowed []constants.ChainID, limits map[constants.ChainID]*big.Int) (*MnemonicSigner, error) {
	mnemonic = strings.Join(strings.Fields(mnemonic), " ")
	if walletcore.IsFallbackBuild() {
		return nil, errors.New("the signer requires the native Trust Wallet Core build")
	}
	if !walletcore.ValidateMnemonic(mnemonic) {
		return nil, errors.New("invalid mnemonic")
	}
	if !signer.IsExternalMode(mode) {
		return nil, errors.New("signer mode must be an external custody mode")
	}
	if len(allowed) == 0 {
		allowed = constants.AllChainIDs()
	}
	s := &MnemonicSigner{mnemonic: mnemonic, mode: signer.NormalizeMode(mode), allowed: make(map[constants.ChainID]bool), limits: limits}
	for _, id := range allowed {
		if !constants.IsSupportedChainID(id) {
			return nil, fmt.Errorf("unsupported chain %d", id)
		}
		s.allowed[id] = true
	}
	return s, nil
}

func (s *MnemonicSigner) Health(context.Context) signer.AdapterHealth {
	return signer.AdapterHealth{Ready: true, Mode: s.mode, Provider: signerProvider}
}

func (s *MnemonicSigner) DeriveAddress(_ context.Context, req signer.DeriveAddressRequest) (signer.DeriveAddressResponse, error) {
	wallet, err := s.wallet(constants.ChainID(req.ChainID), req.Chain, req.DerivationPath)
	if err != nil {
		return signer.DeriveAddressResponse{}, err
	}
	return signer.DeriveAddressResponse{
		Address: wallet.Address, KeyReference: req.KeyReference, DerivationPath: strings.TrimSpace(req.DerivationPath),
		SignerMode: s.mode, CustodyProvider: signerProvider,
	}, nil
}

func (s *MnemonicSigner) KeyReference(_ context.Context, req signer.DeriveAddressRequest) (string, error) {
	return req.KeyReference, nil
}

func (s *MnemonicSigner) SignMessage(context.Context, signer.SignMessageRequest) (signer.SignMessageResponse, error) {
	return signer.SignMessageResponse{}, fmt.Errorf("%w: message signing is not supported", ErrSignerRejected)
}

func (s *MnemonicSigner) SignTransaction(_ context.Context, req signer.SignTransactionRequest) (signer.SignTransactionResponse, error) {
	var none signer.SignTransactionResponse
	id := constants.ChainID(req.ChainID)
	var envelope struct {
		externalSigningEnvelope
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(req.UnsignedPayload, &envelope); err != nil {
		return none, fmt.Errorf("%w: unreadable envelope", ErrSignerRejected)
	}
	if envelope.Format != "gateway.external_signing.v1" || envelope.Chain != req.Chain || envelope.ChainID != req.ChainID ||
		envelope.DerivationPath != req.DerivationPath || envelope.Intent != req.Intent ||
		envelope.AmountRaw != req.AmountRaw || envelope.Destination != req.Destination {
		return none, fmt.Errorf("%w: envelope differs from the request", ErrSignerRejected)
	}
	switch req.Intent {
	case "transfer.native", "sweep.native", "prefund.native", "transfer.token", "sweep.token":
	default:
		return none, fmt.Errorf("%w: unsupported intent", ErrSignerRejected)
	}
	wallet, err := s.wallet(id, req.Chain, req.DerivationPath)
	if err != nil {
		return none, err
	}
	order := signingOrder{chain: id, wallet: *wallet, token: strings.HasSuffix(req.Intent, ".token"), destination: req.Destination, amount: req.AmountRaw, limit: s.limits[id]}
	var signed []byte
	switch {
	case id == constants.Bitcoin:
		signed, err = order.signBitcoin(envelope.Payload)
	case id == constants.Solana:
		signed, err = order.signSolana(envelope.Payload)
	case constants.IsTRONChain(id):
		signed, err = order.signTron(envelope.Payload)
	default:
		signed, err = order.signEVM(envelope.Payload)
	}
	if err != nil {
		return none, err
	}
	return signer.SignTransactionResponse{SignedPayload: signed, BinaryPayload: true, KeyReference: req.KeyReference}, nil
}

func (s *MnemonicSigner) wallet(id constants.ChainID, name, path string) (*walletcore.DerivedWallet, error) {
	if !s.allowed[id] || constants.ChainName(id) != name {
		return nil, fmt.Errorf("%w: chain is not enabled", ErrSignerRejected)
	}
	family := constants.Ethereum
	switch {
	case id == constants.Bitcoin, id == constants.Solana:
		family = id
	case constants.IsTRONChain(id):
		family = constants.TRON
	}
	if !signerPaths[family].MatchString(path) {
		return nil, fmt.Errorf("%w: derivation path is not a gateway wallet", ErrSignerRejected)
	}
	return walletcore.DeriveWallet(s.mnemonic, path, id)
}

type signingOrder struct {
	chain       constants.ChainID
	wallet      walletcore.DerivedWallet
	token       bool
	destination string
	amount      string // raw units, or "max" for sweeps built by the gateway
	limit       *big.Int
}

// approve compares the amount found in the transaction with the request.
func (o signingOrder) approve(actual *big.Int) error {
	if actual == nil || actual.Sign() <= 0 {
		return fmt.Errorf("%w: amount is not positive", ErrSignerRejected)
	}
	if o.amount != "max" && o.amount != actual.String() {
		return fmt.Errorf("%w: amount differs from the request", ErrSignerRejected)
	}
	if !o.token && o.limit != nil && actual.Cmp(o.limit) > 0 {
		return fmt.Errorf("%w: amount is above the signer limit", ErrSignerRejected)
	}
	return nil
}

func (o signingOrder) key() ([]byte, error) { return hex.DecodeString(o.wallet.PrivateKey) }

func (o signingOrder) signEVM(raw json.RawMessage) ([]byte, error) {
	var p struct {
		Format   string `json:"format"`
		Nonce    uint64 `json:"nonce"`
		GasPrice string `json:"gas_price"`
		GasLimit uint64 `json:"gas_limit"`
		To       string `json:"to"`
		Value    string `json:"value"`
		Data     string `json:"data"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Format != "evm_legacy_unsigned_transaction.v1" {
		return nil, fmt.Errorf("%w: unreadable EVM payload", ErrSignerRejected)
	}
	price, priceOK := new(big.Int).SetString(p.GasPrice, 10)
	value, valueOK := new(big.Int).SetString(p.Value, 10)
	data, err := hex.DecodeString(strings.TrimPrefix(p.Data, "0x"))
	if !priceOK || !valueOK || err != nil || price.Sign() <= 0 || p.GasLimit == 0 || p.GasLimit > signerMaxEVMGasLimit ||
		!common.IsHexAddress(p.To) || !common.IsHexAddress(o.destination) || common.HexToAddress(o.destination) == (common.Address{}) {
		return nil, fmt.Errorf("%w: invalid EVM transaction", ErrSignerRejected)
	}
	amount := value
	if o.token {
		if value.Sign() != 0 || len(data) != 68 {
			return nil, fmt.Errorf("%w: not a token transfer", ErrSignerRejected)
		}
		amount = new(big.Int).SetBytes(data[36:])
		if !bytesEqual(data, evmERC20TransferData(o.destination, amount)) {
			return nil, fmt.Errorf("%w: token destination differs from the request", ErrSignerRejected)
		}
	} else if len(data) != 0 || common.HexToAddress(p.To) != common.HexToAddress(o.destination) {
		return nil, fmt.Errorf("%w: destination differs from the request", ErrSignerRejected)
	}
	if err := o.approve(amount); err != nil {
		return nil, err
	}
	seed, err := o.key()
	if err != nil {
		return nil, err
	}
	key, err := crypto.ToECDSA(seed)
	if err != nil {
		return nil, err
	}
	to := common.HexToAddress(p.To)
	tx, err := types.SignNewTx(key, types.LatestSignerForChainID(big.NewInt(int64(o.chain))), &types.LegacyTx{
		Nonce: p.Nonce, GasPrice: price, Gas: p.GasLimit, To: &to, Value: value, Data: data,
	})
	if err != nil {
		return nil, err
	}
	return tx.MarshalBinary()
}

func (o signingOrder) signBitcoin(raw json.RawMessage) ([]byte, error) {
	var p struct {
		Format  string    `json:"format"`
		Source  string    `json:"source_address"`
		To      string    `json:"to_address"`
		Amount  int64     `json:"amount_sat"`
		UseMax  bool      `json:"use_max"`
		FeeRate int64     `json:"fee_rate_sat_vb"`
		UTXOs   []btcUTXO `json:"utxos"`
	}
	// The payload lists confirmation per input as a plain flag, which btcUTXO
	// does not read. It has no effect on the signature.
	if json.Unmarshal(raw, &p) != nil || p.Format != "bitcoin_unsigned_transaction.v1" || o.token {
		return nil, fmt.Errorf("%w: unreadable Bitcoin payload", ErrSignerRejected)
	}
	if p.Source != o.wallet.Address || p.To != o.destination || p.UseMax != (o.amount == "max") || p.FeeRate <= 0 || p.FeeRate > signerMaxBitcoinFeeRate {
		return nil, fmt.Errorf("%w: Bitcoin transaction differs from the request", ErrSignerRejected)
	}
	amount := p.Amount
	if p.UseMax {
		// A sweep spends every input, so the limit applies to their total.
		amount = 0
		for _, input := range p.UTXOs {
			if input.Value <= 0 || amount > 21_000_000*100_000_000-input.Value {
				return nil, fmt.Errorf("%w: invalid Bitcoin input", ErrSignerRejected)
			}
			amount += input.Value
		}
		if amount != p.Amount {
			return nil, fmt.Errorf("%w: Bitcoin sweep total differs from its inputs", ErrSignerRejected)
		}
	}
	if err := o.approve(big.NewInt(amount)); err != nil {
		return nil, err
	}
	key, err := o.key()
	if err != nil {
		return nil, err
	}
	signed, _, err := NewBitcoinChain().signBitcoinWithTrustWallet(blockchain.WalletDetails{Address: o.wallet.Address}, key, p.To, p.Amount, p.UseMax, p.UTXOs, p.FeeRate)
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(signed)
}

func (o signingOrder) signTron(raw json.RawMessage) ([]byte, error) {
	var p struct {
		Format string `json:"format"`
		Source string `json:"source_address"`
		Raw    string `json:"raw_transaction_hex"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Format != "tron_raw_transaction.v1" || p.Source != o.wallet.Address {
		return nil, fmt.Errorf("%w: unreadable TRON payload", ErrSignerRejected)
	}
	if _, err := hex.DecodeString(p.Raw); err != nil {
		return nil, fmt.Errorf("%w: invalid TRON transaction", ErrSignerRejected)
	}
	tx, err := tronSDK.ParseTxStr(p.Raw)
	owner, ownerErr := tronSDK.GetAddressHash(o.wallet.Address)
	to, toErr := tronSDK.GetAddressHash(o.destination)
	if err != nil || ownerErr != nil || toErr != nil || len(tx.Signature) != 0 || len(tx.GetRawData().GetContract()) != 1 {
		return nil, fmt.Errorf("%w: invalid TRON transaction", ErrSignerRejected)
	}
	contract := tx.GetRawData().GetContract()[0]
	var amount *big.Int
	if o.token {
		var call pb.TriggerSmartContract
		if contract.GetType() != pb.Transaction_Contract_TriggerSmartContract || proto.Unmarshal(contract.GetParameter().GetValue(), &call) != nil ||
			!bytesEqual(call.GetOwnerAddress(), owner) || call.GetCallValue() != 0 || call.GetCallTokenValue() != 0 || len(call.GetData()) != 68 {
			return nil, fmt.Errorf("%w: not a TRC-20 transfer", ErrSignerRejected)
		}
		amount = new(big.Int).SetBytes(call.GetData()[36:])
		// The account hash is the address without its network prefix byte. A
		// caller may keep that prefix in the padded argument.
		data := call.GetData()
		prefix := new(big.Int).SetBytes(data[4:16])
		if hex.EncodeToString(data[:4]) != "a9059cbb" || !bytesEqual(data[16:36], to[len(to)-20:]) || prefix.Sign() != 0 && prefix.Int64() != 0x41 {
			return nil, fmt.Errorf("%w: token destination differs from the request", ErrSignerRejected)
		}
	} else {
		var transfer pb.TransferContract
		if contract.GetType() != pb.Transaction_Contract_TransferContract || proto.Unmarshal(contract.GetParameter().GetValue(), &transfer) != nil ||
			!bytesEqual(transfer.GetOwnerAddress(), owner) || !bytesEqual(transfer.GetToAddress(), to) {
			return nil, fmt.Errorf("%w: destination differs from the request", ErrSignerRejected)
		}
		amount = big.NewInt(transfer.GetAmount())
	}
	if err := o.approve(amount); err != nil {
		return nil, err
	}
	seed, err := o.key()
	if err != nil {
		return nil, err
	}
	key, err := crypto.ToECDSA(seed)
	if err != nil {
		return nil, err
	}
	signed, err := tronSignRawTransaction(p.Raw, key)
	if err != nil {
		return nil, err
	}
	return hex.DecodeString(signed)
}

func (o signingOrder) signSolana(raw json.RawMessage) ([]byte, error) {
	var p struct {
		Format string `json:"format"`
		Source string `json:"source_address"`
		Mint   string `json:"token_mint"`
		Tx     string `json:"unsigned_transaction_base64"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Format != "solana_unsigned_transaction.v1" || p.Source != o.wallet.Address {
		return nil, fmt.Errorf("%w: unreadable Solana payload", ErrSignerRejected)
	}
	wire, err := base64.StdEncoding.DecodeString(p.Tx)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid Solana transaction", ErrSignerRejected)
	}
	tx, err := solana.TransactionFromBytes(wire)
	from, fromErr := solana.PublicKeyFromBase58(o.wallet.Address)
	to, toErr := solana.PublicKeyFromBase58(o.destination)
	if err != nil || fromErr != nil || toErr != nil || tx.Message.Header.NumRequiredSignatures != 1 ||
		len(tx.Message.AccountKeys) == 0 || !tx.Message.AccountKeys[0].Equals(from) || tx.Message.IsVersioned() {
		return nil, fmt.Errorf("%w: invalid Solana transaction", ErrSignerRejected)
	}
	amount, err := solanaTransferAmount(tx, from, to, p.Mint, o.token)
	if err != nil {
		return nil, err
	}
	if err := o.approve(new(big.Int).SetUint64(amount)); err != nil {
		return nil, err
	}
	seed, err := o.key()
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("invalid Solana signing key")
	}
	key := solana.PrivateKey(ed25519.NewKeyFromSeed(seed))
	tx.Signatures = nil
	if _, err := tx.Sign(func(account solana.PublicKey) *solana.PrivateKey {
		if account.Equals(from) {
			return &key
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return tx.MarshalBinary()
}

// solanaTransferAmount accepts one transfer, preceded for tokens by creation
// of the destination's token account, and nothing else.
func solanaTransferAmount(tx *solana.Transaction, from, to solana.PublicKey, mintAddress string, token bool) (uint64, error) {
	reject := func(reason string) (uint64, error) { return 0, fmt.Errorf("%w: %s", ErrSignerRejected, reason) }
	type instruction struct {
		program  solana.PublicKey
		accounts []*solana.AccountMeta
		data     []byte
	}
	var list []instruction
	for _, compiled := range tx.Message.Instructions {
		program, err := tx.Message.Program(compiled.ProgramIDIndex)
		if err != nil {
			return reject("unknown Solana program")
		}
		accounts, err := compiled.ResolveInstructionAccounts(&tx.Message)
		if err != nil {
			return reject("unknown Solana account")
		}
		list = append(list, instruction{program, accounts, compiled.Data})
	}
	if !token {
		if len(list) != 1 || !list[0].program.Equals(solana.SystemProgramID) {
			return reject("not a native transfer")
		}
		decoded, err := system.DecodeInstruction(list[0].accounts, list[0].data)
		if err != nil {
			return reject("not a native transfer")
		}
		transfer, ok := decoded.Impl.(*system.Transfer)
		if !ok || transfer.Lamports == nil || len(list[0].accounts) != 2 || !list[0].accounts[0].PublicKey.Equals(from) || !list[0].accounts[1].PublicKey.Equals(to) {
			return reject("destination differs from the request")
		}
		return *transfer.Lamports, nil
	}
	mint, err := solana.PublicKeyFromBase58(mintAddress)
	if err != nil {
		return reject("token mint is missing")
	}
	source, _, sourceErr := solana.FindAssociatedTokenAddress(from, mint)
	target, _, targetErr := solana.FindAssociatedTokenAddress(to, mint)
	if sourceErr != nil || targetErr != nil {
		return reject("invalid token account")
	}
	if len(list) == 2 {
		create := list[0]
		if !create.program.Equals(solana.SPLAssociatedTokenAccountProgramID) || len(create.data) > 1 || len(create.data) == 1 && create.data[0] > 1 || len(create.accounts) < 4 ||
			!create.accounts[0].PublicKey.Equals(from) || !create.accounts[1].PublicKey.Equals(target) || !create.accounts[2].PublicKey.Equals(to) || !create.accounts[3].PublicKey.Equals(mint) {
			return reject("unexpected token account creation")
		}
		list = list[1:]
	}
	// SPL Token instruction 3 is Transfer: one tag byte and a 64-bit amount.
	if len(list) != 1 || !list[0].program.Equals(solana.TokenProgramID) || len(list[0].data) != 9 || list[0].data[0] != 3 || len(list[0].accounts) != 3 ||
		!list[0].accounts[0].PublicKey.Equals(source) || !list[0].accounts[1].PublicKey.Equals(target) || !list[0].accounts[2].PublicKey.Equals(from) {
		return reject("not a token transfer to the requested owner")
	}
	var amount uint64
	for i := 8; i > 0; i-- {
		amount = amount<<8 | uint64(list[0].data[i])
	}
	return amount, nil
}

// ParseSignerLimits reads "chain_id=raw_amount" pairs separated by commas.
func ParseSignerLimits(value string) (map[constants.ChainID]*big.Int, error) {
	limits := make(map[constants.ChainID]*big.Int)
	for _, pair := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' }) {
		chain, raw, ok := strings.Cut(pair, "=")
		id, err := strconv.ParseInt(chain, 10, 64)
		amount, valid := new(big.Int).SetString(raw, 10)
		if !ok || err != nil || !valid || amount.Sign() <= 0 || !constants.IsSupportedChainID(constants.ChainID(id)) {
			return nil, errors.New("signer limits must look like 1=1000000000000000000,0=5000000")
		}
		limits[constants.ChainID(id)] = amount
	}
	return limits, nil
}
