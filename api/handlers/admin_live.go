package handlers

import (
	"strings"
	"time"

	"core/models"

	"github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

// HandleAdminLive runs behind RequireAdmin, with the dashboard's read roles.
func HandleAdminLive(deps DealerDeps) fiber.Handler {
	upgrader := websocket.FastHTTPUpgrader{ReadBufferSize: 1024, WriteBufferSize: 1024}
	return func(c fiber.Ctx) error {
		expiresAt, _ := c.Locals(adminSessionExpiresLocal).(time.Time)
		if _, ok := requireAdmin(c); !ok || !time.Now().Before(expiresAt) {
			return c.SendStatus(fiber.StatusUnauthorized)
		}
		switch c.Locals(adminSessionRoleLocal) {
		case models.AdminRoleOwner, models.AdminRoleSecurity, models.AdminRoleOperator, models.AdminRoleViewer:
		default:
			return c.SendStatus(fiber.StatusForbidden)
		}
		// Browser WebSockets always include an Origin. Also check its scheme
		// because the upgrader's default check only compares hosts.
		scheme := c.Scheme()
		if strings.EqualFold(c.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		origins := c.Request().Header.PeekAll("Origin")
		if len(origins) != 1 || !strings.EqualFold(string(origins[0]), scheme+"://"+c.Host()) {
			return c.SendStatus(fiber.StatusForbidden)
		}
		var merchantID uuid.UUID
		if ids := c.RequestCtx().QueryArgs().PeekMulti("merchant_id"); len(ids) > 0 {
			id, err := uuid.ParseBytes(ids[0])
			if len(ids) != 1 || err != nil || id == uuid.Nil {
				return c.SendStatus(fiber.StatusBadRequest)
			}
			merchantID = id
		}
		if deps.PaymentHub == nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		if !websocket.FastHTTPIsWebSocketUpgrade(c.RequestCtx()) {
			return c.SendStatus(fiber.StatusUpgradeRequired)
		}
		return upgrader.Upgrade(c.RequestCtx(), func(conn *websocket.Conn) {
			expiry := time.AfterFunc(time.Until(expiresAt), func() { _ = conn.Close() })
			defer expiry.Stop()
			deps.PaymentHub.SubscribeAdmin(merchantID, conn)
		})
	}
}
