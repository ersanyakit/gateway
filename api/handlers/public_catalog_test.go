package handlers

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	configurations "core/application/configuration"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/template/html/v3"
)

func TestPublicCatalogRoutes(t *testing.T) {
	app := fiber.New(fiber.Config{Views: html.New("../../views", ".html")})
	routes := CatalogHandlers(configurations.NewAssetRegistry())
	pages := append(productPages(), industryPages()...)
	if len(pages) != len(routes) {
		t.Fatal("duplicate catalog URLs")
	}
	for path, handler := range routes {
		app.Get(path, handler)
	}
	for _, page := range pages {
		for _, link := range page.Related {
			if routes[link] == nil {
				t.Errorf("%s links to missing page %s", page.Path, link)
			}
		}
		if _, err := os.Stat("../../views/assets/illustrations/" + page.Illustration + ".avif"); err != nil {
			t.Error(err)
		}
		for _, lang := range []string{"tr", "en"} {
			resp, err := app.Test(httptest.NewRequest("GET", page.Path+"?lang="+lang, nil))
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%s %s: status %d, %s", page.Path, lang, resp.StatusCode, b)
			}
			body := string(b)
			for _, required := range []string{page.Title.text(lang), page.Path + "?lang=tr", page.Path + "?lang=en", `class="catalog-hero"`, `id="home-auth"`} {
				if !strings.Contains(body, required) {
					t.Errorf("%s %s missing %s", page.Path, lang, required)
				}
			}
			if strings.HasPrefix(page.Path, "/currencies") && page.Path != "/currencies/listing" && !strings.Contains(body, `id="coins"`) {
				t.Errorf("no assets for %s", page.Path)
			}
		}
	}
	pattern := regexp.MustCompile(`href="(/(?:products|funds|solutions|help|currencies|pricing|blog|affiliate)[a-z/-]*)\?`)
	for _, name := range []string{"home_header", "footer"} {
		b, err := os.ReadFile("../../views/dealer/partials/" + name + ".html")
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(b), -1) {
			if routes[match[1]] == nil {
				t.Errorf("missing navigation route %s", match[1])
			}
		}
	}
}

func TestLinkQRUsesOnlyPaymentLinkTokens(t *testing.T) {
	app := fiber.New()
	app.Get("/tools/link-qr/:token.png", HandleLinkQR())
	for _, token := range []string{strings.Repeat("ab", 18), "other", strings.Repeat("x", 36), strings.Repeat("ca", 24)} {
		resp, err := app.Test(httptest.NewRequest("GET", "http://localhost/tools/link-qr/"+token+".png", nil))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if token == strings.Repeat("ab", 18) {
			if resp.StatusCode != 200 || !bytes.HasPrefix(b, []byte("\x89PNG")) {
				t.Fatalf("QR response: %d", resp.StatusCode)
			}
		} else if resp.StatusCode != 400 {
			t.Fatalf("non-payment token accepted: %d", resp.StatusCode)
		}
	}
}
