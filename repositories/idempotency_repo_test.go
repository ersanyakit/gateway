package repositories

import (
	"context"
	"testing"
	"time"

	"core/models"
	"core/types"

	"github.com/google/uuid"
)

func TestIdempotencyRequestHashIncludesSelectedAssetFields(t *testing.T) {
	orderID := "order-1"
	amount := "10"
	currency := "USD"
	chainID := int64(1)
	symbol := "USDT"
	tokenA := "0x1111111111111111111111111111111111111111"
	tokenB := "0x2222222222222222222222222222222222222222"

	paramsA := types.PaymentCreateParams{
		OrderID:  &orderID,
		Amount:   &amount,
		Currency: &currency,
		ChainID:  &chainID,
		Symbol:   &symbol,
		Token:    &tokenA,
	}
	paramsB := types.PaymentCreateParams{
		OrderID:  &orderID,
		Amount:   &amount,
		Currency: &currency,
		ChainID:  &chainID,
		Symbol:   &symbol,
		Token:    &tokenB,
	}
	if err := paramsA.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := paramsB.Validate(); err != nil {
		t.Fatal(err)
	}

	repo := &IdempotencyRepo{}
	hashA, err := repo.RequestHash(paramsA)
	if err != nil {
		t.Fatal(err)
	}
	hashB, err := repo.RequestHash(paramsB)
	if err != nil {
		t.Fatal(err)
	}
	if hashA == hashB {
		t.Fatal("request hash should change when selected token changes")
	}
}

func TestIdempotencyRequestHashIsStableForSameNormalizedPayload(t *testing.T) {
	orderID := " order-1 "
	amount := "10"
	currency := " usd "
	chainID := int64(1)
	symbol := " usdt "
	token := " 0x1111111111111111111111111111111111111111 "

	paramsA := types.PaymentCreateParams{
		OrderID:  &orderID,
		Amount:   &amount,
		Currency: &currency,
		ChainID:  &chainID,
		Symbol:   &symbol,
		Token:    &token,
	}
	paramsB := types.PaymentCreateParams{
		OrderID:  &orderID,
		Amount:   &amount,
		Currency: &currency,
		ChainID:  &chainID,
		Symbol:   &symbol,
		Token:    &token,
	}
	if err := paramsA.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := paramsB.Validate(); err != nil {
		t.Fatal(err)
	}

	repo := &IdempotencyRepo{}
	hashA, err := repo.RequestHash(paramsA)
	if err != nil {
		t.Fatal(err)
	}
	hashB, err := repo.RequestHash(paramsB)
	if err != nil {
		t.Fatal(err)
	}
	if hashA != hashB {
		t.Fatalf("same normalized payload hash mismatch: %s != %s", hashA, hashB)
	}
}

func TestIdempotencyRepoCompleteResourceStoresGenericReference(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.IdempotencyKey{}); err != nil {
		t.Fatalf("automigrate idempotency keys: %v", err)
	}
	ctx := context.Background()
	repo := NewIdempotencyRepo(db)
	domainID := uuid.New()
	merchantID := uuid.New()
	record, shouldCreate, err := repo.Begin(ctx, domainID, merchantID, "outbound-key", "hash-a", time.Hour)
	if err != nil {
		t.Fatalf("begin idempotency: %v", err)
	}
	if !shouldCreate {
		t.Fatal("new idempotency key should create")
	}
	resourceID := uuid.New()
	if err := repo.CompleteResource(ctx, record.ID, "payout", resourceID, `{"result":"ok"}`); err != nil {
		t.Fatalf("complete resource: %v", err)
	}
	replayed, shouldCreate, err := repo.Begin(ctx, domainID, merchantID, "outbound-key", "hash-a", time.Hour)
	if err != nil {
		t.Fatalf("replay begin: %v", err)
	}
	if shouldCreate {
		t.Fatal("completed idempotency key should replay instead of creating")
	}
	if replayed.ResourceType != "payout" || replayed.ResourceID == nil || *replayed.ResourceID != resourceID || replayed.PaymentSessionID != nil || replayed.ResponseBody == "" {
		t.Fatalf("generic resource reference not preserved: %#v", replayed)
	}
}

func TestFailedKeyHasExactlyOneRetryOwner(t *testing.T) {
	db := openMoneyEventOutboxPostgresTestDB(t)
	if err := db.AutoMigrate(&models.IdempotencyKey{}); err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(8)
	ctx := context.Background()
	domain, merchant := uuid.New(), uuid.New()
	repo := NewIdempotencyRepo(db)
	begin := func() (*models.IdempotencyKey, bool, error) {
		return repo.Begin(ctx, domain, merchant, "same-order", "same-request", time.Hour)
	}
	record, claimed, err := begin()
	if err != nil || !claimed {
		t.Fatalf("first request claimed=%v err=%v", claimed, err)
	}
	if err := repo.Fail(ctx, record.ID, "retry me"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		claimed bool
		err     error
	}
	const n = 16
	start := make(chan struct{})
	results := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() { <-start; _, ok, err := begin(); results <- result{ok, err} }()
	}
	close(start)
	owners := 0
	for i := 0; i < n; i++ {
		got := <-results
		if got.err != nil {
			t.Error(got.err)
		}
		if got.claimed {
			owners++
		}
	}
	if owners != 1 {
		t.Fatalf("retry owners=%d, want 1", owners)
	}
	paymentID := uuid.New()
	if err := repo.Complete(ctx, record.ID, paymentID, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Fail(ctx, record.ID, "late error"); err == nil {
		t.Fatal("late failure replaced completed key")
	}
	replay, claimed, err := begin()
	if err != nil || claimed || replay.ResponseBody != "accepted" || replay.PaymentSessionID == nil || *replay.PaymentSessionID != paymentID {
		t.Fatalf("replay=%+v claimed=%v err=%v", replay, claimed, err)
	}
}
