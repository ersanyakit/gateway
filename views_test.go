package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/google/uuid"

	"core/api/handlers"
	"core/models"

	"github.com/gofiber/template/html/v3"
)

func TestFiberBrotliSidecarsMatchSources(t *testing.T) {
	var sidecarCount int
	for _, root := range []string{"views", "static"} {
		err := filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if info.IsDir() || !strings.HasSuffix(path, ".fiber.br") {
				return nil
			}

			sidecarCount++
			sourcePath := strings.TrimSuffix(path, ".fiber.br")
			source, err := os.ReadFile(sourcePath)
			if err != nil {
				t.Errorf("read Brotli source %s: %v", sourcePath, err)
				return nil
			}

			compressed, err := os.Open(path)
			if err != nil {
				t.Errorf("open Brotli sidecar %s: %v", path, err)
				return nil
			}
			decoded, decodeErr := io.ReadAll(brotli.NewReader(compressed))
			closeErr := compressed.Close()
			if decodeErr != nil {
				t.Errorf("decompress Brotli sidecar %s: %v", path, decodeErr)
				return nil
			}
			if closeErr != nil {
				t.Errorf("close Brotli sidecar %s: %v", path, closeErr)
				return nil
			}
			if !bytes.Equal(decoded, source) {
				t.Errorf("Brotli sidecar %s does not match source %s", path, sourcePath)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s for Brotli sidecars: %v", root, err)
		}
	}
	if sidecarCount == 0 {
		t.Fatal("no .fiber.br sidecars found")
	}
}

func TestCheckoutAssetsKeepCopyFallbackAndReadableStatuses(t *testing.T) {
	checkoutJS, err := os.ReadFile("views/assets/checkout.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"function copyWithTextarea()", ".catch(copyWithTextarea)", "function setupLanguageDialogs()", "dialog.showModal()"} {
		if !strings.Contains(string(checkoutJS), expected) {
			t.Fatalf("checkout.js missing clipboard fallback %q", expected)
		}
	}

	styleCSS, err := os.ReadFile("views/assets/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		".crypto-status-box.overpaid",
		".crypto-status-box.partial_paid",
		"var(--color-accent-text)",
		".crypto-lang-dialog::backdrop",
		"overflow-wrap: anywhere",
		"white-space: normal",
	} {
		if !strings.Contains(string(styleCSS), expected) {
			t.Fatalf("style.css missing checkout status rule %q", expected)
		}
	}
}

func TestGatewaySharedTheme(t *testing.T) {
	for _, name := range []string{"dealer/layout", "gateway/checkout", "gateway/pay", "gateway/payment_result", "invoice"} {
		body, err := os.ReadFile("views/" + name + ".html")
		if err != nil {
			t.Fatal(err)
		}
		for _, asset := range []string{"theme.css", "press.css", "press.js"} {
			if !bytes.Contains(body, []byte("/assets/"+asset)) {
				t.Errorf("%s missing shared asset %s", name, asset)
			}
		}
	}
	theme, err := os.ReadFile("views/assets/theme.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"Basel Grotesk", "--color-accent: #0088ff", "--color-accent-soft: #e0f1ff", "--color-accent-pressed: #007deb"} {
		if !bytes.Contains(theme, []byte(expected)) {
			t.Errorf("theme.css missing %q", expected)
		}
	}
	for _, font := range []string{"Book", "Medium"} {
		filename := "/assets/fonts/Basel-Grotesk-" + font + ".woff2"
		data, err := os.ReadFile("views" + filename)
		if err != nil || !bytes.HasPrefix(data, []byte("wOF2")) || !bytes.Contains(theme, []byte(filename)) {
			t.Errorf("invalid or unreferenced font %s", filename)
		}
	}
}

