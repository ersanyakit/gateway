package handlers

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"core/asset"
	"core/blockchain"
	"core/constants"
	"core/helpers"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type historyFixture struct {
	db          *gorm.DB
	app         *fiber.App
	deps        V1APIDeps
	wallet      models.Wallet
	otherDomain uuid.UUID
}

func newHistoryFixture(t *testing.T) historyFixture {
	t.Helper()
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	t.Setenv("MASTER_KEY", "history-test-key")
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}, &models.PaymentSession{}, &models.APISignedRequestReplay{}, &models.IdempotencyKey{}, &models.PriceQuote{}, &models.WebhookDelivery{}, &models.WebhookResourceSequence{}); err != nil {
		t.Fatal(err)
	}
	merchant := models.Merchant{ID: uuid.New(), Email: "test@example.test", Name: "Test", IsActive: true}
	if err := db.Create(&merchant).Error; err != nil {
		t.Fatal(err)
	}
	secret, err := helpers.HMACSecret("test-secret")
	if err != nil {
		t.Fatal(err)
	}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, APIKey: "key-1", APISecret: secret, APIScopes: models.DefaultDomainAPIScopesCSV(), HDAccountID: 1, DomainURL: "a.test", WebhookURL: "https://example.test/callback"}
	other := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, APIKey: "key-2", APISecret: "other", APIScopes: models.DomainAPIScopeRead, HDAccountID: 2, DomainURL: "b.test"}
	wallet := models.Wallet{ID: uuid.New(), MerchantID: merchant.ID, DomainID: domain.ID, HDAccountID: 1, HDAddressId: 1, EthereumAddress: "0x2222222222222222222222222222222222222222"}
	for _, row := range []any{&domain, &other, &wallet} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	deps := V1APIDeps{DomainRepo: repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil)), PaymentRepo: repositories.NewPaymentRepo(db), IdempotencyRepo: repositories.NewIdempotencyRepo(db), WebhookDeliveryRepo: repositories.NewWebhookDeliveryRepo(db)}
	app := fiber.New()
	app.Get("/history", HandleV1PaymentHistory(deps))
	app.Get("/stats", HandleV1PaymentStatistics(deps))
	app.Post("/cancel", HandleV1PaymentCancel(deps))
	return historyFixture{db, app, deps, wallet, other.ID}
}

func (f historyFixture) seed(t *testing.T, session models.PaymentSession) {
	t.Helper()
	session.MerchantID = f.wallet.MerchantID
	if session.DomainID == uuid.Nil {
		session.DomainID = f.wallet.DomainID
	}
	session.WalletID = f.wallet.ID
	session.Amount = "12.00"
	session.Currency = "USD"
	if session.OrderID == "" {
		session.OrderID = session.SessionToken
	}
	if err := f.deps.PaymentRepo.Create(context.Background(), &session); err != nil {
		t.Fatal(err)
	}
}

func (f historyFixture) get(t *testing.T, path string, want int) (http.Header, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-API-Key", "key-1")
	resp, err := f.app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		t.Fatalf("GET %s status %d, want %d, error %v body %s", path, resp.StatusCode, want, err, body)
	}
	return resp.Header, body
}

