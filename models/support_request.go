package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	SupportRequestOpen   = "open"
	SupportRequestClosed = "closed"
)

// SupportRequest is a local inbox entry. The contact address and message
// belong to authorized staff views only.
type SupportRequest struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey"`
	Topic     string    `gorm:"size:24;not null"`
	Language  string    `gorm:"size:2;not null"`
	Email     string    `gorm:"size:254;not null" json:"-"`
	Message   string    `gorm:"size:3000;not null" json:"-"`
	Status    string    `gorm:"size:16;not null;default:open;index:idx_support_requests_status_created,priority:1"`
	CreatedAt time.Time `gorm:"not null;index:idx_support_requests_status_created,priority:2"`
	UpdatedAt time.Time `gorm:"not null"`
	ClosedAt  *time.Time
	ClosedBy  string `gorm:"size:255" json:"-"`
}

func (r *SupportRequest) BeforeCreate(*gorm.DB) error { return ensureUUID(&r.ID) }