func TestHomeIllustrations(t *testing.T) {
	engine := html.New("./views", ".html")
	for page, names := range map[string][]string{
		"home":     {"crypto-checkout", "payment-link", "wallet", "confirmations", "webhook", "scan", "networks", "vault", "support", "get-started"},
		"login":    {"merchant-login"},
		"register": {"merchant-register"},
	} {
		var body bytes.Buffer
		if err := engine.Render(&body, "dealer/"+page, handlers.DealerPageData{Active: page, Language: "tr"}, "dealer/layout"); err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			filename := "/assets/illustrations/" + name + ".avif"
			if !strings.Contains(body.String(), filename) {
				t.Errorf("%s missing illustration %s", page, name)
			}
			data, err := os.ReadFile("views" + filename)
			if err != nil || len(data) < 12 || string(data[4:12]) != "ftypavif" {
				t.Errorf("missing or invalid AVIF %s", filename)
			}
		}
	}
}

func TestPublicHomeAccountAndLanguageControls(t *testing.T) {
	engine := html.New("./views", ".html")
	for lang, flag := range map[string]string{"tr": "tr", "en": "gb"} {
		data := handlers.DealerPageData{
			Active: "home", Language: lang,
			LoginURL: "/merchant/login", RegisterURL: "/merchant/register",
		}
		var buf bytes.Buffer
		if err := engine.Render(&buf, "dealer/home", data, "dealer/layout"); err != nil {
			t.Fatal(err)
		}
		body := buf.String()
		header, _, ok := strings.Cut(body, "</header>")
		if !ok || strings.Count(header, `href="/merchant/login"`) != 1 ||
			strings.Contains(header, data.RegisterURL) || !strings.Contains(header, `data-auth="login"`) {
			t.Errorf("%s: expected a single login action in the guest header", lang)
		}
		summary, _, ok := strings.Cut(header, "</summary>")
		if !ok || !strings.Contains(summary, "/static/icons/flags/"+flag+".svg") {
			t.Errorf("%s: incorrect current language flag", lang)
		}
		for _, option := range []string{`hreflang="tr"`, `hreflang="en"`, "/static/icons/flags/tr.svg", "/static/icons/flags/gb.svg"} {
			if !strings.Contains(header, option) {
				t.Errorf("%s: missing language option %q", lang, option)
			}
		}
		for _, part := range []string{`id="home-auth"`, `id="auth-login"`, `id="auth-register"`, `data-auth="register"`, `src="/assets/home-auth.js"`} {
			if !strings.Contains(body, part) {
				t.Errorf("%s: missing account dialog element %q", lang, part)
			}
		}
	}
}

func TestPublicHomeIntegrationGuides(t *testing.T) {
	engine := html.New("./views", ".html")
	for language, heading := range map[string]string{"tr": "Sıkça sorulan sorular", "en": "Frequently asked questions"} {
		var buf bytes.Buffer
		data := handlers.DealerPageData{Active: "home", Language: language, LoginURL: "/merchant/login", RegisterURL: "/merchant/register"}
		if err := engine.Render(&buf, "dealer/home", data, "dealer/layout"); err != nil {
			t.Fatal(err)
		}
		body := buf.String()
		for _, want := range []string{heading, `id="payment-demo"`, `src="/assets/home.js"`, `id="faqSearch"`, `id="guide-api"`, `id="guide-wordpress"`, `id="guide-woocommerce"`, `id="faq-shopify"`, `id="faq-woocommerce"`, `id="faq-wordpress"`, `id="faq-eticaret"`, `href="/docs/integration-guide.md"`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q", language, want)
			}
		}
		if n := strings.Count(body, `<details id="faq-`); n < 40 {
			t.Errorf("%s only rendered %d answers", language, n)
		}
		for _, part := range strings.Split(body, `href="#`)[1:] {
			target, _, _ := strings.Cut(part, `"`)
			if strings.Count(body, `id="`+target+`"`) != 1 {
				t.Errorf("%s missing or ambiguous fragment %q", language, target)
			}
		}
	}
}

func TestTailwindOutputContainsCurrentAdminUtilities(t *testing.T) {
	tailwindCSS, err := os.ReadFile("views/assets/tailwind.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`.hover\:bg-red-50:hover`,
		`.max-w-3xl`,
		`.max-w-\[360px\]`,
		`.mb-3`,
		`.rounded-md`,
		`.sm\:grid-cols-6`,
		`.text-right`,
		`.xl\:grid-cols-2`,
	} {
		if !bytes.Contains(tailwindCSS, []byte(expected)) {
			t.Fatalf("tailwind.css missing utility %q used by current admin templates", expected)
		}
	}
}

