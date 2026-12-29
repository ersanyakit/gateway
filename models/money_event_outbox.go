package models

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	MoneyEventOutboxStatusPending    = "pending"
	MoneyEventOutboxStatusProcessing = "processing"
	MoneyEventOutboxStatusDelivered  = "delivered"
	MoneyEventOutboxStatusFailed     = "failed"
	MoneyEventOutboxStatusDeadLetter = "dead_letter"
)

type MoneyEventOutbox struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`

	EventID      string `gorm:"size:256;not null;uniqueIndex:ux_money_event_outboxes_event_id" json:"event_id"`
	EventType    string `gorm:"size:120;not null;index" json:"event_type"`
	EventVersion string `gorm:"size:16;not null;default:v1" json:"event_version"`

	AggregateType string `gorm:"size:64;not null;index:idx_money_event_outbox_aggregate,priority:1;index:idx_money_event_outbox_aggregate_sequence,priority:3;uniqueIndex:ux_money_event_outbox_aggregate_sequence,priority:3,where:sequence > 0" json:"aggregate_type"`
	AggregateID   string `gorm:"size:256;not null;index:idx_money_event_outbox_aggregate,priority:2;index:idx_money_event_outbox_aggregate_sequence,priority:4;uniqueIndex:ux_money_event_outbox_aggregate_sequence,priority:4,where:sequence > 0" json:"aggregate_id"`
	Sequence      int64  `gorm:"not null;default:0;index:idx_money_event_outbox_aggregate_sequence,priority:5;uniqueIndex:ux_money_event_outbox_aggregate_sequence,priority:5,where:sequence > 0" json:"sequence"`

	MerchantID uuid.UUID `gorm:"type:uuid;not null;index;uniqueIndex:ux_money_event_outboxes_idempotency_scope,priority:1;index:idx_money_event_outbox_aggregate_sequence,priority:1;uniqueIndex:ux_money_event_outbox_aggregate_sequence,priority:1,where:sequence > 0" json:"merchant_id"`
	DomainID   uuid.UUID `gorm:"type:uuid;not null;index;uniqueIndex:ux_money_event_outboxes_idempotency_scope,priority:2;index:idx_money_event_outbox_aggregate_sequence,priority:2;uniqueIndex:ux_money_event_outbox_aggregate_sequence,priority:2,where:sequence > 0" json:"domain_id"`

	IdempotencyKey string `gorm:"size:256;not null;uniqueIndex:ux_money_event_outboxes_idempotency_scope,priority:3" json:"idempotency_key"`
	PayloadJSON    string `gorm:"type:json;not null;check:money_event_outboxes_payload_object_check,CAST(payload_json AS TEXT) LIKE '{%}'" json:"payload_json"`

	Status   string `gorm:"size:32;not null;index" json:"status"`
	Attempts uint   `gorm:"not null;default:0" json:"attempts"`

	LockedUntil *time.Time `gorm:"index" json:"locked_until,omitempty"`
	LeaseToken  *uuid.UUID `gorm:"type:uuid" json:"-"`
	LastError   string     `gorm:"type:text" json:"last_error,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (event *MoneyEventOutbox) BeforeCreate(*gorm.DB) error {
	payload := strings.TrimSpace(event.PayloadJSON)
	if !strings.HasPrefix(payload, "{") || !json.Valid([]byte(payload)) {
		return errors.New("outbox payload must be a JSON object")
	}
	event.PayloadJSON = payload
	return ensureUUID(&event.ID)
}
