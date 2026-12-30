package repositories

import (
	"context"
	"errors"
	"strings"
	"testing"

	"core/blockchain"
	"core/constants"
	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestWalletAddressLookupBackfillAndFindWallet(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WalletAddressLookup{}); err != nil {
		t.Fatalf("automigrate wallet lookup: %v", err)
	}

	ctx := context.Background()
	wallet := seedWalletAddressLookupWallet(t, db, "0xAbC123")
	repo := NewWalletAddressLookupRepo(db)
	wallets := NewWalletRepo(NewDomainRepo(NewMerchantRepo(db, nil)))
	count, err := wallets.BackfillAddresses(ctx, blockchain.NewChainFactory())
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if count != 1 {
		t.Fatalf("backfilled wallets = %d, want 1", count)
	}

	found, err := repo.FindWallet(ctx, constants.Ethereum, "0xabc123")
	if err != nil {
		t.Fatalf("find normalized evm wallet: %v", err)
	}
	if found.ID != wallet.ID || found.Domain.ID != wallet.DomainID {
		t.Fatalf("found wallet/domain = %s/%s, want %s/%s", found.ID, found.Domain.ID, wallet.ID, wallet.DomainID)
	}

	counts, err := repo.CountByChain(ctx)
	if err != nil {
		t.Fatalf("count by chain: %v", err)
	}
	if counts[constants.Ethereum] != 1 {
		t.Fatalf("ethereum lookup count = %d, want 1", counts[constants.Ethereum])
	}
}

func TestWalletAddressLookupRejectsConflictingOwnership(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WalletAddressLookup{}); err != nil {
		t.Fatalf("automigrate wallet lookup: %v", err)
	}

	ctx := context.Background()
	first := seedWalletAddressLookupWallet(t, db, "0xAbC123")
	second := seedWalletAddressLookupWallet(t, db, "0xabc123")
	repo := NewWalletAddressLookupRepo(db)
	if err := repo.UpsertWallet(ctx, first); err != nil {
		t.Fatalf("upsert first: %v", err)
	}
	err := repo.UpsertWallet(ctx, second)
	if !errors.Is(err, ErrWalletAddressOwnershipConflict) {
		t.Fatalf("conflict error = %v, want ErrWalletAddressOwnershipConflict", err)
	}
}

type addressBackfillChain struct {
	blockchain.Chain
	calls int
	err   error
}

func (c *addressBackfillChain) CreateHDWallet(context.Context, int, int) (*blockchain.WalletDetails, error) {
	c.calls++
	return &blockchain.WalletDetails{Address: "TRON-shared-address"}, c.err
}

