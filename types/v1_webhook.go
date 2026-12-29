package types

import "time"

// V1WebhookDelivery contains only public delivery metadata. Recipient details,
// payloads, worker leases and provider error text are intentionally private.
type V1WebhookDelivery struct {
	DeliveryID         string     `json:"delivery_id" format:"uuid"`
	EventID            string     `json:"event_id"`
	EventType          string     `json:"event_type" example:"payment.succeeded.v1"`
	EventVersion       string     `json:"event_version" example:"v1"`
	ResourceType       string     `json:"resource_type" example:"payment"`
	ResourceID         string     `json:"resource_id"`
	Sequence           int64      `json:"sequence"`
	Status             string     `json:"status" enums:"pending,processing,failed,succeeded,dead_letter"`
	Attempts           uint       `json:"attempts"`
	FailureCategory    string     `json:"failure_category,omitempty" example:"timeout"`
	NextRetryAt        *time.Time `json:"next_retry_at,omitempty"`
	DeliveredAt        *time.Time `json:"delivered_at,omitempty"`
	OriginalDeliveryID string     `json:"original_delivery_id,omitempty" format:"uuid"`
	ReplayCount        uint       `json:"replay_count"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type V1WebhookDeliveryPage struct {
	Deliveries []V1WebhookDelivery `json:"deliveries"`
	Total      int64               `json:"total"`
	Page       int                 `json:"page" example:"1"`
	Limit      int                 `json:"limit" example:"20"`
}

type V1WebhookDeliveriesResponse struct {
	Result string                `json:"result" example:"ok"`
	Data   V1WebhookDeliveryPage `json:"data"`
}

type V1WebhookReplayRequest struct {
	DeliveryID string `json:"delivery_id" format:"uuid" validate:"required" example:"550e8400-e29b-41d4-a716-446655440000"`
}

type V1WebhookReplayData struct {
	Created  bool              `json:"created"`
	Delivery V1WebhookDelivery `json:"delivery"`
}

type V1WebhookReplayResponse struct {
	Result string              `json:"result" example:"ok"`
	Data   V1WebhookReplayData `json:"data"`
}
