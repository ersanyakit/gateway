package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"strconv"
	"strings"
	"time"

	"core/asset"
	"core/blockchain"
	"core/constants"
	"core/helpers"
	"core/models"
	"core/repositories"
	"core/services/networkops"
	"core/services/pricing"
	"core/services/realtime"
	"core/services/txrescan"
	webhooksvc "core/services/webhook"
	"core/types"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

// V1APIDeps holds all dependencies used by the v1 REST API endpoints.
type V1APIDeps struct {
	DomainRepo                  *repositories.DomainRepo
	WalletRepo                  *repositories.WalletRepo
	PaymentRepo                 *repositories.PaymentRepo
	ProductRepo                 *repositories.ProductRepo
	WithdrawalRepo              *repositories.WithdrawalRequestRepo
	RefundRepo                  *repositories.RefundRepo
	LedgerRepo                  *repositories.LedgerRepo
	TransactionRepo             *repositories.TransactionRepo
	WebhookDeliveryRepo         *repositories.WebhookDeliveryRepo
	MoneyEventOutboxRepo        *repositories.MoneyEventOutboxRepo
	SweepJobRepo                *repositories.SweepJobRepo
	OutboundRepo                *repositories.OutboundTransactionRepo
	ReconciliationRepo          *repositories.ReconciliationRepo
	ActivityLogRepo             *repositories.ActivityLogRepo
	OutboundPolicyRepo          *repositories.OutboundPolicyRepo
	NetworkOperationalStateRepo *repositories.NetworkOperationalStateRepo
	ProviderHealthRepo          *repositories.ProviderHealthRepo
	WalletAddressLookupRepo     *repositories.WalletAddressLookupRepo
	AssetRegistry               *asset.Registry
	Blockchains                 *blockchain.ChainFactory
	PriceOracle                 pricing.PriceOracle
	Notifier                    *webhooksvc.Notifier
	PaymentHub                  *realtime.PaymentHub
	IdempotencyRepo             *repositories.IdempotencyRepo
	TxRescanService             func() *txrescan.Service
}

// ────────────────────────────────────────────────────────────────────────────
// Auth helper
// ────────────────────────────────────────────────────────────────────────────

var errInvalidAPICredentials = errors.New("invalid API credentials")

// Keep lookup failures indistinguishable from an unknown key in both API versions.
func lookupPaymentDomain(repo v1DomainLookup, params types.DomainParams) (*models.Domain, error) {
	if repo == nil {
		return nil, errInvalidAPICredentials
	}
	domain, err := repo.FindByAPIKey(params)
	if err != nil || domain == nil {
		return nil, errInvalidAPICredentials
	}
	return domain, nil
}

func v1ResolveDomain(c fiber.Ctx, domainRepo v1DomainLookup) (*models.Domain, error) {
	return v1ResolveDomainForScope(c, domainRepo, models.DomainAPIScopeRead)
}

func v1ResolveDomainForScope(c fiber.Ctx, domainRepo v1DomainLookup, requiredScope string) (*models.Domain, error) {
	key := strings.TrimSpace(c.Get("X-API-Key"))
	if key == "" {
		auth := strings.TrimSpace(c.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			key = strings.TrimSpace(auth[7:])
		}
	}
	if key == "" {
		err := fmt.Errorf("X-API-Key header or Authorization: Bearer <key> is required")
		v1LogAuthFailure(c, nil, "missing_api_key", err)
		return nil, err
	}
	domain, err := lookupPaymentDomain(domainRepo, types.DomainParams{Context: c.Context(), APIKey: &key})
	if err != nil {
		v1LogAuthFailure(c, nil, "invalid_api_key", err)
		return nil, err
	}
	if domain.APISecretRevokedAt != nil {
		err := errInvalidAPICredentials
		v1LogAuthFailure(c, domain, "api_key_revoked", err)
		return nil, err
	}
	if !v1DomainAllowsIP(domain, c.IP()) {
		err := fmt.Errorf("API key is not allowed from this IP")
		v1LogAuthFailure(c, domain, "api_ip_not_allowed", err)
		return nil, err
	}
	if !v1DomainHasScope(domain, requiredScope) {
		err := fmt.Errorf("API key scope is not allowed")
		v1LogAuthFailure(c, domain, "api_scope_denied", err)
		return nil, err
	}
	return domain, nil
}

func v1ResolveSignedDomain(c fiber.Ctx, domainRepo v1DomainLookup) (*models.Domain, error) {
	return v1ResolveSignedDomainForScope(c, domainRepo, models.DomainAPIScopeRead)
}

func v1ResolveSignedDomainForScope(c fiber.Ctx, domainRepo v1DomainLookup, requiredScope string) (*models.Domain, error) {
	domain, err := v1ResolveDomainForScope(c, domainRepo, requiredScope)
	if err != nil {
		return nil, err
	}
	apiSecret := strings.TrimSpace(c.Get("X-API-Secret"))
	if apiSecret == "" {
		err := fmt.Errorf("X-API-Secret header is required")
		v1LogAuthFailure(c, domain, "missing_api_secret", err)
		return nil, err
	}
	secretDomain, err := domainRepo.FindByAPISecret(types.DomainParams{Context: c.Context(), APISecret: &apiSecret})
	if err != nil {
		err := errInvalidAPICredentials
		v1LogAuthFailure(c, domain, "invalid_api_secret", err)
		return nil, err
	}
	if secretDomain == nil || secretDomain.ID != domain.ID {
		err := errInvalidAPICredentials
		v1LogAuthFailure(c, domain, "api_key_secret_mismatch", err)
		return nil, err
	}
	if secretDomain.APISecretRevokedAt != nil {
		err := errInvalidAPICredentials
		v1LogAuthFailure(c, domain, "api_secret_revoked", err)
		return nil, err
	}
	timestamp := strings.TrimSpace(c.Get("X-Gateway-Timestamp"))
	if timestamp == "" {
		err := fmt.Errorf("X-Gateway-Timestamp header is required")
		v1LogAuthFailure(c, domain, "missing_timestamp", err)
		return nil, err
	}
	if err := helpers.ValidateTimestamp(timestamp); err != nil {
		v1LogAuthFailure(c, domain, "invalid_timestamp", err)
		return nil, err
	}
	signature := strings.TrimSpace(c.Get("X-Gateway-Signature"))
	signature = strings.TrimPrefix(signature, "sha256=")
	if signature == "" {
		err := fmt.Errorf("X-Gateway-Signature header is required")
		v1LogAuthFailure(c, domain, "missing_signature", err)
		return nil, err
	}
	if !helpers.VerifyRequestSignature(apiSecret, c.Method(), v1CanonicalRequestTarget(c), timestamp, c.Body(), signature) {
		err := fmt.Errorf("invalid request signature")
		v1LogAuthFailure(c, domain, "invalid_signature", err)
		return nil, err
	}
	if !v1RequestReplayAccepted(domainRepo, domain, c, timestamp, signature) {
		err := v1ReplayError()
		v1LogAuthFailure(c, domain, "signature_replay", err)
		return nil, err
	}
	return domain, nil
}

func v1DomainHasScope(domain *models.Domain, requiredScope string) bool {
	requiredScope = strings.TrimSpace(requiredScope)
	if requiredScope == "" || domain == nil {
		return true
	}
	rawScopes := strings.TrimSpace(domain.APIScopes)
	if rawScopes == "" {
		return true
	}
	for _, scope := range strings.FieldsFunc(rawScopes, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t'
	}) {
		scope = strings.TrimSpace(scope)
		if scope == models.DomainAPIScopeAll || scope == requiredScope {
			return true
		}
	}
	return false
}

func v1DomainAllowsIP(domain *models.Domain, clientIP string) bool {
	if domain == nil || strings.TrimSpace(domain.APIIPAllowlist) == "" {
		return true
	}
	clientIP = strings.TrimSpace(clientIP)
	if host, _, err := net.SplitHostPort(clientIP); err == nil {
		clientIP = host
	}
	parsedIP := net.ParseIP(clientIP)
	if parsedIP == nil {
		return false
	}
	for _, entry := range strings.FieldsFunc(domain.APIIPAllowlist, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t'
	}) {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			if network.Contains(parsedIP) {
				return true
			}
			continue
		}
		if allowedIP := net.ParseIP(entry); allowedIP != nil && allowedIP.Equal(parsedIP) {
			return true
		}
	}
	return false
}

func v1OK(c fiber.Ctx, data interface{}) error {
	return c.JSON(fiber.Map{"result": "ok", "data": data})
}

func v1Err(c fiber.Ctx, status int, msg string) error {
	return c.Status(status).JSON(fiber.Map{"result": "error", "message": msg})
}

func v1QueryInt(c fiber.Ctx, key string, def int) int {
	v := strings.TrimSpace(c.Query(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return def
	}
	return n
}

// ────────────────────────────────────────────────────────────────────────────
// Common API
// ────────────────────────────────────────────────────────────────────────────

// HandleV1CommonStatus godoc
// @Summary System status
// @Description Returns current operational status of the gateway.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1StatusResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/status [get]
func HandleV1CommonStatus(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		return v1OK(c, fiber.Map{
			"status":    "operational",
			"timestamp": time.Now().UTC().Format(time.RFC3339),
		})
	}
}

// HandleV1CommonBalance godoc
// @Summary Account balance
// @Description Returns the ledger balance for each asset held under the authenticated API domain.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1BalanceResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/balance [get]
func HandleV1CommonBalance(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		type balanceItem struct {
			Symbol   string `json:"symbol"`
			Chain    string `json:"chain"`
			ChainID  int64  `json:"chain_id"`
			Balance  string `json:"balance"`
			Decimals uint8  `json:"decimals"`
			LogoURL  string `json:"logo_url,omitempty"`
		}

		var items []balanceItem
		if deps.LedgerRepo != nil {
			rows, err := deps.LedgerRepo.DomainBalances(c.Context(), domain.MerchantID, domain.ID)
			if err != nil {
				return v1Err(c, fiber.StatusInternalServerError, "failed to fetch ledger balances")
			}
			for _, row := range rows {
				if row.Account != models.LedgerAccountMerchantAvailable {
					continue
				}
				logoURL := ""
				if deps.AssetRegistry != nil {
					logoURL = deps.AssetRegistry.LogoURL(row.Symbol)
				}
				items = append(items, balanceItem{
					Symbol:   row.Symbol,
					Chain:    chainLabel(constants.ChainID(row.ChainID)),
					ChainID:  row.ChainID,
					Balance:  formatV1Amount(row.BalanceRaw, row.Decimals),
					Decimals: row.Decimals,
					LogoURL:  logoURL,
				})
			}
		}
		if items == nil {
			items = []balanceItem{}
		}
		return v1OK(c, fiber.Map{"balances": items})
	}
}

// HandleV1CommonPrices godoc
// @Summary Asset prices
// @Description Returns current prices for all supported crypto assets in the requested fiat currency.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Param currency query string false "Fiat currency code" Enums(USD,EUR,TRY,GBP) default(USD)
// @Success 200 {object} types.V1PricesResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/prices [get]
func HandleV1CommonPrices(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		currency := strings.ToUpper(strings.TrimSpace(c.Query("currency")))
		if currency == "" {
			currency = "USD"
		}

		type priceItem struct {
			Symbol   string `json:"symbol"`
			Name     string `json:"name"`
			Price    string `json:"price"`
			Currency string `json:"currency"`
			LogoURL  string `json:"logo_url,omitempty"`
		}

		seen := make(map[string]struct{})
		var items []priceItem
		if deps.AssetRegistry != nil && deps.PriceOracle != nil {
			for _, a := range deps.AssetRegistry.ListAll() {
				sym := a.GetSymbol()
				canonical := deps.AssetRegistry.CanonicalSymbol(sym)
				if _, ok := seen[canonical]; ok {
					continue
				}
				seen[canonical] = struct{}{}
				price, err := deps.PriceOracle.Price(c.Context(), canonical, currency)
				priceStr := "0"
				if err == nil && price != nil {
					f, _ := price.Float64()
					priceStr = strconv.FormatFloat(f, 'f', 8, 64)
				}
				items = append(items, priceItem{
					Symbol:   canonical,
					Name:     a.GetName(),
					Price:    priceStr,
					Currency: currency,
					LogoURL:  deps.AssetRegistry.LogoURL(canonical),
				})
			}
		}
		return v1OK(c, fiber.Map{"prices": items, "currency": currency})
	}
}