func TestWalletBackfillOnlyDerivesMissingAddressesOnce(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WalletAddressLookup{}, &models.WalletAddressReservation{}, &models.WalletAddress{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	wallet := seedWalletAddressLookupWallet(t, db, "0xAbC123")
	if err := db.Model(&wallet).Update("tron_address", "").Error; err != nil {
		t.Fatal(err)
	}
	chains := blockchain.NewChainFactory()
	chain := &addressBackfillChain{err: errors.New("derivation unavailable")}
	for _, name := range []string{"ethereum", "tron", "tron-testnet"} {
		if err := chains.RegisterChain(name, chain); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewWalletRepo(NewDomainRepo(NewMerchantRepo(db, chains)))
	if _, err := repo.BackfillAddresses(ctx, chains); !errors.Is(err, chain.err) {
		t.Fatalf("expected missing address error, got %v", err)
	}
	chain.calls, chain.err = 0, nil
	if n, err := repo.BackfillAddresses(ctx, chains); n != 1 || err != nil {
		t.Fatalf("backfill count=%d err=%v", n, err)
	}
	for _, id := range []constants.ChainID{constants.TRON, constants.TRONTestnet} {
		found, err := repo.FindByChainAddress(ctx, id, "TRON-shared-address")
		if err != nil || found.ID != wallet.ID || found.EthereumAddress != wallet.EthereumAddress {
			t.Fatalf("chain %d lookup failed for wallet %s: %v", id, wallet.ID, err)
		}
	}
	updates := 0
	if err := db.Callback().Update().Before("gorm:update").Register("test:count_address_updates", func(*gorm.DB) {
		updates++
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.BackfillAddresses(ctx, chains); err != nil {
		t.Fatal(err)
	}
	if chain.calls != 1 || updates != 0 {
		t.Fatalf("derivations=%d repeat updates=%d, want 1 and 0", chain.calls, updates)
	}
}

func TestWalletRepoFindByChainAddressBackfillsLookup(t *testing.T) {
	db := openRepositoryTestDB(t)
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.WalletAddressLookup{}); err != nil {
		t.Fatalf("automigrate wallet lookup: %v", err)
	}

	wallet := seedWalletAddressLookupWallet(t, db, "0xAbC123")
	merchantRepo := NewMerchantRepo(db, nil)
	domainRepo := NewDomainRepo(merchantRepo)
	walletRepo := NewWalletRepo(domainRepo)

	found, err := walletRepo.FindByChainAddress(context.Background(), constants.Ethereum, "0xabc123")
	if err != nil {
		t.Fatalf("find by chain address: %v", err)
	}
	if found.ID != wallet.ID {
		t.Fatalf("found wallet = %s, want %s", found.ID, wallet.ID)
	}

	var rows int64
	if err := db.Model(&models.WalletAddressLookup{}).
		Where(clause.And(eq("chain_id", constants.Ethereum), eq("normalized_address", "0xabc123"))).
		Count(&rows).Error; err != nil {
		t.Fatalf("count lookup rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("lookup rows = %d, want 1", rows)
	}
}

func seedWalletAddressLookupWallet(t *testing.T, db *gorm.DB, evmAddress string) models.Wallet {
	t.Helper()
	merchantID := uuid.New()
	domainID := uuid.New()
	merchant := models.Merchant{ID: merchantID, Name: "Lookup Merchant " + merchantID.String(), Email: merchantID.String() + "@example.test"}
	hdAccountID := 1000 + uint32(domainID[0])<<8 + uint32(domainID[1])
	domain := models.Domain{
		ID:          domainID,
		MerchantID:  merchantID,
		DomainURL:   "lookup-" + domainID.String() + ".example.test",
		APIKey:      "key-" + domainID.String(),
		APISecret:   "secret-" + domainID.String(),
		HDAccountID: hdAccountID,
	}
	walletID := uuid.New()
	addressSuffix := strings.ReplaceAll(walletID.String(), "-", "")
	wallet := models.Wallet{
		ID:                 walletID,
		HDAccountID:        hdAccountID,
		HDAddressId:        uint32(len(evmAddress) + 20),
		MerchantID:         merchantID,
		DomainID:           domainID,
		ProductID:          "wallet:" + domainID.String(),
		UserID:             "user:" + domainID.String(),
		BitcoinAddress:     "btc-" + addressSuffix,
		EthereumAddress:    evmAddress,
		AvalancheAddress:   "avax-" + addressSuffix,
		BinanceAddress:     "bnb-" + addressSuffix,
		BaseAddress:        "base-" + addressSuffix,
		ArbitrumAddress:    "arb-" + addressSuffix,
		UnichainAddress:    "uni-" + addressSuffix,
		TronAddress:        "tron-" + addressSuffix,
		SolanaAddress:      "sol-" + addressSuffix,
		ChilizAddress:      "chz-" + addressSuffix,
		ChilizSpicyAddress: "spicy-" + addressSuffix,
	}
	if err := db.Create(&merchant).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.Create(&domain).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	if err := db.Create(&wallet).Error; err != nil {
		t.Fatalf("seed wallet: %v", err)
	}
	return wallet
}
