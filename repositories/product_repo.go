package repositories

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"time"

	"core/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ProductRepo struct {
	db *gorm.DB
}

func NewProductRepo(db *gorm.DB) *ProductRepo {
	return &ProductRepo{db: db}
}

func (r *ProductRepo) Create(ctx context.Context, product *models.Product) error {
	if product == nil {
		return errors.New("product is required")
	}
	if product.ID == uuid.Nil {
		product.ID = uuid.New()
	}
	if strings.TrimSpace(product.LinkToken) == "" {
		token, err := newProductLinkToken()
		if err != nil {
			return err
		}
		product.LinkToken = token
	}
	if strings.TrimSpace(product.Language) == "" {
		product.Language = "tr"
	}
	product.LinkType = models.NormalizePaymentLinkType(product.LinkType)
	now := time.Now()
	if product.CreatedAt.IsZero() {
		product.CreatedAt = now
	}
	product.UpdatedAt = now
	return r.db.WithContext(ctx).Create(product).Error
}

func (r *ProductRepo) FindByToken(ctx context.Context, token string) (*models.Product, error) {
	var product models.Product
	err := r.db.WithContext(ctx).
		Preload("Merchant").
		Preload("Domain").
		First(&product, clause.And(eq("link_token", strings.TrimSpace(token)), eq("is_active", true))).Error
	if err != nil {
		return nil, err
	}
	if !product.Merchant.IsActive || product.Domain.MerchantID != product.MerchantID || product.Domain.ID != product.DomainID {
		return nil, gorm.ErrRecordNotFound
	}
	return &product, nil
}

func (r *ProductRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Product, error) {
	var product models.Product
	err := r.db.WithContext(ctx).First(&product, eq("id", id)).Error
	if err != nil {
		return nil, err
	}
	return &product, nil
}

func (r *ProductRepo) Update(ctx context.Context, product *models.Product) error {
	if product == nil {
		return errors.New("product is required")
	}
	if product.ID == uuid.Nil {
		return errors.New("product id is required")
	}
	if strings.TrimSpace(product.Language) == "" {
		product.Language = "tr"
	}
	product.LinkType = models.NormalizePaymentLinkType(product.LinkType)
	product.UpdatedAt = time.Now()
	result := r.db.WithContext(ctx).
		Model(&models.Product{}).
		Where(clause.And(eq("id", product.ID), eq("merchant_id", product.MerchantID))).
		Updates(map[string]interface{}{
			"domain_id":        product.DomainID,
			"name":             product.Name,
			"description":      product.Description,
			"link_type":        product.LinkType,
			"amount":           product.Amount,
			"currency":         product.Currency,
			"language":         product.Language,
			"success_url":      product.SuccessURL,
			"cancel_url":       product.CancelURL,
			"default_chain_id": product.DefaultChainID,
			"default_symbol":   product.DefaultSymbol,
			"default_token":    product.DefaultToken,
			"x402_enabled":     product.X402Enabled,
			"logo_url":         product.LogoURL,
			"is_active":        product.IsActive,
			"updated_at":       product.UpdatedAt,
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *ProductRepo) ListByMerchant(ctx context.Context, merchantID uuid.UUID, limit int) ([]models.Product, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var products []models.Product
	err := r.db.WithContext(ctx).
		Preload("Domain").
		Where(eq("merchant_id", merchantID)).
		Order(desc("created_at")).
		Limit(limit).
		Find(&products).Error
	return products, err
}

const PaymentLinkPageLimit = 100

func (r *ProductRepo) ListByDomainPage(ctx context.Context, merchantID, domainID uuid.UUID, active *bool, page, limit int) ([]models.Product, int64, error) {
	if merchantID == uuid.Nil || domainID == uuid.Nil || page < 1 || limit < 1 || limit > PaymentLinkPageLimit || page-1 > math.MaxInt/limit {
		return nil, 0, gorm.ErrInvalidData
	}
	query := r.db.WithContext(ctx).Model(&models.Product{}).
		Where(eq("merchant_id", merchantID)).Where(eq("domain_id", domainID))
	if active != nil {
		query = query.Where(eq("is_active", *active))
	}
	var total int64
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var products []models.Product
	err := query.Order(desc("created_at")).Order(desc("id")).
		Limit(limit).Offset((page - 1) * limit).Find(&products).Error
	return products, total, err
}

// DeactivateForDomain serializes requests for this link only. Existing
// checkouts retain the product snapshot captured when they were opened.
func (r *ProductRepo) DeactivateForDomain(ctx context.Context, merchantID, domainID, productID uuid.UUID) (*models.Product, bool, error) {
	if merchantID == uuid.Nil || domainID == uuid.Nil || productID == uuid.Nil {
		return nil, false, gorm.ErrRecordNotFound
	}
	scope := clause.And(eq("id", productID), eq("merchant_id", merchantID), eq("domain_id", domainID))
	var product models.Product
	changed := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Take(&product, scope).Error; err != nil {
			return err
		}
		if !product.IsActive {
			return nil
		}
		result := tx.Model(&product).Where(scope).Update("is_active", false)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		changed = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return &product, changed, nil
}

func (r *ProductRepo) ListPage(ctx context.Context, page, limit int) ([]models.Product, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	var total int64
	if err := r.db.WithContext(ctx).Model(&models.Product{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var products []models.Product
	err := r.db.WithContext(ctx).
		Preload("Merchant").
		Preload("Domain").
		Order(desc("created_at")).
		Limit(limit).Offset((page - 1) * limit).
		Find(&products).Error
	return products, total, err
}

func (r *ProductRepo) DB() *gorm.DB { return r.db }

func newProductLinkToken() (string, error) {
	bytes := make([]byte, 18)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}
