package realtime

import (
	"log"
	"strings"
	"sync"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
)

type PaymentEvent struct {
	Event        string `json:"event"`
	Status       string `json:"status"`
	Paid         bool   `json:"paid"`
	SessionToken string `json:"session_token"`
	PaymentID    string `json:"payment_id"`
	TxHash       string `json:"tx_hash,omitempty"`
	SuccessPath  string `json:"success_path,omitempty"`
	ResultPath   string `json:"result_path,omitempty"`
	CancelPath   string `json:"cancel_path,omitempty"`
	Payable      bool   `json:"payable"`
	Terminal     bool   `json:"terminal"`
	UpdatedAt    int64  `json:"updated_at"`
}

// MerchantEvent tells an open merchant panel that its payments changed. It
// carries no payment data: the panel reloads its own authorized view.
type MerchantEvent struct {
	Event     string `json:"event"`
	UpdatedAt int64  `json:"updated_at"`
}

const merchantRoomPrefix = "merchant:"

type paymentClient struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

type PaymentHub struct {
	mu    sync.RWMutex
	rooms map[string]map[*paymentClient]struct{}
}

func NewPaymentHub() *PaymentHub {
	return &PaymentHub{
		rooms: make(map[string]map[*paymentClient]struct{}),
	}
}

func (h *PaymentHub) Subscribe(token string, conn *websocket.Conn, initial PaymentEvent) {
	token = cleanToken(token)
	if conn == nil {
		log.Printf("payment realtime subscribe error=nil websocket connection")
		return
	}
	if token == "" {
		if err := conn.Close(); err != nil {
			log.Printf("payment realtime invalid-token connection close error=%v", err)
		}
		return
	}

	initial.Event = "payment.connected"
	initial.SessionToken = token
	if initial.Status == "" {
		initial.Status = "awaiting_payment"
	}
	if initial.SuccessPath == "" {
		initial.SuccessPath = "/checkout/" + token + "/return/success"
	}
	if initial.CancelPath == "" {
		initial.CancelPath = "/checkout/" + token + "/cancel"
	}
	if initial.UpdatedAt == 0 {
		initial.UpdatedAt = time.Now().UnixMilli()
	}
	h.serve(token, conn, initial)
}

// SubscribeMerchant keeps a merchant panel connected until the browser leaves.
func (h *PaymentHub) SubscribeMerchant(merchantID uuid.UUID, conn *websocket.Conn) {
	h.serve(merchantRoomPrefix+merchantID.String(), conn, MerchantEvent{Event: "merchant.connected", UpdatedAt: time.Now().UnixMilli()})
}

// NotifyMerchant announces a payment change to the merchant's open panels. It
// does not wait for the browsers, so a slow panel cannot delay a payer.
func (h *PaymentHub) NotifyMerchant(merchantID uuid.UUID) {
	if h == nil || merchantID == uuid.Nil {
		return
	}
	h.notifyRoom(merchantRoomPrefix + merchantID.String())
}

// NotifyMerchants announces a change made by a batch worker, which does not
// report whose payments it touched, to every open panel.
func (h *PaymentHub) NotifyMerchants() {
	if h == nil {
		return
	}
	h.mu.RLock()
	rooms := make([]string, 0, len(h.rooms))
	for room := range h.rooms {
		if strings.HasPrefix(room, merchantRoomPrefix) {
			rooms = append(rooms, room)
		}
	}
	h.mu.RUnlock()
	for _, room := range rooms {
		h.notifyRoom(room)
	}
}

func (h *PaymentHub) notifyRoom(room string) {
	event := MerchantEvent{Event: "payments.changed", UpdatedAt: time.Now().UnixMilli()}
	for _, client := range h.clients(room) {
		go h.send(room, client, event)
	}
}

func (h *PaymentHub) serve(room string, conn *websocket.Conn, initial any) {
	client := &paymentClient{conn: conn}
	h.add(room, client)
	defer h.remove(room, client)
	defer func() {
		if err := conn.Close(); err != nil {
			log.Printf("payment realtime connection close error=%v", err)
		}
	}()

	if err := client.write(initial); err != nil {
		log.Printf("payment realtime initial write error=%v", err)
		return
	}

	conn.SetReadLimit(1024)
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (h *PaymentHub) Broadcast(token string, event PaymentEvent) {
	token = cleanToken(token)
	if token == "" {
		return
	}
	event.SessionToken = token
	if event.UpdatedAt == 0 {
		event.UpdatedAt = time.Now().UnixMilli()
	}

	for _, client := range h.clients(token) {
		h.send(token, client, event)
	}
}

func (h *PaymentHub) send(room string, client *paymentClient, event any) {
	if err := client.write(event); err != nil {
		log.Printf("payment realtime broadcast write error=%v", err)
		h.remove(room, client)
		if closeErr := client.conn.Close(); closeErr != nil {
			log.Printf("payment realtime broadcast connection close error=%v", closeErr)
		}
	}
}

func (h *PaymentHub) add(token string, client *paymentClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rooms[token] == nil {
		h.rooms[token] = make(map[*paymentClient]struct{})
	}
	h.rooms[token][client] = struct{}{}
}

func (h *PaymentHub) remove(token string, client *paymentClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	room := h.rooms[token]
	if room == nil {
		return
	}
	delete(room, client)
	if len(room) == 0 {
		delete(h.rooms, token)
	}
}

func (h *PaymentHub) clients(token string) []*paymentClient {
	h.mu.RLock()
	defer h.mu.RUnlock()
	room := h.rooms[token]
	if len(room) == 0 {
		return nil
	}
	clients := make([]*paymentClient, 0, len(room))
	for client := range room {
		clients = append(clients, client)
	}
	return clients
}

func (c *paymentClient) write(event any) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return c.conn.WriteJSON(event)
}

func cleanToken(token string) string {
	return strings.TrimSpace(token)
}
