package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"core/models"
	"core/types"
	"github.com/gofiber/fiber/v3"
	"gorm.io/gorm"
)

// HandleV1PaymentCancel godoc
// @Summary Cancel an unpaid checkout
// @Description Requires payment:cancel. A repeated signed request with a fresh signature returns the canceled payment. Paid, expired, partially paid or confirming payments cannot be canceled.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "Domain API secret"
// @Param X-Gateway-Timestamp header string true "Unix timestamp"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 request signature"
// @Param payload body types.V1PaymentCancelRequest true "Payment track ID"
// @Success 200 {object} types.V1PaymentInfoResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse
// @Router /api/v1/payment/cancel [post]
func HandleV1PaymentCancel(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		if deps.DomainRepo == nil || deps.PaymentRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "payment service unavailable")
		}
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopePaymentCancel)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		var body types.V1PaymentCancelRequest
		raw := c.Body()
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if !json.Valid(raw) || decoder.Decode(&body) != nil || strings.ContainsRune(body.TrackID, 0) || strings.TrimSpace(body.TrackID) == "" || len(body.TrackID) > 80 {
			return v1Err(c, fiber.StatusBadRequest, "a valid track_id is required")
		}
		s, changed, err := deps.PaymentRepo.CancelForDomain(c.Context(), domain.MerchantID, domain.ID, strings.TrimSpace(body.TrackID))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return v1Err(c, fiber.StatusNotFound, "payment not found")
		}
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "could not cancel payment")
		}
		if s.Status != models.PaymentStatusCanceled {
			return v1Err(c, fiber.StatusConflict, "payment can no longer be canceled")
		}
		if changed {
			notifications := PaymentHandlerDeps{PaymentHub: deps.PaymentHub, PaymentRepo: deps.PaymentRepo, CancelCheckoutWatch: deps.CancelCheckoutWatch}
			if deps.WebhookDeliveryRepo != nil {
				notifications.WebhookDeliveryRepo = deps.WebhookDeliveryRepo
			}
			if deps.MoneyEventOutboxRepo != nil {
				notifications.MoneyEventOutboxRepo = deps.MoneyEventOutboxRepo
			}
			logDealerDecisionActivity(c, deps.ActivityLogRepo, &domain.MerchantID, &domain.ID, "api", "api:"+domain.ID.String(),
				"payment.cancel", "success", "payment", s.ID.String(), "Unpaid payment canceled", "", "")
			notifyPaymentCancellation(c.Context(), notifications, s)
		}
		return v1OK(c, v1PaymentResponse(*s))
	}
}

func notifyPaymentCancellation(ctx context.Context, deps PaymentHandlerDeps, s *models.PaymentSession) {
	if deps.CancelCheckoutWatch != nil {
		deps.CancelCheckoutWatch(*s)
	}
	if deps.PaymentHub != nil {
		deps.PaymentHub.Broadcast(s.SessionToken, checkoutRealtimeEvent(*s, time.Now()))
		deps.PaymentHub.NotifyMerchant(s.MerchantID)
	}
	deliverPaymentWebhook(ctx, deps, s)
}
