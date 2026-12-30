package handlers

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"core/constants"
	"core/models"
	"core/services/realtime"

	"github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	fiberhtml "github.com/gofiber/template/html/v3"
	"github.com/google/uuid"
)

func TestVerifiedCheckoutKeepsConfirmingAfterDeadline(t *testing.T) {
	now := time.Now()
	expired, pending := now.Add(-time.Minute), now.Add(10*time.Minute)
	chain := constants.Ethereum
	session := &models.PaymentSession{
		ID: uuid.New(), SessionToken: "confirm", Status: models.PaymentStatusAwaitingPayment,
		SelectedChainID: &chain, SelectedSymbol: "ETH", SelectedDecimals: 18, ExpectedAmountRaw: "1000000000000000000",
		DepositAddress: "0x1111111111111111111111111111111111111111", ExpiresAt: &expired, CheckoutPendingUntil: &pending,
		CheckoutPendingTransfers: []models.CheckoutPendingTransfer{{TxHash: "seen", LogIndex: "0", AmountRaw: "1000000000000000000", ConfirmationsRequired: 6}},
	}
	repo := &fakeCheckoutMutationRepo{fakePaymentSessionRepo: &fakePaymentSessionRepo{sessions: []*models.PaymentSession{session}}}
	deps := PaymentHandlerDeps{PaymentRepo: repo, PaymentHub: realtime.NewPaymentHub()}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Get("/checkout/:token", HandleCheckout(deps))
	app.Get("/checkout/:token/pay", HandleCheckoutPay(deps))
	app.Get("/checkout/:token/status.json", HandleCheckoutStatus(deps))
	app.Get("/checkout/:token/qr.svg", HandleCheckoutQRCodeSVG(deps))
	app.Post("/checkout/:token/change", HandleCheckoutChangeAsset(deps))
	app.Post("/checkout/:token/select", HandleCheckoutSelectAsset(deps))
	app.Post("/checkout/:token/cancel", HandleCheckoutCancel(deps))
	for _, path := range []string{"", "/pay", "/status.json", "/qr.svg", "/change", "/select", "/cancel"} {
		method := http.MethodGet
		switch path {
		case "/change", "/select", "/cancel":
			method = http.MethodPost
		}
		resp, err := app.Test(httptest.NewRequest(method, "/checkout/confirm"+path+"?lang=tr", nil))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		switch path {
		case "/pay":
			if resp.StatusCode != http.StatusOK || !strings.Contains(text, `data-checkout-status="confirming"`) ||
				!strings.Contains(text, "Ödeme onaylanıyor") || !strings.Contains(text, `class="crypto-payment-pane" data-payable-action hidden`) ||
				strings.Contains(text, `src="/checkout/confirm/qr.svg"`) || strings.Contains(text, `method="post"`) {
				t.Fatal("confirmation page must keep the status visible and prevent further payment actions")
			}
		case "/status.json":
			for _, want := range []string{`"status":"confirming"`, `"payable":false`, `"terminal":false`, `"paid":false`} {
				if resp.StatusCode != http.StatusOK || !strings.Contains(text, want) {
					t.Fatalf("expected %s in %s", want, text)
				}
			}
		case "/qr.svg":
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("QR status = %d", resp.StatusCode)
			}
		default:
			if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/checkout/confirm/pay?lang=tr" {
				t.Fatalf("%s%s returned %d %q", method, path, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
	}
	if repo.expireCalls+repo.cancelCalls+repo.resetCalls+repo.selectCalls != 0 || paymentSessionResponseStatus(*session, now) != session.Status {
		t.Fatal("in-flight checkout was expired or mutated")
	}
	if event := checkoutRealtimeEvent(*session, now); event.Status != checkoutStateConfirming || event.Terminal || event.Payable || event.Paid || event.ResultPath != "" {
		t.Fatalf("unexpected confirming event: %+v", event)
	}
	if state := checkoutPayerState(*session, pending.Add(time.Second)); state.Status != checkoutStateExpired || !state.Terminal {
		t.Fatalf("expired confirmation window stayed open: %+v", state)
	}
}

func TestCheckoutAggregateOnlyRequestsShortfall(t *testing.T) {
	chain := constants.Bitcoin
	session := &models.PaymentSession{
		ID: uuid.New(), SessionToken: "short", Status: models.PaymentStatusPartialPaid, PaymentOutcome: models.PaymentOutcomePartialAggregating,
		SelectedChainID: &chain, SelectedSymbol: "BTC", SelectedDecimals: 8, DepositAddress: "receiver",
		ExpectedAmountRaw: "100000000", MatchedAmountRaw: "70000000", ShortfallAmountRaw: "30000000",
	}
	const uri = "bitcoin:receiver?amount=0.3"
	deps := PaymentHandlerDeps{PaymentRepo: &fakePaymentSessionRepo{sessions: []*models.PaymentSession{session}}}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Get("/checkout/:token/pay", HandleCheckoutPay(deps))
	app.Get("/checkout/:token/qr.svg", handleCheckoutQRCode(deps, func(c fiber.Ctx, payload string) error {
		return c.SendString(payload)
	}))
	for _, route := range []string{"pay", "qr.svg"} {
		resp, err := app.Test(httptest.NewRequest(http.MethodGet, "/checkout/short/"+route+"?lang=en", nil))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		text := string(body)
		if resp.StatusCode != http.StatusOK || !strings.Contains(text, uri) || strings.Contains(text, "?amount=1") {
			t.Fatalf("%s did not use the remaining amount", route)
		}
		if route == "pay" && (!strings.Contains(text, "0.3 BTC") || strings.Contains(text, "1 BTC") || strings.Contains(text, `method="post"`)) {
			t.Fatal("pay page offered the original total, cancellation or asset selection")
		}
	}
	status := checkoutStatusPayload(*session, time.Now())
	if status["amount_display"] != "0.3 BTC" || status["payment_uri"] != uri || status["shortfall_amount_raw"] != "30000000" {
		t.Fatalf("partial status = %v", status)
	}
	until := time.Now().Add(time.Minute)
	session.CheckoutPendingUntil = &until
	session.CheckoutPendingTransfers = []models.CheckoutPendingTransfer{{TxHash: "second", AmountRaw: "30000000", ConfirmationsRequired: 3}}
	if next := checkoutStatusPayload(*session, time.Now()); next["status"] != checkoutStateConfirming || next["payable"] != false || next["payment_uri"] != nil {
		t.Fatalf("second transfer did not suspend payment instructions: %v", next)
	}
}

func TestHandleCheckoutStatusWatchFallback(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	for _, tc := range []struct {
		name, header, status, outcome string
		expires                       *time.Time
		wantCalls                     int
	}{
		{"plain API read", "", models.PaymentStatusAwaitingPayment, "", nil, 0},
		{"unbound watch header", "1", models.PaymentStatusAwaitingPayment, "", nil, 0},
		{"invalid flag", "true", models.PaymentStatusAwaitingPayment, "", nil, 0},
		{"fallback poll", "1", models.PaymentStatusAwaitingPayment, "", nil, 1},
		{"no asset selected", "1", models.PaymentStatusPending, "", nil, 0},
		{"paid", "1", models.PaymentStatusPaid, "", nil, 0},
		{"canceled", "1", models.PaymentStatusCanceled, "", nil, 0},
		{"expired during poll", "1", models.PaymentStatusAwaitingPayment, "", &past, 0},
		{"partial open", "1", models.PaymentStatusPartialPaid, models.PaymentOutcomePartialAggregating, nil, 1},
		{"partial terminal", "1", models.PaymentStatusPartialPaid, models.PaymentOutcomePartialUnsupported, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := &models.PaymentSession{
				ID: uuid.New(), SessionToken: "watch-test", Status: tc.status,
				PaymentOutcome: tc.outcome, ExpiresAt: tc.expires,
			}
			chain := constants.Ethereum
			if tc.status != models.PaymentStatusPending {
				session.SelectedChainID = &chain
				session.SelectedSymbol = "ETH"
				session.DepositAddress = "0x1111111111111111111111111111111111111111"
			}
			calls, canceled := 0, 0
			app := fiber.New()
			app.Get("/checkout/:token/status.json", HandleCheckoutStatus(PaymentHandlerDeps{
				PaymentRepo: &fakePaymentSessionRepo{sessions: []*models.PaymentSession{session}},
				PaymentHub:  realtime.NewPaymentHub(),
				CancelCheckoutWatch: func(got models.PaymentSession) {
					if got.ID != session.ID {
						t.Error("unexpected cancellation")
					}
					canceled++
				},
				WatchCheckout: func(got models.PaymentSession, once bool) func() {
					calls++
					if !once || got.ID != session.ID || got.SelectedChainID == nil ||
						*got.SelectedChainID != chain || got.DepositAddress != session.DepositAddress {
						t.Error("expected a single lookup for the stored checkout selection")
					}
					return func() {}
				},
			}))
			path := "/checkout/watch-test/status.json?address=other"
			if tc.header != "" && tc.name != "unbound watch header" {
				path += "&selection=" + checkoutSelection(*session)
			}
			req := httptest.NewRequest(http.MethodGet, path, nil)
			if tc.header != "" {
				req.Header.Set("X-Checkout-Watch", tc.header)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || calls != tc.wantCalls {
				t.Fatalf("status=%d watch calls=%d, want 200 and %d calls", resp.StatusCode, calls, tc.wantCalls)
			}
			if (canceled == 1) != (tc.expires != nil) {
				t.Fatalf("unexpected expiry cancellations: %d", canceled)
			}
		})
	}
}

func TestCheckoutSelectionBindsPayPageToItsInstructions(t *testing.T) {
	chain := constants.Ethereum
	session := &models.PaymentSession{
		ID: uuid.New(), SessionToken: "tab", Status: models.PaymentStatusAwaitingPayment,
		SelectedChainID: &chain, SelectedSymbol: "ETH", DepositAddress: "receiver",
		SelectedDecimals: 18, ExpectedAmountRaw: "1000000000000000000",
	}
	repo := &fakeCheckoutMutationRepo{fakePaymentSessionRepo: &fakePaymentSessionRepo{sessions: []*models.PaymentSession{session}}}
	var canceled []string
	deps := PaymentHandlerDeps{
		PaymentRepo: repo, PaymentHub: realtime.NewPaymentHub(),
		WatchCheckout: func(models.PaymentSession, bool) func() {
			t.Error("stale page started a watch")
			return func() {}
		},
		CancelCheckoutWatch: func(p models.PaymentSession) { canceled = append(canceled, checkoutSelection(p)) },
	}
	app := fiber.New(fiber.Config{Views: fiberhtml.New("../../views", ".html")})
	app.Get("/checkout/:token/pay", HandleCheckoutPay(deps))
	app.Get("/checkout/:token/status.json", HandleCheckoutStatus(deps))
	app.Get("/checkout/:token/qr.svg", HandleCheckoutQRCodeSVG(deps))
	app.Post("/checkout/:token/change", HandleCheckoutChangeAsset(deps))
	app.Post("/checkout/:token/cancel", HandleCheckoutCancel(deps))
	visit := func(path, key string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/checkout/tab/"+path+"?selection="+key, nil)
		if path == "change" || path == "cancel" {
			req = httptest.NewRequest(http.MethodPost, "/checkout/tab/"+path, strings.NewReader("selection="+key))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("X-Checkout-Watch", "1")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s status=%d, want %d, err=%v", path, resp.StatusCode, want, err)
		}
		return string(data)
	}
	old := checkoutSelection(*session)
	page := visit("pay", "", http.StatusOK)
	if old == "" || !strings.Contains(page, "/checkout/tab/qr.svg?selection="+old) || !strings.Contains(page, `name="selection" value="`+old+`"`) {
		t.Fatal("payment instructions must bind the QR code and forms to the rendered selection")
	}
	// Changing only the network can leave the exact same symbol and address.
	other := constants.Base
	session.SelectedChainID = &other
	if !strings.Contains(visit("status.json", old, http.StatusConflict), `"selection_changed":true`) {
		t.Fatal("stale pay tab was not instructed to refresh")
	}
	visit("qr.svg", old, http.StatusConflict)
	visit("change", old, http.StatusSeeOther)
	visit("cancel", old, http.StatusSeeOther)
	if repo.resetCalls != 0 || repo.cancelCalls != 0 || len(canceled) != 0 {
		t.Fatal("stale tab changed the newer selection")
	}
	current := checkoutSelection(*session)
	visit("change", current, http.StatusSeeOther)
	if repo.resetCalls != 1 || len(canceled) != 1 || canceled[0] != current {
		t.Fatal("reset must cancel exactly the old address watch")
	}
}

func TestCheckoutSocketWatchesOnlyBoundSelectionAndReleases(t *testing.T) {
	chain := constants.Ethereum
	session := models.PaymentSession{
		ID: uuid.New(), SessionToken: "tab", Status: models.PaymentStatusAwaitingPayment,
		SelectedChainID: &chain, SelectedSymbol: "ETH", DepositAddress: "receiver",
	}
	hub := realtime.NewPaymentHub()
	activity := make(chan string, 8)
	app := fiber.New()
	app.Get("/checkout/:token/ws", HandleCheckoutSocket(PaymentHandlerDeps{
		PaymentRepo: &fakePaymentSessionRepo{sessions: []*models.PaymentSession{&session}},
		PaymentHub:  hub,
		WatchCheckout: func(p models.PaymentSession, once bool) func() {
			activity <- checkoutSelection(p)
			return func() { activity <- "released" }
		},
	}))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Shutdown() })
	go app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
	endpoint := "ws://" + listener.Addr().String() + "/checkout/tab/ws"
	key := checkoutSelection(session)
	if conn, resp, err := websocket.DefaultDialer.Dial(endpoint+"?selection=old", nil); err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("stale socket handshake should fail, err=%v", err)
	}
	open := func(query string) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.DefaultDialer.Dial(endpoint+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var snapshot realtime.PaymentEvent
		if err := conn.ReadJSON(&snapshot); err != nil || snapshot.Selection != key {
			t.Fatalf("initial selection = %q, err=%v", snapshot.Selection, err)
		}
		return conn
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-activity:
			if got != want {
				t.Fatalf("subscription = %q, want %q", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing subscription action %q", want)
		}
	}
	_ = open("").Close()
	if len(activity) != 0 {
		t.Fatal("unbound subscriber started a watch")
	}
	_ = open("?selection=" + key).Close()
	expect(key)
	expect("released")
	for _, update := range []realtime.PaymentEvent{{Selection: "another", Status: "active"}, {Selection: key, Status: "paid", Paid: true, Terminal: true}} {
		conn := open("?selection=" + key)
		expect(key)
		hub.Broadcast(session.SessionToken, update)
		var got realtime.PaymentEvent
		if err := conn.ReadJSON(&got); err != nil || got.Status != update.Status {
			t.Fatalf("last update = %+v, err=%v", got, err)
		}
		// The server must release even if an old tab never closes its socket.
		expect("released")
	}
}

