package repositories

import (
	"context"
	"core/blockchain"
	helpers "core/helpers"
	"core/models"
	"core/types"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrMerchantEmailExists = errors.New("email already exists")

func canonicalMerchantEmail(email *string) *string {
	if email == nil {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(*email))
	return &normalized
}

type MerchantRepo struct {
	db          *gorm.DB
	blockchains *blockchain.ChainFactory
}

func (r *MerchantRepo) DB() *gorm.DB {
	if r == nil {
		return nil
	}
	return r.db
}

func (r *MerchantRepo) Blockchains() *blockchain.ChainFactory {
	if r == nil {
		return nil
	}
	return r.blockchains
}

func NewMerchantRepo(db *gorm.DB, blockchains *blockchain.ChainFactory) *MerchantRepo {
	return &MerchantRepo{db: db, blockchains: blockchains}
}

func (r *MerchantRepo) Create(params types.MerchantParams) (merchant *models.Merchant, err error) {
	if params.Context == nil {
		return nil, repositoryOperationError("merchant create", "context is required")
	}
	if r == nil || r.DB() == nil {
		return nil, repositoryOperationError("merchant create", "database is not configured")
	}

	var tx *gorm.DB
	defer func() {
		if recovered := recover(); recovered != nil {
			merchant = nil
			err = recoverRepositoryTransactionPanic("merchant create", tx, recovered)
		}
	}()
	params.Email = canonicalMerchantEmail(params.Email)
	params.EmailRepeat = canonicalMerchantEmail(params.EmailRepeat)
	if err := params.Validate(); err != nil {
		return nil, err
	}

	tx = r.db.WithContext(params.Context).Begin()
	if tx.Error != nil {
		return nil, tx.Error
	}

	// The merchant email index is not unique. Serialize the absence check
	// and insert for all spellings of this address, including inactive rows.
	if err := lockTransactionKey(params.Context, tx, "merchant:email:"+*params.Email); err != nil {
		tx.Rollback()
		return nil, err
	}
	var count int64
	if err := tx.Model(&models.Merchant{}).
		Where(lowerEq("email", *params.Email)).
		Count(&count).Error; err != nil {

		tx.Rollback()
		return nil, err
	}

	if count > 0 {
		tx.Rollback()
		return nil, ErrMerchantEmailExists
	}

	// UUID v7
	merchantID, err := uuid.NewV7()
	if err != nil {
		tx.Rollback()
		return nil, err
	}

	hashedPassword, err := bcrypt.GenerateFromPassword(
		[]byte(*params.Password),
		bcrypt.DefaultCost,
	)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	merchant = &models.Merchant{
		ID:       merchantID,
		Name:     *params.Name,
		Email:    *params.Email,
		Password: string(hashedPassword),
	}

	if err := tx.Create(merchant).Error; err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit().Error; err != nil {
		return nil, err
	}
	return merchant, nil

}

func (r *MerchantRepo) FindByEmail(params types.MerchantParams) (*models.Merchant, error) {
	params.Email = canonicalMerchantEmail(params.Email)
	if err := params.ValidateEmail(); err != nil {
		return nil, err
	}
	return findAccountByEmail[models.Merchant](r.db.WithContext(params.Context).Where(eq("is_active", true)), *params.Email)
}

func (r *MerchantRepo) FindByID(params types.MerchantParams) (*models.Merchant, error) {

	if err := params.ValidateID(); err != nil {
		return nil, err
	}

	var merchant models.Merchant

	err := r.db.WithContext(params.Context).
		First(&merchant, clause.And(eq("id", *params.ID), eq("is_active", true))).Error

	if err != nil {
		return nil, err
	}

	return &merchant, nil
}

func (r *MerchantRepo) FindAnyByID(ctx context.Context, id uuid.UUID) (*models.Merchant, error) {
	var merchant models.Merchant
	err := r.db.WithContext(ctx).
		Where(eq("deleted_at", nil)).
		First(&merchant, eq("id", id)).Error
	if err != nil {
		return nil, err
	}
	return &merchant, nil
}

func (r *MerchantRepo) DeleteByEmail(params types.MerchantParams) error {
	params.Email = canonicalMerchantEmail(params.Email)
	if err := params.ValidateEmail(); err != nil {
		return err
	}
	return r.db.WithContext(params.Context).Transaction(func(tx *gorm.DB) error {
		merchant, err := findAccountByEmail[models.Merchant](tx, *params.Email)
		if err != nil {
			return err
		}
		return tx.Delete(merchant).Error
	})
}

func (r *MerchantRepo) DeleteByID(params types.MerchantParams) error {
	if err := params.ValidateID(); err != nil {
		return err
	}
	return r.db.WithContext(params.Context).Transaction(func(tx *gorm.DB) error {
		var merchant models.Merchant
		if err := tx.
			Where(eq("id", *params.ID)).
			First(&merchant).Error; err != nil {
			return err
		}
		if err := tx.Delete(&merchant).Error; err != nil {
			return err
		}
		return nil
	})
}

func (r *MerchantRepo) Fetch(params types.MerchantParams) ([]models.Merchant, *uuid.UUID, error) {

	if params.Context == nil {
		return nil, nil, errors.New("context is required")
	}

	limit := params.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	query := r.db.WithContext(params.Context).
		Model(&models.Merchant{}).
		Where(eq("deleted_at", nil))

	if params.Cursor != nil {
		query = query.Where(gt("id", *params.Cursor))
	}

	var merchants []models.Merchant

	err := query.
		Order(asc("id")).
		Limit(limit).
		Find(&merchants).Error

	if err != nil {
		return nil, nil, err
	}

	var nextCursor *uuid.UUID
	if len(merchants) == limit {
		lastID := merchants[len(merchants)-1].ID
		nextCursor = &lastID
	}

	return merchants, nextCursor, nil
}

func (r *MerchantRepo) List(ctx context.Context, limit int) ([]models.Merchant, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	var merchants []models.Merchant
	err := r.db.WithContext(ctx).
		Where(eq("deleted_at", nil)).
		Order(desc("created_at")).
		Limit(limit).
		Find(&merchants).Error
	return merchants, err
}

func (r *MerchantRepo) ListPage(ctx context.Context, page, limit int) ([]models.Merchant, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	var total int64
	if err := r.db.WithContext(ctx).Model(&models.Merchant{}).
		Where(eq("deleted_at", nil)).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var merchants []models.Merchant
	err := r.db.WithContext(ctx).
		Where(eq("deleted_at", nil)).
		Order(desc("created_at")).
		Limit(limit).Offset((page - 1) * limit).
		Find(&merchants).Error
	return merchants, total, err
}

func (r *MerchantRepo) SetActive(ctx context.Context, id uuid.UUID, active bool) error {
	return r.db.WithContext(ctx).Model(&models.Merchant{}).
		Where(eq("id", id)).
		Update("is_active", active).Error
}

func (r *MerchantRepo) CreateDomain() (*models.Domain, error) {

	env := "live" //test
	domainURL := "coolvibes.io"
	webhookURL := "https://coolvibes.io/api/webhook"

	merchantID, err := uuid.NewV7()
	if err != nil {
		log.Printf("merchant create domain merchant UUID generation failed: %v", err)
		return nil, fmt.Errorf("generate merchant UUID: %w", err)
	}

	keyID, apiKey, err := helpers.GenerateAPIKey(env)
	if err != nil {
		return nil, err
	}

	secret, err := helpers.GenerateSecret()
	if err != nil {
		return nil, err
	}

	apiKeyHash := helpers.HashSHA256(apiKey)

	encryptedSecret, err := helpers.EncryptSecret(secret)
	if err != nil {
		return nil, err
	}

	domainID, err := uuid.NewV7()
	if err != nil {
		log.Printf("merchant create domain UUID generation failed: %v", err)
		return nil, fmt.Errorf("generate domain UUID: %w", err)
	}

	domain := &models.Domain{
		ID:         domainID,
		MerchantID: merchantID,
		DomainURL:  domainURL,

		KeyID:     keyID,
		APIKey:    apiKeyHash,
		APISecret: encryptedSecret,
		IsEnabled: true,

		WebhookURL: webhookURL,
	}

	if err := r.db.Create(domain).Error; err != nil {
		return nil, err
	}

	return domain, nil

}

func (r *MerchantRepo) UpdateSettings(ctx context.Context, merchantID uuid.UUID, hideTestnets bool, hiddenChains string) error {
	return r.db.WithContext(ctx).Model(&models.Merchant{}).
		Where(eq("id", merchantID)).
		Updates(map[string]interface{}{
			"hide_testnets": hideTestnets,
			"hidden_chains": hiddenChains,
		}).Error
}
