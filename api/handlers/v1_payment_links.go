package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"

	"core/models"
	"core/repositories"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// HandleV1PaymentLinks godoc
// @Summary List payment and donation links
// @Description Requires read scope. Lists links for the authenticated merchant and domain, newest first. Omit is_active to include both active and inactive links.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Param page query int false "Page number" default(1) minimum(1)
// @Param limit query int false "Items per page, capped at 100" default(20) minimum(1) maximum(100)
// @Param is_active query bool false "Filter by active status"
// @Success 200 {object} types.V1PaymentLinksResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse
// @Router /api/v1/payment/links [get]
func HandleV1PaymentLinks(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		if deps.DomainRepo == nil || deps.ProductRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "payment link service unavailable")
		}
		domain, err := v1ResolveDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeRead)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, "invalid credentials or missing read scope")
		}

		page, pageErr := strconv.Atoi(strings.TrimSpace(c.Query("page", "1")))
		limit, limitErr := strconv.Atoi(strings.TrimSpace(c.Query("limit", "20")))
		limit = min(limit, repositories.PaymentLinkPageLimit)
		if pageErr != nil || page < 1 || limitErr != nil || limit < 1 || page-1 > math.MaxInt/limit {
			return v1Err(c, fiber.StatusBadRequest, "invalid page or limit")
		}
		var active *bool
		if c.Request().URI().QueryArgs().Has("is_active") {
			value := strings.ToLower(strings.TrimSpace(c.Query("is_active")))
			if value != "true" && value != "false" {
				return v1Err(c, fiber.StatusBadRequest, "is_active must be true or false")
			}
			filter := value == "true"
			active = &filter
		}
		rows, total, err := deps.ProductRepo.ListByDomainPage(c.Context(), domain.MerchantID, domain.ID, active, page, limit)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to load payment links")
		}
		links := make([]fiber.Map, 0, len(rows))
		for _, row := range rows {
			links = append(links, v1PaymentLinkResponse(c, row))
		}
		return v1OK(c, fiber.Map{"links": links, "total": total, "page": page, "limit": limit})
	}
}

// HandleV1PaymentLinkDeactivate godoc
// @Summary Deactivate a payment or donation link
// @Description Requires payment:cancel and a signed request. Pass the link's payment_link_id as product_id. Stops new uses of the link while keeping existing checkout sessions unchanged. A fresh signed request for the same inactive link also returns 200.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "Domain API secret"
// @Param X-Gateway-Timestamp header string true "Unix timestamp"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 request signature"
// @Param payload body types.V1PaymentLinkDeactivateRequest true "Payment link identifier"
// @Success 200 {object} types.V1PaymentLinkDeactivateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse
// @Router /api/v1/payment/link/deactivate [post]
func HandleV1PaymentLinkDeactivate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		if deps.DomainRepo == nil || deps.ProductRepo == nil {
			return v1Err(c, fiber.StatusServiceUnavailable, "payment link service unavailable")
		}
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopePaymentCancel)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, "invalid signed request or missing payment:cancel scope")
		}
		id := paymentLinkDeactivateID(c.Body())
		if id == uuid.Nil {
			return v1Err(c, fiber.StatusBadRequest, "expected a single product_id UUID")
		}
		product, changed, err := deps.ProductRepo.DeactivateForDomain(c.Context(), domain.MerchantID, domain.ID, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return v1Err(c, fiber.StatusNotFound, "payment link not found")
		}
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "could not deactivate payment link")
		}
		if changed {
			logDealerDecisionActivity(c, deps.ActivityLogRepo, &domain.MerchantID, &domain.ID, "api", "api:"+domain.ID.String(),
				"payment_link.deactivate", "success", "product", id.String(), "Payment link deactivated", "active", "inactive")
		}
		return v1OK(c, v1PaymentLinkResponse(c, *product))
	}
}

// A signed mutation must identify exactly one link. Struct decoding alone
// accepts duplicate keys and would silently pick the last product_id.
func paymentLinkDeactivateID(raw []byte) uuid.UUID {
	if !json.Valid(raw) {
		return uuid.Nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, _ := decoder.Token()
	key, _ := decoder.Token()
	var body types.V1PaymentLinkDeactivateRequest
	if start != json.Delim('{') || key != "product_id" || decoder.Decode(&body.ProductID) != nil || decoder.More() {
		return uuid.Nil
	}
	id, err := uuid.Parse(strings.TrimSpace(body.ProductID))
	if err != nil {
		return uuid.Nil
	}
	return id
}
