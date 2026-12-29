package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"core/helpers"
	"core/models"
	"core/repositories"
	"core/types"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	paymentLinksPath   = "/api/v1/payment/links"
	deactivateLinkPath = "/api/v1/payment/link/deactivate"
)

func newManagedLinksFixture(t *testing.T) (historyFixture, []models.Product) {
	t.Helper()
	f := newHistoryFixture(t)
	if err := f.db.AutoMigrate(&models.Product{}, &models.ActivityLog{}); err != nil {
		t.Fatal(err)
	}
	f.deps.ProductRepo = repositories.NewProductRepo(f.db)
	f.deps.ActivityLogRepo = repositories.NewActivityLogRepo(f.db)
	f.app.Get(paymentLinksPath, HandleV1PaymentLinks(f.deps))
	f.app.Post(deactivateLinkPath, HandleV1PaymentLinkDeactivate(f.deps))
	otherMerchant := models.Merchant{ID: uuid.New(), Name: "Other", Email: "other@example.test", IsActive: true}
	if err := f.db.Create(&otherMerchant).Error; err != nil {
		t.Fatal(err)
	}
	btc := int64(0)
	start := time.Now().UTC().Truncate(time.Second)
	products := []models.Product{
		{Name: "Checkout", DefaultChainID: &btc, DefaultSymbol: "BTC", X402Enabled: true, Amount: "12.00", Currency: "USD"},
		{Name: "Donate", LinkType: models.PaymentLinkTypeDonation, Amount: "0"},
		{Name: "Private domain", DomainID: f.otherDomain},
		// A malformed legacy row must not be exposed by matching domain alone.
		{Name: "Private merchant", MerchantID: otherMerchant.ID},
	}
	for i := range products {
		p := &products[i]
		if p.MerchantID == uuid.Nil {
			p.MerchantID = f.wallet.MerchantID
		}
		if p.DomainID == uuid.Nil {
			p.DomainID = f.wallet.DomainID
		}
		p.IsActive = true
		p.CreatedAt = start.Add(-time.Duration(i) * time.Minute)
		if err := f.deps.ProductRepo.Create(t.Context(), p); err != nil {
			t.Fatal(err)
		}
	}
	return f, products
}

func TestV1PaymentLinksScopedAndPaginated(t *testing.T) {
	f, rows := newManagedLinksFixture(t)
	if _, _, err := f.deps.ProductRepo.DeactivateForDomain(t.Context(), f.wallet.MerchantID, f.wallet.DomainID, rows[1].ID); err != nil {
		t.Fatal(err)
	}
	get := func(query string, total int64, n int) types.V1PaymentLinkPage {
		t.Helper()
		headers, data := f.get(t, paymentLinksPath+query, http.StatusOK)
		var result types.V1PaymentLinksResponse
		if err := json.Unmarshal(data, &result); err != nil || result.Result != "ok" || result.Data.Total != total || result.Data.Links == nil || len(result.Data.Links) != n || headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected list %s, err=%v", data, err)
		}
		for _, foreign := range rows[2:] {
			if bytes.Contains(data, []byte(foreign.LinkToken)) || bytes.Contains(data, []byte(foreign.ID.String())) {
				t.Fatal("response disclosed another merchant or domain's link")
			}
		}
		return result.Data
	}
	page := get("", 2, 2)
	if page.Page != 1 || page.Limit != 20 || page.Links[0].PaymentLinkID != rows[0].ID.String() || !page.Links[0].IsActive || page.Links[1].IsActive {
		t.Fatalf("unexpected defaults or ordering %+v", page)
	}
	if item := get("?is_active=true&limit=999", 1, 1); item.Limit != 100 || !item.Links[0].X402Enabled || item.Links[0].DefaultAsset == nil || item.Links[0].DefaultAsset.ChainID != 0 {
		t.Fatalf("missing hosted link fields %+v", item)
	}
	if inactive := get("?is_active=false", 1, 1); inactive.Links[0].PaymentLinkID != rows[1].ID.String() || inactive.Links[0].LinkType != models.PaymentLinkTypeDonation {
		t.Fatalf("unexpected inactive links %+v", inactive)
	}
	if second := get("?limit=1&page=2", 2, 1); second.Page != 2 || second.Links[0].PaymentLinkID != rows[1].ID.String() {
		t.Fatalf("unexpected second page %+v", second)
	}
	get("?page=3&limit=1", 2, 0)
	for _, query := range []string{"?limit=0", "?page=-1", "?page=9223372036854775807&limit=100", "?is_active=falseish", "?is_active="} {
		f.get(t, paymentLinksPath+query, http.StatusBadRequest)
	}
	if err := f.db.Model(&models.Domain{ID: f.wallet.DomainID}).Update("api_scopes", models.DomainAPIScopePaymentCancel).Error; err != nil {
		t.Fatal(err)
	}
	f.get(t, paymentLinksPath, http.StatusUnauthorized)
}