func TestDealerViewsRender(t *testing.T) {
	engine := html.New("./views", ".html")

	data := handlers.DealerPageData{
		Title:               "Üye işyeri girişi",
		Active:              "login",
		OIDCLoginURL:        "/auth/oidc/login",
		OIDCProvider:        "Kurumsal hesap",
		RegisterURL:         "/merchant/register",
		LoginURL:            "/merchant/login",
		OnboardingURL:       "/merchant/onboarding",
		ActivityURL:         "/merchant/dashboard/activity",
		ActivityAuditURL:    "/merchant/dashboard/activity/audit",
		ActivityPaymentsURL: "/merchant/dashboard/activity/payments",
		ActivityDepositsURL: "/merchant/dashboard/activity/deposits",
		IntegrationsURL:     "/merchant/dashboard/domains",
		DomainsPanelURL:     "/merchant/dashboard/domains",
		ProductsPanelURL:    "/merchant/dashboard/products/index",
		ProductsLinksURL:    "/merchant/dashboard/products/links",
		RescanURL:           "/merchant/dashboard/rescan",
		MerchantID:          "merchant-id",
		MerchantName:        "Demo Merchant",
		MerchantEmail:       "demo@example.com",
		AdminPanel:          "rescan",
		AdminRescanURL:      "/admin/rescan",
		AdminRefundsURL:     "/admin/refunds",
		AssetCount:          1,
		NetworkCount:        3,
		Balances: []handlers.DealerBalanceView{
			{
				Chain:         "Solana",
				Symbol:        "SOL",
				AmountDisplay: "50",
				Deposits:      2,
				Users:         1,
			},
		},
		TreasuryGroups: []handlers.DealerVaultAssetView{
			{
				ID:               "treasury-sol",
				Symbol:           "SOL",
				SearchText:       "SOL Solana",
				NetworkCount:     1,
				VariantCount:     1,
				AvailableDisplay: "50",
				AvailableSort:    "50",
				Details: []handlers.DealerVaultBalanceView{
					{
						Chain:            "Solana",
						Symbol:           "SOL",
						DisplayToken:     "-",
						AvailableDisplay: "50",
					},
				},
			},
		},
		ChainVaults: []handlers.DealerChainVaultView{
			{Chain: "Bitcoin", Empty: true},
			{Chain: "TRON", Empty: true},
			{Chain: "Solana", Deposits: 2},
		},
		AuditLogs: []handlers.DealerAuditLogView{
			{
				Event:       "dealer.login",
				Status:      "success",
				Actor:       "demo@example.com",
				Subject:     "merchant · merchant-id",
				Description: "Üye işyeri e-posta ile giriş yaptı.",
				IPAddress:   "127.0.0.1",
				UserAgent:   "Go test browser",
				Method:      "POST",
				Path:        "/merchant/login",
				CreatedAt:   "2026-06-02 12:00:00.000 UTC",
				CreatedISO:  "2026-06-02T12:00:00Z",
			},
		},
	}

	for _, view := range []string{
		"dealer/home",
		"dealer/login",
		"dealer/register",
		"dealer/dashboard",
		"dealer/admin_login",
		"dealer/admin_dashboard",
		"dealer/onboarding",
	} {
		var buf bytes.Buffer
		if err := engine.Render(&buf, view, data, "dealer/layout"); err != nil {
			t.Fatalf("%s render failed: %v", view, err)
		}
		if buf.Len() == 0 {
			t.Fatalf("%s rendered empty output", view)
		}
		if view == "dealer/dashboard" {
			output := buf.String()
			for _, expected := range []string{"Demo Merchant", "demo@example.com", "/merchant/dashboard/rescan", `href="/merchant/dashboard/activity"`, `href="/merchant/dashboard/domains"`, `href="/merchant/dashboard/products/index"`, `class="merchant-dashboard-overview grid"`} {
				if !strings.Contains(output, expected) {
					t.Fatalf("%s output missing %q", view, expected)
				}
			}
		}
		if view == "dealer/admin_dashboard" {
			output := buf.String()
			for _, expected := range []string{"Refunds", "Rescan", "/admin/refunds", "/admin/rescan", "Transferi yeniden işle", `action="/admin/rescan"`, "data-rescan-form"} {
				if !strings.Contains(output, expected) {
					t.Fatalf("%s output missing %q", view, expected)
				}
			}
		}
	}
}

