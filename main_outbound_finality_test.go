package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"core/api/routes"
	"core/application"
	configuration "core/application/configuration"
	"core/blockchain"
	"core/blockchain/chains"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/services/txrescan"

	"github.com/google/uuid"
)

type localPayoutChain struct {
	blockchain.Chain
	url string
}

func (c localPayoutChain) RPCs() []string { return []string{c.url} }

func TestFinalizeExternalWithdrawalWithoutInboundTransaction(t *testing.T) {
	ctx := context.Background()
	t.Setenv("TEST_DATABASE_URL", "sqlite")
	db := testdb.Open(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// No inbound transactions table or transaction repository.
	check(db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WithdrawalRequest{}, &models.LedgerEntry{}, &models.MoneyEventOutbox{}))
	from, to, hash := "0x"+strings.Repeat("11", 20), "0x"+strings.Repeat("22", 20), "0x"+strings.Repeat("ab", 32)
	merchant, domain, wallet := uuid.New(), uuid.New(), uuid.New()
	check(db.Create(&models.Merchant{ID: merchant, Name: "Test", Email: "test@example.org"}).Error)
	check(db.Create(&models.Domain{ID: domain, MerchantID: merchant, HDAccountID: 1, DomainURL: "https://example.org"}).Error)
	check(db.Create(&models.Wallet{ID: wallet, MerchantID: merchant, DomainID: domain, HDAccountID: 1, EthereumAddress: from}).Error)
	ledger := repositories.NewLedgerRepo(db)
	check(ledger.PostStandaloneDepositAvailable(ctx, models.Transaction{
		ID: uuid.New(), UniqueHash: "seed", Hash: "seed", ChainID: constants.Ethereum, Symbol: "ETH", Decimals: 18, Amount: "100",
		MerchantID: &merchant, DomainID: &domain, WalletID: &wallet, Status: models.TransactionStatusConfirmed, Confirmations: 12,
	}))
	repo := repositories.NewWithdrawalRequestRepo(db)
	request := &models.WithdrawalRequest{ID: uuid.New(), MerchantID: merchant, DomainID: &domain, WalletID: wallet,
		Chain: "ethereum", Symbol: "ETH", Decimals: 18, ToAddress: to, AmountRaw: "42", Status: models.WithdrawalStatusPending}
	check(repo.CreateWithHold(ctx, request, ledger))
	_, err := repo.ApproveWithTransfer(ctx, request.ID, "reviewer", ledger, func(*models.WithdrawalRequest) (string, error) { return hash, nil })
	check(err)

	const location = `"blockNumber":"0x64","blockHash":"0xabc","transactionIndex":"0x0"`
	results := map[string]string{
		"eth_getTransactionByHash":  fmt.Sprintf(`{"hash":%q,"chainId":"0x1","from":%q,"to":%q,"value":"0x2a","input":"0x",%s}`, hash, from, to, location),
		"eth_getTransactionReceipt": fmt.Sprintf(`{"transactionHash":%q,"status":"0x1","logs":[],%s}`, hash, location),
		"eth_getBlockByNumber":      fmt.Sprintf(`{"number":"0x64","hash":"0xabc","parentHash":"0x123","transactions":[%q]}`, hash),
	}
	var head atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var call struct {
			ID     int64
			Method string
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Error(err)
			return
		}
		result := results[call.Method]
		if call.Method == "eth_blockNumber" {
			result = fmt.Sprintf(`"0x%x"`, head.Load())
		}
		if result == "" {
			t.Errorf("unexpected RPC %s", call.Method)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":%s}`, call.ID, result)
	}))
	defer server.Close()
	factory := blockchain.NewChainFactory()
	check(factory.RegisterChain("ethereum", localPayoutChain{chains.NewEthereumChain(), server.URL}))
	domains := repositories.NewDomainRepo(repositories.NewMerchantRepo(db, factory))
	verifier := txrescan.New(factory, configuration.NewAssetRegistry(), nil, nil, repositories.NewWalletRepo(domains))
	verifier.Confirmations = func(constants.ChainID) uint { return 3 }
	old := application.CORE
	defer func() { application.CORE = old }()
	application.CORE = &application.App{DB: db, Router: &routes.Router{DomainRepo: domains, WithdrawalRepo: repo, LedgerRepo: ledger, TxRescanService: verifier}}

	for _, step := range []struct {
		height  int32
		status  string
		entries int64
	}{
		{101, models.WithdrawalStatusProcessing, 0},
		{102, models.WithdrawalStatusFinalized, 2}, // one double-entry posting
		{103, models.WithdrawalStatusFinalized, 2},
	} {
		head.Store(step.height)
		finalizeProcessingTransfers(ctx)
		got, err := repo.Find(ctx, request.ID)
		check(err)
		var entries int64
		check(db.Model(&models.LedgerEntry{}).Where(map[string]any{
			"withdrawal_id": request.ID,
			"entry_type":    models.LedgerEntryTypeWithdrawalDebit,
		}).Count(&entries).Error)
		if got.Status != step.status || got.TxHash != hash || entries != step.entries || (got.FinalizedAt != nil) != (step.entries > 0) {
			t.Fatalf("head %d: status=%s hash=%s finalized=%v debit rows=%d", step.height, got.Status, got.TxHash, got.FinalizedAt, entries)
		}
	}
}