// HandleV1CommonCurrencies godoc
// @Summary Supported crypto currencies
// @Description Lists all supported crypto assets with chain, decimals, and logo URLs.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1CurrenciesResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/currencies [get]
func HandleV1CommonCurrencies(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		type currencyItem struct {
			Symbol       string `json:"symbol"`
			Name         string `json:"name"`
			Type         string `json:"type"`
			Network      string `json:"network"`
			ChainID      int64  `json:"chain_id"`
			Decimals     uint8  `json:"decimals"`
			Native       bool   `json:"native"`
			Identifier   string `json:"identifier"`
			TokenAddress string `json:"token_address,omitempty"`
			MintAddress  string `json:"mint_address,omitempty"`
			LogoURL      string `json:"logo_url,omitempty"`
			ChainLogoURL string `json:"chain_logo_url,omitempty"`
		}

		var items []currencyItem
		if deps.AssetRegistry != nil {
			for _, a := range deps.AssetRegistry.ListAll() {
				items = append(items, currencyItem{
					Symbol:       a.GetSymbol(),
					Name:         a.GetName(),
					Type:         asset.AssetTypeName(a.GetType()),
					Network:      chainLabel(a.GetChainID()),
					ChainID:      int64(a.GetChainID()),
					Decimals:     a.GetDecimals(),
					Native:       a.IsNative(),
					Identifier:   a.GetIdentifier(),
					TokenAddress: asset.TokenAddress(a),
					MintAddress:  asset.MintAddress(a),
					LogoURL:      deps.AssetRegistry.LogoURL(a.GetSymbol()),
					ChainLogoURL: asset.ChainLogoURL(a.GetChainID()),
				})
			}
		}
		return v1OK(c, fiber.Map{"currencies": items})
	}
}

// HandleV1CommonAssets godoc
// @Summary Supported assets
// @Description Lists all supported crypto assets grouped by logical asset with their chain deployments.
// @Tags Common
// @Produce json
// @Success 200 {object} types.V1AssetsResponse
// @Router /api/v1/common/assets [get]
func HandleV1CommonAssets(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		return v1OK(c, fiber.Map{"assets": v1AssetCatalog(deps.AssetRegistry)})
	}
}

// HandleV1CommonAddressQRCode godoc
// @Summary Address QR code
// @Description Returns a PNG QR code containing the supplied wallet address or payment URI payload.
// @Tags Common
// @Produce png
// @Param address query string true "Wallet address or payment URI payload"
// @Param size query int false "PNG image size in pixels" minimum(128) maximum(1024) default(300)
// @Success 200 {file} binary "PNG QR code"
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 500 {object} types.V1ErrorResponse
// @Router /api/v1/common/qrcode [get]
func HandleV1CommonAddressQRCode() fiber.Handler {
	return func(c fiber.Ctx) error {
		address := strings.TrimSpace(c.Query("address"))
		if address == "" {
			return v1Err(c, fiber.StatusBadRequest, "address is required")
		}
		if len(address) > 2048 {
			return v1Err(c, fiber.StatusBadRequest, "address is too long")
		}

		size := 300
		sizeRaw := strings.TrimSpace(c.Query("size"))
		if sizeRaw != "" {
			parsed, err := strconv.Atoi(sizeRaw)
			if err != nil || parsed < 128 || parsed > 1024 {
				return v1Err(c, fiber.StatusBadRequest, "size must be between 128 and 1024")
			}
			size = parsed
		}

		png, err := qrcode.Encode(address, qrcode.Medium, size)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "QR generation failed")
		}
		c.Set("Content-Type", "image/png")
		return c.Send(png)
	}
}

// HandleV1CommonFiatCurrencies godoc
// @Summary Supported fiat currencies
// @Description Lists all fiat currencies accepted as payment amount denomination.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1FiatCurrenciesResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/fiat-currencies [get]
func HandleV1CommonFiatCurrencies(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		fiats := []fiber.Map{
			{"symbol": "USD", "name": "US Dollar", "sign": "$"},
			{"symbol": "EUR", "name": "Euro", "sign": "€"},
			{"symbol": "TRY", "name": "Turkish Lira", "sign": "₺"},
			{"symbol": "GBP", "name": "British Pound", "sign": "£"},
			{"symbol": "JPY", "name": "Japanese Yen", "sign": "¥"},
			{"symbol": "CAD", "name": "Canadian Dollar", "sign": "CA$"},
			{"symbol": "AUD", "name": "Australian Dollar", "sign": "A$"},
			{"symbol": "CHF", "name": "Swiss Franc", "sign": "Fr"},
			{"symbol": "SGD", "name": "Singapore Dollar", "sign": "S$"},
			{"symbol": "AED", "name": "UAE Dirham", "sign": "د.إ"},
			{"symbol": "SAR", "name": "Saudi Riyal", "sign": "﷼"},
			{"symbol": "INR", "name": "Indian Rupee", "sign": "₹"},
			{"symbol": "BRL", "name": "Brazilian Real", "sign": "R$"},
			{"symbol": "RUB", "name": "Russian Ruble", "sign": "₽"},
		}
		return v1OK(c, fiber.Map{"fiat_currencies": fiats})
	}
}

// HandleV1CommonNetworks godoc
// @Summary Supported blockchain networks
// @Description Lists all supported blockchain networks with chain IDs and logo URLs.
// @Tags Common
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1NetworksResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/common/networks [get]
func HandleV1CommonNetworks(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		states := make(map[constants.ChainID]models.NetworkOperationalState)
		if deps.NetworkOperationalStateRepo != nil {
			rows, err := deps.NetworkOperationalStateRepo.ListAll(c.Context())
			if err != nil {
				return v1Err(c, fiber.StatusInternalServerError, "failed to load network operational states")
			}
			for _, state := range rows {
				states[state.ChainID] = state
			}
		}

		allChains := []constants.ChainID{
			constants.Bitcoin,
			constants.Ethereum,
			constants.Binance,
			constants.Avalanche,
			constants.Base,
			constants.Arbitrum,
			constants.Unichain,
			constants.Solana,
			constants.TRON,
			constants.TRONTestnet,
			constants.Chiliz,
			constants.ChilizSpicy,
		}

		type networkItem struct {
			ChainID            int64  `json:"chain_id"`
			Name               string `json:"name"`
			Slug               string `json:"slug"`
			LogoURL            string `json:"logo_url,omitempty"`
			IsEVM              bool   `json:"is_evm"`
			Mode               string `json:"mode"`
			DepositsEnabled    bool   `json:"deposits_enabled"`
			WithdrawalsEnabled bool   `json:"withdrawals_enabled"`
			MaintenanceReason  string `json:"maintenance_reason,omitempty"`
		}

		var networks []networkItem
		for _, id := range allChains {
			state, ok := states[id]
			if !ok {
				state = models.NetworkOperationalState{ChainID: id, Mode: models.NetworkOperationalModeActive}
			}
			networks = append(networks, networkItem{
				ChainID:            int64(id),
				Name:               chainLabel(id),
				Slug:               constants.ChainName(id),
				LogoURL:            asset.ChainLogoURL(id),
				IsEVM:              id != constants.Bitcoin && id != constants.Solana && !constants.IsTRONChain(id),
				Mode:               string(state.Mode),
				DepositsEnabled:    !state.BlocksDeposits(),
				WithdrawalsEnabled: !state.BlocksWithdrawals(),
				MaintenanceReason:  state.Reason,
			})
		}
		return v1OK(c, fiber.Map{"networks": networks})
	}
}

// ────────────────────────────────────────────────────────────────────────────
// Wallet provider API
// ────────────────────────────────────────────────────────────────────────────

// HandleV1WalletCreate godoc
// @Summary Create wallet
// @Description Creates or returns a reusable multi-chain wallet for a merchant user. This endpoint is for wallet-provider integrations.
// @Tags Wallet
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param payload body types.V1WalletCreateRequest true "Wallet create parameters"
// @Success 201 {object} types.V1WalletCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/wallet/create [post]
func HandleV1WalletCreate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeWalletCreate)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		if deps.WalletRepo == nil {
			return v1Err(c, fiber.StatusInternalServerError, "wallet service unavailable")
		}

		var body types.V1WalletCreateRequest
		if err := c.Bind().Body(&body); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid request body")
		}
		userID := strings.TrimSpace(body.UserID)
		if userID == "" {
			return v1Err(c, fiber.StatusBadRequest, "user_id is required")
		}
		if len(userID) > 128 {
			return v1Err(c, fiber.StatusBadRequest, "user_id must be at most 128 characters")
		}
		productID := v1WalletProductID(body.ProductID)
		if len(productID) > 128 {
			return v1Err(c, fiber.StatusBadRequest, "product_id must be at most 128 characters")
		}
		merchantIDStr := domain.MerchantID.String()
		domainIDStr := domain.ID.String()
		wallet, err := deps.WalletRepo.Create(types.WalletParams{
			Context:    c.Context(),
			MerchantId: &merchantIDStr,
			DomainId:   &domainIDStr,
			ProductId:  &productID,
			UserId:     &userID,
		})
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "wallet creation failed")
		}
		if deps.Blockchains != nil {
			if err := deps.WalletRepo.EnsureAllAddresses(c.Context(), wallet.ID, deps.Blockchains); err != nil {
				return v1Err(c, fiber.StatusInternalServerError, "wallet address unavailable")
			}
			if refreshed, err := deps.WalletRepo.FindByID(c.Context(), wallet.ID); err == nil {
				wallet = refreshed
			}
		}

		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"result": "ok",
			"data":   v1WalletResponse(wallet),
		})
	}
}

// HandleV1WalletInfo godoc
// @Summary Wallet information
// @Description Returns a wallet by wallet_id, or by user_id plus optional product_id under the authenticated API domain.
// @Tags Wallet
// @Produce json
// @Security ApiKeyAuth
// @Param wallet_id query string false "Wallet UUID"
// @Param user_id query string false "Merchant user ID"
// @Param product_id query string false "Wallet product scope. Defaults to wallet"
// @Success 200 {object} types.V1WalletInfoResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Router /api/v1/wallet/info [get]
func HandleV1WalletInfo(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		wallet, err := v1FindDomainWallet(c.Context(), deps, domain, c)
		if err != nil {
			status := fiber.StatusNotFound
			if strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "invalid") {
				status = fiber.StatusBadRequest
			}
			return v1Err(c, status, err.Error())
		}
		return v1OK(c, v1WalletResponse(wallet))
	}
}

// HandleV1WalletList godoc
// @Summary Wallet list
// @Description Lists wallet-provider wallets under the authenticated API domain, optionally filtered by user_id.
// @Tags Wallet
// @Produce json
// @Security ApiKeyAuth
// @Param user_id query string false "Filter by user ID"
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page (max 100)" default(20)
// @Success 200 {object} types.V1WalletListResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/wallet/list [get]
func HandleV1WalletList(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		if deps.WalletRepo == nil {
			return v1Err(c, fiber.StatusInternalServerError, "wallet service unavailable")
		}

		page := v1QueryInt(c, "page", 1)
		limit := v1QueryInt(c, "limit", 20)
		if limit > 100 {
			limit = 100
		}
		search := strings.TrimSpace(c.Query("user_id"))
		offset := (page - 1) * limit
		wallets, total, err := deps.WalletRepo.ListProviderByDomainPage(c.Context(), domain.MerchantID, domain.ID, search, limit, offset)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to list wallets")
		}
		items := make([]v1WalletItemType, 0, len(wallets))
		for _, wallet := range wallets {
			items = append(items, v1WalletItem(wallet))
		}
		return v1OK(c, fiber.Map{
			"wallets": items,
			"total":   total,
			"page":    page,
			"limit":   limit,
		})
	}
}

// HandleV1WalletBalance godoc
// @Summary Wallet balance
// @Description Returns ledger balances scoped to one wallet-provider wallet.
// @Tags Wallet
// @Produce json
// @Security ApiKeyAuth
// @Param wallet_id query string false "Wallet UUID"
// @Param user_id query string false "Merchant user ID"
// @Param product_id query string false "Wallet product scope. Defaults to wallet"
// @Success 200 {object} types.V1WalletBalanceResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Router /api/v1/wallet/balance [get]
func HandleV1WalletBalance(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		wallet, err := v1FindDomainWallet(c.Context(), deps, domain, c)
		if err != nil {
			status := fiber.StatusNotFound
			if strings.Contains(err.Error(), "required") || strings.Contains(err.Error(), "invalid") {
				status = fiber.StatusBadRequest
			}
			return v1Err(c, status, err.Error())
		}
		balances, err := v1WalletBalances(c.Context(), deps, domain, wallet)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to fetch wallet balances")
		}
		return v1OK(c, fiber.Map{
			"wallet":   v1WalletResponse(wallet),
			"balances": balances,
		})
	}
}

// ────────────────────────────────────────────────────────────────────────────
// Payment API
// ────────────────────────────────────────────────────────────────────────────