func TestMerchantWalletGroupsKeepExactAddressesAndNetworks(t *testing.T) {
	data := handlers.DealerPageData{
		ActivePanel: "users",
		Wallets: []handlers.DealerWalletView{
			{ID: "one", Addresses: []handlers.DealerAddressView{
				{Chain: "ETH", Address: "0xAbC", ExplorerURL: "https://example.test/eth/0xAbC"},
				{Chain: "BASE", Address: "0xabc"},
				{Chain: "CHZ-Spicy", Network: "Chiliz Spicy", Address: "0xAbC", Testnet: true, ExplorerURL: "https://example.test/spicy/0xAbC"},
			}},
			{ID: "empty"},
		},
	}
	var buf bytes.Buffer
	if err := html.New("./views", ".html").Render(&buf, "dealer/dashboard", data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"2 adres", "3 ağ", "Bu cüzdanın henüz bir adresi yok.",
		`data-copy-value="0xAbC"`, `data-copy-value="0xabc"`, ">0xAbC</code>", ">0xabc</code>",
		`href="https://example.test/eth/0xAbC"`, `href="https://example.test/spicy/0xAbC"`,
		"Chiliz Spicy<small>Test ağı</small>", "ETH, CHZ-Spicy adresini kopyala",
	} {
		if strings.Count(buf.String(), want) != 1 {
			t.Errorf("expected one occurrence of %q", want)
		}
	}
}

func TestMerchantTransferScreens(t *testing.T) {
	engine := html.New("./views", ".html")
	const recipient = "0x1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		panel string
		want  []string
	}{
		{"withdrawals", []string{`action="/merchant/withdrawals"`, `type="hidden" name="asset"`, `data-value="1|0xAbCd"`, `data-withdraw-asset`, `data-token="0xAbCd"`, `<input type="text" id="withdraw-address" name="to_address"`, `<input type="text" id="withdraw-amount" name="amount" inputmode="decimal"`, `id="withdraw-amount-status"`, "Alıcı cüzdan adresi", `data-review-address`, `data-copy-value="` + recipient + `"`, ">" + recipient + "</code>"}},
		{"rescan", []string{`action="/merchant/rescan"`, `name="chain"`, `name="tx_hash"`, "data-rescan-feedback", `data-network="tron-testnet"`}},
	} {
		t.Run(tc.panel, func(t *testing.T) {
			data := handlers.DealerPageData{
				ActivePanel: tc.panel, Success: "İşlem alındı",
				WithdrawalWallets:     []handlers.DealerWalletView{{ID: "wallet"}},
				SettingsVisibleChains: []handlers.DealerSettingsNetworkView{{Chain: "Ethereum", Key: "ethereum"}},
				WithdrawalAssets:      []handlers.DealerWithdrawalAssetView{{Value: "1|0xAbCd", Token: "0xAbCd", Chain: "ethereum", Symbol: "USDT"}},
				Withdrawals:           []handlers.DealerWithdrawalView{{ToAddress: recipient}},
				RescanChains:          []handlers.DealerRescanChainOption{{Name: "tron-testnet", Label: "TRON Nile", Meta: "Testnet"}},
			}
			var buf bytes.Buffer
			if err := engine.Render(&buf, "dealer/dashboard", data); err != nil {
				t.Fatal(err)
			}
			for _, want := range append(tc.want, "İşlem alındı", "data-network-picker", `aria-pressed="false"`) {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("missing %s", want)
				}
			}
			if strings.Contains(buf.String(), `<select name="asset"`) {
				t.Error("asset choices should use the visible picker")
			}
		})
	}
}

