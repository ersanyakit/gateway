package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/text/language"
)

func TestCheckoutCatalogs(t *testing.T) {
	for _, code := range strings.Fields("tr en zh zh-TW zh-HK ja vi km si ta ne hi id ms de pl fr ru es it uk nl pt sv el ro cs da hu fi sk bg hr lt sl et lv mt ga") {
		if _, ok := checkoutCatalog[code]; !ok {
			t.Errorf("missing checkout language %s", code)
		}
	}
	reference := checkoutCatalog["en"].Text
	if len(checkoutLanguages) != len(checkoutCatalog) || checkoutLanguages[0].Code != defaultCheckoutLanguage {
		t.Fatal("checkout menu and default language must match the catalog")
	}
	for code, loc := range checkoutCatalog {
		t.Run(code, func(t *testing.T) {
			if _, err := language.Parse(code); err != nil || len(code) > 8 || matchCheckoutLanguage(strings.ToUpper(code)) != code {
				t.Errorf("tag must be valid, match case-insensitively and fit product.language: %q (%v)", code, err)
			}
			if strings.TrimSpace(loc.Name) == "" {
				t.Error("missing language name")
			}
			if _, err := os.Stat("../../static/icons/flags/" + loc.Flag + ".svg"); err != nil {
				t.Error(err)
			}
			if len(loc.Text) != len(reference) {
				t.Errorf("got %d translations, want %d", len(loc.Text), len(reference))
			}
			for key := range reference {
				if strings.TrimSpace(loc.Text[key]) == "" {
					t.Errorf("missing translation for %q", key)
				}
			}
			warning := loc.Text["warning"]
			if strings.Count(warning, "{asset}") != 1 || strings.Count(warning, "{network}") != 1 || strings.Count(warning, "{") != 2 || strings.Count(warning, "}") != 2 {
				t.Errorf("invalid payment warning placeholders: %q", warning)
			}
		})
	}
}

func TestCheckoutLanguageNegotiation(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		return c.SendString(checkoutLanguage(c))
	})
	for _, tc := range []struct{ query, cookie, accept, want string }{
		{"ja-JP", "de", "pl-PL", "ja"},
		{"", "de-DE", "pl-PL", "de"},
		{"", "", "fr-FR;q=0.7,pl-PL;q=0.9,ru;q=0", "pl"},
		{"", "", "zxx,fr-CH;q=0.8", "fr"},
		{"", "", "ja;q=0, *", "tr"},
		{"", "", "", "tr"},
		{"xx-XX", "", "", "tr"},
		{"..%2F..%2F", "", "", "tr"},
		{"zh-Hant", "", "", "zh-TW"},
		{"zh_TW", "", "", "zh-TW"},
		{"zh-Hant-HK", "", "", "zh-HK"},
		{"zh-Hans-HK", "", "", "zh"},
		{"zh-CN", "", "", "zh"},
		{"", "", "yue-HK", "zh-HK"},
		{"si-LK", "", "", "si"},
		{"ta-LK", "", "", "ta"},
		{"hi-IN", "", "", "hi"},
		{"pt_BR", "", "", "pt-BR"},
		{"sr-Latn-RS", "", "", "sr-Latn"},
		{"no-NO", "", "", "nb"},
		{"fil-PH", "", "", "tl"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/?lang="+tc.query, nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "gateway_lang", Value: tc.cookie})
		}
		req.Header.Set("Accept-Language", tc.accept)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != tc.want {
			t.Errorf("%+v: language %q, err %v", tc, body, err)
		}
		cookies := res.Cookies()
		if len(cookies) != 1 || cookies[0].Name != "gateway_lang" || cookies[0].Value != tc.want || !cookies[0].HttpOnly {
			t.Errorf("%+v: unexpected cookies %v", tc, cookies)
		}
	}
}

func TestCheckoutLocaleLinksAreRequestLocal(t *testing.T) {
	first := CheckoutMenu("ja", "/checkout/first", "eth")
	second := CheckoutMenu("de", "/checkout/second/pay", "")
	for i, lang := range checkoutLanguages {
		if lang.URL != "" || first.Options[i].URL != "/checkout/first?asset=ETH&lang="+lang.Code || second.Options[i].URL != "/checkout/second/pay?lang="+lang.Code {
			t.Errorf("invalid menu links for %s", lang.Code)
		}
	}
}

func TestCheckoutNetworkLabel(t *testing.T) {
	for _, tc := range []struct {
		code  string
		count int
		label string
	}{
		{"de", 1, "Netzwerk"}, {"de", 2, "Netzwerke"},
		{"pl", 2, "sieci"}, {"ru", 2, "сети"}, {"ru", 5, "сетей"}, {"ru", 21, "сеть"},
		{"cs", 3, "sítě"}, {"sl", 2, "omrežji"}, {"sl", 4, "omrežja"},
		{"zh-HK", 1, "個網絡"}, {"zh-HK", 3, "個網絡"},
	} {
		if got := CheckoutMenu(tc.code, "", "").NetworkLabel(tc.count); got != tc.label {
			t.Errorf("%s, %d: got %q, want %q", tc.code, tc.count, got, tc.label)
		}
	}
}
