package handlers

import (
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"core/helpers"
	"core/models"
	"core/repositories"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/tyler-smith/go-bip39/wordlists"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const supportAdminPath = "/admin/support"

var supportTopics = map[string]string{
	"support":   "Teknik destek",
	"sales":     "Satış",
	"listing":   "Varlık listeleme",
	"affiliate": "İş ortaklığı",
}

// Never retain recognizable wallet exports or credentials in a support ticket.
// The customer-facing warning remains important for unrecognized formats.
var supportSecret = regexp.MustCompile(`(?i)(private[ _-]?key|seed[ _-]?phrase|recovery[ _-]?phrase|mnemonic|özel anahtar|kurtarma (ifade|kelime)|gizli anahtar|api[ _-]?secret|webhook[ _-]?secret|gw_(live|test)_|(?:0x)?[a-f0-9]{64}|[5KL][1-9A-HJ-NP-Za-km-z]{50,51}|[1-9A-HJ-NP-Za-km-z]{85,88})`)

var supportRecoveryWords = func() map[string]bool {
	words := make(map[string]bool, len(wordlists.English))
	for _, word := range wordlists.English {
		words[word] = true
	}
	return words
}()

func validSupportMessage(message string) bool {
	if !utf8.ValidString(message) || len(message) > 3000*utf8.UTFMax {
		return false
	}
	if n := utf8.RuneCountInString(message); n < 10 || n > 3000 || supportSecret.MatchString(message) {
		return false
	}
	for _, char := range message {
		if unicode.IsControl(char) && char != '\n' && char != '\t' {
			return false
		}
	}
	// Reject a run of mnemonic words even when a customer omits the label
	// or mistypes a checksum. Do not derive or validate any wallet keys.
	run := 0
	for _, word := range strings.FieldsFunc(strings.ToLower(message), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if !supportRecoveryWords[word] {
			run = 0
			continue
		}
		run++
		if run >= 12 {
			return false
		}
	}
	return true
}

func validSupportEmail(email string) bool {
	if len(email) > 254 || !utf8.ValidString(email) || supportSecret.MatchString(email) {
		return false
	}
	parsed, err := mail.ParseAddress(email)
	local, host, ok := strings.Cut(email, "@")
	return err == nil && parsed.Address == email && ok && len(local) <= 64 && helpers.ValidateDomainHost(host) == nil
}

// HandleSupportCreate accepts plain HTML form submissions. Redirects carry
// only a fixed result code, never contact details or database diagnostics.
func HandleSupportCreate(db *gorm.DB) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		form := c.Request().PostArgs()
		field := func(name string) string { return strings.TrimSpace(string(form.Peek(name))) }
		lang := field("lang")
		if lang != "tr" && lang != "en" {
			return c.Redirect().To("/help/contact?lang=tr&error=invalid")
		}
		target := "/help/contact?lang=" + lang
		request := models.SupportRequest{
			Topic: field("topic"), Language: lang, Email: field("email"),
			Message: strings.ReplaceAll(field("message"), "\r\n", "\n"),
			Status:  models.SupportRequestOpen,
		}
		if supportTopics[request.Topic] == "" || !validSupportEmail(request.Email) || !validSupportMessage(request.Message) {
			return c.Redirect().To(target + "&error=invalid")
		}
		if db == nil || db.WithContext(c.Context()).Create(&request).Error != nil {
			return c.Redirect().To(target + "&error=offline")
		}
		return c.Redirect().To(target + "&sent=1")
	}
}

func supportAccess(c fiber.Ctx, repo *repositories.AdminRepo) (email, role string, allowed bool) {
	c.Set("Cache-Control", "private, no-store")
	c.Set("Referrer-Policy", "no-referrer")
	email, role, active := verifyActiveAdminSession(c, repo)
	return email, role, active && (role == models.AdminRoleOwner || role == models.AdminRoleOperator)
}

type supportRequestRow struct {
	models.SupportRequest
	Label string
}

type supportPage struct {
	DealerPageData
	Requests []supportRequestRow
	Closed   bool
}

func HandleAdminSupport(db *gorm.DB, repo *repositories.AdminRepo) fiber.Handler {
	return func(c fiber.Ctx) error {
		email, role, allowed := supportAccess(c, repo)
		if !allowed {
			return c.SendStatus(fiber.StatusForbidden)
		}
		if db == nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		state := models.SupportRequestOpen
		if c.Query("status") == models.SupportRequestClosed {
			state = models.SupportRequestClosed
		}
		page, limit := adminDashboardPageParams(c)
		limit = min(limit, 50)
		query := db.WithContext(c.Context()).Model(&models.SupportRequest{}).Where(clause.Eq{Column: "status", Value: state})
		var count int64
		if err := query.Count(&count).Error; err != nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		page = min(page, max(1, totalPagesFor(count, limit)))
		var rows []models.SupportRequest
		if err := query.Order(clause.OrderByColumn{Column: clause.Column{Name: "created_at"}, Desc: true}).
			Order(clause.OrderByColumn{Column: clause.Column{Name: "id"}, Desc: true}).
			Offset((page - 1) * limit).Limit(limit).Find(&rows).Error; err != nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		data := supportPage{DealerPageData: adminPageData(email, "support"), Closed: state == models.SupportRequestClosed}
		data.Title = "Destek talepleri"
		data.AdminRole = role
		data.AdminPagination = dealerPaginationView(page, limit, count, supportAdminPath+"?status="+state)
		for _, row := range rows {
			data.Requests = append(data.Requests, supportRequestRow{SupportRequest: row, Label: supportTopics[row.Topic]})
		}
		applyFlash(c, &data.DealerPageData)
		return c.Render("dealer/support_requests", data, "dealer/layout")
	}
}

func HandleAdminSupportClose(db *gorm.DB, repo *repositories.AdminRepo) fiber.Handler {
	return func(c fiber.Ctx) error {
		email, _, allowed := supportAccess(c, repo)
		if !allowed {
			return c.SendStatus(fiber.StatusForbidden)
		}
		id, err := uuid.Parse(c.Params("id"))
		if err != nil || id == uuid.Nil {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		if db == nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		// Competing closes cannot overwrite the first operator's identity or timestamp.
		result := db.WithContext(c.Context()).Model(&models.SupportRequest{}).
			Where(map[string]any{"id": id, "status": models.SupportRequestOpen}).
			Updates(map[string]any{"status": models.SupportRequestClosed, "closed_at": db.NowFunc().UTC(), "closed_by": email})
		if result.Error != nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		if result.RowsAffected == 0 {
			return redirectWithError(c, supportAdminPath, "Açık talep bulunamadı.")
		}
		return redirectWithSuccess(c, supportAdminPath, "Talep kapatıldı.")
	}
}