func TestDashboardTreeOpensOnlyCurrentBranch(t *testing.T) {
	engine := html.New("./views", ".html")
	for _, tc := range []struct {
		panel, admin string
		nested       bool
	}{
		{"overview", "", false},
		{"withdrawals", "", true},
		{"activity", "", true},
		{"domains", "", true},
		{"settings", "", true},
		{"security", "", true},
		{"", "overview", false},
		{"", "payments", true},
		{"", "rescan", true},
	} {
		view := "dealer/dashboard"
		if tc.admin != "" {
			view = "dealer/admin_dashboard"
		}
		var buf bytes.Buffer
		data := handlers.DealerPageData{ActivePanel: tc.panel, AdminPanel: tc.admin}
		if err := engine.Render(&buf, view, data); err != nil {
			t.Fatal(err)
		}
		menu, _, _ := strings.Cut(buf.String(), "</nav>")
		const open = `<details class="tree-branch" open>`
		const current = `aria-current="page"`
		_, after, expanded := strings.Cut(menu, open)
		branch, _, _ := strings.Cut(after, "</details>")
		if strings.Count(menu, current) != 1 || expanded != tc.nested ||
			(expanded && (!strings.Contains(branch, current) || strings.Contains(after, open))) {
			t.Errorf("%s %s should expand only the branch containing the current page", view, tc.panel+tc.admin)
		}
	}
}

func TestDashboardPaymentRows(t *testing.T) {
	engine := html.New("./views", ".html")
	payment := handlers.DealerPaymentView{
		ID: "p-42", OrderID: "Order 42", Amount: "120.00", Currency: "USD", AmountDisplay: "120.00 USD",
		Status: "canceled", StatusLabel: "İptal", CreatedDate: "30 Ara 2026", CreatedClock: "10:15:12",
	}
	payment.CheckoutIP = "192.0.2.20"
	payment.CheckoutCountry = "Türkiye"
	for _, tc := range []struct {
		view, panel, detailID string
	}{
		{"dealer/dashboard", "", "activity-p-42"},
		{"dealer/admin_dashboard", "payments", "payment-p-42-details"},
	} {
		data := handlers.DealerPageData{
			ActivePanel: "activity", ActivityTab: "payments", AdminPanel: tc.panel,
			Payments: []handlers.DealerPaymentView{payment},
		}
		var buf bytes.Buffer
		if err := engine.Render(&buf, tc.view, data); err != nil {
			t.Fatal(err)
		}
		body := buf.String()
		for _, want := range []string{
			`aria-controls="` + tc.detailID + `"`, `id="` + tc.detailID + `"`,
			"Order 42", "İptal", "192.0.2.20", "Türkiye", "30 Ara 2026", "10:15:12",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s payment missing %q", tc.view, want)
			}
		}
		if strings.Count(body, "USD") != 1 || !strings.Contains(body, "120.00") {
			t.Errorf("%s should display the amount with one currency label", tc.view)
		}
	}
}

func TestDealerHomeKeepsPublicStylesWithSession(t *testing.T) {
	engine := html.New("./views", ".html")
	data := handlers.DealerPageData{
		Title:        "Crypto payment gateway",
		Active:       "home",
		HasSession:   true,
		DashboardURL: "/merchant/dashboard",
		LogoutURL:    "/merchant/logout",
		RegisterURL:  "/merchant/register",
		LoginURL:     "/merchant/login",
	}

	var buf bytes.Buffer
	if err := engine.Render(&buf, "dealer/home", data, "dealer/layout"); err != nil {
		t.Fatalf("dealer/home render failed: %v", err)
	}
	output := buf.String()
	for _, expected := range []string{`href="/assets/home.css"`, "home-public-body", "Dashboard", "One link for<br><span>crypto payments.</span>"} {
		if !strings.Contains(output, expected) {
			t.Fatalf("home output missing %q", expected)
		}
	}
	for _, unexpected := range []string{`href="/assets/admin.css"`, "admin-vscode-root", "merchant-titlebar", `id="home-auth"`, `data-auth="register"`} {
		if strings.Contains(output, unexpected) {
			t.Fatalf("home output unexpectedly contains %q", unexpected)
		}
	}
}