func TestPaymentReportingFiltersAndCSV(t *testing.T) {
	f := newHistoryFixture(t)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 1)
	last := end.Add(-time.Microsecond)
	btc := constants.Bitcoin
	session := models.PaymentSession{OrderID: "=unsafe,order", UserID: "u-1", SelectedChainID: &btc, SelectedSymbol: "BTC", CreatedAt: start, Status: models.PaymentStatusPaid, MatchedAmountRaw: "900719925474099312345", PaidAt: &last, SessionToken: "secret-track"}
	f.seed(t, session)
	session.SessionToken = "foreign"
	session.DomainID = f.otherDomain
	f.seed(t, session)
	f.seed(t, models.PaymentSession{SessionToken: "day-two", Status: models.PaymentStatusPaid, CreatedAt: end, PaidAt: &end})
	f.seed(t, models.PaymentSession{SessionToken: "stale", Status: models.PaymentStatusPending, CreatedAt: start, ExpiresAt: &last})
	f.seed(t, models.PaymentSession{SessionToken: "donation", LinkType: models.PaymentLinkTypeDonation, Status: models.PaymentStatusExpired, CreatedAt: start, ExpiresAt: &last})
	path := "/history?created_from=2026-07-01&created_to=2026-07-01&paid_from=2026-07-01&paid_to=2026-07-02T00:00:00Z&status=paid&chain_id=0&symbol=btc&user_id=u-1&order_id=%3Dunsafe%2Corder"
	_, body := f.get(t, path, 200)
	var history types.V1PaymentHistoryResponse
	if err := json.Unmarshal(body, &history); err != nil || history.Data.Total != 1 || len(history.Data.Payments) != 1 || history.Data.Payments[0].TrackID != "secret-track" || !history.Data.Payments[0].Terminal {
		t.Fatalf("history=%s err=%v", body, err)
	}
	headers, body := f.get(t, path+"&format=csv", 200)
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][1] != "'=unsafe,order" || rows[1][15] != session.MatchedAmountRaw || headers.Get("X-Total-Count") != "1" || headers.Get("Cache-Control") != "no-store" || bytes.Contains(body, []byte("secret-track")) {
		t.Fatalf("csv=%s headers=%+v err=%v", body, headers, err)
	}
	_, body = f.get(t, "/stats?created_to=2026-07-01", 200)
	var stats types.V1PaymentStatisticsResponse
	if err := json.Unmarshal(body, &stats); err != nil || stats.Data.Total != 3 {
		t.Fatalf("stats=%s err=%v", body, err)
	}
	counts := map[string]int64{}
	for _, s := range stats.Data.Statuses {
		counts[s.Status] = s.Count
	}
	if counts["paid"] != 1 || counts["pending"] != 1 || counts["expired"] != 1 {
		t.Fatalf("stats=%s", body)
	}
	for status, token := range map[string]string{"expired": "stale", "pending": "donation"} {
		_, body = f.get(t, "/history?status="+status, 200)
		if err := json.Unmarshal(body, &history); err != nil || history.Data.Total != 1 || history.Data.Payments[0].TrackID != token {
			t.Fatalf("history=%s err=%v", body, err)
		}
	}
	seen := map[string]bool{}
	for i := 1; i <= 4; i++ {
		_, body = f.get(t, "/history?sort=created_at_asc&limit=1&page="+strconv.Itoa(i), 200)
		if err := json.Unmarshal(body, &history); err != nil || history.Data.Total != 4 || len(history.Data.Payments) != 1 {
			t.Fatalf("page=%s err=%v", body, err)
		}
		token := history.Data.Payments[0].TrackID
		if seen[token] || token == "foreign" || (i == 4 && token != "day-two") {
			t.Fatalf("page=%d token=%s", i, token)
		}
		seen[token] = true
	}
	for _, q := range []string{"chain_id=-1", "status=unknown", "created_from=2026-02-30", "paid_from=2026-07-01&paid_to=2026-06-30", "sort=bad", "format=xml", "page=9223372036854775807", "page=0", "page=foo", "limit=-1", "limit=x"} {
		f.get(t, "/history?"+q, 400)
	}
}

func TestPaymentCancelScopedAndIdempotent(t *testing.T) {
	f := newHistoryFixture(t)
	hash := "tx"
	exp := time.Now().Add(-time.Minute)
	for _, s := range []models.PaymentSession{
		{SessionToken: "cancel-me"}, {SessionToken: "paid", Status: models.PaymentStatusPaid},
		{SessionToken: "foreign", DomainID: f.otherDomain}, {SessionToken: "expired", ExpiresAt: &exp},
		{SessionToken: "matched", MatchedAmountRaw: "20"}, {SessionToken: "new-state", Status: "unrecognized"}, {SessionToken: "partial", Status: models.PaymentStatusPartialPaid}, {SessionToken: "confirming", Status: models.PaymentStatusAwaitingPayment, TxHash: &hash},
	} {
		f.seed(t, s)
	}
	post := func(key, track string, offset int, want int) {
		t.Helper()
		body := []byte(`{"track_id":"` + track + `"}`)
		req := httptest.NewRequest("POST", "/cancel", bytes.NewReader(body))
		ts := strconv.FormatInt(time.Now().Unix()+int64(offset), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", key)
		req.Header.Set("X-API-Secret", "test-secret")
		req.Header.Set("X-Gateway-Timestamp", ts)
		req.Header.Set("X-Gateway-Signature", helpers.GenerateRequestSignature("test-secret", "POST", "/cancel", ts, body))
		resp, err := f.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			data, _ := io.ReadAll(resp.Body)
			t.Fatalf("cancel %s got %d want %d body=%s", track, resp.StatusCode, want, data)
		}
	}
	post("key-2", "cancel-me", 0, 401)
	post("key-1", "foreign", 0, 404)
	for _, token := range []string{"paid", "expired", "partial", "confirming", "matched", "new-state"} {
		post("key-1", token, 0, 409)
	}
	post("key-1", "cancel-me", 0, 200)
	first, err := f.deps.PaymentRepo.FindByToken(context.Background(), "cancel-me")
	if err != nil || first.Status != models.PaymentStatusCanceled || first.WebhookEvent != constants.WebhookEventPaymentFailed {
		t.Fatalf("canceled=%+v err=%v", first, err)
	}
	post("key-1", "cancel-me", 2, 200)
	var deliveries []models.WebhookDelivery
	if err := f.db.Find(&deliveries).Error; err != nil || len(deliveries) != 1 ||
		deliveries[0].PaymentID == nil || *deliveries[0].PaymentID != first.ID ||
		deliveries[0].DomainID != f.wallet.DomainID || deliveries[0].Status != models.WebhookDeliveryStatusPending {
		t.Fatalf("cancel delivery count=%d err=%v", len(deliveries), err)
	}
	repeat, changed, err := f.deps.PaymentRepo.Cancel(context.Background(), "cancel-me")
	if err != nil || changed || !repeat.UpdatedAt.Equal(first.UpdatedAt) {
		t.Fatalf("duplicate cancel changed=%v err=%v", changed, err)
	}
	for _, token := range []string{"paid", "expired", "partial", "confirming", "matched", "new-state", "cancel-me"} {
		if _, err := f.deps.PaymentRepo.ResetSelection(context.Background(), token); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("reset %s: %v", token, err)
		}
		if _, err := f.deps.PaymentRepo.SelectAsset(context.Background(), token, constants.Bitcoin, "BTC", nil, 8, "1", "btc", nil); !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("select %s: %v", token, err)
		}
	}
}