// HandleV1PaymentCreate godoc
// @Summary Generate invoice
// @Description Creates a hosted checkout payment session. Returns a checkout URL the customer visits to complete payment.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param Idempotency-Key header string false "Idempotency key. If omitted, order_id is used within the domain scope."
// @Param payload body types.V1InvoiceRequest true "Invoice parameters"
// @Success 201 {object} types.V1PaymentCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse "Price or network temporarily unavailable"
// @Router /api/v1/payment/create [post]
func HandleV1PaymentCreate(deps V1APIDeps) fiber.Handler {
	return handlePaymentCreate(PaymentHandlerDeps{
		DomainRepo:                  deps.DomainRepo,
		WalletRepo:                  deps.WalletRepo,
		PaymentRepo:                 deps.PaymentRepo,
		AssetRegistry:               deps.AssetRegistry,
		Blockchains:                 deps.Blockchains,
		PriceOracle:                 deps.PriceOracle,
		Notifier:                    deps.Notifier,
		PaymentHub:                  deps.PaymentHub,
		IdempotencyRepo:             deps.IdempotencyRepo,
		NetworkOperationalStateRepo: deps.NetworkOperationalStateRepo,
		RequireSignature:            true,
	}, paymentCreateModeV1)
}

// HandleV1PaymentWhiteLabel godoc
// @Summary Generate white label payment
// @Description Creates a white label hosted checkout session. Identical to Generate Invoice but returns a branded URL.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param Idempotency-Key header string false "Idempotency key. If omitted, order_id is used within the domain scope."
// @Param payload body types.V1InvoiceRequest true "Invoice parameters"
// @Success 201 {object} types.V1PaymentCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Failure 503 {object} types.V1ErrorResponse "Price or network temporarily unavailable"
// @Router /api/v1/payment/white-label [post]
func HandleV1PaymentWhiteLabel(deps V1APIDeps) fiber.Handler {
	return HandleV1PaymentCreate(deps)
}

// HandleV1PaymentLinkCreate godoc
// @Summary Create payment or donation link
// @Description Creates a hosted payment link under the authenticated API domain. An optional chain_id/symbol/token sets the default checkout asset; omit them to let the payer choose from all available assets. Set link_type=donation to create a donation link where the payer chooses the crypto amount at checkout; amount and currency are ignored for donation links.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param payload body types.V1PaymentLinkCreateRequest true "Payment or donation link parameters"
// @Success 201 {object} types.V1PaymentLinkCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/link/create [post]
func HandleV1PaymentLinkCreate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopePaymentCreate)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		if deps.ProductRepo == nil {
			return v1Err(c, fiber.StatusInternalServerError, "payment link service unavailable")
		}

		var body types.V1PaymentLinkCreateRequest
		if err := c.Bind().Body(&body); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid request body")
		}
		product, err := v1PaymentLinkProductFromRequest(domain, body)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		if err := normalizePaymentLinkDefaultAsset(deps.AssetRegistry, product); err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		if product.DefaultChainID != nil {
			chainID := constants.ChainID(*product.DefaultChainID)
			if err := networkops.RequireDeposits(c.Context(), deps.NetworkOperationalStateRepo, chainID); err != nil {
				status := fiber.StatusInternalServerError
				if networkops.IsUnavailable(err) {
					status = fiber.StatusServiceUnavailable
				}
				return v1Err(c, status, transferErrorMessage(err, "could not verify network availability"))
			}
		}
		if err := deps.ProductRepo.Create(c.Context(), product); err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "payment link creation failed")
		}

		return c.Status(fiber.StatusCreated).JSON(fiber.Map{
			"result": "ok",
			"data":   v1PaymentLinkResponse(c, *product),
		})
	}
}

// HandleV1PaymentStaticAddressCreate godoc
// @Summary Generate static address
// @Description Creates a permanent deposit wallet for a user and asset scope. Subsequent calls with the same domain, product_id, user_id, chain, symbol, and token return the existing address.
// @Tags Payment
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param payload body types.V1StaticAddressRequest true "Static address parameters"
// @Success 200 {object} types.V1StaticAddressResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/static-address [post]
func HandleV1PaymentStaticAddressCreate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeWalletCreate)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		if deps.WalletRepo == nil {
			return v1Err(c, fiber.StatusInternalServerError, "wallet service unavailable")
		}

		var body types.V1StaticAddressRequest
		if err := c.Bind().Body(&body); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid request body")
		}
		userID := strings.TrimSpace(body.UserID)
		if userID == "" {
			return v1Err(c, fiber.StatusBadRequest, "user_id is required")
		}
		if len(userID) > 128 {
			return v1Err(c, fiber.StatusBadRequest, "user_id must be at most 128 characters")
		}
		scope, err := v1ResolveStaticAddressScope(deps.AssetRegistry, body)
		if err != nil {
			if errors.Is(err, errStaticAssetRegistryUnavailable) {
				return v1Err(c, fiber.StatusBadRequest, "selected asset is unavailable")
			}
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		if err := networkops.RequireDeposits(c.Context(), deps.NetworkOperationalStateRepo, scope.ChainID); err != nil {
			status := fiber.StatusInternalServerError
			if networkops.IsUnavailable(err) {
				status = fiber.StatusServiceUnavailable
			}
			return v1Err(c, status, transferErrorMessage(err, "could not verify network availability"))
		}
		if err := v1ValidateStaticAddressChainReady(deps.Blockchains, scope.ChainID); err != nil {
			if deps.Blockchains == nil {
				return v1Err(c, fiber.StatusInternalServerError, "deposit address unavailable")
			}
			return v1Err(c, fiber.StatusBadRequest, "unsupported chain_id")
		}
		if len(scope.ProductID) > 128 {
			return v1Err(c, fiber.StatusBadRequest, "product_id scope must be at most 128 characters")
		}

		scope, err = resolveLegacyStaticScope(c.Context(), deps.WalletRepo, deps.AssetRegistry, domain, userID, scope)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "could not resolve existing deposit wallet")
		}
		wallet, err := v1CreateStaticAddressWallet(c.Context(), deps.WalletRepo, deps.Blockchains, domain, userID, scope)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "deposit address unavailable")
		}

		resp, err := v1StaticAddressResponseForScope(wallet, scope, body.Label)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "deposit address unavailable")
		}
		return v1OK(c, resp)
	}
}

// HandleV1PaymentStaticAddressList godoc
// @Summary Static address list
// @Description Lists static deposit wallets under the authenticated API domain, optionally filtered by user_id.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Param user_id query string false "Filter by user ID" example(customer_42)
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page (max 100)" default(20)
// @Success 200 {object} types.V1StaticAddressListResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/static-addresses [get]
func HandleV1PaymentStaticAddressList(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		page := v1QueryInt(c, "page", 1)
		limit := v1QueryInt(c, "limit", 20)
		if limit > 100 {
			limit = 100
		}
		search := strings.TrimSpace(c.Query("user_id"))
		offset := (page - 1) * limit

		wallets, total, err := deps.WalletRepo.ListStaticByDomainPage(c.Context(), domain.MerchantID, domain.ID, search, limit, offset)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to list wallets")
		}

		items := make([]fiber.Map, 0, len(wallets))
		for _, w := range wallets {
			item := v1StaticWalletListItem(w)
			if scope, ok := parseStaticWalletProductScope(w.ProductID); ok && scope.Token != "" {
				if token, unique := legacyStaticToken(deps.AssetRegistry, scope); unique {
					item["token"] = token
				}
			}
			items = append(items, item)
		}
		return v1OK(c, fiber.Map{
			"wallets": items,
			"total":   total,
			"page":    page,
			"limit":   limit,
		})
	}
}

// HandleV1PaymentInfo godoc
// @Summary Payment information
// @Description Retrieves detailed payment session info by track_id (session token) or order_id.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Param track_id query string false "Session token (UUID)" example(550e8400-e29b-41d4-a716-446655440000)
// @Param order_id query string false "Merchant order ID" example(ORD-2024-001)
// @Success 200 {object} types.V1PaymentInfoResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Router /api/v1/payment/info [get]
func HandleV1PaymentInfo(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		trackID := strings.TrimSpace(c.Query("track_id"))
		orderID := strings.TrimSpace(c.Query("order_id"))

		var session *models.PaymentSession
		if trackID != "" {
			session, err = deps.PaymentRepo.FindByTokenForDomain(c.Context(), domain.MerchantID, domain.ID, trackID)
		} else if orderID != "" {
			session, err = deps.PaymentRepo.FindByOrderIDForDomain(c.Context(), domain.MerchantID, domain.ID, orderID)
		} else {
			return v1Err(c, fiber.StatusBadRequest, "track_id or order_id query param is required")
		}

		if errors.Is(err, gorm.ErrRecordNotFound) {
			return v1Err(c, fiber.StatusNotFound, "payment not found")
		}
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to load payment")
		}
		c.Set("Cache-Control", "no-store")
		return v1OK(c, v1PaymentResponse(*session))
	}
}

// HandleV1PaymentHistory godoc
// @Summary Payment history
// @Description Returns paginated payment session history for the authenticated API domain.
// @Tags Payment
// @Produce json,text/csv
// @Security ApiKeyAuth
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page (max 100)" default(20)
// @Param format query string false "CSV exports one page with X-Total-Count, X-Page and X-Limit headers" Enums(json,csv)
// @Param sort query string false "Stable creation order" Enums(created_at_desc,created_at_asc)
// @Param order_id query string false "Exact order ID"
// @Param user_id query string false "Exact user ID"
// @Param chain_id query int false "Selected blockchain, including 0 for Bitcoin"
// @Param symbol query string false "Selected asset symbol"
// @Param created_from query string false "Inclusive UTC date or RFC3339 timestamp"
// @Param created_to query string false "Inclusive UTC date or exclusive RFC3339 timestamp"
// @Param paid_from query string false "Inclusive UTC date or RFC3339 timestamp"
// @Param paid_to query string false "Inclusive UTC date or exclusive RFC3339 timestamp"
// @Param status query string false "Filter by status" Enums(pending,awaiting_payment,paid,expired,canceled,failed,underpaid,overpaid,partial_paid)
// @Failure 400 {object} types.V1ErrorResponse
// @Success 200 {object} types.V1PaymentHistoryResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/history [get]
func HandleV1PaymentHistory(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		page, pageErr := strconv.Atoi(strings.TrimSpace(c.Query("page", "1")))
		limit, limitErr := strconv.Atoi(strings.TrimSpace(c.Query("limit", "20")))
		if pageErr != nil || page < 1 || limitErr != nil || limit < 1 {
			return v1Err(c, fiber.StatusBadRequest, "invalid page or limit")
		}
		limit = min(limit, 100)
		filter, err := paymentHistoryFilter(c)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		format := strings.ToLower(strings.TrimSpace(c.Query("format")))
		if format != "" && format != "json" && format != "csv" {
			return v1Err(c, fiber.StatusBadRequest, "format must be json or csv")
		}
		sessions, total, err := deps.PaymentRepo.HistoryPage(c.Context(), domain.MerchantID, domain.ID, filter, page, limit)
		if errors.Is(err, gorm.ErrInvalidData) {
			return v1Err(c, fiber.StatusBadRequest, "invalid page")
		}
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to fetch payment history")
		}

		c.Set("Cache-Control", "no-store")
		if format == "csv" {
			return paymentHistoryCSV(c, sessions, total, page, limit, filter.Now)
		}
		items := make([]fiber.Map, 0, len(sessions))
		for _, s := range sessions {
			items = append(items, v1PaymentResponseAt(s, filter.Now))
		}
		return v1OK(c, fiber.Map{
			"payments": items,
			"total":    total,
			"page":     page,
			"limit":    limit,
		})
	}
}

// HandleV1PaymentStatistics godoc
// @Summary Payment statistics
// @Description Returns count of payments grouped by status for the authenticated API domain.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Param order_id query string false "Exact order ID"
// @Param user_id query string false "Exact user ID"
// @Param chain_id query int false "Selected blockchain, including 0 for Bitcoin"
// @Param symbol query string false "Selected asset symbol"
// @Param created_from query string false "Inclusive UTC date or RFC3339 timestamp"
// @Param created_to query string false "Inclusive UTC date or exclusive RFC3339 timestamp"
// @Param paid_from query string false "Inclusive UTC date or RFC3339 timestamp"
// @Param paid_to query string false "Inclusive UTC date or exclusive RFC3339 timestamp"
// @Param status query string false "Filter by status" Enums(pending,awaiting_payment,paid,expired,canceled,failed,underpaid,overpaid,partial_paid)
// @Failure 400 {object} types.V1ErrorResponse
// @Success 200 {object} types.V1PaymentStatisticsResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/statistics [get]
func HandleV1PaymentStatistics(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		filter, err := paymentHistoryFilter(c)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		c.Set("Cache-Control", "no-store")
		stats, err := deps.PaymentRepo.HistoryStats(c.Context(), domain.MerchantID, domain.ID, filter)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to fetch statistics")
		}

		statuses := v1PaymentStatisticStatuses()
		var total int64
		for _, s := range statuses {
			total += stats[s]
		}

		statusCounts := make([]fiber.Map, 0, len(statuses))
		for _, s := range statuses {
			statusCounts = append(statusCounts, fiber.Map{"status": s, "count": stats[s]})
		}
		return v1OK(c, fiber.Map{
			"total":    total,
			"statuses": statusCounts,
		})
	}
}

