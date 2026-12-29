package repositories

import (
	"context"
	"core/models"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrOutboundPolicyInvalidAmount = errors.New("outbound policy amount must be a positive integer")

// OutboundPolicyGuard runs with the same transaction as the hold or queue
// mutation. Approvals pass the locked, authoritative record to the guard.
type OutboundPolicyGuard[T any] func(context.Context, *gorm.DB, T) error

func runOutboundPolicyGuards[T any](ctx context.Context, tx *gorm.DB, merchantID uuid.UUID, chain string, token *string, row T, guards []OutboundPolicyGuard[T]) error {
	if len(guards) == 0 {
		return nil
	}
	// Both resource types and all merchant domains share the same budget
	// for a given asset. Acquire before any ledger reservation or queue write.
	asset := ""
	if token != nil {
		asset = strings.ToLower(strings.TrimSpace(*token))
	}
	key := "outbound-velocity:" + merchantID.String() + ":" + strings.ToLower(strings.TrimSpace(chain)) + ":" + asset
	if err := lockTransactionKey(ctx, tx, key); err != nil {
		return err
	}
	for _, guard := range guards {
		if guard == nil {
			return gorm.ErrInvalidData
		}
		if err := guard(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}

// Each request contributes once, even when it was both created and approved
// during the window. A recent approval or broadcast also counts if the request
// was created before the window. An unconfirmed failed broadcast still has an
// outstanding hold until reconciliation resolves it.
func sumOutboundVelocity(ctx context.Context, db *gorm.DB, model any, active []string, merchantID uuid.UUID, chain string, token *string, symbol string, since time.Time, excludeIDs []uuid.UUID) (*big.Int, error) {
	query := db.WithContext(ctx).Model(model).
		Where(eq("merchant_id", merchantID)).
		Where(lowerEq("chain", strings.ToLower(strings.TrimSpace(chain)))).
		Where(clause.Or(gte("created_at", since), gte("reviewed_at", since), gte("broadcasted_at", since))).
		Where(clause.Or(
			in("status", active),
			clause.And(eq("status", models.WithdrawalStatusFailed), nonBlank("tx_hash"), eq("finalized_at", nil)),
		))
	if len(excludeIDs) != 0 {
		query = query.Where(clause.Not(in("id", excludeIDs)))
	}
	if token != nil && strings.TrimSpace(*token) != "" {
		query = query.Where(lowerEq("token", strings.ToLower(strings.TrimSpace(*token))))
	} else {
		query = query.Where(clause.Or(eq("token", nil), eq("token", "")))
		if strings.TrimSpace(symbol) != "" {
			query = query.Where(lowerEq("symbol", strings.ToLower(strings.TrimSpace(symbol))))
		}
	}
	var amounts []string
	if err := query.Pluck("amount_raw", &amounts).Error; err != nil {
		return nil, err
	}
	total := new(big.Int)
	for _, raw := range amounts {
		value, ok := new(big.Int).SetString(strings.TrimSpace(raw), 10)
		if !ok || value.Sign() < 0 {
			return nil, gorm.ErrInvalidData
		}
		total.Add(total, value)
	}
	return total, nil
}

type OutboundPolicyRepo struct {
	db *gorm.DB
}

type OutboundPolicyScope struct {
	MerchantID *uuid.UUID
	DomainID   *uuid.UUID
	Chain      string
	Token      *string
}

type OutboundPolicyUpdate struct {
	Scope              OutboundPolicyScope
	WhitelistRequired  bool
	EmergencyFrozen    bool
	MaxAmountRaw       string
	VelocityLimitRaw   string
	VelocityWindowSecs int64
	ActorEmail         string
}

type OutboundWhitelistCreate struct {
	Scope      OutboundPolicyScope
	Address    string
	Label      string
	ActorEmail string
}

func NewOutboundPolicyRepo(db *gorm.DB) *OutboundPolicyRepo {
	return &OutboundPolicyRepo{db: db}
}

func (r *OutboundPolicyRepo) DB() *gorm.DB { return r.db }

func (r *OutboundPolicyRepo) GetGlobal(ctx context.Context) (*models.OutboundPolicySetting, error) {
	var setting models.OutboundPolicySetting
	err := r.db.WithContext(ctx).
		Where(clause.And(eq("merchant_id", nil), eq("domain_id", nil), eq("chain", ""), eq("token", nil))).
		First(&setting).Error
	if err != nil {
		return nil, err
	}
	return &setting, nil
}

func (r *OutboundPolicyRepo) Upsert(ctx context.Context, update OutboundPolicyUpdate) (*models.OutboundPolicySetting, error) {
	scope := normalizeOutboundPolicyScope(update.Scope)
	if err := validateOptionalPositiveRaw(update.MaxAmountRaw); err != nil {
		return nil, err
	}
	if err := validateOptionalPositiveRaw(update.VelocityLimitRaw); err != nil {
		return nil, err
	}
	if update.VelocityWindowSecs <= 0 {
		update.VelocityWindowSecs = 86400
	}
	actor := strings.TrimSpace(update.ActorEmail)
	var saved models.OutboundPolicySetting
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := outboundPolicyScopeQuery(tx.Model(&models.OutboundPolicySetting{}), scope)
		var existing models.OutboundPolicySetting
		err := query.First(&existing).Error
		now := time.Now().UTC()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			saved = models.OutboundPolicySetting{
				ID:                 uuid.New(),
				MerchantID:         scope.MerchantID,
				DomainID:           scope.DomainID,
				Chain:              scope.Chain,
				Token:              scope.Token,
				WhitelistRequired:  update.WhitelistRequired,
				EmergencyFrozen:    update.EmergencyFrozen,
				MaxAmountRaw:       strings.TrimSpace(update.MaxAmountRaw),
				VelocityLimitRaw:   strings.TrimSpace(update.VelocityLimitRaw),
				VelocityWindowSecs: update.VelocityWindowSecs,
				CreatedBy:          actor,
				UpdatedBy:          actor,
				CreatedAt:          now,
				UpdatedAt:          now,
			}
			return tx.Create(&saved).Error
		}
		if err != nil {
			return err
		}
		updates := map[string]any{
			"whitelist_required":   update.WhitelistRequired,
			"emergency_frozen":     update.EmergencyFrozen,
			"max_amount_raw":       strings.TrimSpace(update.MaxAmountRaw),
			"velocity_limit_raw":   strings.TrimSpace(update.VelocityLimitRaw),
			"velocity_window_secs": update.VelocityWindowSecs,
			"updated_by":           actor,
			"updated_at":           now,
		}
		if err := tx.Model(&models.OutboundPolicySetting{}).Where(eq("id", existing.ID)).Updates(updates).Error; err != nil {
			return err
		}
		return tx.First(&saved, eq("id", existing.ID)).Error
	})
	if err != nil {
		return nil, err
	}
	return &saved, nil
}