func TestGatewayViewsRenderCriticalStates(t *testing.T) {
	engine := html.New("./views", ".html")
	session := &models.PaymentSession{
		SessionToken:      "checkout-token",
		OrderID:           "ORDER-1001",
		Amount:            "25.00",
		Currency:          "USD",
		SelectedSymbol:    "USDT",
		DepositAddress:    "0x1111111111111111111111111111111111111111",
		ExpectedAmountRaw: "25000000",
	}

	tests := []struct {
		name     string
		view     string
		data     any
		expected []string
	}{
		{
			name: "checkout asset grid with unavailable quote",
			view: "gateway/checkout",
			data: map[string]any{
				"Session":        session,
				"Locale":         handlers.CheckoutMenu("en", "/checkout/checkout-token", ""),
				"AssetGroups":    []handlers.CheckoutAssetGroup{{Symbol: "PEPPER", Name: "PEPPER", ChainCount: 1, URL: "/checkout/checkout-token?asset=PEPPER", QuoteAvailable: false}},
				"SelectedSymbol": "",
				"Assets":         []handlers.CheckoutAssetOption{},
				"ExpiresAtUnix":  time.Now().Add(time.Hour).UnixMilli(),
			},
			expected: []string{
				"Gateway pricing", "Choose coin", "Select network", "PEPPER", "1 network",
				`data-symbol="PEPPER"`, `data-token-search`, `data-clear-token`, `data-network-panel`,
				`data-copy-value="ORDER-1001"`, `data-countdown-unix=`,
			},
		},
		{
			name: "Turkish open amount picker with native and wrapped tokens",
			view: "gateway/checkout",
			data: map[string]any{
				"Session":        session,
				"Locale":         handlers.CheckoutMenu("tr", "/checkout/checkout-token", "AVAX"),
				"ProductName":    "Atölye",
				"IsDonation":     true,
				"SelectedSymbol": "AVAX",
				"AssetGroups":    []handlers.CheckoutAssetGroup{{Symbol: "AVAX", Name: "Avalanche", ChainCount: 1}},
				"Assets": []handlers.CheckoutAssetOption{
					{Symbol: "AVAX", GroupSymbol: "AVAX", ChainName: "Avalanche", Available: true, Native: true},
					{Symbol: "WAVAX", GroupSymbol: "AVAX", ChainName: "Avalanche", Available: true},
				},
			},
			expected: []string{
				"Atölye", "Siz belirlersiniz", "Süresiz", "Varlık seçin", "Ağ seçin", "1 ağ",
				`data-selected-symbol="AVAX"`, `name="symbol" value="AVAX"`, `name="symbol" value="WAVAX"`,
			},
		},
		{
			name: "checkout selected asset with no usable networks",
			view: "gateway/checkout",
			data: map[string]any{
				"Session":        session,
				"Locale":         handlers.CheckoutMenu("en", "/checkout/checkout-token", ""),
				"AssetGroups":    []handlers.CheckoutAssetGroup{},
				"SelectedSymbol": "PEPPER",
				"Assets":         []handlers.CheckoutAssetOption{},
				"ExpiresAtUnix":  time.Now().Add(time.Hour).UnixMilli(),
			},
			expected: []string{"No payment networks are available", "Change asset"},
		},
		{
			name: "payment instruction page",
			view: "gateway/pay",
			data: map[string]any{
				"Session":              session,
				"Locale":               handlers.CheckoutMenu("en", "/checkout/checkout-token/pay", ""),
				"QRCodeURL":            "/checkout/checkout-token/qr.png",
				"PaymentURI":           "ethereum:0x1111111111111111111111111111111111111111",
				"ChainName":            "ethereum",
				"ChainLogoURL":         "/static/chains/ethereumchain.svg",
				"AmountDisplay":        "25 USDT",
				"ExpiresAtUnix":        time.Now().Add(time.Hour).UnixMilli(),
				"SelectedAssetLogoURL": "/static/coins/usdt.svg",
				"CheckoutState": map[string]any{
					"Status":  "active",
					"Payable": true,
				},
				"StatusMode":  "detecting",
				"StatusTitle": "Waiting for payment",
				"StatusBody":  "Send the exact amount to the address below.",
			},
			expected: []string{
				"Send exactly", "Payment QR", "Copy address",
				`data-copy-value="ORDER-1001"`, `id="amountDue" data-amount-display>25 USDT`,
				`data-copy-target="amountDue"`, `id="depositAddress">` + session.DepositAddress,
				`class="crypto-send-asset" dir="ltr">USDT`, `class="crypto-network-name" dir="ltr">ethereum`,
				`aria-expanded="false" aria-controls="paymentURISection"`,
				`id="paymentURISection" hidden`, `data-copy-target="paymentURI"`,
			},
		},
		{
			name: "payment result page",
			view: "gateway/payment_result",
			data: map[string]any{
				"Title":       "Payment complete",
				"Message":     "Payment received successfully.",
				"Status":      "paid",
				"ResultKind":  "success",
				"Locale":      handlers.CheckoutMenu("en", "/checkout/result-token", ""),
				"CheckoutURL": "/checkout/result-token?lang=en",
			},
			expected: []string{"Payment complete", "Payment received successfully.", "Gateway Pay", "crypto-flow-select", "crypto-lang-switch", "crypto-lang-dialog", "/assets/checkout.js"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := engine.Render(&buf, tt.view, tt.data); err != nil {
				t.Fatalf("%s render failed: %v", tt.view, err)
			}
			output := buf.String()
			if strings.TrimSpace(output) == "" {
				t.Fatalf("%s rendered empty output", tt.view)
			}
			if tt.view == "gateway/pay" && strings.Count(output, `data-copy-target="depositAddress"`) != 1 {
				t.Fatal("payment instructions must have one address copy action")
			}
			for _, expected := range tt.expected {
				if !strings.Contains(output, expected) {
					t.Fatalf("%s output missing %q", tt.view, expected)
				}
			}
		})
	}
}