func v1PaymentStatisticStatuses() []string {
	return []string{
		models.PaymentStatusPending,
		models.PaymentStatusAwaitingPayment,
		models.PaymentStatusPaid,
		models.PaymentStatusCanceled,
		models.PaymentStatusExpired,
		models.PaymentStatusFailed,
		models.PaymentStatusUnderpaid,
		models.PaymentStatusOverpaid,
		models.PaymentStatusPartialPaid,
	}
}

// HandleV1PaymentCurrencies godoc
// @Summary Accepted currencies
// @Description Lists all crypto currencies that can be accepted as payment.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1CurrenciesResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/currencies [get]
func HandleV1PaymentCurrencies(deps V1APIDeps) fiber.Handler {
	return HandleV1CommonCurrencies(deps)
}

// HandleV1PaymentAssets godoc
// @Summary Accepted assets
// @Description Lists all crypto assets that can be accepted as payment grouped by logical asset with their chain deployments.
// @Tags Payment
// @Produce json
// @Success 200 {object} types.V1AssetsResponse
// @Router /api/v1/payment/assets [get]
func HandleV1PaymentAssets(deps V1APIDeps) fiber.Handler {
	return HandleV1CommonAssets(deps)
}

// HandleV1PaymentStatusTable godoc
// @Summary Payment status table
// @Description Returns all possible payment statuses with descriptions and whether each is a terminal state.
// @Tags Payment
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1PaymentStatusTableResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payment/status-table [get]
func HandleV1PaymentStatusTable(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		return v1OK(c, types.V1PaymentStatusTableData{Statuses: v1PaymentStatusTable()})
	}
}

func v1PaymentStatusTable() []types.V1StatusTableItem {
	return []types.V1StatusTableItem{
		{Status: models.PaymentStatusPending, Description: "Payment session created, waiting for asset selection.", IsFinal: false},
		{Status: models.PaymentStatusAwaitingPayment, Description: "Asset selected, waiting for blockchain deposit.", IsFinal: false},
		{Status: models.PaymentStatusPaid, Description: "Deposit confirmed on-chain. Payment complete.", IsFinal: true},
		{Status: models.PaymentStatusExpired, Description: "Payment window elapsed without deposit.", IsFinal: true},
		{Status: models.PaymentStatusCanceled, Description: "Manually canceled by the customer or merchant.", IsFinal: true},
		{Status: models.PaymentStatusFailed, Description: "Deposit detected but amount or confirmations did not match.", IsFinal: true},
		{Status: models.PaymentStatusUnderpaid, Description: "Deposit amount is below the expected payment amount.", IsFinal: true},
		{Status: models.PaymentStatusOverpaid, Description: "Deposit amount exceeds the expected payment amount and needs operator or refund follow-up.", IsFinal: true},
		{Status: models.PaymentStatusPartialPaid, Description: "Partial deposit received; aggregate-enabled sessions may remain payable until cumulative finality reaches a terminal outcome.", IsFinal: false},
	}
}

// ────────────────────────────────────────────────────────────────────────────
// Payout API
// ────────────────────────────────────────────────────────────────────────────

const v1CreateMetadataMaxLen = 180

func v1CreateIdempotencyKey(c fiber.Ctx) string {
	return strings.TrimSpace(c.Get("Idempotency-Key"))
}

func validateV1CreateMetadata(idempotencyKey string, correlationID string) error {
	if len(idempotencyKey) > v1CreateMetadataMaxLen {
		return fmt.Errorf("Idempotency-Key must be at most %d characters", v1CreateMetadataMaxLen)
	}
	if len(correlationID) > v1CreateMetadataMaxLen {
		return fmt.Errorf("X-Request-ID must be at most %d characters", v1CreateMetadataMaxLen)
	}
	return nil
}

func beginV1CreateIdempotency(ctx context.Context, repo *repositories.IdempotencyRepo, domain models.Domain, key string, payload any) (*models.IdempotencyKey, bool, error) {
	if repo == nil || strings.TrimSpace(key) == "" {
		return nil, true, nil
	}
	requestHash, err := repo.RequestHash(payload)
	if err != nil {
		return nil, false, err
	}
	return repo.Begin(ctx, domain.ID, domain.MerchantID, strings.TrimSpace(key), requestHash, 24*time.Hour)
}

func replayV1CreateIdempotency(c fiber.Ctx, record *models.IdempotencyKey) error {
	if record != nil && strings.TrimSpace(record.ResponseBody) != "" {
		c.Set("Content-Type", "application/json")
		return c.Status(fiber.StatusOK).SendString(record.ResponseBody)
	}
	return v1Err(c, fiber.StatusConflict, "idempotency key is still in progress")
}

func completeV1CreateIdempotencyWithCompleteResource(ctx context.Context, repo *repositories.IdempotencyRepo, record *models.IdempotencyKey, resourceType string, resourceID uuid.UUID, response any) error {
	if repo == nil || record == nil || resourceID == uuid.Nil {
		return nil
	}
	bodyBytes, err := json.Marshal(response)
	if err != nil {
		return err
	}
	body := string(bodyBytes)
	if record.ID != uuid.Nil {
		if err := repo.CompleteResource(ctx, record.ID, resourceType, resourceID, body); err != nil {
			return err
		}
	} else {
		if err := repo.CompleteResourceByKey(ctx, record.DomainID, record.Key, resourceType, resourceID, body); err != nil {
			return err
		}
	}
	resourceIDCopy := resourceID
	record.Status = models.IdempotencyStatusCompleted
	record.ResourceType = resourceType
	record.ResourceID = &resourceIDCopy
	record.ResponseBody = body
	record.Error = ""
	return nil
}

func failV1CreateIdempotency(ctx context.Context, repo *repositories.IdempotencyRepo, record *models.IdempotencyKey, err error) {
	if repo == nil || record == nil || err == nil {
		return
	}
	if failErr := repo.Fail(ctx, record.ID, err.Error()); failErr != nil {
		log.Printf("v1 idempotency fail record_id=%s error=%v", record.ID, failErr)
	}
}

func enqueueV1PayoutRequestedLifecycle(ctx context.Context, deps V1APIDeps, domain models.Domain, request models.WithdrawalRequest) error {
	if deps.WebhookDeliveryRepo == nil {
		return nil
	}
	payload := webhooksvc.NewPayoutPayload(constants.WebhookEventPayoutRequestedV1, request)
	_, err := enqueueV1LifecycleDelivery(ctx, deps, domain, payload)
	return err
}

func enqueueV1RefundRequestedLifecycle(ctx context.Context, deps V1APIDeps, domain models.Domain, refund models.Refund) error {
	if deps.WebhookDeliveryRepo == nil {
		return nil
	}
	payload := webhooksvc.NewRefundPayload(constants.WebhookEventRefundRequestedV1, refund)
	_, err := enqueueV1LifecycleDelivery(ctx, deps, domain, payload)
	return err
}

func enqueueV1LifecycleDelivery(ctx context.Context, deps V1APIDeps, domain models.Domain, payload webhooksvc.LifecyclePayload) (*models.WebhookDelivery, error) {
	if deps.WebhookDeliveryRepo == nil {
		return nil, nil
	}
	if deps.MoneyEventOutboxRepo != nil {
		_, err := deps.MoneyEventOutboxRepo.FindByEventID(ctx, payload.EventID)
		switch {
		case err == nil:
			// Persisting the canonical outbox row already completed this enqueue.
			// The ordered relay is the sole writer of its delivery row.
			return nil, nil
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return nil, err
		}
		ownedByOutbox, err := deps.MoneyEventOutboxRepo.HasAggregate(ctx, payload.EntityType, payload.EntityID)
		if err != nil {
			return nil, err
		}
		if ownedByOutbox {
			return nil, fmt.Errorf("canonical money event outbox owns aggregate %s/%s but event %s is missing; direct delivery fallback is blocked", payload.EntityType, payload.EntityID, payload.EventID)
		}
	}
	delivery, _, err := deps.WebhookDeliveryRepo.EnqueueLifecycle(ctx, domain, payload)
	return delivery, err
}

func openV1OutboundLifecycleReconciliation(ctx context.Context, deps V1APIDeps, chain string, merchantID uuid.UUID, domainID *uuid.UUID, resourceType string, resourceID string, lifecycleStatus string, reason string, err error, txHash string) {
	if deps.ReconciliationRepo == nil {
		return
	}
	evidence := map[string]any{
		"chain":   strings.TrimSpace(chain),
		"tx_hash": strings.TrimSpace(txHash),
	}
	if err != nil {
		evidence["error"] = err.Error()
	}
	_, _, openErr := deps.ReconciliationRepo.OpenStuckLifecycleJob(ctx, chainSlugToID(chain), &merchantID, domainID, resourceType, resourceID, lifecycleStatus, reason, evidence)
	if openErr != nil {
		log.Printf("v1 outbound lifecycle reconciliation open error: %v\n", openErr)
	}
}

func repairV1PayoutRequestedLifecycleOnReplay(ctx context.Context, deps V1APIDeps, domain models.Domain, record *models.IdempotencyKey) *models.IdempotencyKey {
	if deps.WithdrawalRepo == nil || record == nil || (record.ResourceType != "" && record.ResourceType != "payout") {
		return record
	}
	var request *models.WithdrawalRequest
	var err error
	if record.ResourceID != nil {
		request, err = deps.WithdrawalRepo.FindByDomain(ctx, domain.MerchantID, domain.ID, *record.ResourceID)
	} else {
		request, err = deps.WithdrawalRepo.FindByDomainIdempotencyKey(ctx, domain.MerchantID, domain.ID, record.Key)
	}
	if err != nil || request == nil {
		return record
	}
	if strings.TrimSpace(record.ResponseBody) == "" {
		response := fiber.Map{"result": "ok", "data": v1PayoutResponse(*request)}
		if err := completeV1CreateIdempotencyWithCompleteResource(ctx, deps.IdempotencyRepo, record, "payout", request.ID, response); err != nil {
			log.Printf("payout idempotency replay repair error: %v\n", err)
		}
	}
	if err := enqueueV1PayoutRequestedLifecycle(ctx, deps, domain, *request); err != nil {
		log.Printf("payout lifecycle webhook replay enqueue error: %v\n", err)
		openV1OutboundLifecycleReconciliation(ctx, deps, request.Chain, request.MerchantID, request.DomainID, "payout", request.ID.String(), request.Status, "outbound_requested_event_repair_failed", err, request.TxHash)
	}
	return record
}

func repairV1RefundRequestedLifecycleOnReplay(ctx context.Context, deps V1APIDeps, domain models.Domain, record *models.IdempotencyKey) *models.IdempotencyKey {
	if deps.RefundRepo == nil || record == nil || (record.ResourceType != "" && record.ResourceType != "refund") {
		return record
	}
	var refund *models.Refund
	var err error
	if record.ResourceID != nil {
		refund, err = deps.RefundRepo.FindByDomain(ctx, domain.MerchantID, domain.ID, *record.ResourceID)
	} else {
		refund, err = deps.RefundRepo.FindByDomainIdempotencyKey(ctx, domain.MerchantID, domain.ID, record.Key)
	}
	if err != nil || refund == nil {
		return record
	}
	if strings.TrimSpace(record.ResponseBody) == "" {
		response := fiber.Map{"result": "ok", "data": v1RefundResponse(*refund)}
		if err := completeV1CreateIdempotencyWithCompleteResource(ctx, deps.IdempotencyRepo, record, "refund", refund.ID, response); err != nil {
			log.Printf("refund idempotency replay repair error: %v\n", err)
		}
	}
	if err := enqueueV1RefundRequestedLifecycle(ctx, deps, domain, *refund); err != nil {
		log.Printf("refund lifecycle webhook replay enqueue error: %v\n", err)
		domainID := refund.DomainID
		openV1OutboundLifecycleReconciliation(ctx, deps, refund.Chain, refund.MerchantID, &domainID, "refund", refund.ID.String(), refund.Status, "outbound_requested_event_repair_failed", err, refund.TxHash)
	}
	return record
}