type historyWallet struct{ models.Wallet }

func (w historyWallet) Create(types.WalletParams) (*models.Wallet, error) { return &w.Wallet, nil }
func (w historyWallet) EnsureAllAddresses(context.Context, uuid.UUID, *blockchain.ChainFactory) error {
	return nil
}

func TestCheckoutRollbackDoesNotLeavePayableSession(t *testing.T) {
	f := newHistoryFixture(t)
	registry := asset.NewRegistry()
	token := "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"
	registry.Register(asset.NewERC20(constants.Ethereum, token, "USDC", "USD Coin", 6))
	oracle := &countingPriceOracle{prices: map[string]string{"USDC|USD": "1"}}
	f.app.Post("/create", HandlePaymentCreate(PaymentHandlerDeps{DomainRepo: f.deps.DomainRepo, WalletRepo: historyWallet{f.wallet}, PaymentRepo: f.deps.PaymentRepo, IdempotencyRepo: f.deps.IdempotencyRepo, AssetRegistry: registry, PriceOracle: oracle}))
	const callback = "test:reject-completion"
	if err := f.db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table == "idempotency_keys" {
			if changes, ok := tx.Statement.Dest.(map[string]any); ok && changes["status"] == models.IdempotencyStatusCompleted {
				tx.AddError(errors.New("completion interrupted"))
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	payload := `{"order_id":"one","amount":"10","currency":"USD","chain_id":1,"symbol":"USDC","token":"` + token + `"}`
	status, body := performPaymentCreateRequest(t, f.app, "/create", payload, "one")
	if status != 500 {
		t.Fatalf("failed create status=%d body=%v", status, body)
	}
	checkCounts := func(want int64) {
		t.Helper()
		for _, model := range []any{&models.PaymentSession{}, &models.PriceQuote{}} {
			var count int64
			if err := f.db.Model(model).Count(&count).Error; err != nil || count != want {
				t.Fatalf("%T count %d want %d err=%v", model, count, want, err)
			}
		}
	}
	checkCounts(0)
	if err := f.db.Callback().Update().Remove(callback); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []int{201, 200} {
		status, body = performPaymentCreateRequest(t, f.app, "/create", payload, "one")
		if status != expected {
			t.Fatalf("status=%d want=%d body=%v", status, expected, body)
		}
		checkCounts(1)
	}
}

func TestPaymentLinkOwnershipAndCheckoutAtomicity(t *testing.T) {
	f := newHistoryFixture(t)
	ctx := context.Background()
	if err := f.db.AutoMigrate(&models.Product{}); err != nil {
		t.Fatal(err)
	}
	products := repositories.NewProductRepo(f.db)
	product := models.Product{MerchantID: f.wallet.MerchantID, DomainID: f.wallet.DomainID, IsActive: true, Amount: "10", Currency: "USD", Name: "Test"}
	if err := products.Create(ctx, &product); err != nil {
		t.Fatal(err)
	}
	if _, err := products.FindByToken(ctx, product.LinkToken); err != nil {
		t.Fatalf("active link inaccessible: %v", err)
	}
	selection := &paymentCreateAssetSelection{chainID: constants.Ethereum, symbol: "ETH", decimals: 18, expectedAmountRaw: "10", quotedAt: time.Now().Add(-time.Hour), quoteExpiresAt: time.Now().Add(-time.Minute)}
	session := models.PaymentSession{MerchantID: product.MerchantID, DomainID: product.DomainID, WalletID: f.wallet.ID, OrderID: "link-1", Amount: product.Amount, Currency: product.Currency}
	session.ProductID = product.ID.String()
	snapshot, err := models.MarshalPaymentProductSnapshot(product)
	if err != nil {
		t.Fatal(err)
	}
	session.ProductSnapshot = snapshot
	if err := persistCheckout(ctx, f.deps.PaymentRepo, nil, &session, f.wallet, selection, nil); err == nil {
		t.Fatal("accepted an expired quote")
	}
	var count int64
	if err := f.db.Model(&models.PaymentSession{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("orphaned sessions %d, err=%v", count, err)
	}
	selection.quotedAt, selection.quoteExpiresAt = time.Now(), time.Now().Add(time.Hour)
	expires := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	session.ExpiresAt = &expires
	if err := persistCheckout(ctx, f.deps.PaymentRepo, nil, &session, f.wallet, selection, nil); err != nil {
		t.Fatal(err)
	}
	var quote models.PriceQuote
	if err := f.db.First(&quote, &models.PriceQuote{PaymentID: session.ID}).Error; err != nil || !quote.ExpiresAt.Equal(expires) {
		t.Fatalf("quote expiry %v, want %v err=%v", quote.ExpiresAt, expires, err)
	}
	if err := f.db.Model(&product).Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	pending := session
	pending.ID, pending.SessionToken, pending.OrderID = uuid.Nil, "", "link-2"
	if err := persistCheckout(ctx, f.deps.PaymentRepo, nil, &pending, f.wallet, nil, nil); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("opened session from a link deactivated during wallet allocation: %v", err)
	}
	if err := f.db.Model(&product).Update("is_active", true).Error; err != nil {
		t.Fatal(err)
	}
	other := models.Merchant{ID: uuid.New(), Email: "other@example.test", Name: "Other", IsActive: true}
	if err := f.db.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&product).Update("merchant_id", other.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := products.FindByToken(ctx, product.LinkToken); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("mismatched domain and merchant: %v", err)
	}
	if err := f.db.Model(&product).Update("merchant_id", f.wallet.MerchantID).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&models.Merchant{ID: f.wallet.MerchantID}).Update("is_active", false).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := products.FindByToken(ctx, product.LinkToken); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("inactive merchant: %v", err)
	}
}

