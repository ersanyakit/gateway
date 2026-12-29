package models

import (
	"strings"
	"time"

	"core/constants"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type OutboundPolicySetting struct {
	ID uuid.UUID `gorm:"type:uuid;default:uuid_generate_v4();primaryKey" json:"id"`

	MerchantID *uuid.UUID `gorm:"type:uuid;index" json:"merchant_id,omitempty"`
	DomainID   *uuid.UUID `gorm:"type:uuid;index" json:"domain_id,omitempty"`
	Chain      string     `gorm:"size:40;not null;default:'';index" json:"chain,omitempty"`
	Token      *string    `gorm:"type:varchar(128);index" json:"token,omitempty"`

	WhitelistRequired  bool   `gorm:"not null;default:false;index" json:"whitelist_required"`
	EmergencyFrozen    bool   `gorm:"not null;default:false;index" json:"emergency_frozen"`
	MaxAmountRaw       string `gorm:"type:text;not null;default:''" json:"max_amount_raw,omitempty"`
	VelocityLimitRaw   string `gorm:"type:text;not null;default:''" json:"velocity_limit_raw,omitempty"`
	VelocityWindowSecs int64  `gorm:"not null;default:86400" json:"velocity_window_secs"`

	CreatedBy string    `gorm:"size:255" json:"created_by,omitempty"`
	UpdatedBy string    `gorm:"size:255" json:"updated_by,omitempty"`
	CreatedAt time.Time `gorm:"index" json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (p *OutboundPolicySetting) BeforeCreate(tx *gorm.DB) error {
	normalizeOutboundPolicySetting(p)
	return nil
}

func (p *OutboundPolicySetting) BeforeUpdate(tx *gorm.DB) error {
	normalizeOutboundPolicySetting(p)
	return nil
}

type OutboundAddressWhitelist struct {
	ID uuid.UUID `gorm:"type:uuid;default:uuid_generate_v4();primaryKey" json:"id"`

	MerchantID *uuid.UUID `gorm:"type:uuid;index" json:"merchant_id,omitempty"`
	DomainID   *uuid.UUID `gorm:"type:uuid;index" json:"domain_id,omitempty"`
	Chain      string     `gorm:"size:40;not null;default:'';index" json:"chain,omitempty"`
	Token      *string    `gorm:"type:varchar(128);index" json:"token,omitempty"`
	Address    string     `gorm:"size:180;not null;index" json:"address"`
	// Legacy rows lost the original case of both address and token. Toggling
	// their active status cannot recover it, so only explicit entry sets this.
	CasePreserved bool      `gorm:"not null;default:false" json:"-"`
	Label         string    `gorm:"size:160" json:"label,omitempty"`
	IsActive      bool      `gorm:"not null;default:true;index" json:"is_active"`
	CreatedBy     string    `gorm:"size:255" json:"created_by,omitempty"`
	UpdatedBy     string    `gorm:"size:255" json:"updated_by,omitempty"`
	CreatedAt     time.Time `gorm:"index" json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func (w *OutboundAddressWhitelist) BeforeCreate(tx *gorm.DB) error {
	normalizeOutboundWhitelist(w)
	w.CasePreserved = true
	return nil
}

func (w *OutboundAddressWhitelist) BeforeUpdate(tx *gorm.DB) error {
	normalizeOutboundWhitelist(w)
	return nil
}

func normalizeOutboundPolicySetting(p *OutboundPolicySetting) {
	if p == nil {
		return
	}
	p.Chain = strings.ToLower(strings.TrimSpace(p.Chain))
	// Keep restrictive settings and velocity budgets keyed as before, even
	// when the existing token identifier has already lost its original case.
	normalizeTokenPointer(&p.Token, true)
	p.MaxAmountRaw = strings.TrimSpace(p.MaxAmountRaw)
	p.VelocityLimitRaw = strings.TrimSpace(p.VelocityLimitRaw)
	if p.VelocityWindowSecs <= 0 {
		p.VelocityWindowSecs = 86400
	}
	p.CreatedBy = strings.TrimSpace(p.CreatedBy)
	p.UpdatedBy = strings.TrimSpace(p.UpdatedBy)
}

func normalizeOutboundWhitelist(w *OutboundAddressWhitelist) {
	if w == nil {
		return
	}
	w.Chain = strings.ToLower(strings.TrimSpace(w.Chain))
	normalizeTokenPointer(&w.Token, OutboundAddressCaseInsensitive(w.Chain))
	w.Address = NormalizeOutboundAddress(w.Chain, w.Address)
	w.Label = strings.TrimSpace(w.Label)
	w.CreatedBy = strings.TrimSpace(w.CreatedBy)
	w.UpdatedBy = strings.TrimSpace(w.UpdatedBy)
}

// OutboundAddressCaseInsensitive only accepts known EVM networks. A wildcard
// entry may later be used on a case-sensitive network, so preserve its case.
func OutboundAddressCaseInsensitive(chain string) bool {
	switch strings.ToLower(strings.TrimSpace(chain)) {
	case constants.ChainName(constants.Ethereum), "eth",
		constants.ChainName(constants.Base),
		constants.ChainName(constants.Arbitrum), "arb", "arbitrum-one",
		constants.ChainName(constants.Binance), "bnb chain", "bsc", "binance", "bnb",
		constants.ChainName(constants.Unichain), "uni",
		constants.ChainName(constants.Avalanche), "avax",
		constants.ChainName(constants.Chiliz), "chz",
		constants.ChainName(constants.ChilizSpicy), "chiliz spicy", "spicy":
		return true
	default:
		return false
	}
}

func NormalizeOutboundAddress(chain, address string) string {
	address = strings.TrimSpace(address)
	if OutboundAddressCaseInsensitive(chain) {
		return strings.ToLower(address)
	}
	return address
}

func normalizeTokenPointer(token **string, foldCase bool) {
	if token == nil || *token == nil {
		return
	}
	value := strings.TrimSpace(**token)
	if value == "" {
		*token = nil
		return
	}
	if foldCase {
		value = strings.ToLower(value)
	}
	*token = &value
}