// HandleV1PayoutCreate godoc
// @Summary Generate payout
// @Description Creates a withdrawal (payout) request from the merchant's wallet to the specified address. Requires admin approval before execution.
// @Tags Payout
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param Idempotency-Key header string false "Idempotency key for replay-safe payout creation."
// @Param payload body types.V1PayoutRequest true "Payout parameters"
// @Success 200 {object} types.V1PayoutCreateResponse "Idempotent replay response"
// @Success 201 {object} types.V1PayoutCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Router /api/v1/payout/create [post]
func HandleV1PayoutCreate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopePayoutCreate)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		var body types.V1PayoutRequest
		if err := c.Bind().Body(&body); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid request body")
		}

		chain := strings.TrimSpace(body.Chain)
		symbol := strings.TrimSpace(body.Symbol)
		tokenAddress := strings.TrimSpace(body.TokenAddress)
		toAddress := strings.TrimSpace(body.ToAddress)
		amount := strings.TrimSpace(body.Amount)

		if chain == "" {
			return v1Err(c, fiber.StatusBadRequest, "chain is required")
		}
		if toAddress == "" {
			return v1Err(c, fiber.StatusBadRequest, "to_address is required")
		}
		if amount == "" {
			return v1Err(c, fiber.StatusBadRequest, "amount is required")
		}
		if err := types.ValidatePositiveDecimal(amount); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid amount: "+err.Error())
		}
		chain, token, symbol, decimals, err := resolveWithdrawalAsset(deps.AssetRegistry, chain, symbol, tokenAddress)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}

		idempotencyKey := v1CreateIdempotencyKey(c)
		correlationID := v1RequestID(c)
		if err := validateV1CreateMetadata(idempotencyKey, correlationID); err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		idempotencyRecord, shouldCreate, err := beginV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, *domain, idempotencyKey, body)
		if err != nil {
			status, message := idempotencyCheckError(err)
			return v1Err(c, status, message)
		}
		if !shouldCreate {
			idempotencyRecord = repairV1PayoutRequestedLifecycleOnReplay(c.Context(), deps, *domain, idempotencyRecord)
			return replayV1CreateIdempotency(c, idempotencyRecord)
		}

		amountRaw, err := types.DecimalToRaw(amount, decimals)
		if err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			return v1Err(c, fiber.StatusBadRequest, "invalid amount: "+err.Error())
		}
		requestID := uuid.New()
		if err := enforceV1OutboundPolicy(c.Context(), deps, outboundPolicyCheck{
			MerchantID:             domain.MerchantID,
			DomainID:               &domain.ID,
			ResourceType:           "payout",
			ResourceID:             requestID.String(),
			Action:                 "payout.create",
			Chain:                  chain,
			Token:                  token,
			Symbol:                 symbol,
			ToAddress:              toAddress,
			AmountRaw:              amountRaw,
			CurrentAlreadyRecorded: false,
		}); err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			logV1OutboundPolicyFailure(c, deps.ActivityLogRepo, *domain, "payout.create", "payout", requestID.String(), err)
			status := fiber.StatusBadRequest
			if networkops.IsUnavailable(err) {
				status = fiber.StatusServiceUnavailable
			}
			return v1Err(c, status, transferErrorMessage(err, "could not verify transfer eligibility"))
		}

		wallet, err := ensureV1ReserveWallet(c.Context(), deps, domain.MerchantID)
		if err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			return v1Err(c, fiber.StatusInternalServerError, "transfer wallet unavailable")
		}

		req := &models.WithdrawalRequest{
			ID:             requestID,
			MerchantID:     domain.MerchantID,
			DomainID:       &domain.ID,
			WalletID:       wallet.ID,
			Chain:          chain,
			Token:          token,
			Symbol:         symbol,
			Decimals:       decimals,
			ToAddress:      toAddress,
			AmountRaw:      amountRaw,
			Note:           strings.TrimSpace(body.Note),
			Status:         models.WithdrawalStatusPending,
			RequestedBy:    "api",
			IdempotencyKey: idempotencyKey,
			CorrelationID:  correlationID,
		}
		if err := deps.WithdrawalRepo.CreateWithHold(c.Context(), req, deps.LedgerRepo, withdrawalVelocityGuard(deps.OutboundPolicyRepo != nil, false)); err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			status := fiber.StatusInternalServerError
			if errors.Is(err, errOutboundPolicyRejected) {
				logV1OutboundPolicyFailure(c, deps.ActivityLogRepo, *domain, "payout.create", "payout", requestID.String(), err)
				return v1Err(c, fiber.StatusBadRequest, transferErrorMessage(err, "payout creation failed"))
			}
			if errors.Is(err, repositories.ErrInsufficientAvailableBalance) || errors.Is(err, repositories.ErrLedgerReservationRequired) {
				status = fiber.StatusBadRequest
			}
			return v1Err(c, status, transferErrorMessage(err, "payout creation failed"))
		}
		response := fiber.Map{
			"result": "ok",
			"data":   v1PayoutResponse(*req),
		}
		if err := completeV1CreateIdempotencyWithCompleteResource(c.Context(), deps.IdempotencyRepo, idempotencyRecord, "payout", req.ID, response); err != nil {
			openV1OutboundLifecycleReconciliation(c.Context(), deps, req.Chain, req.MerchantID, req.DomainID, "payout", req.ID.String(), req.Status, "outbound_idempotency_completion_failed", err, req.TxHash)
			return v1Err(c, fiber.StatusInternalServerError, "idempotency completion failed")
		}
		if err := enqueueV1PayoutRequestedLifecycle(c.Context(), deps, *domain, *req); err != nil {
			log.Printf("payout lifecycle webhook enqueue error: %v\n", err)
			openV1OutboundLifecycleReconciliation(c.Context(), deps, req.Chain, req.MerchantID, req.DomainID, "payout", req.ID.String(), req.Status, "outbound_requested_event_enqueue_failed", err, req.TxHash)
			return v1Err(c, fiber.StatusInternalServerError, "payout lifecycle webhook enqueue failed")
		}
		return c.Status(fiber.StatusCreated).JSON(response)
	}
}

// HandleV1PayoutInfo godoc
// @Summary Payout information
// @Description Returns details of a specific payout request by payout_id.
// @Tags Payout
// @Produce json
// @Security ApiKeyAuth
// @Param payout_id query string true "Payout UUID" example(550e8400-e29b-41d4-a716-446655440000)
// @Success 200 {object} types.V1PayoutInfoResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Router /api/v1/payout/info [get]
func HandleV1PayoutInfo(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		payoutIDStr := strings.TrimSpace(c.Query("payout_id"))
		if payoutIDStr == "" {
			return v1Err(c, fiber.StatusBadRequest, "payout_id is required")
		}
		payoutID, err := uuid.Parse(payoutIDStr)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid payout_id")
		}

		req, err := deps.WithdrawalRepo.FindByDomain(c.Context(), domain.MerchantID, domain.ID, payoutID)
		if err != nil {
			return v1Err(c, fiber.StatusNotFound, "payout not found")
		}
		return v1OK(c, v1PayoutResponse(*req))
	}
}

// HandleV1PayoutHistory godoc
// @Summary Payout history
// @Description Returns paginated payout (withdrawal) history for the authenticated API domain.
// @Tags Payout
// @Produce json
// @Security ApiKeyAuth
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page (max 100)" default(20)
// @Success 200 {object} types.V1PayoutHistoryResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payout/history [get]
func HandleV1PayoutHistory(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		page := v1QueryInt(c, "page", 1)
		limit := v1QueryInt(c, "limit", 20)
		if limit > 100 {
			limit = 100
		}

		requests, total, err := deps.WithdrawalRepo.ListByDomainPage(c.Context(), domain.MerchantID, domain.ID, page, limit)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to fetch payout history")
		}

		var items []fiber.Map
		for _, r := range requests {
			items = append(items, v1PayoutResponse(r))
		}
		if items == nil {
			items = []fiber.Map{}
		}
		return v1OK(c, fiber.Map{
			"payouts": items,
			"total":   total,
			"page":    page,
			"limit":   limit,
		})
	}
}

// HandleV1PayoutStatusTable godoc
// @Summary Payout status table
// @Description Returns all possible payout statuses with descriptions and whether each is a terminal state.
// @Tags Payout
// @Produce json
// @Security ApiKeyAuth
// @Success 200 {object} types.V1PayoutStatusTableResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/payout/status-table [get]
func HandleV1PayoutStatusTable(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if _, err := v1ResolveDomain(c, deps.DomainRepo); err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}

		table := []fiber.Map{
			{"status": "pending", "description": "Payout request received, awaiting admin approval."},
			{"status": "processing", "description": "Approved by admin and broadcast; awaiting finality evidence and ledger finalization."},
			{"status": "finalized", "description": "On-chain finality was observed and ledger debit was finalized."},
			{"status": "approved", "description": "Legacy compatibility alias for finalized payout records."},
			{"status": "rejected", "description": "Rejected by admin. Funds not moved."},
			{"status": "failed", "description": "Failed before broadcast or requires operator reconciliation after broadcast uncertainty."},
		}
		return v1OK(c, fiber.Map{"statuses": table})
	}
}

// HandleV1RefundCreate godoc
// @Summary Create refund request
// @Description Creates a refund request for a paid payment. Provide payment_id OR order_id to identify the payment. Admin approval broadcasts the on-chain refund.
// @Tags Refund
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param Idempotency-Key header string false "Idempotency key for replay-safe refund creation."
// @Param payload body types.V1RefundRequest true "Refund parameters"
// @Success 200 {object} types.V1RefundCreateResponse "Idempotent replay response"
// @Success 201 {object} types.V1RefundCreateResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 409 {object} types.V1ErrorResponse
// @Router /api/v1/refund/create [post]
func HandleV1RefundCreate(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopeRefundCreate)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		var body struct {
			PaymentID string `json:"payment_id"`
			OrderID   string `json:"order_id"`
			TrackID   string `json:"track_id"`
			AmountRaw string `json:"amount_raw"`
			Reason    string `json:"reason"`
		}
		if err := c.Bind().Body(&body); err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid request body")
		}
		session, err := v1ResolvePayment(c, deps, domain.MerchantID, domain.ID, body.PaymentID, body.TrackID, body.OrderID)
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		if session.Status != models.PaymentStatusPaid {
			return v1Err(c, fiber.StatusBadRequest, "only paid payments can be refunded")
		}
		if session.SelectedChainID == nil || !constants.IsSupportedChainID(*session.SelectedChainID) {
			return v1Err(c, fiber.StatusBadRequest, "payment chain is missing or unsupported")
		}

		idempotencyKey := v1CreateIdempotencyKey(c)
		correlationID := v1RequestID(c)
		if err := validateV1CreateMetadata(idempotencyKey, correlationID); err != nil {
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		idempotencyRecord, shouldCreate, err := beginV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, *domain, idempotencyKey, body)
		if err != nil {
			status, message := idempotencyCheckError(err)
			return v1Err(c, status, message)
		}
		if !shouldCreate {
			idempotencyRecord = repairV1RefundRequestedLifecycleOnReplay(c.Context(), deps, *domain, idempotencyRecord)
			return replayV1CreateIdempotency(c, idempotencyRecord)
		}

		limitRaw, err := v1RefundLimitRaw(c.Context(), deps, session)
		if err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			return v1Err(c, fiber.StatusBadRequest, err.Error())
		}
		amountRaw := strings.TrimSpace(body.AmountRaw)
		if amountRaw == "" {
			amountRaw = limitRaw.String()
		}
		requestedRaw, ok := stringsToPositiveBigInt(amountRaw)
		if !ok || strings.HasPrefix(amountRaw, "+") {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, repositories.ErrRefundAmountInvalid)
			return v1Err(c, fiber.StatusBadRequest, "amount_raw must be a positive integer")
		}
		// The cumulative check runs under the payment row lock in CreateWithHold.
		if requestedRaw.Cmp(limitRaw) > 0 {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, repositories.ErrRefundLimitExceeded)
			return v1Err(c, fiber.StatusBadRequest, repositories.ErrRefundLimitExceeded.Error())
		}
		chainName := constants.ChainName(*session.SelectedChainID)
		requestID := uuid.New()
		if err := enforceV1OutboundPolicy(c.Context(), deps, outboundPolicyCheck{
			MerchantID:             domain.MerchantID,
			DomainID:               &domain.ID,
			ResourceType:           "refund",
			ResourceID:             requestID.String(),
			Action:                 "refund.create",
			Chain:                  chainName,
			Token:                  session.SelectedToken,
			Symbol:                 session.SelectedSymbol,
			AmountRaw:              amountRaw,
			CurrentAlreadyRecorded: false,
		}); err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			logV1OutboundPolicyFailure(c, deps.ActivityLogRepo, *domain, "refund.create", "refund", requestID.String(), err)
			status := fiber.StatusBadRequest
			if networkops.IsUnavailable(err) {
				status = fiber.StatusServiceUnavailable
			}
			return v1Err(c, status, transferErrorMessage(err, "could not verify transfer eligibility"))
		}
		sourceWallet, err := ensureV1ReserveWallet(c.Context(), deps, domain.MerchantID)
		if err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			return v1Err(c, fiber.StatusInternalServerError, "transfer wallet unavailable")
		}
		walletID := sourceWallet.ID
		refund := &models.Refund{
			ID:             requestID,
			MerchantID:     domain.MerchantID,
			DomainID:       domain.ID,
			WalletID:       &walletID,
			PaymentID:      session.ID,
			AmountRaw:      amountRaw,
			Reason:         strings.TrimSpace(body.Reason),
			Status:         models.RefundStatusPending,
			RequestedBy:    "api",
			Chain:          chainName,
			Token:          session.SelectedToken,
			Symbol:         session.SelectedSymbol,
			Decimals:       session.SelectedDecimals,
			IdempotencyKey: idempotencyKey,
			CorrelationID:  correlationID,
		}
		if err := deps.RefundRepo.CreateWithHold(c.Context(), refund, *session, deps.LedgerRepo, refundVelocityGuard(deps.OutboundPolicyRepo != nil, false)); err != nil {
			failV1CreateIdempotency(c.Context(), deps.IdempotencyRepo, idempotencyRecord, err)
			status := fiber.StatusInternalServerError
			switch {
			case errors.Is(err, repositories.ErrRefundLimitExceeded), errors.Is(err, repositories.ErrRefundPaymentInvalid),
				errors.Is(err, repositories.ErrRefundAmountInvalid), errors.Is(err, repositories.ErrRefundDestination):
				return v1Err(c, fiber.StatusBadRequest, transferErrorMessage(err, "refund creation failed"))
			case errors.Is(err, errOutboundPolicyRejected):
				logV1OutboundPolicyFailure(c, deps.ActivityLogRepo, *domain, "refund.create", "refund", requestID.String(), err)
				status = fiber.StatusBadRequest
			case errors.Is(err, repositories.ErrInsufficientAvailableBalance), errors.Is(err, repositories.ErrLedgerReservationRequired):
				status = fiber.StatusBadRequest
			}
			return v1Err(c, status, transferErrorMessage(err, "refund creation failed"))
		}
		response := fiber.Map{"result": "ok", "data": v1RefundResponse(*refund)}
		if err := completeV1CreateIdempotencyWithCompleteResource(c.Context(), deps.IdempotencyRepo, idempotencyRecord, "refund", refund.ID, response); err != nil {
			domainID := refund.DomainID
			openV1OutboundLifecycleReconciliation(c.Context(), deps, refund.Chain, refund.MerchantID, &domainID, "refund", refund.ID.String(), refund.Status, "outbound_idempotency_completion_failed", err, refund.TxHash)
			return v1Err(c, fiber.StatusInternalServerError, "idempotency completion failed")
		}
		if err := enqueueV1RefundRequestedLifecycle(c.Context(), deps, *domain, *refund); err != nil {
			log.Printf("refund lifecycle webhook enqueue error: %v\n", err)
			domainID := refund.DomainID
			openV1OutboundLifecycleReconciliation(c.Context(), deps, refund.Chain, refund.MerchantID, &domainID, "refund", refund.ID.String(), refund.Status, "outbound_requested_event_enqueue_failed", err, refund.TxHash)
			return v1Err(c, fiber.StatusInternalServerError, "refund lifecycle webhook enqueue failed")
		}
		return c.Status(fiber.StatusCreated).JSON(response)
	}
}

