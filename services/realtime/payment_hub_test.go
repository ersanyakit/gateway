package realtime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
)

func TestCleanToken(t *testing.T) {
	if got := cleanToken(" token "); got != "token" {
		t.Fatalf("cleanToken = %q", got)
	}
	if got := cleanToken("   "); got != "" {
		t.Fatalf("blank cleanToken = %q", got)
	}
	if got := cleanToken(allMerchantsRoom); got != "" {
		t.Fatalf("checkout token can address the admin room: %q", got)
	}
}

func TestPaymentHubMerchantRooms(t *testing.T) {
	var none *PaymentHub
	none.NotifyMerchant(uuid.New())
	none.Broadcast("token", PaymentEvent{})

	hub := NewPaymentHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			hub.SubscribeMerchant(uuid.MustParse(r.URL.Path[1:]), conn)
		}
	}))
	defer server.Close()
	open := func(id uuid.UUID) *websocket.Conn {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/"+id.String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	expect := func(conn *websocket.Conn, want string) {
		t.Helper()
		var event MerchantEvent
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		if err := conn.ReadJSON(&event); err != nil || event.Event != want {
			t.Fatalf("event = %+v, %v, want %s", event, err, want)
		}
	}
	first, second := uuid.New(), uuid.New()
	a, b := open(first), open(second)
	defer a.Close()
	defer b.Close()
	expect(a, "merchant.connected")
	expect(b, "merchant.connected")

	hub.Broadcast(merchantRoomPrefix+first.String(), PaymentEvent{Status: "private"})
	hub.NotifyMerchant(first)
	expect(a, "payments.changed")
	hub.NotifyMerchant(second)
	expect(b, "payments.changed")
	_ = b.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if _, extra, err := b.ReadMessage(); err == nil {
		t.Fatalf("another merchant received %s", extra)
	}
}

func TestPaymentHubAddRemoveAndClients(t *testing.T) {
	hub := NewPaymentHub()
	client := &paymentClient{}
	hub.add("token", client)
	clients := hub.clients("token")
	if len(clients) != 1 || clients[0] != client {
		t.Fatalf("clients = %#v", clients)
	}
	hub.remove("token", client)
	if clients := hub.clients("token"); len(clients) != 0 {
		t.Fatalf("clients after remove = %#v", clients)
	}
	if _, ok := hub.rooms["token"]; ok {
		t.Fatal("empty room should be deleted")
	}
}

func TestCheckoutReceivesTerminalPaymentUpdate(t *testing.T) {
	hub := NewPaymentHub()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err == nil {
			hub.Subscribe("checkout-one", conn, PaymentEvent{Status: "active", Payable: true})
		}
	}))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var initial, update PaymentEvent
	if err := conn.ReadJSON(&initial); err != nil || initial.Event != "payment.connected" || !initial.Payable {
		t.Fatalf("initial snapshot: %+v, %v", initial, err)
	}
	hub.Broadcast("checkout-two", PaymentEvent{Event: "payment.updated", Status: "failed"})
	hub.Broadcast("checkout-one", PaymentEvent{Event: "payment.updated", Status: "paid", Paid: true, Terminal: true})
	if err := conn.ReadJSON(&update); err != nil || update.Event != "payment.updated" || update.SessionToken != "checkout-one" || !update.Paid || !update.Terminal || update.Payable {
		t.Fatalf("terminal event: %+v, %v", update, err)
	}
}
