package repositories

import (
	"context"
	"core/helpers"
	"core/models"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrAdminInactive = errors.New("admin account is inactive")

const adminCreationLock = "admin:bootstrap"

// A legacy case collision must not select an arbitrary account for a login,
// promotion or deletion. New writes store the normalized address.
func findAccountByEmail[T models.Admin | models.Merchant](db *gorm.DB, email string) (*T, error) {
	var rows []T
	if err := db.Where(lowerEq("email", strings.ToLower(strings.TrimSpace(email)))).Limit(2).Find(&rows).Error; err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, gorm.ErrRecordNotFound
	case 1:
		return &rows[0], nil
	default:
		return nil, gorm.ErrDuplicatedKey
	}
}

type AdminRepo struct {
	db *gorm.DB
}

func NewAdminRepo(db *gorm.DB) *AdminRepo {
	return &AdminRepo{db: db}
}

func (r *AdminRepo) DB() *gorm.DB { return r.db }

func (r *AdminRepo) Create(ctx context.Context, email, name, rawPassword string) (*models.Admin, error) {
	return r.CreateWithRole(ctx, email, name, rawPassword, models.AdminRoleOperator)
}

func (r *AdminRepo) CreateWithRole(ctx context.Context, email, name, rawPassword string, role string) (*models.Admin, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	if email == "" || rawPassword == "" {
		return nil, errors.New("email and password required")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(rawPassword), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	admin := &models.Admin{
		ID:        uuid.New(),
		Email:     email,
		Name:      name,
		Password:  string(hash),
		Role:      models.NormalizeAdminRole(role),
		IsActive:  true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockTransactionKey(ctx, tx, adminCreationLock); err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&models.Admin{}).Where(lowerEq("email", email)).Count(&count).Error; err != nil {
			return err
		}
		if count != 0 {
			return gorm.ErrDuplicatedKey
		}
		return tx.Create(admin).Error
	})
	if err != nil {
		return nil, err
	}
	return admin, nil
}

func (r *AdminRepo) FindByEmail(ctx context.Context, email string) (*models.Admin, error) {
	admin, err := findAccountByEmail[models.Admin](r.db.WithContext(ctx).Where(eq("is_active", true)), email)
	if err != nil {
		return nil, err
	}
	decryptAdminTOTPSecret(admin)
	return admin, nil
}

func (r *AdminRepo) FindAnyByEmail(ctx context.Context, email string) (*models.Admin, error) {
	admin, err := findAccountByEmail[models.Admin](r.db.WithContext(ctx), email)
	if err != nil {
		return nil, err
	}
	decryptAdminTOTPSecret(admin)
	return admin, nil
}

func (r *AdminRepo) FindByID(ctx context.Context, id uuid.UUID) (*models.Admin, error) {
	var admin models.Admin
	if err := r.db.WithContext(ctx).First(&admin, eq("id", id)).Error; err != nil {
		return nil, err
	}
	decryptAdminTOTPSecret(&admin)
	return &admin, nil
}

func (r *AdminRepo) List(ctx context.Context) ([]models.Admin, error) {
	var admins []models.Admin
	err := r.db.WithContext(ctx).Order(asc("created_at")).Find(&admins).Error
	return admins, err
}

func (r *AdminRepo) SetActive(ctx context.Context, id uuid.UUID, active bool) error {
	return r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"is_active": active, "updated_at": time.Now()}).Error
}

func (r *AdminRepo) SetRole(ctx context.Context, id uuid.UUID, role string) error {
	result := r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"role": models.NormalizeAdminRole(role), "updated_at": time.Now()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (r *AdminRepo) CountActivePrivileged(ctx context.Context) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(clause.And(eq("is_active", true), lowerIn("role", []string{"", "admin", models.AdminRoleOwner, models.AdminRoleSecurity}))).
		Count(&count).Error
	return count, err
}

func (r *AdminRepo) SaveTOTPSecret(ctx context.Context, id uuid.UUID, secret string) error {
	encrypted, err := helpers.EncryptSecret(secret)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"totp_secret": encrypted, "totp_enabled": false, "updated_at": time.Now()}).Error
}