// HandleV1RefundInfo godoc
// @Summary Get refund info
// @Description Returns a refund request owned by the authenticated API domain.
// @Tags Refund
// @Produce json
// @Security ApiKeyAuth
// @Param refund_id query string true "Refund UUID" example(550e8400-e29b-41d4-a716-446655440000)
// @Success 200 {object} types.V1RefundInfoResponse
// @Failure 400 {object} types.V1ErrorResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Failure 404 {object} types.V1ErrorResponse
// @Router /api/v1/refund/info [get]
func HandleV1RefundInfo(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		id, err := uuid.Parse(strings.TrimSpace(c.Query("refund_id")))
		if err != nil {
			return v1Err(c, fiber.StatusBadRequest, "invalid refund_id")
		}
		refund, err := deps.RefundRepo.FindByDomain(c.Context(), domain.MerchantID, domain.ID, id)
		if err != nil {
			return v1Err(c, fiber.StatusNotFound, "refund not found")
		}
		return v1OK(c, v1RefundResponse(*refund))
	}
}

// HandleV1RefundHistory godoc
// @Summary Get refund history
// @Description Returns paginated refund requests for the authenticated API domain.
// @Tags Refund
// @Produce json
// @Security ApiKeyAuth
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page (max 100)" default(20)
// @Success 200 {object} types.V1RefundHistoryResponse
// @Failure 401 {object} types.V1ErrorResponse
// @Router /api/v1/refund/history [get]
func HandleV1RefundHistory(deps V1APIDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		domain, err := v1ResolveDomain(c, deps.DomainRepo)
		if err != nil {
			return v1Err(c, fiber.StatusUnauthorized, err.Error())
		}
		page := v1QueryInt(c, "page", 1)
		limit := v1QueryInt(c, "limit", 20)
		refunds, total, err := deps.RefundRepo.ListByDomainPage(c.Context(), domain.MerchantID, domain.ID, page, limit)
		if err != nil {
			return v1Err(c, fiber.StatusInternalServerError, "failed to fetch refund history")
		}
		items := make([]fiber.Map, 0, len(refunds))
		for _, refund := range refunds {
			items = append(items, v1RefundResponse(refund))
		}
		return v1OK(c, fiber.Map{"refunds": items, "total": total, "page": page, "limit": limit})
	}
}

func v1ResolvePayment(c fiber.Ctx, deps V1APIDeps, merchantID, domainID uuid.UUID, paymentID, trackID, orderID string) (*models.PaymentSession, error) {
	var session *models.PaymentSession
	var err error
	switch {
	case strings.TrimSpace(paymentID) != "":
		id, parseErr := uuid.Parse(strings.TrimSpace(paymentID))
		if parseErr != nil {
			return nil, fmt.Errorf("invalid payment_id")
		}
		session, err = deps.PaymentRepo.FindByIDForDomain(c.Context(), merchantID, domainID, id)
	case strings.TrimSpace(trackID) != "":
		session, err = deps.PaymentRepo.FindByTokenForDomain(c.Context(), merchantID, domainID, strings.TrimSpace(trackID))
	case strings.TrimSpace(orderID) != "":
		session, err = deps.PaymentRepo.FindByOrderIDForDomain(c.Context(), merchantID, domainID, strings.TrimSpace(orderID))
	default:
		return nil, fmt.Errorf("payment_id, track_id or order_id is required")
	}
	if err != nil {
		return nil, fmt.Errorf("payment not found")
	}
	return session, nil
}

func v1RefundResponse(r models.Refund) fiber.Map {
	resp := fiber.Map{
		"refund_id":       r.ID.String(),
		"payment_id":      r.PaymentID.String(),
		"merchant_id":     r.MerchantID.String(),
		"domain_id":       r.DomainID.String(),
		"amount_raw":      r.AmountRaw,
		"status":          r.Status,
		"reason":          r.Reason,
		"tx_hash":         r.TxHash,
		"error":           transferStatusError(r.Error, r.Status, r.TxHash),
		"chain":           r.Chain,
		"symbol":          r.Symbol,
		"decimals":        r.Decimals,
		"to_address":      r.ToAddress,
		"requested_by":    r.RequestedBy,
		"reviewed_by":     r.ReviewedBy,
		"idempotency_key": r.IdempotencyKey,
		"correlation_id":  r.CorrelationID,
		"created_at":      r.CreatedAt.UTC().Format(time.RFC3339),
	}
	if r.WalletID != nil {
		resp["wallet_id"] = r.WalletID.String()
	}
	if r.Token != nil {
		resp["token_address"] = *r.Token
	}
	if r.ReviewedAt != nil {
		resp["reviewed_at"] = r.ReviewedAt.UTC().Format(time.RFC3339)
	}
	if r.BroadcastedAt != nil {
		resp["broadcasted_at"] = r.BroadcastedAt.UTC().Format(time.RFC3339)
	}
	if r.FinalizedAt != nil {
		resp["finalized_at"] = r.FinalizedAt.UTC().Format(time.RFC3339)
	}
	return resp
}

func stringsToPositiveBigInt(value string) (*big.Int, bool) {
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, ".") || strings.HasPrefix(value, "-") {
		return nil, false
	}
	amount, ok := new(big.Int).SetString(value, 10)
	return amount, ok && amount.Sign() > 0
}

func v1RefundLimitRaw(_ context.Context, _ V1APIDeps, session *models.PaymentSession) (*big.Int, error) {
	if session == nil {
		return nil, repositories.ErrRefundPaymentInvalid
	}
	return repositories.RefundLimitRaw(*session)
}

func ensureV1ReserveWallet(ctx context.Context, deps V1APIDeps, merchantID uuid.UUID) (*models.Wallet, error) {
	if deps.DomainRepo == nil || deps.WalletRepo == nil {
		return nil, fmt.Errorf("reserve wallet repositories are not ready")
	}
	wallet, err := deps.WalletRepo.FindReserveWallet(ctx, merchantID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		domain, createErr := deps.DomainRepo.CreateReserveDomain(ctx, merchantID)
		if createErr != nil {
			return nil, fmt.Errorf("reserve domain: %w", createErr)
		}
		wallet, err = deps.WalletRepo.CreateReserveWallet(ctx, merchantID, domain.ID, domain.HDAccountID)
	}
	if err != nil {
		return nil, err
	}
	if deps.Blockchains != nil {
		if err := deps.WalletRepo.EnsureAllAddresses(ctx, wallet.ID, deps.Blockchains); err != nil {
			return nil, err
		}
	}
	return deps.WalletRepo.FindByID(ctx, wallet.ID)
}

// ────────────────────────────────────────────────────────────────────────────
// Internal helpers
// ────────────────────────────────────────────────────────────────────────────

func v1WalletProductID(productID string) string {
	productID = strings.TrimSpace(productID)
	if productID == "" || productID == "wallet" {
		return "wallet:default"
	}
	if strings.HasPrefix(productID, "wallet:") {
		return productID
	}
	return "wallet:" + productID
}

func v1WalletDisplayProductID(productID string) string {
	productID = strings.TrimSpace(productID)
	if productID == "wallet:default" {
		return "wallet"
	}
	if strings.HasPrefix(productID, "wallet:") {
		return strings.TrimPrefix(productID, "wallet:")
	}
	return productID
}

type v1StaticAddressScope struct {
	ChainID   constants.ChainID
	Symbol    string
	Token     string
	ProductID string
}

type v1StaticWalletProductScope struct {
	ChainID constants.ChainID
	Symbol  string
	Token   string
	Product string
}

type v1StaticWalletRepository interface {
	Create(types.WalletParams) (*models.Wallet, error)
	EnsureAllAddresses(context.Context, uuid.UUID, *blockchain.ChainFactory) error
	FindByID(context.Context, uuid.UUID) (*models.Wallet, error)
}

var errStaticAssetRegistryUnavailable = errors.New("asset registry is not configured")

func v1ResolveStaticAddressScope(registry *asset.Registry, body types.V1StaticAddressRequest) (v1StaticAddressScope, error) {
	if body.ChainID == nil {
		return v1StaticAddressScope{}, fmt.Errorf("chain_id is required")
	}
	chainID := constants.ChainID(*body.ChainID)
	if !constants.IsSupportedChainID(chainID) {
		return v1StaticAddressScope{}, fmt.Errorf("unsupported chain_id")
	}
	if registry == nil {
		return v1StaticAddressScope{}, errStaticAssetRegistryUnavailable
	}

	symbol := strings.TrimSpace(body.Symbol)
	token := strings.TrimSpace(body.Token)
	resolved, normalizedToken, err := v1ResolveStaticAddressAsset(registry, chainID, symbol, token)
	if err != nil {
		return v1StaticAddressScope{}, err
	}
	symbol = resolved.GetSymbol()
	token = normalizedToken

	return v1StaticAddressScope{
		ChainID:   chainID,
		Symbol:    strings.ToUpper(strings.TrimSpace(symbol)),
		Token:     token,
		ProductID: v1StaticWalletProductID(body.ProductID, chainID, symbol, token),
	}, nil
}

func v1ResolveStaticAddressAsset(registry *asset.Registry, chainID constants.ChainID, symbol string, token string) (asset.Asset, string, error) {
	symbol = strings.TrimSpace(symbol)
	token = strings.TrimSpace(token)
	if token != "" {
		resolved, ok := registry.Get(chainID, token)
		if !ok {
			return nil, "", fmt.Errorf("unsupported asset for chain_id")
		}
		if symbol != "" && !strings.EqualFold(resolved.GetSymbol(), symbol) {
			return nil, "", fmt.Errorf("unsupported asset for chain_id")
		}
		if resolved.IsNative() {
			return resolved, "", nil
		}
		return resolved, asset.NormalizeIdentifier(chainID, resolved.GetIdentifier()), nil
	}
	if symbol == "" {
		native, ok := registry.GetNative(chainID)
		if !ok {
			return nil, "", fmt.Errorf("symbol is required")
		}
		return native, "", nil
	}
	resolved, ok := registry.GetBySymbol(chainID, symbol)
	if !ok {
		return nil, "", fmt.Errorf("unsupported asset for chain_id")
	}
	if !resolved.IsNative() {
		return nil, "", fmt.Errorf("token is required for non-native asset")
	}
	return resolved, "", nil
}

