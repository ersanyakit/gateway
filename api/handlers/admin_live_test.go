package handlers

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	"core/services/realtime"

	"github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

func adminLiveTestApp(t *testing.T) (*fiber.App, *realtime.PaymentHub, models.Admin) {
	t.Helper()
	t.Setenv("DEALER_SESSION_SECRET", "test-admin-live")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.Admin{}); err != nil {
		t.Fatal(err)
	}
	admin := models.Admin{Email: "viewer@example.test", Role: models.AdminRoleViewer, IsActive: true}
	if err := db.Create(&admin).Error; err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	hub := realtime.NewPaymentHub()
	app.Use("/admin", RequireAdmin(repositories.NewAdminRepo(db)))
	app.Get("/admin/live", HandleAdminLive(DealerDeps{PaymentHub: hub}))
	return app, hub, admin
}

func TestAdminLiveRequiresSessionOriginAndValidFilter(t *testing.T) {
	app, _, admin := adminLiveTestApp(t)
	const origin = "http://gateway.test"
	session := signedDealerSessionValue(adminSessionPayload(admin.Email, time.Now().Add(time.Hour)))
	temp := signedDealerSessionValue(adminTempSessionPayload(admin.ID, false))
	id := uuid.NewString()
	for _, tc := range []struct {
		name, cookie, value, origin, query string
		want                               int
	}{
		{"no login", "", "", origin, "", 303},
		{"merchant", dealerSessionCookie, signedDealerSessionValue(id), origin, "", 303},
		{"awaiting 2FA", adminPendingTOTPCookie, temp, origin, "", 303},
		{"setting up 2FA", adminSetupTOTPCookie, temp, origin, "", 303},
		{"wrong session type", adminSessionCookie, temp, origin, "", 303},
		{"bad signature", adminSessionCookie, session + "x", origin, "", 303},
		{"expired", adminSessionCookie, signedDealerSessionValue(adminSessionPayload(admin.Email, time.Now().Add(-time.Minute))), origin, "", 303},
		{"missing account", adminSessionCookie, signedDealerSessionValue(adminSessionPayload("missing@example.test", time.Now().Add(time.Hour))), origin, "", 303},
		{"no origin", adminSessionCookie, session, "", "", 403},
		{"cross origin", adminSessionCookie, session, "http://other.test", "", 403},
		{"different scheme", adminSessionCookie, session, "https://gateway.test", "", 403},
		{"empty filter", adminSessionCookie, session, origin, "?merchant_id=", 400},
		{"invalid filter", adminSessionCookie, session, origin, "?merchant_id=bad", 400},
		{"zero filter", adminSessionCookie, session, origin, "?merchant_id=" + uuid.Nil.String(), 400},
		{"multiple filters", adminSessionCookie, session, origin, "?merchant_id=" + id + "&merchant_id=" + id, 400},
		{"no upgrade", adminSessionCookie, session, origin, "", 426},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, origin+"/admin/live"+tc.query, nil)
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: tc.cookie, Value: tc.value})
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestAdminLiveSignalsRespectMerchantFilter(t *testing.T) {
	app, hub, admin := adminLiveTestApp(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown() })
	go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
	host := listener.Addr().String()
	expect := func(conn *websocket.Conn, name string) {
		t.Helper()
		var event map[string]any
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := conn.ReadJSON(&event); err != nil {
			t.Fatal(err)
		}
		if ts, ok := event["updated_at"].(float64); !ok || ts <= 0 || event["event"] != name || len(event) != 2 {
			t.Fatalf("expected only %s and a timestamp, got %+v", name, event)
		}
	}
	open := func(query string) *websocket.Conn {
		t.Helper()
		headers := http.Header{}
		headers.Set("Origin", "http://"+host)
		headers.Set("Cookie", adminSessionCookie+"="+signedDealerSessionValue(adminSessionPayload(admin.Email, time.Now().Add(time.Hour))))
		conn, _, err := websocket.DefaultDialer.Dial("ws://"+host+"/admin/live"+query, headers)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		expect(conn, "admin.connected")
		return conn
	}
	merchantID := uuid.New()
	all := open("")
	filtered := open("?merchant_id=" + merchantID.String())
	hub.NotifyMerchant(merchantID)
	expect(all, "payments.changed")
	expect(filtered, "payments.changed")
	hub.NotifyMerchant(uuid.New())
	expect(all, "payments.changed")
	_ = filtered.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, msg, err := filtered.ReadMessage(); err == nil {
		t.Fatalf("filtered socket received another merchant's event %s", msg)
	}
}
