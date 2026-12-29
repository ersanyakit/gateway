package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"core/models"
	"core/repositories"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func v1WebhookDelivery(row models.WebhookDelivery) types.V1WebhookDelivery {
	item := types.V1WebhookDelivery{
		DeliveryID: row.ID.String(), EventID: row.EventID, EventType: row.EventType, EventVersion: row.EventVersion,
		ResourceType: row.ResourceType, ResourceID: row.ResourceID, Sequence: row.Sequence,
		Status: row.Status, Attempts: row.Attempts, DeliveredAt: row.DeliveredAt, ReplayCount: row.ReplayCount,
		CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}
	if row.OriginalDeliveryID != nil {
		item.OriginalDeliveryID = row.OriginalDeliveryID.String()
	}
	// While a worker owns a delivery, next_retry_at is its lease expiry.
	if row.Status == models.WebhookDeliveryStatusFailed || row.Status == models.WebhookDeliveryStatusPending {
		item.NextRetryAt = row.NextRetryAt
	}
	switch row.FailureCategory {
	case "", "permanent", "timeout", "http_response", "network", "transient", "duplicate":
		item.FailureCategory = row.FailureCategory
	default:
		item.FailureCategory = "unknown"
	}
	return item
}

// HandleV1WebhookDeliveries godoc
// @Summary List webhook delivery attempts
// @Description Returns delivery metadata for the authenticated domain, newest first. Requires the read scope. Filters match exact identifiers. Payloads and destinations are omitted.
// @Tags Webhook
// @Produce json
// @Security ApiKeyAuth
// @Param page query int false "Page number" default(1) minimum(1)
// @Param limit query int false "Items per page, capped at 100" default(20) minimum(1) maximum(100)
// @Param status query string false "Delivery status" Enums(pending,processing,failed,succeeded,dead_letter)
// @Param event_id query string false "Exact event ID"
// @Param resource_id query string false "Exact resource ID"
// @Success 200 {object} types.V1WebhookDeliveriesResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse
// @Router /api/v1/webhook/deliveries [get]
func HandleV1WebhookDeliveries(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		if deps.DomainRepo == nil || deps.WebhookDeliveryRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "webhook service unavailable")
		}
		domain, err := v1ResolveDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeRead)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, "invalid credentials or missing read scope")
		}
		filter := repositories.WebhookDeliveryFilter{
			Status:     strings.ToLower(strings.TrimSpace(c.Query("status"))),
			EventID:    strings.TrimSpace(c.Query("event_id")),
			ResourceID: strings.TrimSpace(c.Query("resource_id")),
		}
		switch filter.Status {
		case "", models.WebhookDeliveryStatusPending, models.WebhookDeliveryStatusProcessing,
			models.WebhookDeliveryStatusFailed, models.WebhookDeliveryStatusSucceeded, models.WebhookDeliveryStatusDeadLetter:
		default:
			return v1Err(c, fiber.StatusBadRequest, "invalid webhook status")
		}
		if !validDeliveryFilter(filter.EventID, 256) || !validDeliveryFilter(filter.ResourceID, 128) {
			return v1Err(c, fiber.StatusBadRequest, "invalid event_id or resource_id")
		}
		page, pageErr := strconv.Atoi(strings.TrimSpace(c.Query("page", "1")))
		limit, limitErr := strconv.Atoi(strings.TrimSpace(c.Query("limit", "20")))
		limit = min(limit, repositories.WebhookDeliveryPageLimit)
		if pageErr != nil || page < 1 || limitErr != nil || limit < 1 || page-1 > math.MaxInt/limit {
			return v1Err(c, fiber.StatusBadRequest, "invalid page or limit")
		}
		rows, total, err := deps.WebhookDeliveryRepo.ListByDomainPage(c.Context(), domain.MerchantID, domain.ID, filter, page, limit)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to load webhook deliveries")
		}
		result := types.V1WebhookDeliveryPage{
			Deliveries: make([]types.V1WebhookDelivery, 0, len(rows)), Total: total, Page: page, Limit: limit,
		}
		for _, row := range rows {
			result.Deliveries = append(result.Deliveries, v1WebhookDelivery(row))
		}
		return v1OK(c, result)
	}
}

func validDeliveryFilter(value string, maxLen int) bool {
	return utf8.ValidString(value) && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= maxLen
}

// HandleV1WebhookReplay godoc
// @Summary Queue a failed webhook delivery for replay
// @Description Requires a signed request with webhook:manage scope. A failed delivery keeps its scheduled retry. A dead-letter delivery queues a replay unless a retry or replay is active. Completed or duplicate-suppressed deliveries cannot be replayed.
// @Tags Webhook
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method, path with query, timestamp and raw body"
// @Param payload body types.V1WebhookReplayRequest true "Failed or dead-letter delivery ID"
// @Success 200 {object} types.V1WebhookReplayResponse "Existing retry or replay"
// @Success 202 {object} types.V1WebhookReplayResponse "Replay queued"
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse
// @Router /api/v1/webhook/replay [post]
func HandleV1WebhookReplay(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		if deps.DomainRepo == nil || deps.WebhookDeliveryRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "webhook service unavailable")
		}
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeWebhookManage)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, "invalid signed request or missing webhook:manage scope")
		}
		var body types.V1WebhookReplayRequest
		raw := c.Body()
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if !json.Valid(raw) || decoder.Decode(&body) != nil {
			return v1Err(c, fiber.StatusBadRequest, "expected a JSON object containing only delivery_id")
		}
		id, err := uuid.Parse(strings.TrimSpace(body.DeliveryID))
		if err != nil || id == uuid.Nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid delivery_id")
		}
		actor := "api:" + domain.ID.String()
		audit := func(status, message string) {
			logDealerDecisionActivity(c, deps.ActivityLogRepo, &domain.MerchantID, &domain.ID, "api", actor,
				"webhook.replay", status, "webhook_delivery", id.String(), message, "", "")
		}
		delivery, created, err := deps.WebhookDeliveryRepo.EnqueueReplay(c.Context(), repositories.WebhookReplayParams{
			DeliveryID: id, MerchantID: &domain.MerchantID, DomainID: &domain.ID, ActorEmail: actor, FailedOnly: true,
		})
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, repositories.ErrWebhookReplayScopeDenied):
			audit("failed", "Webhook delivery not found")
			return v1Err(c, fiber.StatusNotFound, "webhook delivery not found")
		case errors.Is(err, repositories.ErrWebhookReplayNotReady):
			audit("failed", "Webhook delivery is not eligible for replay")
			return v1Err(c, fiber.StatusConflict, "webhook delivery is not eligible for replay")
		case err != nil:
			audit("failed", "Webhook replay could not be queued")
			return v1Err(c, fiber.StatusInternalServerError, "failed to queue webhook replay")
		}
		if created {
			audit("success", "Webhook replay queued")
			c.Status(fiber.StatusAccepted)
		} else {
			audit("success", "Webhook delivery retry already active")
		}
		return v1OK(c, types.V1WebhookReplayData{Created: created, Delivery: v1WebhookDelivery(*delivery)})
	}
}