func TestStaticWalletPreservesMintAndLegacyAddress(t *testing.T) {
	f := newHistoryFixture(t)
	ctx := context.Background()
	registry := asset.NewRegistry()
	const mint = "MiNtAbCDEF123"
	const folded = "mintabcdef123"
	registry.Register(asset.NewSPL(constants.Solana, mint, "USD", "Dollar", 6))
	chainID := int64(constants.Solana)
	request := types.V1StaticAddressRequest{ChainID: &chainID, Symbol: "USD", Token: mint, ProductID: "shop"}
	scope, err := v1ResolveStaticAddressScope(registry, request)
	if err != nil || scope.Token != mint {
		t.Fatalf("scope=%+v err=%v", scope, err)
	}
	legacyID := v1StaticWalletProductID("shop", constants.Solana, "USD", folded)
	if err := f.db.Model(&f.wallet).Updates(map[string]any{"product_id": legacyID, "user_id": "user1"}).Error; err != nil {
		t.Fatal(err)
	}
	repo := repositories.NewWalletRepo(f.deps.DomainRepo)
	domain := &models.Domain{ID: f.wallet.DomainID, MerchantID: f.wallet.MerchantID}
	for _, user := range []string{"user1", "user2"} {
		got, err := resolveLegacyStaticScope(ctx, repo, registry, domain, user, scope)
		if err != nil || got.Token != mint || (got.ProductID == legacyID) != (user == "user1") {
			t.Fatalf("legacy static mapping user=%s: %+v err=%v", user, got, err)
		}
	}
	request.Token = folded
	if _, err := v1ResolveStaticAddressScope(registry, request); err == nil {
		t.Fatal("case-altered mint should not match registered token")
	}
	registry.Register(asset.NewSPL(constants.Solana, "mintAbcdef123", "USD", "Another token", 6))
	got, err := resolveLegacyStaticScope(ctx, repo, registry, domain, "user1", scope)
	if err != nil || got.ProductID != scope.ProductID {
		t.Fatalf("ambiguous legacy mint reused: %+v err=%v", got, err)
	}
}
