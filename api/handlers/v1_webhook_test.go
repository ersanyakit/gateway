package handlers

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"core/helpers"
	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	deliveryHistoryPath = "/api/v1/webhook/deliveries"
	deliveryReplayPath  = "/api/v1/webhook/replay"
)

type deliveryAPIFixture struct {
	db     *gorm.DB
	app    *fiber.App
	domain models.Domain
	secret string
}

func newDeliveryAPIFixture(t *testing.T, scopes string) deliveryAPIFixture {
	t.Helper()
	t.Setenv("MASTER_KEY", "local-webhook-api-test")
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.WebhookDelivery{}, &models.APISignedRequestReplay{}, &models.ActivityLog{}); err != nil {
		t.Fatal(err)
	}
	pool, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(5)
	merchant := models.Merchant{ID: uuid.New(), Name: "Webhooks", Email: "webhooks@example.test", IsActive: true}
	if err := db.Create(&merchant).Error; err != nil {
		t.Fatal(err)
	}
	secret := uuid.NewString()
	hashed, err := helpers.HMACSecret(secret)
	if err != nil {
		t.Fatal(err)
	}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, APIKey: uuid.NewString(), APISecret: hashed,
		APIScopes: scopes, DomainURL: "webhook.example.test", HDAccountID: 1}
	if err := db.Create(&domain).Error; err != nil {
		t.Fatal(err)
	}
	deps := V1APIDeps{
		DomainRepo:          repositories.NewDomainRepo(repositories.NewMerchantRepo(db, nil)),
		WebhookDeliveryRepo: repositories.NewWebhookDeliveryRepo(db),
		ActivityLogRepo:     repositories.NewActivityLogRepo(db),
	}
	app := fiber.New()
	app.Get(deliveryHistoryPath, HandleV1WebhookDeliveries(deps))
	app.Post(deliveryReplayPath, HandleV1WebhookReplay(deps))
	return deliveryAPIFixture{db: db, app: app, domain: domain, secret: secret}
}

func (f deliveryAPIFixture) row(event, status string) models.WebhookDelivery {
	retry := time.Now().UTC().Add(time.Hour)
	lease := uuid.New()
	return models.WebhookDelivery{
		ID: uuid.New(), MerchantID: f.domain.MerchantID, DomainID: f.domain.ID, Status: status,
		EventID: event, EventType: "payment.succeeded.v1", EventVersion: "v1", ResourceType: "payment", ResourceID: "order-1",
		Sequence: 12, Attempts: 3, FailureCategory: "network", NextRetryAt: &retry, LeaseToken: &lease,
		PayloadJSON: `{"token":"private-payload"}`, LastError: "private-error", TargetURL: "https://private-endpoint.example.test",
		TargetSubject: "private-subject", IdempotencyKey: "private-key", ReplayRequestedBy: "private-operator",
	}
}

func (f deliveryAPIFixture) request(method, target, body string, signed bool) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("X-API-Key", f.domain.APIKey)
	if signed {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Secret", f.secret)
		req.Header.Set("X-Gateway-Timestamp", ts)
		req.Header.Set("X-Gateway-Signature", helpers.GenerateRequestSignature(f.secret, method, target, ts, []byte(body)))
	}
	return req
}

func (f deliveryAPIFixture) replay(id uuid.UUID) *http.Request {
	return f.request(http.MethodPost, deliveryReplayPath, `{"delivery_id":"`+id.String()+`"}`, true)
}

func (f deliveryAPIFixture) response(t *testing.T, req *http.Request, want int) []byte {
	t.Helper()
	res, err := f.app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: status %d want %d, body %s, err %v", req.URL.Path, res.StatusCode, want, data, err)
	}
	for _, forbidden := range []string{"private-", "target_url", "target_subject", "payload_json", "lease_token", "last_error", "operator_action", "replay_requested_by", "idempotency_key", "merchant_id", "domain_id", f.secret, f.domain.APIKey} {
		if bytes.Contains(data, []byte(forbidden)) {
			t.Fatalf("disclosed %q in %s", forbidden, data)
		}
	}
	return data
}

