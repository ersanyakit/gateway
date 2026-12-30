package handlers

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/gofiber/fiber/v3"
)

func TestCheckoutClientIP(t *testing.T) {
	const proxies = "10.0.0.0/8, 2001:db8:1::/48"
	for _, tc := range []struct {
		name, config, peer string
		forwarded, real    []string
		want               string
	}{
		{"direct ignores headers", "", "::ffff:192.0.2.1", []string{"203.0.113.1"}, []string{"203.0.113.2"}, "192.0.2.1"},
		{"direct IPv6", "", "2001:db8::1", nil, nil, "2001:db8::1"},
		{"no peer", "", "0.0.0.0", nil, nil, ""},
		{"untrusted peer", proxies, "192.0.2.1", []string{"198.51.100.1, 10.0.0.1"}, []string{"198.51.100.2"}, "192.0.2.1"},
		{"invalid config", proxies + ",bad", "10.0.0.1", []string{"198.51.100.1"}, nil, ""},
		{"missing client", proxies, "10.0.0.1", nil, nil, ""},
		{"trusted hops only", proxies, "10.0.0.1", []string{"2001:db8:1::1, 10.0.0.2"}, nil, ""},
		{"mixed proxies", proxies, "2001:db8:1::1", []string{"198.51.100.1, ::ffff:192.0.2.1, 10.0.0.2"}, []string{"198.51.100.2"}, "192.0.2.1"},
		{"local proxy chain", "::1/128, 127.0.0.1/32", "::1", []string{"192.0.2.1, 127.0.0.1"}, nil, "192.0.2.1"},
		{"mapped CIDR", "::ffff:10.0.0.0/104", "10.0.0.1", []string{"192.0.2.1"}, nil, "192.0.2.1"},
		{"repeated lines", proxies, "10.0.0.1", []string{"198.51.100.1", "2001:db8::2, 10.0.0.2"}, nil, "2001:db8::2"},
		{"broken chain", proxies, "10.0.0.1", []string{"198.51.100.1, bad, 10.0.0.2"}, []string{"192.0.2.1"}, ""},
		{"empty hop", proxies, "10.0.0.1", []string{"198.51.100.1,"}, []string{"192.0.2.1"}, ""},
		{"trusted real IP", proxies, "10.0.0.1", nil, []string{"::ffff:192.0.2.1"}, "192.0.2.1"},
		{"real IP list", proxies, "10.0.0.1", nil, []string{"198.51.100.1, 192.0.2.1"}, ""},
		{"repeated real IP", proxies, "10.0.0.1", nil, []string{"198.51.100.1", "192.0.2.1"}, ""},
		{"real IP is proxy", proxies, "10.0.0.1", nil, []string{"10.0.0.2"}, ""},
		{"loopback as client", proxies, "10.0.0.1", nil, []string{"127.0.0.1"}, ""},
		{"IPv6 zone", proxies, "10.0.0.1", nil, []string{"2001:db8::1%zone"}, ""},
		{"no usable client", proxies, "10.0.0.1", nil, []string{"::"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CHECKOUT_TRUSTED_PROXY_CIDRS", tc.config)
			// Even if Fiber itself is configured to trust a header, checkout
			// must base its own trust decision on the actual socket.
			app := fiber.New(fiber.Config{
				TrustProxy: true, ProxyHeader: "CF-Connecting-IP",
				TrustProxyConfig: fiber.TrustProxyConfig{Proxies: []string{tc.peer}},
			})
			var got netip.Addr
			app.Get("/", func(c fiber.Ctx) error {
				c.RequestCtx().SetRemoteAddr(&net.TCPAddr{IP: net.ParseIP(tc.peer)})
				got = checkoutClientIP(c)
				return c.SendStatus(fiber.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("CF-Connecting-IP", "203.0.113.99")
			for _, value := range tc.forwarded {
				req.Header.Add("X-Forwarded-For", value)
			}
			for _, value := range tc.real {
				req.Header.Add("X-Real-IP", value)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			var want netip.Addr
			if tc.want != "" {
				want = netip.MustParseAddr(tc.want)
			}
			if resp.StatusCode != fiber.StatusNoContent || got != want {
				t.Fatalf("status %d, checkoutClientIP = %v, want %v", resp.StatusCode, got, want)
			}
		})
	}
}
