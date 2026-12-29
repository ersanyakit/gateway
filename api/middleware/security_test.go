package middleware

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gofiber/fiber/v3"
	staticmw "github.com/gofiber/fiber/v3/middleware/static"
)

func TestSecurityHeadersAndCaching(t *testing.T) {
	app := fiber.New()
	app.Use(SecurityHeaders())
	app.Use("/assets", staticmw.New(".", staticmw.Config{
		FS:     fstest.MapFS{"theme.css": {Data: []byte("body{}")}},
		MaxAge: 300,
	}))
	app.Get("/checkout/:token", func(c fiber.Ctx) error { return c.Type("html").SendString("checkout") })
	app.Get("/payment-links/:token", func(c fiber.Ctx) error {
		return c.Redirect().Status(fiber.StatusFound).To("/checkout/example")
	})
	app.Get("/api/v1/payment/info", func(c fiber.Ctx) error { return fiber.ErrUnauthorized })

	for _, tc := range []struct {
		path   string
		status int
		cache  string
	}{
		{"/checkout/example", http.StatusOK, "no-store"},
		{"/payment-links/example", http.StatusFound, "no-store"},
		{"/api/v1/payment/info", http.StatusUnauthorized, "no-store"},
		{"/assets/theme.css", http.StatusOK, "public, max-age=300"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := app.Test(httptest.NewRequest(http.MethodGet, tc.path, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			for header, want := range map[string]string{
				"Cache-Control":          tc.cache,
				"Referrer-Policy":        "same-origin",
				"X-Frame-Options":        "DENY",
				"X-Content-Type-Options": "nosniff",
			} {
				if got := resp.Header.Get(header); got != want {
					t.Errorf("%s = %q, want %q", header, got, want)
				}
			}
			csp := resp.Header.Get("Content-Security-Policy")
			for _, rule := range []string{"frame-ancestors 'none'", "object-src 'none'", "base-uri 'none'"} {
				if !strings.Contains(csp, rule) {
					t.Errorf("CSP missing %q: %s", rule, csp)
				}
			}
		})
	}
}

func TestHSTSUsesEffectiveScheme(t *testing.T) {
	app := fiber.New(fiber.Config{TrustProxy: true, TrustProxyConfig: fiber.TrustProxyConfig{Loopback: true}})
	app.Use(func(c fiber.Ctx) error {
		c.RequestCtx().SetRemoteAddr(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
		return c.Next()
	})
	app.Use(SecurityHeaders())
	app.Get("/", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) })
	for _, scheme := range []string{"http", "https"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Forwarded-Proto", scheme)
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		got := resp.Header.Get("Strict-Transport-Security")
		if (scheme == "https" && !strings.Contains(got, "max-age=31536000")) || (scheme == "http" && got != "") {
			t.Errorf("%s Strict-Transport-Security = %q", scheme, got)
		}
	}
}

func TestRequireSameOrigin(t *testing.T) {
	app := fiber.New()
	app.Post("/checkout/token/cancel", RequireSameOrigin(), func(c fiber.Ctx) error {
		return c.SendStatus(fiber.StatusNoContent)
	})

	tests := []struct {
		name      string
		origin    string
		referer   string
		forwarded string
		want      int
	}{
		{name: "same origin", origin: "http://checkout.example", want: fiber.StatusNoContent},
		{name: "same origin default port", origin: "http://checkout.example:80", want: fiber.StatusNoContent},
		{name: "same origin referer fallback", referer: "http://checkout.example/checkout/token/pay?lang=en", want: fiber.StatusNoContent},
		{name: "forwarded https origin", origin: "https://checkout.example", forwarded: "https", want: fiber.StatusNoContent},
		{name: "cross origin", origin: "https://attacker.example", want: fiber.StatusForbidden},
		{name: "origin wins over same origin referer", origin: "https://attacker.example", referer: "http://checkout.example/checkout/token/pay", want: fiber.StatusForbidden},
		{name: "cross origin referer", referer: "https://attacker.example/form", want: fiber.StatusForbidden},
		{name: "opaque origin", origin: "null", want: fiber.StatusForbidden},
		{name: "missing provenance", want: fiber.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://checkout.example/checkout/token/cancel", nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			if tt.referer != "" {
				req.Header.Set("Referer", tt.referer)
			}
			if tt.forwarded != "" {
				req.Header.Set("X-Forwarded-Proto", tt.forwarded)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}
