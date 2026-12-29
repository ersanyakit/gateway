package services

import (
	"context"
	"core/models"
	"core/repositories"
	"core/types"
	"errors"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

type MerchantService struct {
	merchantRepo *repositories.MerchantRepo
}

func NewMerchantService(merchantRepo *repositories.MerchantRepo) *MerchantService {
	return &MerchantService{merchantRepo: merchantRepo}
}

func (s *MerchantService) ServiceName() string {
	return "MerchantService"
}

func (s *MerchantService) Repo() *repositories.MerchantRepo {
	return s.merchantRepo
}

func (s *MerchantService) Create(params types.MerchantParams) (*models.Merchant, error) {
	return s.merchantRepo.Create(params)
}

func (s *MerchantService) FindByEmail(params types.MerchantParams) (*models.Merchant, error) {
	return s.merchantRepo.FindByEmail(params)
}

func (s *MerchantService) Authenticate(params types.MerchantParams) (*models.Merchant, error) {
	if params.Email == nil || strings.TrimSpace(*params.Email) == "" {
		return nil, errors.New("email is required")
	}
	if params.Password == nil || *params.Password == "" {
		return nil, errors.New("password is required")
	}

	// bcrypt hashes at most 72 bytes. Reject suffixes on a full-length password.
	if len(*params.Password) > 72 {
		return nil, errors.New("invalid email or password")
	}

	merchant, err := s.merchantRepo.FindByEmail(params)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(merchant.Password), []byte(*params.Password)) != nil {
		return nil, errors.New("invalid email or password")
	}
	return merchant, nil
}

func (s *MerchantService) FindByID(params types.MerchantParams) (*models.Merchant, error) {
	return s.merchantRepo.FindByID(params)
}

func (s *MerchantService) DeleteByEmail(params types.MerchantParams) error {
	return s.merchantRepo.DeleteByEmail(params)
}

func (s *MerchantService) DeleteByID(params types.MerchantParams) error {
	return s.merchantRepo.DeleteByID(params)
}

func (s *MerchantService) Fetch(params types.MerchantParams) ([]models.Merchant, *uuid.UUID, error) {
	return s.merchantRepo.Fetch(params)
}

func (s *MerchantService) List(ctx context.Context, limit int) ([]models.Merchant, error) {
	return s.merchantRepo.List(ctx, limit)
}
