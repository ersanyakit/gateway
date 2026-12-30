package realtime

import (
	"log"
	"net"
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
	Selection    string `json:"selection,omitempty"`
	TxHash       string `json:"tx_hash,omitempty"`
	SuccessPath  string `json:"success_path,omitempty"`
	ResultPath   string `json:"result_path,omitempty"`
	CancelPath   string `json:"cancel_path,omitempty"`
	Payable      bool   `json:"payable"`
	Terminal     bool   `json:"terminal"`
	UpdatedAt    int64  `json:"updated_at"`
}

// MerchantEvent tells an open dashboard that its data changed. It
// carries no payment data: the panel reloads its own authorized view.
type MerchantEvent struct {
	Event     string `json:"event"`
	UpdatedAt int64  `json:"updated_at"`
}

const merchantRoomPrefix = "merchant:"
const allMerchantsRoom = merchantRoomPrefix + "all"

type paymentClient struct {
	conn    *websocket.Conn
	updates chan any
	done    chan struct{}
	stop    sync.Once
}

func (c *paymentClient) close() {
	c.stop.Do(func() {
		close(c.done)
		// fasthttp can defer Close until the hijack callback returns. Wake a
		// blocked ReadMessage now so the handler can release its address watch.
		_ = c.conn.NetConn().SetDeadline(time.Now())
		if err := c.conn.Close(); err != nil {
			log.Printf("payment realtime connection close error=%v", err)
		}
	})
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

// SubscribeAdmin joins either one merchant's signal stream or the reserved
// all-merchants room. Checkout tokens cannot address either room.
func (h *PaymentHub) SubscribeAdmin(merchantID uuid.UUID, conn *websocket.Conn) {
	room := allMerchantsRoom
	if merchantID != uuid.Nil {
		room = merchantRoomPrefix + merchantID.String()
	}
	h.serve(room, conn, MerchantEvent{Event: "admin.connected", UpdatedAt: time.Now().UnixMilli()})
}

// NotifyMerchant coalesces invalidations for slow browsers. The event name is
// retained for panels already open when the gateway is upgraded.
func (h *PaymentHub) NotifyMerchant(merchantID uuid.UUID) {
	if h == nil || merchantID == uuid.Nil {
		return
	}
	event := MerchantEvent{Event: "payments.changed", UpdatedAt: time.Now().UnixMilli()}
	for _, room := range []string{merchantRoomPrefix + merchantID.String(), allMerchantsRoom} {
		for _, client := range h.clients(room) {
			select {
			case client.updates <- event:
			default:
			}
		}
	}
}

func (h *PaymentHub) serve(room string, conn *websocket.Conn, initial any) {
	client := &paymentClient{conn: conn, updates: make(chan any, 1), done: make(chan struct{})}
	h.add(room, client)
	defer h.remove(room, client)
	var writer sync.WaitGroup
	defer func() {
		client.close()
		// The hijacked connection and write buffer are pooled after we return.
		writer.Wait()
	}()

	if err := client.write(initial); err != nil {
		log.Printf("payment realtime initial write error=%v", err)
		return
	}
	snapshot, _ := initial.(PaymentEvent)
	if snapshot.Terminal {
		return
	}

	// One writer per socket keeps snapshots and updates in order. Neither a
	// blocked socket nor an unresponsive browser can stall the deposit worker.
	writer.Go(func() { client.writeUpdates(snapshot.Selection) })

	conn.SetReadLimit(1024)
	extend := func(string) error {
		err := conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		select {
		case <-client.done:
			return net.ErrClosed
		default:
			return err
		}
	}
	conn.SetPongHandler(extend)
	if err := extend(""); err != nil {
		return
	}
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (h *PaymentHub) Broadcast(token string, event PaymentEvent) {
	token = cleanToken(token)
	if h == nil || token == "" {
		return
	}
	event.SessionToken = token
	if event.UpdatedAt == 0 {
		event.UpdatedAt = time.Now().UnixMilli()
	}

	for _, client := range h.clients(token) {
		select {
		case client.updates <- event:
		default:
			// Never discard a terminal result behind a queued partial payment.
			// The client reconnects and receives the latest durable state.
			client.close()
		}
	}
}

func (c *paymentClient) writeUpdates(selection string) {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		var err error
		select {
		case <-c.done:
			return
		case update := <-c.updates:
			err = c.write(update)
			// Release the old subscription even when the tab cannot respond.
			if event, ok := update.(PaymentEvent); ok && (event.Terminal || event.Selection != selection) {
				c.close()
				return
			}
		case <-ticker.C:
			err = c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
		}
		if err != nil {
			c.close()
			return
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
	if err := c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return c.conn.WriteJSON(event)
}

func cleanToken(token string) string {
	token = strings.TrimSpace(token)
	if strings.HasPrefix(token, merchantRoomPrefix) {
		return ""
	}
	return token
}
