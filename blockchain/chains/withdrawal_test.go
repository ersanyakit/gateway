package chains_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	configuration "core/application/configuration"
	"core/blockchain"
	"core/blockchain/chains"
	"core/constants"
	"core/services/chainresource"
	"core/services/signer"
)

func TestRegisteredWithdrawalRoutes(t *testing.T) {
	// Stop at the policy boundary, before any signing or RPC connection.
	t.Setenv("APP_ENV", "production")
	t.Setenv("SIGNER_MODE", "software")
	ctx := chainresource.WithDatabaseReservation(context.Background())
	factory := configuration.NewChainFactory()
	var audit strings.Builder
	t.Cleanup(signer.SetAuditOutput(&audit))
	for _, id := range constants.AllChainIDs() {
		t.Run(constants.ChainName(id), func(t *testing.T) {
			chain, err := factory.GetChainByID(id)
			if err != nil {
				t.Fatal(err)
			}
			from, to, contract := "0x"+strings.Repeat("11", 20), "0x"+strings.Repeat("22", 20), "0x"+strings.Repeat("33", 20)
			switch id {
			case constants.TRON, constants.TRONTestnet:
				from, to, contract = "TLa2f6VPqDgRE67v1736s7bJ8Ray5wYjU7", "TJRabPrwbZy45sbavfcjinPJC18kjpRTv8", "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
			case constants.Solana:
				from, to, contract = "So11111111111111111111111111111111111111112", "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA", "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
			case constants.Bitcoin:
				from, to, contract = "1BoatSLRHtKNngkdXEeobR76b53LETtpyT", "1BitcoinEaterAddressDontSendf59kuE", ""
			}
			wallet := blockchain.WalletDetails{Address: from}
			for _, kind := range []string{"native", "token"} {
				withdraw := func(amount string) error {
					if kind == "native" {
						_, err := chain.Withdraw(ctx, wallet, amount, to)
						return err
					}
					_, err := chain.WithdrawToken(ctx, wallet, contract, amount, to)
					return err
				}
				audit.Reset()
				if id == constants.Bitcoin && kind == "token" {
					if err := withdraw("42"); err == nil || !strings.Contains(err.Error(), "does not support token withdrawal") || audit.Len() != 0 {
						t.Fatalf("bitcoin token withdrawal error = %v", err)
					}
					continue
				}
				if err := withdraw("0"); err == nil || audit.Len() != 0 {
					t.Fatalf("%s zero amount reached signer or was accepted: %v", kind, err)
				}
				if err := withdraw("42"); !errors.Is(err, signer.ErrProductionSoftwareSignerDisabled) {
					t.Fatalf("%s withdrawal error = %v, want signer policy denial", kind, err)
				}
				for _, field := range []string{"chain=" + chain.Name(), fmt.Sprintf("chain_id=%d", id), "intent=transfer." + kind, "amount_raw=42", "destination=" + to} {
					if !strings.Contains(audit.String(), field+" ") {
						t.Fatalf("missing %q in %q", field, audit.String())
					}
				}
			}
		})
	}
}

func TestSolanaWithdrawalRejectsSystemProgram(t *testing.T) {
	chain := chains.NewSolanaChain()
	chain.RPCHttp = nil
	wallet := blockchain.WalletDetails{Address: "So11111111111111111111111111111111111111112"}
	const systemProgram = "11111111111111111111111111111111"
	if _, err := chain.Withdraw(context.Background(), wallet, "42", systemProgram); err == nil || !strings.Contains(err.Error(), "invalid solana recipient") {
		t.Fatalf("native withdrawal error = %v", err)
	}
	if _, err := chain.WithdrawToken(context.Background(), wallet, wallet.Address, "42", systemProgram); err == nil || !strings.Contains(err.Error(), "invalid solana recipient") {
		t.Fatalf("token withdrawal error = %v", err)
	}
}
