package chains

import (
	"bytes"
	"fmt"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// Bind the signer's response to the inputs already reserved by this request,
// the intended recipient, our own change address and the approved fee rate.
func verifyBitcoinCustodyTransaction(raw []byte, source, destination string, amount int64, sweep bool, inputs []btcUTXO, rate int64) (string, error) {
	reader := bytes.NewReader(raw)
	var tx wire.MsgTx
	if err := tx.Deserialize(reader); err != nil || reader.Len() != 0 || len(inputs) == 0 || len(tx.TxIn) != len(inputs) {
		return "", fmt.Errorf("invalid signed bitcoin transaction or input count")
	}
	sourceScript, err := bitcoinSourceScript(source)
	if err != nil {
		return "", err
	}
	address, err := btcutil.DecodeAddress(destination, &chaincfg.MainNetParams)
	if err != nil || !address.IsForNet(&chaincfg.MainNetParams) {
		return "", fmt.Errorf("invalid bitcoin recipient")
	}
	recipientScript, err := txscript.PayToAddrScript(address)
	if err != nil {
		return "", err
	}
	available := make(map[wire.OutPoint]*wire.TxOut, len(inputs))
	var total int64
	for _, u := range inputs {
		hash, err := bitcoinTrustWalletOutPointHash(u.Txid)
		if err != nil || !u.Status.Confirmed || u.Value <= 0 || u.Value > btcutil.MaxSatoshi-total {
			return "", fmt.Errorf("invalid reserved bitcoin input")
		}
		point := wire.OutPoint{Index: u.Vout}
		copy(point.Hash[:], hash)
		available[point] = wire.NewTxOut(u.Value, sourceScript)
		total += u.Value
	}
	prev := txscript.NewMultiPrevOutFetcher(nil)
	for _, input := range tx.TxIn {
		point := input.PreviousOutPoint
		if available[point] == nil {
			return "", fmt.Errorf("bitcoin signer returned unexpected or duplicate input")
		}
		prev.AddPrevOut(point, available[point])
		delete(available, point)
	}
	var sent, change int64
	for _, output := range tx.TxOut {
		switch {
		case output.Value <= 0 || output.Value > total-sent-change:
			return "", fmt.Errorf("invalid signed bitcoin output amount")
		case sent == 0 && bytes.Equal(output.PkScript, recipientScript):
			sent = output.Value
		case !sweep && change == 0 && bytes.Equal(output.PkScript, sourceScript):
			change = output.Value
		default:
			return "", fmt.Errorf("bitcoin signer returned unexpected destination")
		}
	}
	if sent <= 0 || (!sweep && sent != amount) || (sweep && total != amount) {
		return "", fmt.Errorf("bitcoin signer returned an unexpected transfer amount")
	}
	outputs := 2
	if sweep {
		outputs = 1
	}
	limit, err := btcEstimateFeeAtRate(len(inputs), outputs, rate)
	if err != nil {
		return "", err
	}
	fee := total - sent - change
	// A remainder below the builder's dust threshold may be folded into the fee.
	if fee <= 0 || (fee > limit && (sweep || change != 0 || fee-limit >= 546)) {
		return "", fmt.Errorf("bitcoin signer returned an unexpected fee")
	}
	hashes := txscript.NewTxSigHashes(&tx, prev)
	for index, input := range tx.TxIn {
		prevOut := prev.FetchPrevOutput(input.PreviousOutPoint)
		engine, err := txscript.NewEngine(sourceScript, &tx, index, txscript.StandardVerifyFlags, nil, hashes, prevOut.Value, prev)
		if err != nil || engine.Execute() != nil {
			return "", fmt.Errorf("invalid bitcoin signer signature for input %d", index)
		}
	}
	return tx.TxHash().String(), nil
}