// Older static wallets embedded a case-folded identifier in the product ID.
// Only reuse that key for a single matching token on the same network and
// symbol. Preserve the customer's original deposit address across upgrades.
func legacyStaticToken(registry *asset.Registry, scope v1StaticWalletProductScope) (string, bool) {
	if registry == nil || scope.Token == "" || scope.Token != strings.ToLower(scope.Token) ||
		!(constants.IsTRONChain(scope.ChainID) || scope.ChainID == constants.Solana) {
		return "", false
	}
	match := ""
	for _, a := range registry.ListByChain(scope.ChainID) {
		if a.IsNative() || !strings.EqualFold(scope.Symbol, a.GetSymbol()) || !strings.EqualFold(scope.Token, a.GetIdentifier()) {
			continue
		}
		if match != "" {
			return "", false
		}
		match = a.GetIdentifier()
	}
	return match, match != ""
}

func resolveLegacyStaticScope(ctx context.Context, repo *repositories.WalletRepo, registry *asset.Registry, domain *models.Domain, userID string, scope v1StaticAddressScope) (v1StaticAddressScope, error) {
	if scope.Token == "" || scope.Token == strings.ToLower(scope.Token) {
		return scope, nil
	}
	legacy, ok := parseStaticWalletProductScope(scope.ProductID)
	if !ok {
		return scope, gorm.ErrInvalidData
	}
	legacy.Token = strings.ToLower(legacy.Token)
	token, unique := legacyStaticToken(registry, legacy)
	if !unique || token != scope.Token {
		return scope, nil
	}
	// Prefer an existing exact product ID over the legacy key.
	for _, id := range []string{scope.ProductID, v1StaticWalletProductID(legacy.Product, legacy.ChainID, legacy.Symbol, legacy.Token)} {
		_, err := repo.FindByDomainOwner(ctx, domain.MerchantID, domain.ID, id, userID)
		if err == nil {
			scope.ProductID = id
			return scope, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return scope, err
		}
	}
	return scope, nil
}

func v1StaticWalletProductID(productID string, chainID constants.ChainID, symbol string, token string) string {
	parts := []string{
		"static",
		strconv.FormatInt(int64(chainID), 10),
		strings.ToUpper(strings.TrimSpace(symbol)),
	}
	if token = v1StaticScopePart(token); token != "" {
		parts = append(parts, "token", token)
	}
	if productID = v1StaticScopePart(productID); productID != "" && productID != "static" {
		parts = append(parts, "product", productID)
	}
	return strings.Join(parts, ":")
}

func v1ValidateStaticAddressChainReady(blockchains *blockchain.ChainFactory, chainID constants.ChainID) error {
	if blockchains == nil {
		return fmt.Errorf("chain factory is not ready")
	}
	if _, err := blockchains.GetChainByID(chainID); err != nil {
		return fmt.Errorf("unsupported chain_id")
	}
	return nil
}

func v1CreateStaticAddressWallet(ctx context.Context, repo v1StaticWalletRepository, blockchains *blockchain.ChainFactory, domain *models.Domain, userID string, scope v1StaticAddressScope) (*models.Wallet, error) {
	if repo == nil {
		return nil, fmt.Errorf("wallet service unavailable")
	}
	if domain == nil {
		return nil, fmt.Errorf("domain is required")
	}
	merchantIDStr := domain.MerchantID.String()
	domainIDStr := domain.ID.String()
	wallet, err := repo.Create(types.WalletParams{
		Context:    ctx,
		MerchantId: &merchantIDStr,
		DomainId:   &domainIDStr,
		ProductId:  &scope.ProductID,
		UserId:     &userID,
	})
	if err != nil {
		return nil, fmt.Errorf("wallet creation failed: %w", err)
	}
	if strings.TrimSpace(repositories.WalletAddressForChainID(*wallet, scope.ChainID)) == "" && blockchains != nil {
		if err := repo.EnsureAllAddresses(ctx, wallet.ID, blockchains); err != nil {
			return nil, fmt.Errorf("wallet address backfill failed: %w", err)
		}
		if refreshed, err := repo.FindByID(ctx, wallet.ID); err == nil {
			wallet = refreshed
		}
	}
	if strings.TrimSpace(repositories.WalletAddressForChainID(*wallet, scope.ChainID)) == "" {
		return nil, fmt.Errorf("wallet address unavailable for chain_id")
	}
	return wallet, nil
}

func v1StaticScopePart(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, ":", "_")
	return value
}

func v1FindDomainWallet(ctx context.Context, deps V1APIDeps, domain *models.Domain, c fiber.Ctx) (*models.Wallet, error) {
	if deps.WalletRepo == nil {
		return nil, fmt.Errorf("wallet service unavailable")
	}
	walletIDRaw := strings.TrimSpace(c.Query("wallet_id"))
	var wallet *models.Wallet
	var err error
	if walletIDRaw != "" {
		walletID, parseErr := uuid.Parse(walletIDRaw)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid wallet_id")
		}
		wallet, err = deps.WalletRepo.FindByDomain(ctx, domain.MerchantID, domain.ID, walletID)
	} else {
		userID := strings.TrimSpace(c.Query("user_id"))
		if userID == "" {
			return nil, fmt.Errorf("wallet_id or user_id is required")
		}
		productID := v1WalletProductID(c.Query("product_id"))
		wallet, err = deps.WalletRepo.FindByDomainOwner(ctx, domain.MerchantID, domain.ID, productID, userID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			legacyProductID := strings.TrimSpace(c.Query("product_id"))
			if legacyProductID == "" {
				legacyProductID = "wallet"
			}
			wallet, err = deps.WalletRepo.FindByDomainOwner(ctx, domain.MerchantID, domain.ID, legacyProductID, userID)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("wallet not found")
	}
	if deps.Blockchains != nil {
		if err := deps.WalletRepo.EnsureAllAddresses(ctx, wallet.ID, deps.Blockchains); err != nil {
			return nil, errors.New("wallet address unavailable")
		}
		if refreshed, err := deps.WalletRepo.FindByID(ctx, wallet.ID); err == nil {
			wallet = refreshed
		}
	}
	return wallet, nil
}

func v1WalletBalances(ctx context.Context, deps V1APIDeps, domain *models.Domain, wallet *models.Wallet) ([]fiber.Map, error) {
	if deps.LedgerRepo == nil {
		return []fiber.Map{}, nil
	}
	rows, err := deps.LedgerRepo.WalletBalances(ctx, domain.MerchantID, domain.ID, wallet.ID)
	if err != nil {
		return nil, err
	}
	items := make([]fiber.Map, 0, len(rows))
	for _, row := range rows {
		logoURL := ""
		if deps.AssetRegistry != nil {
			logoURL = deps.AssetRegistry.LogoURL(row.Symbol)
		}
		items = append(items, fiber.Map{
			"symbol":      row.Symbol,
			"chain":       chainLabel(constants.ChainID(row.ChainID)),
			"chain_id":    row.ChainID,
			"account":     row.Account,
			"balance":     formatV1Amount(row.BalanceRaw, row.Decimals),
			"balance_raw": row.BalanceRaw,
			"token":       valueOrDefault(row.Token, ""),
			"decimals":    row.Decimals,
			"logo_url":    logoURL,
		})
	}
	return items, nil
}

func v1StaticWalletListItem(w models.Wallet) fiber.Map {
	scope, ok := parseStaticWalletProductScope(w.ProductID)
	address := ""
	chain := ""
	var chainIDValue any
	if ok {
		chain = constants.ChainName(scope.ChainID)
		address = repositories.WalletAddressForChainID(w, scope.ChainID)
		chainIDValue = int64(scope.ChainID)
	}
	item := fiber.Map{
		"wallet_id":  w.ID.String(),
		"user_id":    w.UserID,
		"product_id": w.ProductID,
		"chain":      chain,
		"chain_id":   chainIDValue,
		"symbol":     scope.Symbol,
		"address":    address,
		"created_at": w.CreatedAt.UTC().Format(time.RFC3339),
	}
	if scope.Token != "" {
		item["token"] = scope.Token
	}
	return item
}

func parseStaticWalletProductID(productID string) (constants.ChainID, string, bool) {
	scope, ok := parseStaticWalletProductScope(productID)
	return scope.ChainID, scope.Symbol, ok
}

func parseStaticWalletProductScope(productID string) (v1StaticWalletProductScope, bool) {
	parts := strings.Split(strings.TrimSpace(productID), ":")
	if len(parts) < 3 || parts[0] != "static" {
		return v1StaticWalletProductScope{}, false
	}
	chainIDRaw, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return v1StaticWalletProductScope{}, false
	}
	chainID := constants.ChainID(chainIDRaw)
	if !constants.IsSupportedChainID(chainID) {
		return v1StaticWalletProductScope{}, false
	}
	scope := v1StaticWalletProductScope{
		ChainID: chainID,
		Symbol:  strings.ToUpper(strings.TrimSpace(parts[2])),
	}
	for i := 3; i+1 < len(parts); i += 2 {
		switch strings.ToLower(strings.TrimSpace(parts[i])) {
		case "token":
			scope.Token = strings.TrimSpace(parts[i+1])
		case "product":
			scope.Product = strings.TrimSpace(parts[i+1])
		}
	}
	return scope, true
}