func (r *OutboundPolicyRepo) FindEffective(ctx context.Context, merchantID uuid.UUID, domainID *uuid.UUID, chain string, token *string) (*models.OutboundPolicySetting, error) {
	scopes := outboundPolicyPrecedenceScopes(merchantID, domainID, chain, token)
	for _, scope := range scopes {
		var setting models.OutboundPolicySetting
		err := outboundPolicyScopeQuery(r.db.WithContext(ctx).Model(&models.OutboundPolicySetting{}), scope).First(&setting).Error
		if err == nil {
			return &setting, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	return nil, gorm.ErrRecordNotFound
}

func (r *OutboundPolicyRepo) ListWhitelist(ctx context.Context, limit int) ([]models.OutboundAddressWhitelist, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var rows []models.OutboundAddressWhitelist
	err := r.db.WithContext(ctx).
		Order(desc("created_at")).
		Limit(limit).
		Find(&rows).Error
	return rows, err
}

func (r *OutboundPolicyRepo) ListWhitelistPage(ctx context.Context, page int, limit int) ([]models.OutboundAddressWhitelist, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var total int64
	if err := r.db.WithContext(ctx).Model(&models.OutboundAddressWhitelist{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []models.OutboundAddressWhitelist
	err := r.db.WithContext(ctx).
		Order(desc("created_at")).
		Limit(limit).
		Offset((page - 1) * limit).
		Find(&rows).Error
	return rows, total, err
}

func (r *OutboundPolicyRepo) AddWhitelist(ctx context.Context, input OutboundWhitelistCreate) (*models.OutboundAddressWhitelist, error) {
	scope := normalizeOutboundPolicyScope(input.Scope)
	address := models.NormalizeOutboundAddress(scope.Chain, input.Address)
	if address == "" {
		return nil, errors.New("whitelist address is required")
	}
	entry := &models.OutboundAddressWhitelist{
		ID:         uuid.New(),
		MerchantID: scope.MerchantID,
		DomainID:   scope.DomainID,
		Chain:      scope.Chain,
		Token:      scope.Token,
		Address:    address,
		Label:      strings.TrimSpace(input.Label),
		IsActive:   true,
		CreatedBy:  strings.TrimSpace(input.ActorEmail),
		UpdatedBy:  strings.TrimSpace(input.ActorEmail),
		CreatedAt:  time.Now().UTC(),
		UpdatedAt:  time.Now().UTC(),
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing models.OutboundAddressWhitelist
		err := outboundWhitelistScopeQuery(tx.Model(&models.OutboundAddressWhitelist{}), scope).
			Where(eq("address", address)).
			First(&existing).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Create(entry).Error
		}
		if err != nil {
			return err
		}
		updates := map[string]any{
			"label":          entry.Label,
			"is_active":      true,
			"case_preserved": true,
			"updated_by":     entry.UpdatedBy,
			"updated_at":     entry.UpdatedAt,
		}
		if err := tx.Model(&models.OutboundAddressWhitelist{}).Where(eq("id", existing.ID)).Updates(updates).Error; err != nil {
			return err
		}
		// Clear the proposed ID so GORM does not also filter by that primary key.
		entry = &models.OutboundAddressWhitelist{}
		return tx.First(entry, eq("id", existing.ID)).Error
	})
	if err != nil {
		return nil, err
	}
	return entry, nil
}

func (r *OutboundPolicyRepo) SetWhitelistActive(ctx context.Context, id uuid.UUID, active bool, actorEmail string) error {
	result := r.db.WithContext(ctx).Model(&models.OutboundAddressWhitelist{}).
		Where(eq("id", id)).
		Updates(map[string]any{
			"is_active":  active,
			"updated_by": strings.TrimSpace(actorEmail),
			"updated_at": time.Now().UTC(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *OutboundPolicyRepo) IsAddressWhitelisted(ctx context.Context, merchantID uuid.UUID, domainID *uuid.UUID, chain string, token *string, address string) (bool, error) {
	address = models.NormalizeOutboundAddress(chain, address)
	if address == "" {
		return false, nil
	}
	// Decide from the actual transfer chain, including when checking a
	// wildcard scope. Legacy lowercase values are ambiguous outside EVM.
	match := clause.And(eq("case_preserved", true), eq("address", address))
	if models.OutboundAddressCaseInsensitive(chain) {
		match = lowerEq("address", address)
	}
	for _, scope := range outboundPolicyPrecedenceScopes(merchantID, domainID, chain, token) {
		var count int64
		err := outboundWhitelistScopeQuery(r.db.WithContext(ctx).Model(&models.OutboundAddressWhitelist{}), scope).
			Where(match).Where(eq("is_active", true)).
			Count(&count).Error
		if err != nil {
			return false, err
		}
		if count > 0 {
			return true, nil
		}
	}
	return false, nil
}

func outboundPolicyPrecedenceScopes(merchantID uuid.UUID, domainID *uuid.UUID, chain string, token *string) []OutboundPolicyScope {
	normalized := normalizeOutboundPolicyScope(OutboundPolicyScope{
		MerchantID: &merchantID,
		DomainID:   domainID,
		Chain:      chain,
		Token:      token,
	})
	scopes := make([]OutboundPolicyScope, 0, 12)
	if normalized.DomainID != nil {
		scopes = append(scopes, OutboundPolicyScope{DomainID: normalized.DomainID, Chain: normalized.Chain, Token: normalized.Token})
	}
	if normalized.MerchantID != nil {
		scopes = append(scopes, OutboundPolicyScope{MerchantID: normalized.MerchantID, Chain: normalized.Chain, Token: normalized.Token})
	}
	scopes = append(scopes, OutboundPolicyScope{Chain: normalized.Chain, Token: normalized.Token})
	if normalized.DomainID != nil {
		scopes = append(scopes, OutboundPolicyScope{DomainID: normalized.DomainID, Chain: normalized.Chain})
	}
	if normalized.MerchantID != nil {
		scopes = append(scopes, OutboundPolicyScope{MerchantID: normalized.MerchantID, Chain: normalized.Chain})
	}
	scopes = append(scopes, OutboundPolicyScope{Chain: normalized.Chain})
	if normalized.DomainID != nil {
		scopes = append(scopes, OutboundPolicyScope{DomainID: normalized.DomainID})
	}
	if normalized.MerchantID != nil {
		scopes = append(scopes, OutboundPolicyScope{MerchantID: normalized.MerchantID})
	}
	scopes = append(scopes, OutboundPolicyScope{})
	return scopes
}

func normalizeOutboundPolicyScope(scope OutboundPolicyScope) OutboundPolicyScope {
	normalized := OutboundPolicyScope{
		MerchantID: scope.MerchantID,
		DomainID:   scope.DomainID,
		Chain:      strings.ToLower(strings.TrimSpace(scope.Chain)),
	}
	if scope.Token != nil {
		token := models.NormalizeOutboundAddress(normalized.Chain, *scope.Token)
		if token != "" {
			normalized.Token = &token
		}
	}
	return normalized
}

func outboundPolicyScopeQuery(query *gorm.DB, scope OutboundPolicyScope) *gorm.DB {
	scope = normalizeOutboundPolicyScope(scope)
	query = outboundScopeQuery(query, scope)
	if scope.Token == nil {
		return query.Where(eq("token", nil))
	}
	// Existing limits and freezes were stored with lowercased identifiers.
	return query.Where(lowerEq("token", strings.ToLower(*scope.Token)))
}

func outboundWhitelistScopeQuery(query *gorm.DB, scope OutboundPolicyScope) *gorm.DB {
	scope = normalizeOutboundPolicyScope(scope)
	query = outboundScopeQuery(query, scope)
	if scope.Token == nil {
		return query.Where(eq("token", nil))
	}
	if models.OutboundAddressCaseInsensitive(scope.Chain) {
		return query.Where(lowerEq("token", *scope.Token))
	}
	// A grant only applies to the exact token on case-sensitive chains.
	return query.Where(eq("token", *scope.Token))
}

func outboundScopeQuery(query *gorm.DB, scope OutboundPolicyScope) *gorm.DB {
	query = nullableUUIDWhere(query, "merchant_id", scope.MerchantID)
	query = nullableUUIDWhere(query, "domain_id", scope.DomainID)
	return query.Where(eq("chain", scope.Chain))
}

func nullableUUIDWhere(query *gorm.DB, column string, id *uuid.UUID) *gorm.DB {
	if id == nil || *id == uuid.Nil {
		return query.Where(eq(column, nil))
	}
	return query.Where(eq(column, *id))
}

func validateOptionalPositiveRaw(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	value, ok := new(big.Int).SetString(raw, 10)
	if !ok || value.Sign() <= 0 {
		return ErrOutboundPolicyInvalidAmount
	}
	return nil
}
