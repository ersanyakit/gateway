package models

import (
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Generate keys in Go so inserts (including batches) work with any dialect.
// Callers may already have assigned IDs referenced by related rows.
func ensureUUID(id *uuid.UUID) error {
	if *id != uuid.Nil {
		return nil
	}
	value, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	*id = value
	return nil
}

// Models with additional create-time logic call ensureUUID in their own hook.
func (m *APIRateLimitCounter) BeforeCreate(*gorm.DB) error              { return ensureUUID(&m.ID) }
func (m *APISignedRequestReplay) BeforeCreate(*gorm.DB) error           { return ensureUUID(&m.ID) }
func (m *ActivityLog) BeforeCreate(*gorm.DB) error                      { return ensureUUID(&m.ID) }
func (m *Block) BeforeCreate(*gorm.DB) error                            { return ensureUUID(&m.ID) }
func (m *ChainFact) BeforeCreate(*gorm.DB) error                        { return ensureUUID(&m.ID) }
func (m *Deposit) BeforeCreate(*gorm.DB) error                          { return ensureUUID(&m.ID) }
func (m *Domain) BeforeCreate(*gorm.DB) error                           { return ensureUUID(&m.ID) }
func (m *IdempotencyKey) BeforeCreate(*gorm.DB) error                   { return ensureUUID(&m.ID) }
func (m *LedgerBalanceProjection) BeforeCreate(*gorm.DB) error          { return ensureUUID(&m.ID) }
func (m *LedgerEntry) BeforeCreate(*gorm.DB) error                      { return ensureUUID(&m.ID) }
func (m *Merchant) BeforeCreate(*gorm.DB) error                         { return ensureUUID(&m.ID) }
func (m *MoneyEventInbox) BeforeCreate(*gorm.DB) error                  { return ensureUUID(&m.ID) }
func (m *OutboundChainResourceReservation) BeforeCreate(*gorm.DB) error { return ensureUUID(&m.ID) }
func (m *OutboundTransaction) BeforeCreate(*gorm.DB) error              { return ensureUUID(&m.ID) }
func (m *PaymentDepositAllocation) BeforeCreate(*gorm.DB) error         { return ensureUUID(&m.ID) }
func (m *PaymentSession) BeforeCreate(*gorm.DB) error                   { return ensureUUID(&m.ID) }
func (m *PriceQuote) BeforeCreate(*gorm.DB) error                       { return ensureUUID(&m.ID) }
func (m *Product) BeforeCreate(*gorm.DB) error                          { return ensureUUID(&m.ID) }
func (m *ProviderHealthSnapshot) BeforeCreate(*gorm.DB) error           { return ensureUUID(&m.ID) }
func (m *ReconciliationJob) BeforeCreate(*gorm.DB) error                { return ensureUUID(&m.ID) }
func (m *Refund) BeforeCreate(*gorm.DB) error                           { return ensureUUID(&m.ID) }
func (m *SweepJob) BeforeCreate(*gorm.DB) error                         { return ensureUUID(&m.ID) }
func (m *Transaction) BeforeCreate(*gorm.DB) error                      { return ensureUUID(&m.ID) }
func (m *Wallet) BeforeCreate(*gorm.DB) error                           { return ensureUUID(&m.ID) }
func (m *WalletAddress) BeforeCreate(*gorm.DB) error                    { return ensureUUID(&m.ID) }
func (m *WalletAddressGapScanAnomaly) BeforeCreate(*gorm.DB) error      { return ensureUUID(&m.ID) }
func (m *WalletAddressGapScanCursor) BeforeCreate(*gorm.DB) error       { return ensureUUID(&m.ID) }
func (m *WalletAddressLookup) BeforeCreate(*gorm.DB) error              { return ensureUUID(&m.ID) }
func (m *WalletAddressReservation) BeforeCreate(*gorm.DB) error         { return ensureUUID(&m.ID) }
func (m *WebhookDelivery) BeforeCreate(*gorm.DB) error                  { return ensureUUID(&m.ID) }
func (m *WebhookResourceSequence) BeforeCreate(*gorm.DB) error          { return ensureUUID(&m.ID) }
func (m *WithdrawalRequest) BeforeCreate(*gorm.DB) error                { return ensureUUID(&m.ID) }
func (m *WorkerLease) BeforeCreate(*gorm.DB) error                      { return ensureUUID(&m.ID) }