func formatV1Amount(raw string, decimals uint8) string {
	if raw == "" || raw == "0" || decimals == 0 {
		return raw
	}
	for len(raw) <= int(decimals) {
		raw = "0" + raw
	}
	pos := len(raw) - int(decimals)
	whole := raw[:pos]
	frac := strings.TrimRight(raw[pos:], "0")
	if whole == "" {
		whole = "0"
	}
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

func v1PaymentLinkProductFromRequest(domain *models.Domain, body types.V1PaymentLinkCreateRequest) (*models.Product, error) {
	if domain == nil {
		return nil, fmt.Errorf("domain is required")
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	if len(name) > 180 {
		return nil, fmt.Errorf("name must be at most 180 characters")
	}

	linkType, err := v1PaymentLinkType(body.LinkType)
	if err != nil {
		return nil, err
	}

	description := strings.TrimSpace(body.Description)
	if len(description) > 500 {
		return nil, fmt.Errorf("description must be at most 500 characters")
	}
	successURL, err := v1OptionalURL(body.SuccessURL, "success_url")
	if err != nil {
		return nil, err
	}
	cancelURL, err := v1OptionalURL(body.CancelURL, "cancel_url")
	if err != nil {
		return nil, err
	}
	logoURL := strings.TrimSpace(body.LogoURL)
	if len(logoURL) > 500 {
		return nil, fmt.Errorf("logo_url must be at most 500 characters")
	}
	symbol := strings.ToUpper(strings.TrimSpace(body.Symbol))
	token := strings.TrimSpace(body.Token)
	if body.ChainID == nil && (symbol != "" || token != "") {
		return nil, fmt.Errorf("chain_id is required when selecting a default asset")
	}
	if body.ChainID != nil && symbol == "" {
		return nil, fmt.Errorf("symbol is required when selecting a default asset")
	}
	if body.ChainID != nil && *body.ChainID < 0 {
		return nil, fmt.Errorf("invalid chain_id")
	}
	amount := strings.TrimSpace(body.Amount)
	currency := strings.ToUpper(strings.TrimSpace(body.Currency))
	if models.IsDonationLinkType(linkType) {
		if body.X402Enabled {
			return nil, fmt.Errorf("x402 is only supported for fixed-amount payment links")
		}
		amount = "0"
		currency = ""
	} else {
		if err := types.ValidatePositiveDecimal(amount); err != nil {
			return nil, fmt.Errorf("amount must be a positive decimal")
		}
		if currency == "" {
			currency = "USD"
		}
	}

	return &models.Product{
		MerchantID:     domain.MerchantID,
		DomainID:       domain.ID,
		Name:           name,
		Description:    description,
		LinkType:       linkType,
		Amount:         amount,
		Currency:       currency,
		Language:       normalizeLanguage(body.Language),
		SuccessURL:     successURL,
		CancelURL:      cancelURL,
		LogoURL:        logoURL,
		X402Enabled:    body.X402Enabled,
		DefaultChainID: body.ChainID,
		DefaultSymbol:  symbol,
		DefaultToken:   optionalStringPtr(token),
		IsActive:       true,
	}, nil
}

func normalizePaymentLinkDefaultAsset(registry *asset.Registry, product *models.Product) error {
	if product == nil || product.DefaultChainID == nil {
		return nil
	}
	if registry == nil {
		return errors.New("selected asset is unavailable")
	}
	token := ""
	if product.DefaultToken != nil {
		token = strings.TrimSpace(*product.DefaultToken)
	}
	assetInfo, err := findCheckoutAsset(registry, constants.ChainID(*product.DefaultChainID), product.DefaultSymbol, token)
	if err != nil {
		return err
	}
	chainID := int64(assetInfo.GetChainID())
	product.DefaultChainID = &chainID
	product.DefaultSymbol = strings.ToUpper(strings.TrimSpace(assetInfo.GetSymbol()))
	if assetInfo.IsNative() {
		product.DefaultToken = nil
		return nil
	}
	product.DefaultToken = optionalStringPtr(assetInfo.GetIdentifier())
	return nil
}

func optionalStringPtr(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func v1PaymentLinkType(value string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(value))
	switch normalized {
	case "", models.PaymentLinkTypeFixed:
		return models.PaymentLinkTypeFixed, nil
	case models.PaymentLinkTypeDonation:
		return models.PaymentLinkTypeDonation, nil
	default:
		return "", fmt.Errorf("link_type must be fixed or donation")
	}
}

func v1OptionalURL(value string, field string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 500 {
		return "", fmt.Errorf("%s must be at most 500 characters", field)
	}
	if !types.ValidCheckoutReturnURL(trimmed) {
		return "", fmt.Errorf("invalid %s", field)
	}
	return trimmed, nil
}

func v1PaymentLinkResponse(c fiber.Ctx, product models.Product) fiber.Map {
	response := fiber.Map{
		"payment_link_id":  product.ID.String(),
		"domain_id":        product.DomainID.String(),
		"link_token":       product.LinkToken,
		"payment_url":      baseURL(c) + "/payment-links/" + product.LinkToken,
		"link_type":        models.NormalizePaymentLinkType(product.LinkType),
		"name":             product.Name,
		"description":      product.Description,
		"amount":           product.Amount,
		"currency":         product.Currency,
		"language":         normalizeLanguage(product.Language),
		"success_url":      product.SuccessURL,
		"cancel_url":       product.CancelURL,
		"logo_url":         product.LogoURL,
		"x402_enabled":     product.X402Enabled,
		"chain_id":         product.DefaultChainID,
		"symbol":           product.DefaultSymbol,
		"default_chain_id": product.DefaultChainID,
		"default_symbol":   product.DefaultSymbol,
		"is_active":        product.IsActive,
		"created_at":       product.CreatedAt.UTC().Format(time.RFC3339),
	}
	if product.DefaultToken != nil {
		response["default_token"] = *product.DefaultToken
		response["token"] = *product.DefaultToken
	}
	if product.DefaultChainID != nil {
		defaultAsset := fiber.Map{
			"chain_id": *product.DefaultChainID,
			"symbol":   product.DefaultSymbol,
		}
		if product.DefaultToken != nil {
			defaultAsset["token"] = *product.DefaultToken
		}
		response["default_asset"] = defaultAsset
	}
	return response
}

func v1PaymentResponse(s models.PaymentSession) fiber.Map {
	return v1PaymentResponseAt(s, time.Now())
}

func v1PaymentResponseAt(s models.PaymentSession, now time.Time) fiber.Map {
	var paidAt, expiresAt string
	if s.PaidAt != nil {
		paidAt = s.PaidAt.UTC().Format(time.RFC3339)
	}
	if s.ExpiresAt != nil {
		expiresAt = s.ExpiresAt.UTC().Format(time.RFC3339)
	}
	var chainID *int64
	if s.SelectedChainID != nil {
		v := int64(*s.SelectedChainID)
		chainID = &v
	}
	token := ""
	if s.SelectedToken != nil {
		token = *s.SelectedToken
	}
	response := fiber.Map{
		"payment_id":          s.ID.String(),
		"track_id":            s.SessionToken,
		"order_id":            s.OrderID,
		"product_id":          s.ProductID,
		"user_id":             s.UserID,
		"status":              paymentSessionResponseStatus(s, now),
		"link_type":           models.NormalizePaymentLinkType(s.LinkType),
		"amount":              s.Amount,
		"currency":            s.Currency,
		"chain_id":            chainID,
		"symbol":              s.SelectedSymbol,
		"token":               token,
		"decimals":            s.SelectedDecimals,
		"deposit_address":     s.DepositAddress,
		"expected_amount_raw": s.ExpectedAmountRaw,
		"x402_enabled":        s.X402Enabled,
		"tx_hash":             s.TxHash,
		"paid_at":             paidAt,
		"expires_at":          expiresAt,
		"created_at":          s.CreatedAt.UTC().Format(time.RFC3339),
	}
	state := checkoutPayerState(s, now)
	response["payable"] = state.Payable
	response["terminal"] = state.Terminal
	response["settlement_policy"] = s.SettlementPolicy
	response["confirmations_required"] = s.ConfirmationsRequired
	if s.ConfirmedAt != nil {
		response["confirmed_at"] = s.ConfirmedAt.UTC().Format(time.RFC3339)
	}
	copyPaymentOutcomeFields(response, s)
	if strings.TrimSpace(string(s.ProductSnapshot)) != "" {
		response["product"] = s.ProductSnapshot
	}
	return response
}

func v1PayoutResponse(r models.WithdrawalRequest) fiber.Map {
	var reviewedAt string
	if r.ReviewedAt != nil {
		reviewedAt = r.ReviewedAt.UTC().Format(time.RFC3339)
	}
	token := ""
	if r.Token != nil {
		token = *r.Token
	}
	resp := fiber.Map{
		"payout_id":       r.ID.String(),
		"wallet_id":       r.WalletID.String(),
		"chain":           r.Chain,
		"symbol":          r.Symbol,
		"token_address":   token,
		"to_address":      r.ToAddress,
		"amount_raw":      r.AmountRaw,
		"decimals":        r.Decimals,
		"note":            r.Note,
		"status":          r.Status,
		"tx_hash":         r.TxHash,
		"error":           transferStatusError(r.Error, r.Status, r.TxHash),
		"reviewed_at":     reviewedAt,
		"idempotency_key": r.IdempotencyKey,
		"correlation_id":  r.CorrelationID,
		"created_at":      r.CreatedAt.UTC().Format(time.RFC3339),
	}
	if r.BroadcastedAt != nil {
		resp["broadcasted_at"] = r.BroadcastedAt.UTC().Format(time.RFC3339)
	}
	if r.FinalizedAt != nil {
		resp["finalized_at"] = r.FinalizedAt.UTC().Format(time.RFC3339)
	}
	if r.DomainID != nil {
		resp["domain_id"] = r.DomainID.String()
	}
	return resp
}

type v1WalletItemType struct {
	WalletID  string            `json:"wallet_id"`
	UserID    string            `json:"user_id"`
	ProductID string            `json:"product_id"`
	Addresses map[string]string `json:"addresses"`
	CreatedAt string            `json:"created_at"`
}

func v1WalletItem(w models.Wallet) v1WalletItemType {
	addrs := make(map[string]string)
	if w.EthereumAddress != "" {
		addrs["ethereum"] = w.EthereumAddress
	}
	if w.BitcoinAddress != "" {
		addrs["bitcoin"] = w.BitcoinAddress
	}
	if w.BinanceAddress != "" {
		addrs["bnbchain"] = w.BinanceAddress
	}
	if w.AvalancheAddress != "" {
		addrs["avalanche"] = w.AvalancheAddress
	}
	if w.BaseAddress != "" {
		addrs["base"] = w.BaseAddress
	}
	if w.ArbitrumAddress != "" {
		addrs["arbitrum"] = w.ArbitrumAddress
	}
	if w.UnichainAddress != "" {
		addrs["unichain"] = w.UnichainAddress
	}
	if w.TronAddress != "" {
		addrs["tron"] = w.TronAddress
		addrs["tron_testnet"] = w.TronAddress
	}
	if w.SolanaAddress != "" {
		addrs["solana"] = w.SolanaAddress
	}
	if w.ChilizAddress != "" {
		addrs["chiliz"] = w.ChilizAddress
	}
	if w.ChilizSpicyAddress != "" {
		addrs["chiliz_spicy"] = w.ChilizSpicyAddress
	}
	return v1WalletItemType{
		WalletID:  w.ID.String(),
		UserID:    w.UserID,
		ProductID: v1WalletDisplayProductID(w.ProductID),
		Addresses: addrs,
		CreatedAt: w.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func v1WalletResponse(w *models.Wallet) fiber.Map {
	item := v1WalletItem(*w)
	return fiber.Map{
		"wallet_id":  item.WalletID,
		"user_id":    item.UserID,
		"product_id": item.ProductID,
		"addresses":  item.Addresses,
		"created_at": item.CreatedAt,
	}
}

func v1StaticAddressResponse(w *models.Wallet, chainID constants.ChainID, symbol string, label string) fiber.Map {
	scope := v1StaticAddressScope{
		ChainID:   chainID,
		Symbol:    strings.ToUpper(strings.TrimSpace(symbol)),
		ProductID: w.ProductID,
	}
	if parsed, ok := parseStaticWalletProductScope(w.ProductID); ok {
		scope.Token = parsed.Token
	}
	resp, err := v1StaticAddressResponseForScope(w, scope, label)
	if err != nil {
		return fiber.Map{
			"wallet_id": w.ID.String(),
			"user_id":   w.UserID,
			"chain":     constants.ChainName(chainID),
			"symbol":    strings.ToUpper(strings.TrimSpace(symbol)),
			"address":   "",
			"label":     strings.TrimSpace(label),
		}
	}
	return resp
}

func v1StaticAddressResponseForScope(w *models.Wallet, scope v1StaticAddressScope, label string) (fiber.Map, error) {
	if w == nil {
		return nil, fmt.Errorf("wallet is required")
	}
	address := strings.TrimSpace(repositories.WalletAddressForChainID(*w, scope.ChainID))
	if address == "" {
		return nil, fmt.Errorf("wallet address unavailable for chain_id")
	}
	resp := fiber.Map{
		"wallet_id": w.ID.String(),
		"user_id":   w.UserID,
		"chain":     constants.ChainName(scope.ChainID),
		"chain_id":  int64(scope.ChainID),
		"symbol":    strings.ToUpper(strings.TrimSpace(scope.Symbol)),
		"address":   address,
		"label":     strings.TrimSpace(label),
	}
	if scope.ProductID != "" {
		resp["product_id"] = scope.ProductID
	}
	if scope.Token != "" {
		resp["token"] = scope.Token
	}
	if !w.CreatedAt.IsZero() {
		resp["created_at"] = w.CreatedAt.UTC().Format(time.RFC3339)
	}
	return resp, nil
}

func v1AssetCatalog(registry *asset.Registry) []fiber.Map {
	if registry == nil {
		return []fiber.Map{}
	}
	definitions := registry.ListDefinitions()
	items := make([]fiber.Map, 0, len(definitions))
	for _, def := range definitions {
		deployments := make([]fiber.Map, 0, len(def.Deployments))
		for _, deployment := range def.Deployments {
			if !deployment.IsEnabled() {
				continue
			}
			deploymentAsset := asset.NewDeploymentAsset(def, deployment)
			deployments = append(deployments, fiber.Map{
				"symbol":         deploymentAsset.GetSymbol(),
				"name":           deploymentAsset.GetName(),
				"type":           asset.AssetTypeName(deploymentAsset.GetType()),
				"chain":          chainLabel(deploymentAsset.GetChainID()),
				"network":        constants.ChainName(deploymentAsset.GetChainID()),
				"chain_id":       int64(deploymentAsset.GetChainID()),
				"decimals":       deploymentAsset.GetDecimals(),
				"native":         deploymentAsset.IsNative(),
				"enabled":        deployment.IsEnabled(),
				"identifier":     deploymentAsset.GetIdentifier(),
				"token_address":  asset.TokenAddress(deploymentAsset),
				"mint_address":   asset.MintAddress(deploymentAsset),
				"logo_url":       registry.LogoURL(deploymentAsset.GetSymbol()),
				"chain_logo_url": asset.ChainLogoURL(deploymentAsset.GetChainID()),
			})
		}
		items = append(items, fiber.Map{
			"symbol":      strings.ToUpper(strings.TrimSpace(def.Symbol)),
			"name":        strings.TrimSpace(def.Name),
			"type":        asset.AssetTypeName(def.Type),
			"decimals":    def.Decimals,
			"logo_url":    registry.LogoURL(def.Symbol),
			"deployments": deployments,
		})
	}
	return items
}

func findAssetByChain(registry *asset.Registry, chainName string) asset.Asset {
	if registry == nil {
		return nil
	}
	chainLower := strings.ToLower(chainName)
	for _, a := range registry.ListAll() {
		name := strings.ToLower(chainLabel(a.GetChainID()))
		if strings.Contains(name, chainLower) || strings.Contains(chainLower, strings.ToLower(a.GetSymbol())) {
			return a
		}
	}
	return nil
}
