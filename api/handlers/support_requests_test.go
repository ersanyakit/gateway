package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"

	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func supportTestApp(t *testing.T) (*fiber.App, *gorm.DB) {
	t.Helper()
	t.Setenv("DEALER_SESSION_SECRET", "local-test-secret")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.SupportRequest{}, &models.Admin{}); err != nil {
		t.Fatal(err)
	}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	repo := repositories.NewAdminRepo(db)
	app.Post("/help/contact", HandleSupportCreate(db))
	app.Post("/offline", HandleSupportCreate(nil))
	app.Get("/admin/support", HandleAdminSupport(db, repo))
	app.Post("/admin/support/:id/close", HandleAdminSupportClose(db, repo))
	return app, db
}

func supportTestForm(t *testing.T, app *fiber.App, path, topic, email, message, lang, want string) {
	t.Helper()
	values := url.Values{"topic": {topic}, "email": {email}, "message": {message}, "lang": {lang}}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
		t.Fatalf("status=%d location=%q want redirect to %q", resp.StatusCode, resp.Header.Get("Location"), want)
	}
	if len(resp.Cookies()) != 0 {
		t.Fatal("unexpected contact data cookie")
	}
}

func TestSupportCreateAcceptsContactTopicsAndRejectsSecrets(t *testing.T) {
	app, db := supportTestApp(t)
	const email = "Support+shop@example.test"
	const message = "Satış ekibine ulaşmak istiyorum."
	for _, topic := range []string{"support", "sales", "listing", "affiliate"} {
		supportTestForm(t, app, "/help/contact", topic, email, "  "+message+"\r\n", "tr", "/help/contact?lang=tr&sent=1")
	}
	supportTestForm(t, app, "/offline", "support", email, message, "en", "/help/contact?lang=en&error=offline")
	supportTestForm(t, app, "/help/contact", "other", email, message, "en", "/help/contact?lang=en&error=invalid")
	supportTestForm(t, app, "/help/contact", "support", email, message, "en&sent=1", "/help/contact?lang=tr&error=invalid")
	for _, invalid := range []string{"not-an-email", "test@local", "Name <test@example.test>", "test@example.test\r\nBcc: user@example.test"} {
		supportTestForm(t, app, "/help/contact", "support", invalid, message, "tr", "/help/contact?lang=tr&error=invalid")
	}
	for _, invalid := range []string{"short", "bad\x00message", strings.Repeat("ü", 3001), "private key: [redacted]", "API_SECRET=example", strings.Repeat("a", 64), strings.Repeat("abandon ", 12)} {
		supportTestForm(t, app, "/help/contact", "support", email, invalid, "en", "/help/contact?lang=en&error=invalid")
	}
	var rows []models.SupportRequest
	if err := db.Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("stored requests=%d want 4", len(rows))
	}
	for _, row := range rows {
		if row.ID == uuid.Nil || row.Email != email || row.Message != message || row.Status != models.SupportRequestOpen || row.Language != "tr" || row.ClosedAt != nil || row.ClosedBy != "" {
			t.Fatal("unexpected support entry")
		}
	}
}

func supportAdminRequest(t *testing.T, app *fiber.App, method, path, who string, status int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if who != "" {
		email := who + "@example.test"
		req.AddCookie(&http.Cookie{Name: adminSessionCookie, Value: signedDealerSessionValue(adminSessionPayload(email, time.Now().Add(time.Hour)))})
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status {
		t.Fatalf("%s %s as %s returned %d, want %d", method, path, who, resp.StatusCode, status)
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatal("admin response must not be cached")
	}
	if status == http.StatusSeeOther && resp.Header.Get("Location") != supportAdminPath {
		t.Fatal("wrong admin redirect")
	}
	return string(body)
}

func TestSupportAdminAccessDisplayAndClose(t *testing.T) {
	app, db := supportTestApp(t)
	for who, role := range map[string]string{
		"owner": models.AdminRoleOwner, "operator": models.AdminRoleOperator,
		"viewer": models.AdminRoleViewer, "security": models.AdminRoleSecurity, "inactive": models.AdminRoleOwner,
	} {
		admin := models.Admin{Email: who + "@example.test", Role: role, IsActive: true}
		if err := db.Create(&admin).Error; err != nil {
			t.Fatal(err)
		}
		if who == "inactive" {
			if err := db.Model(&admin).UpdateColumn("is_active", false).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	const email = "contact@example.test"
	supportTestForm(t, app, "/help/contact", "listing", email, "Question about <script>example</script>", "en", "/help/contact?lang=en&sent=1")
	var row models.SupportRequest
	if err := db.Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	closePath := supportAdminPath + "/" + row.ID.String() + "/close"
	for _, who := range []string{"", "unknown", "inactive", "viewer", "security"} {
		body := supportAdminRequest(t, app, http.MethodGet, supportAdminPath, who, http.StatusForbidden)
		if strings.Contains(body, email) {
			t.Fatal("contact data visible to unauthorized staff")
		}
		supportAdminRequest(t, app, http.MethodPost, closePath, who, http.StatusForbidden)
	}
	body := supportAdminRequest(t, app, http.MethodGet, supportAdminPath, "operator", http.StatusOK)
	for _, want := range []string{email, "&lt;script&gt;example&lt;/script&gt;", closePath, "Varlık listeleme", "Yönetime dön"} {
		if !strings.Contains(body, want) {
			t.Fatalf("support page missing %q", want)
		}
	}
	if strings.Contains(body, "<script>example</script>") {
		t.Fatal("message rendered as markup")
	}
	supportAdminRequest(t, app, http.MethodPost, supportAdminPath+"/invalid/close", "owner", http.StatusBadRequest)
	supportAdminRequest(t, app, http.MethodPost, closePath, "operator", http.StatusSeeOther)
	load := func() models.SupportRequest {
		t.Helper()
		var stored models.SupportRequest
		if err := db.Where(clause.Eq{Column: "id", Value: row.ID}).Take(&stored).Error; err != nil {
			t.Fatal(err)
		}
		return stored
	}
	first := load()
	if first.Status != models.SupportRequestClosed || first.ClosedAt == nil || first.ClosedBy != "operator@example.test" {
		t.Fatal("close was not attributed to the operator")
	}
	supportAdminRequest(t, app, http.MethodPost, closePath, "owner", http.StatusSeeOther)
	second := load()
	if second.ClosedBy != first.ClosedBy || second.ClosedAt == nil || !second.ClosedAt.Equal(*first.ClosedAt) {
		t.Fatal("duplicate close overwrote original action")
	}
	if strings.Contains(supportAdminRequest(t, app, http.MethodGet, supportAdminPath, "owner", http.StatusOK), email) {
		t.Fatal("closed ticket still appears in open list")
	}
	closed := supportAdminRequest(t, app, http.MethodGet, supportAdminPath+"?status=closed", "owner", http.StatusOK)
	if !strings.Contains(closed, first.ClosedBy) || strings.Contains(closed, closePath) {
		t.Fatal("invalid closed ticket view")
	}
}
