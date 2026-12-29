package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"core/models"
	"core/repositories"
	"core/services/dbmigrations/testdb"
	services "core/services/system"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
)

func postMerchantCommand(t *testing.T, app *fiber.App, path string, data map[string]string, want int) map[string]any {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s status = %d, want %d", path, resp.StatusCode, want)
	}
	if _, leaked := result["password"]; leaked {
		t.Fatalf("%s returned a password", path)
	}
	return result
}

func TestLegacyMerchantRegistrationAndLookups(t *testing.T) {
	db := testdb.Open(t, os.Getenv("TEST_DATABASE_URL"))
	if err := db.AutoMigrate(&models.Merchant{}); err != nil {
		t.Fatal(err)
	}
	service := services.NewMerchantService(repositories.NewMerchantRepo(db, nil))
	app := fiber.New()
	app.Post("/create", HandleMerchantCreate(service))
	app.Post("/id", HandleMerchantFindById(service))
	app.Post("/email", HandleMerchantFindByEmail(service))
	app.Post("/list", HandleMerchantFetch(service))

	password := " MixedCase-42 "
	email := "store@example.test"
	data := map[string]string{
		"name": "İstanbul Store", "email": " Store@Example.test ", "email_repeat": email,
		"password": password, "password_repeat": " mixedcase-42 ",
	}
	bad := postMerchantCommand(t, app, "/create", data, http.StatusBadRequest)
	if bad["errors"] == nil {
		t.Fatal("password mismatch did not return field errors")
	}
	data["password"] = strings.Repeat("ş", 37)
	data["password_repeat"] = data["password"]
	postMerchantCommand(t, app, "/create", data, http.StatusBadRequest)
	data["password"] = password
	data["password_repeat"] = password
	created := postMerchantCommand(t, app, "/create", data, http.StatusCreated)
	if created["name"] != data["name"] || created["email"] != email {
		t.Fatal("registration changed the display name or failed to canonicalize the email")
	}
	account, err := service.Authenticate(types.MerchantParams{Context: t.Context(), Email: &email, Password: &password})
	if err != nil || created["id"] != account.ID.String() {
		t.Fatalf("exact password did not authenticate the created merchant: %v", err)
	}
	postMerchantCommand(t, app, "/create", data, http.StatusConflict)
	for path, query := range map[string]map[string]string{
		"/id":    {"id": account.ID.String()},
		"/email": {"email": " STORE@example.test "},
	} {
		result := postMerchantCommand(t, app, path, query, http.StatusOK)
		if result["id"] != created["id"] {
			t.Fatalf("%s returned the wrong merchant", path)
		}
		postMerchantCommand(t, app, path, map[string]string{}, http.StatusBadRequest)
	}
	postMerchantCommand(t, app, "/id", map[string]string{"id": uuid.NewString()}, http.StatusNotFound)
	postMerchantCommand(t, app, "/email", map[string]string{"email": "unknown@example.test"}, http.StatusNotFound)
	if result := postMerchantCommand(t, app, "/list", map[string]string{}, http.StatusOK); result["success"] != true {
		t.Fatal("successful merchant listing reported failure")
	}
	// Older registrations could create two accounts differing only in email case.
	if err := db.Create(&models.Merchant{Name: "Other Store", Email: strings.ToUpper(email)}).Error; err != nil {
		t.Fatal(err)
	}
	postMerchantCommand(t, app, "/email", map[string]string{"email": email}, http.StatusConflict)
}
