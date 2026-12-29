package handlers

import (
	"errors"
	"strings"

	"core/repositories"
	services "core/services/system"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type MerchantHandler struct {
	service *services.MerchantService
}

func NewMerchantHandler(service *services.MerchantService) *MerchantHandler {
	return &MerchantHandler{service: service}
}

// HandleMerchantCreate creates a merchant account.
// @Summary Create merchant
// @Description Creates a merchant account for self-service onboarding.
// @Tags Merchant Portal
// @Accept json
// @Produce json
// @Param payload body types.MerchantParams true "Merchant create payload"
// @Success 201 {object} types.MerchantCreateResponse
// @Failure 400 {object} types.ErrorResponse
// @Failure 409 {object} types.ErrorResponse
// @Failure 500 {object} types.ErrorResponse
// @Router /merchant.create [post]
func HandleMerchantCreate(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}
		params.Context = c.Context()

		// The repository normalizes the email fields before validating the request.
		merchant, err := s.Create(params)
		if err != nil {
			var validationErrors types.ValidationErrors
			switch {
			case errors.As(err, &validationErrors):
				return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"success": false, "errors": validationErrors})
			case errors.Is(err, bcrypt.ErrPasswordTooLong):
				return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{"success": false, "error": "Password must be at most 72 bytes"})
			case errors.Is(err, repositories.ErrMerchantEmailExists):
				return c.Status(fiber.StatusConflict).JSON(fiber.Map{"success": false, "error": "Email already exists"})
			}
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"success": false,
				"error":   "Failed to create merchant",
			})
		}

		return c.Status(fiber.StatusCreated).JSON(merchant)
	}
}

func HandleMerchantFindById(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}

		params.Context = c.Context()
		if err := params.ValidateID(); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   err.Error(),
			})
		}

		merchant, err := s.FindByID(params)
		if err != nil {
			return merchantLookupError(c, err)
		}

		return c.JSON(merchant)
	}
}

func HandleMerchantFindByEmail(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}

		params.Context = c.Context()
		if params.Email != nil {
			email := strings.TrimSpace(*params.Email)
			params.Email = &email
		}
		if err := params.ValidateEmail(); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   err.Error(),
			})
		}

		merchant, err := s.FindByEmail(params)
		if err != nil {
			return merchantLookupError(c, err)
		}

		return c.JSON(merchant)
	}
}

func merchantLookupError(c fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"success": false, "error": "Merchant not found"})
	case errors.Is(err, gorm.ErrDuplicatedKey):
		return c.Status(fiber.StatusConflict).JSON(fiber.Map{"success": false, "error": "Ambiguous merchant email"})
	default:
		return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"success": false, "error": "Failed to find merchant"})
	}
}

func HandleMerchantDeleteById(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}

		params.Context = c.Context()
		if err := params.ValidateID(); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"errors":  err,
			})
		}

		err := s.DeleteByID(params)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"error": "Failed to delete merchant by id: " + err.Error(),
			})
		}

		return c.Status(fiber.StatusOK).JSON(fiber.Map{
			"success": true,
		})
	}
}

func HandleMerchantDeleteByEmail(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}

		params.Context = c.Context()
		if err := params.ValidateEmail(); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"errors":  err,
			})
		}

		err := s.DeleteByEmail(params)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"error": "Failed to delete merchant by email: " + err.Error(),
			})
		}

		return c.Status(fiber.StatusOK).JSON(fiber.Map{
			"success": true,
		})
	}
}

func HandleMerchantFetch(s *services.MerchantService) fiber.Handler {
	return func(c fiber.Ctx) error {
		var params types.MerchantParams
		if err := c.Bind().Body(&params); err != nil {
			return c.Status(fiber.StatusBadRequest).JSON(fiber.Map{
				"success": false,
				"error":   "Invalid JSON body: " + err.Error(),
			})
		}

		params.Context = c.Context()

		merchants, cursor, err := s.Fetch(params)
		if err != nil {
			return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
				"error": "Failed to fetch merchants: " + err.Error(),
			})
		}

		return c.Status(fiber.StatusOK).JSON(fiber.Map{
			"success":   true,
			"merchants": merchants,
			"cursor":    cursor,
		})
	}
}