func TestCheckoutWatchPayPageLifecycle(t *testing.T) {
	tmpl, err := parseCheckoutTemplate("../../views/gateway/pay.html")
	if err != nil {
		t.Fatal(err)
	}
	var html strings.Builder
	if err := tmpl.Execute(&html, fiber.Map{
		"Locale":    CheckoutMenu("tr", "/checkout/test/pay", ""),
		"Session":   models.PaymentSession{SessionToken: "test", SelectedSymbol: "ETH"},
		"ChainName": "Ethereum",
	}); err != nil {
		t.Fatal(err)
	}
	script := html.String()
	for _, marker := range []string{
		`function stopPaymentUpdates()`, `clearTimeout(statusTimer)`, `clearTimeout(reconnectTimer)`, `statusRequest.abort()`, `paymentSocket.close()`,
		`data.selection_changed`, `stopPaymentUpdates()`, `window.location.reload()`, `if (paymentFinished) stopPaymentUpdates()`,
		`/ws" + watchQuery`,
		`paymentSocket.readyState === WebSocket.OPEN ? {} : { "X-Checkout-Watch": "1" }`,
		`/status.json" + watchQuery`, `headers: headers`, `signal: statusRequest.signal`,
		`window.addEventListener("pagehide"`, `pageClosed = true`, `stopPaymentUpdates()`,
		`function startPaymentUpdates()`, `connectPaymentSocket()`, `if (paymentSocket) scheduleStatusPoll()`, `else pollStatus()`,
		`window.addEventListener("pageshow"`, `if (!event.persisted) return`, `pageClosed = false`, `startPaymentUpdates()`,
	} {
		var found bool
		_, script, found = strings.Cut(script, marker)
		if !found {
			t.Fatalf("checkout watch lifecycle missing or out of order: %q", marker)
		}
	}
}