func (r *AdminRepo) EnableTOTPSecret(ctx context.Context, id uuid.UUID, secret string) error {
	encrypted, err := helpers.EncryptSecret(secret)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"totp_secret": encrypted, "totp_enabled": true, "updated_at": time.Now()}).Error
}

func (r *AdminRepo) DisableTOTP(ctx context.Context, id uuid.UUID) error {
	return r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"totp_secret": "", "totp_enabled": false, "updated_at": time.Now()}).Error
}

func (r *AdminRepo) SetPassword(ctx context.Context, id uuid.UUID, rawPassword string) error {
	hash, err := bcrypt.GenerateFromPassword([]byte(rawPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&models.Admin{}).
		Where(eq("id", id)).
		Updates(map[string]any{"password": string(hash), "updated_at": time.Now()}).Error
}

func (r *AdminRepo) Authenticate(ctx context.Context, email, rawPassword string) (*models.Admin, error) {
	admin, err := r.FindByEmail(ctx, email)
	if err != nil {
		return nil, errors.New("geçersiz bilgiler")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(admin.Password), []byte(rawPassword)); err != nil {
		return nil, errors.New("geçersiz bilgiler")
	}
	return admin, nil
}

func (r *AdminRepo) EnsureOIDCAdmin(ctx context.Context, email, name string) (*models.Admin, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	if email == "" {
		return nil, errors.New("email required")
	}
	admin, err := r.FindAnyByEmail(ctx, email)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if len(name) < 3 {
			name = strings.Split(email, "@")[0]
		}
		if len(name) < 3 {
			name = "OIDC Admin"
		}
		admin, err = r.Create(ctx, email, name, uuid.NewString()+uuid.NewString())
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			// Another request may have provisioned the account while hashing.
			admin, err = r.FindAnyByEmail(ctx, email)
		}
	}
	if err != nil {
		return nil, err
	}
	if !admin.IsActive {
		return nil, ErrAdminInactive
	}
	return admin, nil
}

func (r *AdminRepo) EnsureBootstrapAdmin(ctx context.Context, email, name, rawPassword string) (*models.Admin, error) {
	return r.EnsureBootstrapAdminWithSetup(ctx, email, name, rawPassword, nil)
}

// EnsureBootstrapAdminWithSetup runs setup only for a newly inserted owner,
// before commit. A setup error rolls back the insert. Existing accounts retain
// their original credentials even when promoted to owner.
func (r *AdminRepo) EnsureBootstrapAdminWithSetup(ctx context.Context, email, name, rawPassword string, setup func() error) (*models.Admin, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	name = strings.TrimSpace(name)
	var changed *models.Admin
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockTransactionKey(ctx, tx, adminCreationLock); err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&models.Admin{}).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			var privilegedCount int64
			if err := tx.Model(&models.Admin{}).
				Where(clause.And(eq("is_active", true), lowerIn("role", []string{"", "admin", models.AdminRoleOwner, models.AdminRoleSecurity}))).
				Count(&privilegedCount).Error; err != nil {
				return err
			}
			if privilegedCount > 0 || email == "" {
				return nil
			}
			existing, err := findAccountByEmail[models.Admin](tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).Where(eq("is_active", true)), email)
			if err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			now := time.Now()
			if err := tx.Model(&models.Admin{}).
				Where(eq("id", existing.ID)).
				Updates(map[string]any{"role": models.AdminRoleOwner, "updated_at": now}).Error; err != nil {
				return err
			}
			existing.Role = models.AdminRoleOwner
			existing.UpdatedAt = now
			changed = existing
			return nil
		}
		if email == "" || rawPassword == "" {
			return errors.New("email and password required")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(rawPassword), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		admin := &models.Admin{
			ID:        uuid.New(),
			Email:     email,
			Name:      name,
			Password:  string(hash),
			Role:      models.AdminRoleOwner,
			IsActive:  true,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}
		if err := tx.Create(admin).Error; err != nil {
			return err
		}
		changed = admin
		if setup != nil {
			return setup()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return changed, nil
}

func decryptAdminTOTPSecret(admin *models.Admin) {
	if admin == nil || admin.TOTPSecret == "" {
		return
	}
	if decrypted, err := helpers.DecryptSecret(admin.TOTPSecret); err == nil {
		admin.TOTPSecret = decrypted
	}
}
