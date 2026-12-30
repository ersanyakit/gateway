package handlers

import (
	"context"
	"errors"
	"testing"
	"time"

	"core/constants"
	"core/services/txrescan"
)

func TestParseTxRescanChainAcceptsIDsAndSlugs(t *testing.T) {
	tests := map[string]constants.ChainID{
		"1":            constants.Ethereum,
		"ethereum":     constants.Ethereum,
		"ETHEREUM":     constants.Ethereum,
		"base":         constants.Base,
		"bnbchain":     constants.Binance,
		"bsc":          constants.Binance,
		"bitcoin":      constants.Bitcoin,
		"solana":       constants.Solana,
		"tron":         constants.TRON,
		"tron-testnet": constants.TRONTestnet,
		"nile":         constants.TRONTestnet,
		"tron-nile":    constants.TRONTestnet,
		"shasta":       constants.TRONTestnet,
		"chiliz-spicy": constants.ChilizSpicy,
		"arbitrum-one": constants.Arbitrum,
		"99999998":     constants.TRON,
		"99999997":     constants.TRONTestnet,
		"99999999":     constants.Solana,
	}
	for input, expected := range tests {
		got, err := parseTxRescanChain(input)
		if err != nil {
			t.Fatalf("parseTxRescanChain(%q) error: %v", input, err)
		}
		if got != expected {
			t.Fatalf("parseTxRescanChain(%q) = %d, want %d", input, got, expected)
		}
	}
}

func TestParseTxRescanChainRejectsUnsupportedIDs(t *testing.T) {
	for _, input := range []string{"", "554576", "unknown-chain"} {
		if _, err := parseTxRescanChain(input); err == nil {
			t.Fatalf("parseTxRescanChain(%q) should fail", input)
		}
	}
}

func TestTxRescanMessages(t *testing.T) {
	if txRescanRequestTimeout != 90*time.Second {
		t.Fatalf("txRescanRequestTimeout = %s, want 90s", txRescanRequestTimeout)
	}
	if got := txRescanSuccessMessage(&txrescan.Result{ChainID: constants.Ethereum, Events: 2}); got != "Ethereum ağında 2 transfer kontrol edildi." {
		t.Fatalf("success message = %q", got)
	}
	got := txRescanSuccessMessage(&txrescan.Result{
		ChainID:              constants.TRON,
		Events:               1,
		DepositsMatched:      1,
		TransactionsRecorded: 1,
		DepositsFinalized:    1,
		PaymentsSettled:      1,
	})
	want := "TRON ağında 1 transfer kontrol edildi. 1 transfer kayıtlı bir cüzdanla eşleşti. 1 işlem kaydedildi. 1 transfer kesinleşti. 1 ödeme tamamlandı."
	if got != want {
		t.Fatalf("detailed success message = %q, want %q", got, want)
	}
	got = txRescanSuccessMessage(&txrescan.Result{ChainID: constants.Chiliz, Events: 1, DepositsUnmatched: 1})
	want = "Chiliz ağında 1 transfer kontrol edildi. 1 transfer kayıtlı bir cüzdanla eşleşmediği için bakiyeye eklenmedi."
	if got != want {
		t.Fatalf("unmatched success message = %q, want %q", got, want)
	}
	tests := map[error]string{
		txrescan.ErrTransactionNotFound:        "İşlem seçilen ağda bulunamadı. Ağı ve işlem kimliğini kontrol edin.",
		txrescan.ErrUnauthorizedTx:             "Bu işlemde hesaba eklenebilecek bir transfer bulunamadı. Alıcı adresini ve varlığı kontrol edin.",
		txrescan.ErrUnsupportedChain:           "Bu ağda işlem kontrolü desteklenmiyor.",
		context.DeadlineExceeded:               "Süre dolduğu için işlem sonucu doğrulanamadı. Biraz sonra tekrar deneyin.",
		context.Canceled:                       "Kontrol iptal edildi. İşlem sonucu doğrulanamadı.",
		errors.New("private upstream failure"): "İşlem kontrol edilemedi. Lütfen daha sonra tekrar deneyin.",
	}
	for err, expected := range tests {
		if got := txRescanErrorMessage(err); got != expected {
			t.Fatalf("error message for %v = %q, want %q", err, got, expected)
		}
	}
	wrappedTimeout := errors.New("chiliz https://rpc.chiliz.com request failed: timeout: context deadline exceeded")
	want = "Süre dolduğu için işlem sonucu doğrulanamadı. Biraz sonra tekrar deneyin."
	if got := txRescanErrorMessage(wrappedTimeout); got != want {
		t.Fatalf("wrapped timeout message = %q, want %q", got, want)
	}
}

func TestFirstNonEmptyTrimsForDecisionButReturnsOriginal(t *testing.T) {
	if got := firstNonEmpty("", "   ", " tx "); got != " tx " {
		t.Fatalf("firstNonEmpty = %q", got)
	}
	if got := firstNonEmpty("", " "); got != "" {
		t.Fatalf("empty firstNonEmpty = %q", got)
	}
}
