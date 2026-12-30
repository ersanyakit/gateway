package models

import (
	"errors"
	"math/big"
	"strings"
	"time"
)

const (
	PlatformFeePayment    = "payment"
	PlatformFeeWithdrawal = "withdrawal"
	PlatformFeeRefund     = "refund"

	// Rates are basis points: 10 is 0.10%, one in a thousand.
	DefaultPlatformFeeBps uint32 = 10
	MaxPlatformFeeBps     uint32 = 1000

	platformFeeSettingID = 1
)

var ErrPlatformFeeRate = errors.New("platform fee rate must be between 0 and 1000 basis points")

// PlatformFeeSetting is a single row. A change applies to later transactions;
// the ledger keeps the amount that was actually charged on earlier ones.
type PlatformFeeSetting struct {
	ID            uint32    `gorm:"primaryKey;autoIncrement:false" json:"-"`
	PaymentBps    uint32    `gorm:"not null" json:"payment_bps"`
	WithdrawalBps uint32    `gorm:"not null" json:"withdrawal_bps"`
	RefundBps     uint32    `gorm:"not null" json:"refund_bps"`
	UpdatedBy     string    `gorm:"size:255" json:"updated_by,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func DefaultPlatformFeeSetting() PlatformFeeSetting {
	return PlatformFeeSetting{
		ID: platformFeeSettingID, PaymentBps: DefaultPlatformFeeBps,
		WithdrawalBps: DefaultPlatformFeeBps, RefundBps: DefaultPlatformFeeBps,
	}
}

func (s PlatformFeeSetting) Validate() error {
	if max(s.PaymentBps, s.WithdrawalBps, s.RefundBps) > MaxPlatformFeeBps {
		return ErrPlatformFeeRate
	}
	return nil
}

func (s PlatformFeeSetting) Bps(operation string) uint32 {
	switch operation {
	case PlatformFeePayment:
		return s.PaymentBps
	case PlatformFeeWithdrawal:
		return s.WithdrawalBps
	case PlatformFeeRefund:
		return s.RefundBps
	}
	return 0
}

// PlatformFeeRaw rounds down to the asset's smallest unit.
func PlatformFeeRaw(amountRaw string, bps uint32) *big.Int {
	amount, ok := new(big.Int).SetString(strings.TrimSpace(amountRaw), 10)
	if !ok || amount.Sign() <= 0 || bps == 0 {
		return new(big.Int)
	}
	amount.Mul(amount, big.NewInt(int64(bps)))
	return amount.Quo(amount, big.NewInt(10_000))
}

// NetworkFee is what the chain charged the sender, in the native coin.
type NetworkFee struct {
	AmountRaw string
	Symbol    string
	Decimals  uint8
}