func TestV1PaymentLinkDeactivateRequiresSignatureAndPreservesCheckouts(t *testing.T) {
	f, rows := newManagedLinksFixture(t)
	target := rows[0]
	snapshot, err := models.MarshalPaymentProductSnapshot(target)
	if err != nil {
		t.Fatal(err)
	}
	f.seed(t, models.PaymentSession{SessionToken: "existing", ProductID: target.ID.String(), ProductSnapshot: snapshot, Status: models.PaymentStatusAwaitingPayment})
	before, err := f.deps.PaymentRepo.FindByToken(t.Context(), "existing")
	if err != nil {
		t.Fatal(err)
	}
	body := func(id uuid.UUID) string { return `{"product_id":"` + id.String() + `"}` }
	post := func(raw, ts string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, deactivateLinkPath, bytes.NewBufferString(raw))
		req.Header.Set("X-API-Key", "key-1")
		req.Header.Set("Content-Type", "application/json")
		if ts != "" {
			req.Header.Set("X-API-Secret", "test-secret")
			req.Header.Set("X-Gateway-Timestamp", ts)
			req.Header.Set("X-Gateway-Signature", helpers.GenerateRequestSignature("test-secret", http.MethodPost, deactivateLinkPath, ts, []byte(raw)))
		}
		resp, err := f.app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("deactivate status %d want %d, body %s, err=%v", resp.StatusCode, want, data, err)
		}
		return data
	}
	now := time.Now().Unix()
	ts := strconv.FormatInt(now, 10)
	post(body(target.ID), "", http.StatusUnauthorized)
	for _, raw := range []string{`{}`, body(uuid.Nil), `{"product_id":"bad"}`, `{"product_id":"` + target.ID.String() + `","is_active":true}`, `{"product_id":"` + target.ID.String() + `","product_id":"` + rows[1].ID.String() + `"}`, body(target.ID) + `{}`} {
		post(raw, ts, http.StatusBadRequest)
	}
	unknown := post(body(uuid.New()), ts, http.StatusNotFound)
	for _, foreign := range rows[2:] {
		if data := post(body(foreign.ID), ts, http.StatusNotFound); !bytes.Equal(unknown, data) {
			t.Fatal("response reveals foreign product existence")
		}
	}
	if _, err := f.deps.ProductRepo.FindByToken(t.Context(), target.LinkToken); err != nil {
		t.Fatal(err)
	}
	data := post(body(target.ID), ts, http.StatusOK)
	var result types.V1PaymentLinkDeactivateResponse
	if err := json.Unmarshal(data, &result); err != nil || result.Result != "ok" || result.Data.IsActive || result.Data.PaymentLinkID != target.ID.String() || result.Data.LinkToken != target.LinkToken {
		t.Fatalf("deactivate response %s err=%v", data, err)
	}
	if _, err := f.deps.ProductRepo.FindByToken(t.Context(), target.LinkToken); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("inactive link can still be opened: %v", err)
	}
	disabled, err := f.deps.ProductRepo.FindByID(t.Context(), target.ID)
	if err != nil || disabled.IsActive {
		t.Fatalf("persisted state %+v err=%v", disabled, err)
	}
	post(body(target.ID), ts, http.StatusUnauthorized)
	post(body(target.ID), strconv.FormatInt(now+1, 10), http.StatusOK)
	repeat, err := f.deps.ProductRepo.FindByID(t.Context(), target.ID)
	if err != nil || !disabled.UpdatedAt.Equal(repeat.UpdatedAt) {
		t.Fatalf("repeat touched link: %v", err)
	}
	var actions int64
	if err := f.db.Model(&models.ActivityLog{}).Where(&models.ActivityLog{Event: "payment_link.deactivate", SubjectID: target.ID.String()}).Count(&actions).Error; err != nil || actions != 1 {
		t.Fatalf("deactivation log count=%d err=%v", actions, err)
	}
	if err := f.db.Model(&models.Domain{ID: f.wallet.DomainID}).Update("api_scopes", models.DomainAPIScopeRead).Error; err != nil {
		t.Fatal(err)
	}
	post(body(rows[1].ID), ts, http.StatusUnauthorized)
	for _, untouched := range rows[1:] {
		row, err := f.deps.ProductRepo.FindByID(t.Context(), untouched.ID)
		if err != nil || !row.IsActive {
			t.Fatalf("untargeted link changed: %v", err)
		}
	}
	after, err := f.deps.PaymentRepo.FindByToken(t.Context(), "existing")
	if err != nil || after.Status != before.Status || after.ProductSnapshot != before.ProductSnapshot || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("deactivation changed existing payment session: %v", err)
	}
}