func TestV1WebhookDeliveriesTenantFiltersPaginationAndRedaction(t *testing.T) {
	f := newDeliveryAPIFixture(t, models.DomainAPIScopeRead)
	rows := []models.WebhookDelivery{
		f.row("same", models.WebhookDeliveryStatusFailed),
		f.row("same", models.WebhookDeliveryStatusFailed),
		f.row("same", models.WebhookDeliveryStatusFailed),
		f.row("same", models.WebhookDeliveryStatusProcessing),
		f.row("other", models.WebhookDeliveryStatusFailed),
		f.row("same", models.WebhookDeliveryStatusFailed),
		f.row("same", models.WebhookDeliveryStatusFailed),
	}
	rows[1].DomainID = uuid.New()
	rows[2].MerchantID = uuid.New()
	rows[3].FailureCategory = "private-legacy-text"
	rows[5].ResourceID = "other"
	rows[6].OriginalDeliveryID = &rows[1].ID
	for i := range rows {
		rows[i].CreatedAt = time.Now().Add(time.Duration(-i) * time.Minute)
	}
	if err := f.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	get := func(query string, total int64, count int) types.V1WebhookDeliveryPage {
		t.Helper()
		result := f.response(t, f.request(http.MethodGet, deliveryHistoryPath+query, "", false), http.StatusOK)
		var body types.V1WebhookDeliveriesResponse
		if err := json.Unmarshal(result, &body); err != nil || body.Data.Total != total || body.Data.Deliveries == nil || len(body.Data.Deliveries) != count {
			t.Fatalf("unexpected page %s, err=%v", result, err)
		}
		return body.Data
	}
	page := get("?status=failed&event_id=same&resource_id=order-1", 1, 1)
	if item := page.Deliveries[0]; item.DeliveryID != rows[0].ID.String() || item.FailureCategory != "network" || item.NextRetryAt == nil || item.Attempts != 3 {
		t.Fatalf("unexpected diagnostic %+v", item)
	}
	if page := get("?limit=1&page=2", 4, 1); page.Deliveries[0].DeliveryID != rows[3].ID.String() || page.Deliveries[0].NextRetryAt != nil || page.Deliveries[0].FailureCategory != "unknown" {
		t.Fatalf("processing lease metadata %+v", page)
	}
	if page := get("?limit=500", 4, 4); page.Limit != 100 {
		t.Fatalf("limit = %d", page.Limit)
	}
	get("?event_id=missing", 0, 0)
	for _, query := range []string{"?page=-1", "?limit=abc", "?limit=0", "?page=9223372036854775807&limit=100", "?status=not_a_status", "?resource_id=" + strings.Repeat("x", 129)} {
		f.response(t, f.request(http.MethodGet, deliveryHistoryPath+query, "", false), http.StatusBadRequest)
	}
	f.response(t, f.replay(rows[0].ID), http.StatusUnauthorized)
}

