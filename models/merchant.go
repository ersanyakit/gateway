package models

import (
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type Merchant struct {
	ID       uuid.UUID `gorm:"type:uuid;primaryKey" json:"id"`
	Name     string    `gorm:"size:255;not null" json:"name"`
	Email    string    `gorm:"size:255;not null;index" json:"email"`
	Password string    `json:"-"`
	Domains  []Domain  `gorm:"foreignKey:MerchantID" json:"domains,omitempty"`
	IsActive bool      `gorm:"not null;default:true;index" json:"is_active"`

	TOTPSecret         string `gorm:"size:512;not null;default:''" json:"-"`
	TOTPLastStep       int64  `gorm:"not null;default:0" json:"-"`
	TOTPEpoch          int64  `gorm:"not null;default:0" json:"-"`
	TOTPRecoveryHashes string `gorm:"not null;default:''" json:"-"`

	HideTestnets bool   `gorm:"not null;default:false" json:"hide_testnets"`
	HiddenChains string `gorm:"size:1024;default:''" json:"hidden_chains"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (m Merchant) TOTPEnabled() bool {
	return m.TOTPSecret != ""
}

func (m Merchant) RecoveryCodesRemaining() int {
	return len(strings.Fields(m.TOTPRecoveryHashes))
}