func TestStandaloneDepositWalletProductClassification(t *testing.T) {
	tests := map[string]bool{
		"static:1:USDT":  true,
		"wallet:default": true,
		"wallet:app":     true,
		"ORDER-1001":     false,
		"wallet":         false,
		"":               false,
	}
	for productID, expected := range tests {
		if got := isStandaloneDepositWalletProduct(productID); got != expected {
			t.Fatalf("isStandaloneDepositWalletProduct(%q) = %v, want %v", productID, got, expected)
		}
	}
}

func TestPaymentRealtimeBroadcastEventMarksPaidTerminal(t *testing.T) {
	txHash := "0xabc"
	session := &models.PaymentSession{
		ID:           uuid.New(),
		SessionToken: "checkout-token",
		Status:       models.PaymentStatusPaid,
		TxHash:       &txHash,
	}
	event := paymentRealtimeBroadcastEvent(session)
	if event.Status != models.PaymentStatusPaid || !event.Paid || !event.Terminal || event.Payable {
		t.Fatalf("event state = %#v, want paid terminal non-payable", event)
	}
	if event.PaymentID != session.ID.String() || event.TxHash != txHash {
		t.Fatalf("event identifiers = %#v", event)
	}
	if event.SuccessPath != "/checkout/checkout-token/return/success" || event.CancelPath != "/checkout/checkout-token/cancel" {
		t.Fatalf("event paths = %#v", event)
	}
}

func TestPaymentRealtimeBroadcastEventMapsAwaitingPaymentToPayerState(t *testing.T) {
	txHash := "0xabc"
	session := &models.PaymentSession{
		ID:           uuid.New(),
		SessionToken: "checkout-token",
		Status:       models.PaymentStatusAwaitingPayment,
		TxHash:       &txHash,
	}
	event := paymentRealtimeBroadcastEvent(session)
	if event.Status != "confirming" || !event.Payable || event.Terminal || event.Paid {
		t.Fatalf("event state = %#v, want confirming payable nonterminal", event)
	}
	session.TxHash = nil
	event = paymentRealtimeBroadcastEvent(session)
	if event.Status != "active" || !event.Payable || event.Terminal || event.Paid {
		t.Fatalf("event state without tx = %#v, want active payable nonterminal", event)
	}
}