func TestV1WebhookReplayRequiresSignatureAndFailedOwnedRoot(t *testing.T) {
	f := newDeliveryAPIFixture(t, models.DomainAPIScopeWebhookManage)
	rows := []models.WebhookDelivery{
		f.row("pending", models.WebhookDeliveryStatusPending),
		f.row("processing", models.WebhookDeliveryStatusProcessing),
		f.row("succeeded", models.WebhookDeliveryStatusSucceeded),
		f.row("duplicate", models.WebhookDeliveryStatusDeadLetter),
		f.row("foreign-domain", models.WebhookDeliveryStatusDeadLetter),
		f.row("foreign-merchant", models.WebhookDeliveryStatusDeadLetter),
		f.row("local-child", models.WebhookDeliveryStatusDeadLetter),
		f.row("foreign-child", models.WebhookDeliveryStatusDeadLetter),
		f.row("retrying", models.WebhookDeliveryStatusFailed),
	}
	rows[3].FailureCategory = "duplicate"
	rows[4].DomainID = uuid.New()
	rows[5].MerchantID = uuid.New()
	rows[6].OriginalDeliveryID = &rows[4].ID
	rows[7].DomainID = rows[4].DomainID
	rows[7].OriginalDeliveryID = &rows[8].ID
	if err := f.db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	f.response(t, f.request(http.MethodGet, deliveryHistoryPath, "", false), http.StatusUnauthorized)
	f.response(t, f.request(http.MethodPost, deliveryReplayPath, "{}", false), http.StatusUnauthorized)
	bad := f.replay(rows[8].ID)
	bad.Header.Set("X-Gateway-Signature", "invalid")
	f.response(t, bad, http.StatusUnauthorized)
	for _, body := range []string{`{}`, `{"delivery_id":"bad"}`, `{"delivery_id":"` + rows[8].ID.String() + `","target_url":"https://example.test"}`} {
		f.response(t, f.request(http.MethodPost, deliveryReplayPath, body, true), http.StatusBadRequest)
	}
	for _, row := range rows[:4] {
		f.response(t, f.replay(row.ID), http.StatusConflict)
	}
	for _, row := range rows[4:8] {
		f.response(t, f.replay(row.ID), http.StatusNotFound)
	}
	f.response(t, f.replay(uuid.New()), http.StatusNotFound)
	data := f.response(t, f.replay(rows[8].ID), http.StatusOK)
	var response types.V1WebhookReplayResponse
	if err := json.Unmarshal(data, &response); err != nil || response.Data.Created || response.Data.Delivery.DeliveryID != rows[8].ID.String() {
		t.Fatalf("failed delivery retry changed: %s", data)
	}
	var count int64
	if err := f.db.Model(&models.WebhookDelivery{}).Count(&count).Error; err != nil || count != int64(len(rows)) {
		t.Fatalf("unexpected extra deliveries: %d, %v", count, err)
	}
}

func TestV1WebhookReplayDeduplicatesAndKeepsSnapshotPrivate(t *testing.T) {
	f := newDeliveryAPIFixture(t, "read,webhook:manage")
	root := f.row("event", models.WebhookDeliveryStatusDeadLetter)
	if err := f.db.Create(&root).Error; err != nil {
		t.Fatal(err)
	}
	req := f.replay(root.ID)
	repeated := f.replay(root.ID)
	repeated.Header = req.Header.Clone()
	data := f.response(t, req, http.StatusAccepted)
	var queued types.V1WebhookReplayResponse
	if err := json.Unmarshal(data, &queued); err != nil || !queued.Data.Created || queued.Data.Delivery.OriginalDeliveryID != root.ID.String() || queued.Data.Delivery.Status != models.WebhookDeliveryStatusPending {
		t.Fatalf("unexpected queued response: %s", data)
	}
	f.response(t, repeated, http.StatusUnauthorized)
	body := `{"delivery_id": "` + root.ID.String() + `"}`
	data = f.response(t, f.request(http.MethodPost, deliveryReplayPath, body, true), http.StatusOK)
	var existing types.V1WebhookReplayResponse
	if err := json.Unmarshal(data, &existing); err != nil || existing.Data.Created || existing.Data.Delivery.DeliveryID != queued.Data.Delivery.DeliveryID {
		t.Fatalf("existing replay changed: %s", data)
	}
	var children []models.WebhookDelivery
	if err := f.db.Where(&models.WebhookDelivery{OriginalDeliveryID: &root.ID}).Find(&children).Error; err != nil || len(children) != 1 {
		t.Fatalf("replay count = %d, %v", len(children), err)
	}
	replay := children[0]
	if replay.TargetURL != root.TargetURL || replay.PayloadJSON != root.PayloadJSON || replay.IdempotencyKey != root.IdempotencyKey || replay.LeaseToken != nil || replay.Attempts != 0 {
		t.Fatal("replay failed to preserve target and immutable payload without sending")
	}
	if err := f.db.Model(&replay).Update("status", models.WebhookDeliveryStatusSucceeded).Error; err != nil {
		t.Fatal(err)
	}
	f.response(t, f.request(http.MethodPost, deliveryReplayPath, body+" ", true), http.StatusConflict)
}
