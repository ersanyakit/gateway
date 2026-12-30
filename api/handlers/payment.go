package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"core/asset"
	"core/blockchain"
	"core/constants"
	"core/models"
	"core/repositories"
	"core/services/pricing"
	"core/services/realtime"
	webhooksvc "core/services/webhook"
	x402svc "core/services/x402"
	"core/types"

	"github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	qrcode "github.com/skip2/go-qrcode"
	"gorm.io/gorm"
)

type PaymentHandlerDeps struct {
	WatchCheckout               func(models.PaymentSession, bool) func()
	CancelCheckoutWatch         func(models.PaymentSession)
	DomainRepo                  paymentDomainLookup
	WalletRepo                  paymentWalletRepository
	PaymentRepo                 paymentSessionRepository
	NetworkOperationalStateRepo paymentNetworkOperationalStateRepository
	WebhookDeliveryRepo         paymentWebhookDeliveryRepository
	MoneyEventOutboxRepo        paymentMoneyEventOutboxRepository
	ProductRepo                 paymentProductRepository
	IdempotencyRepo             paymentIdempotencyRepository
	AssetRegistry               *asset.Registry
	Blockchains                 *blockchain.ChainFactory
	PriceOracle                 pricing.PriceOracle
	Notifier                    *webhooksvc.Notifier
	PaymentHub                  *realtime.PaymentHub
	RequireSignature            bool
}

type paymentNetworkOperationalStateRepository interface {
	GetByChain(context.Context, constants.ChainID) (*models.NetworkOperationalState, error)
}

type paymentDomainLookup interface {
	v1DomainLookup
}

type paymentWalletRepository interface {
	Create(types.WalletParams) (*models.Wallet, error)
	EnsureAllAddresses(context.Context, uuid.UUID, *blockchain.ChainFactory) error
}

type paymentSessionRepository interface {
	RecordCheckoutOrigin(context.Context, uuid.UUID, string, string) (bool, error)
	DB() *gorm.DB
	Create(context.Context, *models.PaymentSession) error
	FindByID(context.Context, uuid.UUID) (*models.PaymentSession, error)
	FindByToken(context.Context, string) (*models.PaymentSession, error)
	SelectAsset(context.Context, string, constants.ChainID, string, *string, uint8, string, string, *models.PriceQuote) (*models.PaymentSession, error)
	ResetSelection(context.Context, string) (*models.PaymentSession, error)
	Cancel(context.Context, string) (*models.PaymentSession, bool, error)
	Expire(context.Context, string) (*models.PaymentSession, bool, error)
	MarkWebhookAttempt(context.Context, uuid.UUID, bool, error) error
}

type paymentIdempotencyRepository interface {
	RequestHash(any) (string, error)
	Begin(context.Context, uuid.UUID, uuid.UUID, string, string, time.Duration) (*models.IdempotencyKey, bool, error)
	Complete(context.Context, uuid.UUID, uuid.UUID, string) error
	Fail(context.Context, uuid.UUID, string) error
}

type paymentProductRepository interface {
	FindByID(context.Context, uuid.UUID) (*models.Product, error)
}

type paymentWebhookDeliveryRepository interface {
	EnqueuePayment(context.Context, models.Domain, models.PaymentSession) (*models.WebhookDelivery, bool, error)
	MarkAttempt(context.Context, uuid.UUID, uuid.UUID, bool, error) error
}

type paymentMoneyEventOutboxRepository interface {
	HasAggregateEvent(context.Context, string, string, string) (bool, error)
}

type paymentCreateMode int

const (
	paymentCreateModeLegacy paymentCreateMode = iota
	paymentCreateModeV1
)

type paymentCreateAssetSelection struct {
	chainID           constants.ChainID
	symbol            string
	token             *string
	decimals          uint8
	expectedAmountRaw string
	priceSource       string
	price             string
	quotedAt          time.Time
	quoteExpiresAt    time.Time
}

type checkoutResultBrand struct {
	Name        string
	Description string
	LogoURL     string
}

func lookupCheckoutProduct(ctx context.Context, deps PaymentHandlerDeps, productID string) (name, description, logoURL string) {
	if deps.ProductRepo == nil || productID == "" {
		return
	}
	id, err := uuid.Parse(productID)
	if err != nil {
		return
	}
	product, err := deps.ProductRepo.FindByID(ctx, id)
	if err != nil {
		return
	}
	return product.Name, product.Description, product.LogoURL
}

type CheckoutAssetOption struct {
	ChainID           int64
	ChainName         string
	ChainLogoURL      string
	GroupSymbol       string
	Symbol            string
	Name              string
	Token             string
	Decimals          uint8
	AmountRaw         string
	AmountDisplay     string
	Native            bool
	Available         bool
	QuoteAvailable    bool
	UnavailableReason string
	LogoURL           string
}

type CheckoutAssetGroup struct {
	Symbol         string
	Name           string
	AmountDisplay  string
	ChainCount     int
	URL            string
	LogoURL        string
	QuoteAvailable bool
}

const checkoutNetworkAvailabilityError = "Network availability could not be verified. Please try again shortly."

type paymentNetworkDepositAvailabilityResult struct {
	available bool
	reason    string
	err       error
}

func paymentNetworkDepositAvailability(ctx context.Context, repo paymentNetworkOperationalStateRepository, chainID constants.ChainID) (bool, string, error) {
	if repo == nil {
		return true, "", nil
	}
	state, err := repo.GetByChain(ctx, chainID)
	if err != nil {
		return false, checkoutNetworkAvailabilityError, err
	}
	if state == nil {
		return false, checkoutNetworkAvailabilityError, errors.New("network operational state is nil")
	}
	if !state.BlocksDeposits() {
		return true, "", nil
	}
	reason := strings.TrimSpace(state.Reason)
	if reason != "" {
		return false, reason, nil
	}
	switch state.Mode {
	case models.NetworkOperationalModeMaintenance:
		return false, "This network is temporarily under maintenance.", nil
	default:
		return false, "Deposits are temporarily disabled for this network.", nil
	}
}

func cachedPaymentNetworkDepositAvailability(ctx context.Context, repo paymentNetworkOperationalStateRepository, cache map[constants.ChainID]paymentNetworkDepositAvailabilityResult, chainID constants.ChainID) (bool, string, error) {
	if result, ok := cache[chainID]; ok {
		return result.available, result.reason, result.err
	}
	available, reason, err := paymentNetworkDepositAvailability(ctx, repo, chainID)
	cache[chainID] = paymentNetworkDepositAvailabilityResult{available: available, reason: reason, err: err}
	return available, reason, err
}

// HandlePaymentCreate creates a merchant payment checkout session.
// @Summary Create payment session
// @Description Creates a checkout session for a merchant order and returns a hosted checkout URL.
// @Tags Payments
// @Accept json
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param X-API-Secret header string true "API secret returned when the domain was created or rotated"
// @Param X-Gateway-Timestamp header string true "Unix timestamp used in HMAC signature"
// @Param X-Gateway-Signature header string true "HMAC-SHA256 over method + path/query + timestamp + raw body, optionally prefixed with sha256="
// @Param Idempotency-Key header string false "Idempotency key. If omitted, order_id is used within the domain scope."
// @Param payload body types.PaymentCreateParams true "Payment create payload"
// @Success 201 {object} types.PaymentCreateResponse
// @Failure 400 {object} types.ErrorResponse
// @Failure 401 {object} types.ErrorResponse
// @Failure 409 {object} types.ErrorResponse
// @Failure 500 {object} types.ErrorResponse
// @Failure 503 {object} types.ErrorResponse
// @Router /payments/create [post]
func HandlePaymentCreate(deps PaymentHandlerDeps) fiber.Handler {
	return handlePaymentCreate(deps, paymentCreateModeLegacy)
}

func handlePaymentCreate(deps PaymentHandlerDeps, mode paymentCreateMode) fiber.Handler {
	return func(c fiber.Ctx) error {
		var domain *models.Domain
		var err error
		if deps.RequireSignature {
			domain, err = v1ResolveSignedDomainForScope(c, deps.DomainRepo, models.DomainAPIScopePaymentCreate)
			if err != nil {
				return paymentCreateError(c, mode, fiber.StatusUnauthorized, err.Error())
			}
		}

		var params types.PaymentCreateParams
		if err := c.Bind().Body(&params); err != nil {
			return paymentCreateError(c, mode, fiber.StatusBadRequest, "Invalid JSON body")
		}
		params.Context = c.Context()
		if err := params.Validate(); err != nil {
			return paymentCreateError(c, mode, fiber.StatusBadRequest, err.Error())
		}

		if !deps.RequireSignature {
			domain, err = resolvePaymentDomain(c, deps.DomainRepo, params)
			if err != nil {
				return paymentCreateError(c, mode, fiber.StatusUnauthorized, err.Error())
			}
		}
		if params.ChainID != nil {
			chainID := constants.ChainID(*params.ChainID)
			if constants.IsSupportedChainID(chainID) {
				available, reason, availabilityErr := paymentNetworkDepositAvailability(params.Context, deps.NetworkOperationalStateRepo, chainID)
				if availabilityErr != nil {
					return paymentCreateError(c, mode, fiber.StatusServiceUnavailable, checkoutNetworkAvailabilityError)
				}
				if !available {
					return paymentCreateError(c, mode, fiber.StatusServiceUnavailable, reason)
				}
			}
		}

		idempotencyKey := paymentIdempotencyKey(c, params)
		if len(idempotencyKey) > v1CreateMetadataMaxLen {
			return paymentCreateError(c, mode, fiber.StatusBadRequest, "Idempotency-Key must be at most 180 bytes")
		}
		var idempotencyRecord *models.IdempotencyKey
		if deps.IdempotencyRepo != nil && idempotencyKey != "" {
			requestHash, err := deps.IdempotencyRepo.RequestHash(params)
			if err != nil {
				return paymentCreateError(c, mode, fiber.StatusInternalServerError, "idempotency check failed")
			}
			record, shouldCreate, err := deps.IdempotencyRepo.Begin(params.Context, domain.ID, domain.MerchantID, idempotencyKey, requestHash, 24*time.Hour)
			if err != nil {
				status, message := idempotencyCheckError(err)
				return paymentCreateError(c, mode, status, message)
			}
			idempotencyRecord = record
			if !shouldCreate {
				if record.ResponseBody != "" {
					c.Set("Content-Type", "application/json")
					return c.Status(fiber.StatusOK).SendString(record.ResponseBody)
				}
				if record.PaymentSessionID != nil {
					session, err := deps.PaymentRepo.FindByID(params.Context, *record.PaymentSessionID)
					if err == nil {
						checkoutURL := baseURL(c) + "/checkout/" + session.SessionToken
						return c.Status(fiber.StatusOK).JSON(paymentCreateResponseBody(mode, *session, checkoutURL, session.WalletID, time.Now()))
					}
				}
				return paymentCreateError(c, mode, fiber.StatusConflict, "idempotency key is still in progress")
			}
		}

		now := time.Now()
		expiresAt := now.Add(paymentSessionTTL())
		selection, err := preparePaymentCreateAssetSelection(params.Context, deps.AssetRegistry, deps.PriceOracle, params, expiresAt, now)
		if err != nil {
			failPaymentCreateIdempotency(params.Context, deps.IdempotencyRepo, idempotencyRecord, err)
			if errors.Is(err, errCheckoutPriceUnavailable) {
				return paymentCreateError(c, mode, fiber.StatusServiceUnavailable, errCheckoutPriceUnavailable.Error())
			}
			return paymentCreateError(c, mode, fiber.StatusBadRequest, err.Error())
		}

		productID := valueOrDefault(params.ProductID, *params.OrderID)
		userID := valueOrDefault(params.UserID, *params.OrderID)
		merchantID := domain.MerchantID.String()
		domainID := domain.ID.String()
		wallet, err := deps.WalletRepo.Create(types.WalletParams{
			Context:    params.Context,
			MerchantId: &merchantID,
			DomainId:   &domainID,
			ProductId:  &productID,
			UserId:     &userID,
		})
		if err != nil {
			failPaymentCreateIdempotency(params.Context, deps.IdempotencyRepo, idempotencyRecord, err)
			return paymentCreateError(c, mode, fiber.StatusInternalServerError, "wallet creation failed")
		}

		session := &models.PaymentSession{
			MerchantID:       domain.MerchantID,
			DomainID:         domain.ID,
			WalletID:         wallet.ID,
			OrderID:          *params.OrderID,
			ProductID:        productID,
			UserID:           userID,
			LinkType:         models.PaymentLinkTypeFixed,
			Amount:           *params.Amount,
			Currency:         *params.Currency,
			SuccessURL:       valueOrDefault(params.SuccessURL, ""),
			CancelURL:        valueOrDefault(params.CancelURL, ""),
			IdempotencyKey:   idempotencyKey,
			Status:           models.PaymentStatusPending,
			ExpiresAt:        &expiresAt,
			SettlementPolicy: paymentCreateSettlementPolicy(params),
		}
		if requiredMemo := normalizePaymentMemoForHandler(valueOrDefault(params.RequiredMemo, "")); requiredMemo != "" {
			session.RequiredMemo = valueOrDefault(params.RequiredMemo, "")
			session.RequiredMemoNormalized = requiredMemo
		}
		// Quote, session and replay response must commit together. A failed
		// selection must never leave a second payable checkout on retry.
		var response fiber.Map
		failure := "payment session create failed"
		complete := func(saved *models.PaymentSession, keys paymentIdempotencyRepository) error {
			session = saved
			checkoutURL := baseURL(c) + "/checkout/" + session.SessionToken
			response = paymentCreateResponseBody(mode, *session, checkoutURL, wallet.ID, now)
			if idempotencyRecord == nil {
				return nil
			}
			failure = "idempotency response encoding failed"
			body, err := json.Marshal(response)
			if err != nil {
				return err
			}
			failure = "idempotency completion failed"
			return keys.Complete(params.Context, idempotencyRecord.ID, session.ID, string(body))
		}
		err = persistCheckout(params.Context, deps.PaymentRepo, deps.IdempotencyRepo, session, *wallet, selection, complete)
		if err != nil {
			failPaymentCreateIdempotency(params.Context, deps.IdempotencyRepo, idempotencyRecord, err)
			log.Printf("payment creation failed stage=%q error_type=%T", failure, err)
			return paymentCreateError(c, mode, fiber.StatusInternalServerError, failure)
		}
		deps.PaymentHub.NotifyMerchant(session.MerchantID)
		return c.Status(fiber.StatusCreated).JSON(response)
	}
}

func failPaymentCreateIdempotency(ctx context.Context, repo paymentIdempotencyRepository, record *models.IdempotencyKey, cause error) {
	if repo == nil || record == nil || cause == nil {
		return
	}
	if err := repo.Fail(ctx, record.ID, cause.Error()); err != nil {
		log.Printf("payment idempotency fail record_id=%s error=%v", record.ID, err)
	}
}

func idempotencyCheckError(err error) (int, string) {
	if errors.Is(err, repositories.ErrIdempotencyConflict) {
		return fiber.StatusConflict, repositories.ErrIdempotencyConflict.Error()
	}
	return fiber.StatusInternalServerError, "idempotency check failed"
}

func paymentCreateError(c fiber.Ctx, mode paymentCreateMode, status int, msg string) error {
	if mode == paymentCreateModeV1 {
		return v1Err(c, status, msg)
	}
	return c.Status(status).JSON(fiber.Map{
		"success": false,
		"error":   msg,
	})
}

func preparePaymentCreateAssetSelection(ctx context.Context, registry *asset.Registry, oracle pricing.PriceOracle, params types.PaymentCreateParams, sessionExpiresAt time.Time, now time.Time) (*paymentCreateAssetSelection, error) {
	if params.ChainID == nil && params.Symbol == nil && params.Token == nil {
		return nil, nil
	}
	if registry == nil {
		return nil, errors.New("Selected asset is not available.")
	}
	if params.ChainID == nil || params.Symbol == nil || strings.TrimSpace(*params.Symbol) == "" {
		return nil, errors.New("chain_id and symbol are required when selecting an asset")
	}
	chainID := constants.ChainID(*params.ChainID)
	if !constants.IsSupportedChainID(chainID) {
		return nil, errors.New("unsupported chain_id")
	}
	token := ""
	if params.Token != nil {
		token = strings.TrimSpace(*params.Token)
	}
	assetInfo, err := findCheckoutAsset(registry, chainID, *params.Symbol, token)
	if err != nil {
		return nil, err
	}
	tempSession := models.PaymentSession{
		Amount:   valueOrDefault(params.Amount, ""),
		Currency: valueOrDefault(params.Currency, "USD"),
		LinkType: models.PaymentLinkTypeFixed,
	}
	if strings.TrimSpace(tempSession.Amount) == "0" && strings.TrimSpace(valueOrDefault(params.Currency, "")) == "" {
		tempSession.LinkType = models.PaymentLinkTypeDonation
	}
	amountRaw := ""
	quotePrice := ""
	quoteSource := ""
	if !models.IsDonationLinkType(tempSession.LinkType) {
		var err error
		amountRaw, quotePrice, quoteSource, err = checkoutExpectedQuote(ctx, oracle, tempSession, assetInfo)
		if err != nil {
			return nil, err
		}
	}
	var selectedToken *string
	if !assetInfo.IsNative() {
		identifier := assetInfo.GetIdentifier()
		selectedToken = &identifier
	}
	quoteExpiresAt := now.Add(15 * time.Minute)
	if !sessionExpiresAt.IsZero() && sessionExpiresAt.Before(quoteExpiresAt) {
		quoteExpiresAt = sessionExpiresAt
	}
	return &paymentCreateAssetSelection{
		chainID:           assetInfo.GetChainID(),
		symbol:            strings.ToUpper(strings.TrimSpace(assetInfo.GetSymbol())),
		token:             selectedToken,
		decimals:          assetInfo.GetDecimals(),
		expectedAmountRaw: amountRaw,
		priceSource:       quoteSource,
		price:             quotePrice,
		quotedAt:          now,
		quoteExpiresAt:    quoteExpiresAt,
	}, nil
}

// persistCheckout commits the session, any selected quote and the optional
// idempotent response together for all three checkout entry points.
func persistCheckout(ctx context.Context, payments paymentSessionRepository, keys paymentIdempotencyRepository,
	session *models.PaymentSession, wallet models.Wallet, selection *paymentCreateAssetSelection,
	complete func(*models.PaymentSession, paymentIdempotencyRepository) error) error {
	write := func(repo paymentSessionRepository, records paymentIdempotencyRepository) error {
		if err := repo.Create(ctx, session); err != nil {
			return err
		}
		saved := session
		if selection != nil {
			var err error
			saved, err = applyPaymentCreateAssetSelection(ctx, repo, session, wallet, selection)
			if err != nil {
				return fmt.Errorf("asset selection failed: %w", err)
			}
		}
		if complete != nil {
			return complete(saved, records)
		}
		return nil
	}
	if db := payments.DB(); db != nil {
		return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			return write(repositories.NewPaymentRepo(tx), repositories.NewIdempotencyRepo(tx))
		})
	}
	return write(payments, keys)
}

func applyPaymentCreateAssetSelection(ctx context.Context, repo paymentSessionRepository, session *models.PaymentSession, wallet models.Wallet, selection *paymentCreateAssetSelection) (*models.PaymentSession, error) {
	if repo == nil || session == nil || selection == nil {
		return session, errors.New("payment asset selection is not configured")
	}
	depositAddress := paymentDepositAddressForChain(wallet, selection.chainID)
	if depositAddress == "" {
		return session, errors.New("deposit address is not available for this network")
	}
	var quote *models.PriceQuote
	if !models.IsDonationLinkType(session.LinkType) {
		quote = &models.PriceQuote{
			ChainID:           selection.chainID,
			Token:             selection.token,
			Symbol:            selection.symbol,
			Decimals:          selection.decimals,
			FiatCurrency:      strings.ToUpper(strings.TrimSpace(session.Currency)),
			FiatAmount:        strings.TrimSpace(session.Amount),
			ExpectedAmountRaw: selection.expectedAmountRaw,
			PriceSource:       selection.priceSource,
			Price:             selection.price,
			QuotedAt:          selection.quotedAt,
			ExpiresAt:         selection.quoteExpiresAt,
			CreatedAt:         selection.quotedAt,
			UpdatedAt:         selection.quotedAt,
		}
		if quote.FiatCurrency == "" {
			quote.FiatCurrency = "USD"
		}
	}
	return repo.SelectAsset(ctx, session.SessionToken, selection.chainID, selection.symbol, selection.token, selection.decimals, selection.expectedAmountRaw, depositAddress, quote)
}

func paymentCreateResponseBody(mode paymentCreateMode, session models.PaymentSession, checkoutURL string, walletID uuid.UUID, now time.Time) fiber.Map {
	data := paymentCreateResponseData(session, checkoutURL, walletID, now)
	if mode == paymentCreateModeV1 {
		return fiber.Map{
			"result": "ok",
			"data":   data,
		}
	}
	response := fiber.Map{
		"success":        true,
		"payment_id":     session.ID,
		"session_token":  session.SessionToken,
		"checkout_url":   checkoutURL,
		"status":         data["status"],
		"expires_at":     data["expires_at"],
		"deposit_wallet": walletID,
		"link_type":      data["link_type"],
	}
	copySelectedPaymentFields(response, data)
	return response
}

func paymentCreateResponseData(session models.PaymentSession, checkoutURL string, walletID uuid.UUID, now time.Time) fiber.Map {
	var expiresAt string
	if !models.IsDonationLinkType(session.LinkType) && session.ExpiresAt != nil {
		expiresAt = session.ExpiresAt.UTC().Format(time.RFC3339)
	}
	data := fiber.Map{
		"payment_id":    session.ID.String(),
		"track_id":      session.SessionToken,
		"session_token": session.SessionToken,
		"checkout_url":  checkoutURL,
		"status":        paymentSessionResponseStatus(session, now),
		"expires_at":    expiresAt,
		"order_id":      session.OrderID,
		"link_type":     models.NormalizePaymentLinkType(session.LinkType),
		"amount":        session.Amount,
		"currency":      session.Currency,
		"wallet_id":     walletID.String(),
	}
	if session.SelectedChainID != nil {
		data["chain_id"] = int64(*session.SelectedChainID)
	}
	copySessionSelectedFields(data, session)
	return data
}

func copySelectedPaymentFields(dst fiber.Map, src fiber.Map) {
	for _, key := range []string{"chain_id", "symbol", "token", "decimals", "expected_amount_raw", "deposit_address"} {
		if value, ok := src[key]; ok {
			dst[key] = value
		}
	}
}

func copySessionSelectedFields(dst fiber.Map, session models.PaymentSession) {
	if session.SelectedSymbol == "" && session.ExpectedAmountRaw == "" && session.DepositAddress == "" {
		return
	}
	if session.SelectedSymbol != "" {
		dst["symbol"] = session.SelectedSymbol
	}
	if session.SelectedToken != nil {
		dst["token"] = *session.SelectedToken
	}
	if session.SelectedDecimals != 0 {
		dst["decimals"] = session.SelectedDecimals
	}
	if session.ExpectedAmountRaw != "" {
		dst["expected_amount_raw"] = session.ExpectedAmountRaw
	}
	if session.DepositAddress != "" {
		dst["deposit_address"] = session.DepositAddress
	}
}

func paymentSessionResponseStatus(session models.PaymentSession, now time.Time) string {
	if models.IsDonationLinkType(session.LinkType) && session.Status == models.PaymentStatusExpired {
		if session.SelectedChainID != nil && strings.TrimSpace(session.SelectedSymbol) != "" && strings.TrimSpace(session.DepositAddress) != "" {
			return models.PaymentStatusAwaitingPayment
		}
		return models.PaymentStatusPending
	}
	if paymentStatusTerminal(session.Status) && !paymentSessionAggregatePartial(session) {
		return session.Status
	}
	if !now.IsZero() && checkoutDeadlinePassed(session, now) {
		return models.PaymentStatusExpired
	}
	return session.Status
}

func paymentSessionTerminal(session models.PaymentSession) bool {
	if models.IsDonationLinkType(session.LinkType) && session.Status == models.PaymentStatusExpired {
		return false
	}
	if paymentSessionAggregatePartial(session) {
		return false
	}
	return paymentStatusTerminal(session.Status)
}

func paymentSessionAggregatePartial(session models.PaymentSession) bool {
	return session.Status == models.PaymentStatusPartialPaid && session.PaymentOutcome == models.PaymentOutcomePartialAggregating
}

func paymentCreateSettlementPolicy(params types.PaymentCreateParams) string {
	if params.SettlementPolicy != nil && strings.EqualFold(strings.TrimSpace(*params.SettlementPolicy), models.PaymentSettlementPolicyAggregate) {
		return models.PaymentSettlementPolicyAggregate
	}
	return models.PaymentSettlementPolicySingle
}

func normalizePaymentMemoForHandler(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func paymentStatusTerminal(status string) bool {
	switch status {
	case models.PaymentStatusPaid,
		models.PaymentStatusCanceled,
		models.PaymentStatusExpired,
		models.PaymentStatusFailed,
		models.PaymentStatusUnderpaid,
		models.PaymentStatusOverpaid,
		models.PaymentStatusPartialPaid:
		return true
	default:
		return false
	}
}

const (
	checkoutStateActive      = "active"
	checkoutStatePending     = "pending"
	checkoutStateConfirming  = "confirming"
	checkoutStatePaid        = "paid"
	checkoutStateExpired     = "expired"
	checkoutStateCanceled    = "canceled"
	checkoutStateFailed      = "failed"
	checkoutStateUnderpaid   = "underpaid"
	checkoutStateOverpaid    = "overpaid"
	checkoutStatePartialPaid = "partial_paid"
)

type checkoutPaymentState struct {
	Status      string
	Mode        string
	TitleKey    string
	BodyKey     string
	Paid        bool
	Payable     bool
	Terminal    bool
	PaymentID   string
	TxHash      string
	SuccessPath string
	ResultPath  string
	CancelPath  string
}

func checkoutPayerState(session models.PaymentSession, now time.Time) checkoutPaymentState {
	state := checkoutPaymentState{
		PaymentID:   uuidString(session.ID),
		TxHash:      valueOrDefault(session.TxHash, ""),
		SuccessPath: "/checkout/" + session.SessionToken + "/return/success",
		ResultPath:  "/checkout/" + session.SessionToken + "/pay",
		CancelPath:  "/checkout/" + session.SessionToken + "/cancel",
	}
	if session.AwaitingCheckoutConfirmations(now) {
		state.Status = checkoutStateConfirming
		state.Mode = "confirming"
		state.TitleKey = "confirming"
		state.BodyKey = "confirmingBody"
		return state
	}
	status := paymentSessionResponseStatus(session, now)
	switch status {
	case models.PaymentStatusPaid:
		state.Status = checkoutStatePaid
		state.Mode = "paid"
		state.Paid = true
		state.Terminal = true
		state.TitleKey = "paid"
		state.BodyKey = "received"
	case models.PaymentStatusExpired:
		state.Status = checkoutStateExpired
		state.Mode = "expired"
		state.Terminal = true
		state.TitleKey = "expired"
		state.BodyKey = "expiredBody"
	case models.PaymentStatusCanceled:
		state.Status = checkoutStateCanceled
		state.Mode = "canceled"
		state.Terminal = true
		state.TitleKey = "canceled"
		state.BodyKey = "cancelBody"
	case models.PaymentStatusFailed:
		state.Status = checkoutStateFailed
		state.Mode = "failed"
		state.Terminal = true
		state.TitleKey = "failed"
		state.BodyKey = "failedBody"
	case models.PaymentStatusUnderpaid:
		state.Status = checkoutStateUnderpaid
		state.Mode = "underpaid"
		state.Terminal = true
		state.TitleKey = "underpaid"
		state.BodyKey = "underpaidBody"
	case models.PaymentStatusOverpaid:
		state.Status = checkoutStateOverpaid
		state.Mode = "overpaid"
		state.Terminal = true
		state.TitleKey = "overpaid"
		state.BodyKey = "overpaidBody"
	case models.PaymentStatusPartialPaid:
		state.Status = checkoutStatePartialPaid
		state.Mode = "partial_paid"
		state.TitleKey = "partialReceived"
		if session.PaymentOutcome == models.PaymentOutcomePartialAggregating {
			state.Payable = true
			state.BodyKey = "sendRemaining"
		} else {
			state.Terminal = true
			state.BodyKey = "partialBody"
		}
	case models.PaymentStatusAwaitingPayment:
		if strings.TrimSpace(state.TxHash) != "" || session.ConfirmedAt != nil {
			state.Status = checkoutStateConfirming
			state.Mode = "confirming"
			state.Payable = true
			state.TitleKey = "confirming"
			state.BodyKey = "confirmingBody"
			return state
		}
		state.Status = checkoutStateActive
		state.Mode = "detecting"
		state.Payable = true
		state.TitleKey = "waiting"
		if models.IsDonationLinkType(session.LinkType) {
			state.BodyKey = "chooseAmount"
		} else {
			state.BodyKey = "sendAmount"
		}
	default:
		state.Status = checkoutStatePending
		state.Mode = "detecting"
		state.TitleKey = "waitingAsset"
		state.BodyKey = "chooseAssetNetwork"
	}
	return state
}

// A pay tab may outlive the instructions it displays. Bind each lookup to
// those instructions without taking a wallet address from the browser.
// Confirmation progress and partial payments leave the selection unchanged.
func checkoutSelection(session models.PaymentSession) string {
	if session.SelectedChainID == nil || session.SelectedSymbol == "" || session.DepositAddress == "" {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%s\x00%s\x00%s\x00%s", session.ID, *session.SelectedChainID,
		valueOrDefault(session.SelectedToken, ""), session.SelectedSymbol, session.DepositAddress, session.ExpectedAmountRaw)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func notifyCheckoutSelection(deps PaymentHandlerDeps, previous models.PaymentSession, current *models.PaymentSession) {
	selection := checkoutSelection(previous)
	if selection != "" && selection != checkoutSelection(*current) {
		if deps.CancelCheckoutWatch != nil {
			deps.CancelCheckoutWatch(previous)
		}
		deps.PaymentHub.Broadcast(current.SessionToken, CheckoutUpdate(current))
	}
	deps.PaymentHub.NotifyMerchant(current.MerchantID)
}

func checkoutStatusPayload(session models.PaymentSession, now time.Time) fiber.Map {
	state := checkoutPayerState(session, now)
	payload := fiber.Map{
		"success":      true,
		"status":       state.Status,
		"paid":         state.Paid,
		"payment_id":   state.PaymentID,
		"success_path": state.SuccessPath,
		"cancel_path":  state.CancelPath,
		"payable":      state.Payable,
		"terminal":     state.Terminal,
	}
	if state.TxHash != "" {
		payload["tx_hash"] = state.TxHash
	}
	if state.Terminal && !state.Paid {
		payload["result_path"] = state.ResultPath
	}
	if state.Status == checkoutStatePartialPaid && state.Payable && positiveTokenAmountRaw(session.ShortfallAmountRaw) {
		payload["amount_display"] = formatPaymentAmount(session.ShortfallAmountRaw, session.SelectedDecimals, session.SelectedSymbol)
		payload["payment_uri"] = paymentURI(session)
	}
	copyPaymentOutcomeFields(payload, session)
	return payload
}

func copyPaymentOutcomeFields(dst fiber.Map, session models.PaymentSession) {
	if session.PaymentOutcome != "" {
		dst["payment_outcome"] = session.PaymentOutcome
	}
	if session.PaymentOutcomeReason != "" {
		dst["payment_outcome_reason"] = session.PaymentOutcomeReason
	}
	if session.MatchedAmountRaw != "" {
		dst["matched_amount_raw"] = session.MatchedAmountRaw
	}
	if session.ShortfallAmountRaw != "" {
		dst["shortfall_amount_raw"] = session.ShortfallAmountRaw
	}
	if session.ExcessAmountRaw != "" {
		dst["excess_amount_raw"] = session.ExcessAmountRaw
	}
}

func checkoutRealtimeEvent(session models.PaymentSession, now time.Time) realtime.PaymentEvent {
	state := checkoutPayerState(session, now)
	event := realtime.PaymentEvent{
		Event:       "payment.updated",
		Selection:   checkoutSelection(session),
		UpdatedAt:   now.UnixMilli(),
		Status:      state.Status,
		Paid:        state.Paid,
		PaymentID:   state.PaymentID,
		TxHash:      state.TxHash,
		SuccessPath: state.SuccessPath,
		CancelPath:  state.CancelPath,
		Payable:     state.Payable,
		Terminal:    state.Terminal,
	}
	if state.Terminal && !state.Paid {
		event.ResultPath = state.ResultPath
	}
	return event
}

// CheckoutUpdate uses the same payer state for an asynchronous settlement as
// the initial socket snapshot and the status endpoint.
func CheckoutUpdate(session *models.PaymentSession) realtime.PaymentEvent {
	if session == nil {
		return realtime.PaymentEvent{}
	}
	return checkoutRealtimeEvent(*session, time.Now())
}

// HandleCheckout renders the asset selection page for a checkout session.
// @Summary Show checkout
// @Description Renders the hosted checkout page where the payer selects a network and asset.
// @Tags Payments
// @Produce html
// @Param token path string true "Payment session token"
// @Success 200 {string} string "HTML checkout page"
// @Failure 404 {string} string "HTML error page"
// @Failure 410 {string} string "HTML error page"
// @Router /checkout/{token} [get]
func HandleCheckout(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		recordCheckoutOrigin(c, deps, session)
		lang := checkoutLanguage(c)
		checkoutState := checkoutPayerState(*session, time.Now())
		// The picker reloads this route when its timer ends. Persist a computed
		// expiry before showing the result so the panel sees the same state.
		if checkoutState.Status == checkoutStateExpired && !paymentSessionTerminal(*session) {
			return expireAndRenderCheckout(c, deps, session, lang)
		}
		if checkoutState.Terminal {
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutState, deps, session)
		}
		effectiveStatus := paymentSessionResponseStatus(*session, time.Now())
		if effectiveStatus == models.PaymentStatusPaid || session.AwaitingCheckoutConfirmations(time.Now()) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if effectiveStatus == models.PaymentStatusAwaitingPayment || paymentSessionAggregatePartial(*session) {
			if session.SelectedChainID != nil {
				available, reason, availabilityErr := paymentNetworkDepositAvailability(c.Context(), deps.NetworkOperationalStateRepo, *session.SelectedChainID)
				if availabilityErr != nil {
					return renderPaymentError(c, fiber.StatusServiceUnavailable, checkoutNetworkAvailabilityError)
				}
				if !available {
					return renderPaymentError(c, fiber.StatusServiceUnavailable, reason)
				}
			}
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		selectedSymbol := strings.ToUpper(strings.TrimSpace(c.Query("asset")))
		session = ensureCheckoutPickerWalletAddresses(c.Context(), deps, session)
		options := checkoutAssetOptions(c.Context(), deps, *session, "")
		productName, productDesc, productLogo := lookupCheckoutProduct(c.Context(), deps, session.ProductID)
		return c.Render("gateway/checkout", fiber.Map{
			"Session":            session,
			"Locale":             CheckoutMenu(lang, "/checkout/"+session.SessionToken, selectedSymbol),
			"AssetGroups":        checkoutAssetGroups(c.Context(), deps, *session),
			"SelectedSymbol":     selectedSymbol,
			"Assets":             options,
			"IsDonation":         models.IsDonationLinkType(session.LinkType),
			"ExpiresAtUnix":      checkoutExpiresAtUnix(session),
			"Error":              "",
			"ProductName":        productName,
			"ProductDescription": productDesc,
			"ProductLogoURL":     productLogo,
			"CheckoutURL":        checkoutLocalizedURL(session.SessionToken, "", lang, ""),
			"SelectURL":          checkoutLocalizedURL(session.SessionToken, "/select", lang, ""),
		})
	}
}

func checkoutMutationPostRequired(c fiber.Ctx) error {
	c.Set("Allow", fiber.MethodPost)
	return c.Status(fiber.StatusMethodNotAllowed).SendString("method not allowed")
}

// HandleCheckoutSelectAsset selects the chain and asset for a checkout session.
// @Summary Select checkout asset
// @Description Stores the selected network and asset, computes the raw expected amount, and redirects to the payment page.
// @Tags Payments
// @Accept mpfd
// @Produce html
// @Param token path string true "Payment session token"
// @Param chain_id formData integer true "Chain ID"
// @Param symbol formData string true "Asset symbol"
// @Param token formData string false "Token contract address or asset identifier"
// @Success 303 {string} string "Redirect to payment page"
// @Failure 400 {string} string "HTML checkout page with validation error"
// @Failure 404 {string} string "HTML error page"
// @Failure 410 {string} string "HTML error page"
// @Failure 503 {string} string "Price or network temporarily unavailable"
// @Router /checkout/{token}/select [post]
func HandleCheckoutSelectAsset(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if c.Method() != fiber.MethodPost {
			return checkoutMutationPostRequired(c)
		}
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		recordCheckoutOrigin(c, deps, session)
		lang := checkoutLanguage(c)
		if session.AwaitingCheckoutConfirmations(time.Now()) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if paymentSessionTerminal(*session) {
			if session.Status == models.PaymentStatusPaid {
				return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/return/success", lang, ""))
			}
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutPayerState(*session, time.Now()), deps, session)
		}
		if paymentSessionAggregatePartial(*session) {
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutPayerState(*session, time.Now()), deps, session)
		}
		if isSessionExpired(session) {
			return expireAndRenderCheckout(c, deps, session, lang)
		}

		chainID, err := strconv.ParseInt(c.FormValue("chain_id"), 10, 64)
		if err != nil {
			return renderCheckoutWithError(c, deps, session, checkoutText(lang, "invalidNetwork"))
		}
		symbol := strings.ToUpper(strings.TrimSpace(c.FormValue("symbol")))
		token := strings.TrimSpace(c.FormValue("token"))

		assetInfo, err := findCheckoutAsset(deps.AssetRegistry, constants.ChainID(chainID), symbol, token)
		if err != nil {
			return renderCheckoutWithError(c, deps, session, checkoutText(lang, "badAsset"))
		}
		if !checkoutAssetAllowedForSession(*session, assetInfo) {
			return renderCheckoutWithError(c, deps, session, checkoutText(lang, "unsupportedX402"))
		}
		available, reason, availabilityErr := paymentNetworkDepositAvailability(c.Context(), deps.NetworkOperationalStateRepo, assetInfo.GetChainID())
		if availabilityErr != nil {
			return renderCheckoutWithErrorStatus(c, deps, session, fiber.StatusServiceUnavailable, checkoutNetworkAvailabilityError)
		}
		if !available {
			return renderCheckoutWithErrorStatus(c, deps, session, fiber.StatusServiceUnavailable, reason)
		}

		if paymentDepositAddressForChain(session.Wallet, assetInfo.GetChainID()) == "" {
			session = ensureCheckoutWalletAddresses(c.Context(), deps, session)
		}

		depositAddress := paymentDepositAddressForChain(session.Wallet, assetInfo.GetChainID())
		if depositAddress == "" {
			return renderCheckoutWithError(c, deps, session, checkoutText(lang, "addressError"))
		}

		var selectedToken *string
		if !assetInfo.IsNative() {
			identifier := assetInfo.GetIdentifier()
			selectedToken = &identifier
		}

		amountRaw := ""
		var quote *models.PriceQuote
		if !models.IsDonationLinkType(session.LinkType) {
			var quotePrice, quoteSource string
			amountRaw, quotePrice, quoteSource, err = checkoutExpectedQuote(c.Context(), deps.PriceOracle, *session, assetInfo)
			if errors.Is(err, errCheckoutPriceUnavailable) {
				return renderCheckoutWithErrorStatus(c, deps, session, fiber.StatusServiceUnavailable, checkoutPriceUnavailableMessage(lang))
			}
			if err != nil {
				return renderCheckoutWithError(c, deps, session, checkoutText(lang, "priceError"))
			}
			quotedAt := time.Now()
			quoteExpiresAt := quotedAt.Add(15 * time.Minute)
			if session.ExpiresAt != nil && session.ExpiresAt.Before(quoteExpiresAt) {
				quoteExpiresAt = *session.ExpiresAt
			}
			quote = &models.PriceQuote{
				ChainID:           assetInfo.GetChainID(),
				Token:             selectedToken,
				Symbol:            assetInfo.GetSymbol(),
				Decimals:          assetInfo.GetDecimals(),
				FiatCurrency:      strings.ToUpper(strings.TrimSpace(session.Currency)),
				FiatAmount:        strings.TrimSpace(session.Amount),
				ExpectedAmountRaw: amountRaw,
				PriceSource:       quoteSource,
				Price:             quotePrice,
				QuotedAt:          quotedAt,
				ExpiresAt:         quoteExpiresAt,
				CreatedAt:         quotedAt,
				UpdatedAt:         quotedAt,
			}
			if quote.FiatCurrency == "" {
				quote.FiatCurrency = "USD"
			}
		}
		previous := *session
		updatedSession, err := deps.PaymentRepo.SelectAsset(
			c.Context(),
			session.SessionToken,
			assetInfo.GetChainID(),
			assetInfo.GetSymbol(),
			selectedToken,
			assetInfo.GetDecimals(),
			amountRaw,
			depositAddress,
			quote,
		)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// A transfer or expiry can win the conditional update after quoting.
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if err != nil {
			return renderCheckoutWithError(c, deps, session, checkoutText(lang, "badAsset"))
		}
		notifyCheckoutSelection(deps, previous, updatedSession)

		return c.Redirect().To(checkoutLocalizedURL(updatedSession.SessionToken, "/pay", lang, ""))
	}
}

// HandleCheckoutChangeAsset clears the selected asset so the payer can choose again.
// @Summary Change checkout asset
// @Description Resets a pending or awaiting payment session back to asset selection.
// @Tags Payments
// @Produce html
// @Param token path string true "Payment session token"
// @Success 303 {string} string "Redirect to checkout page"
// @Failure 404 {string} string "HTML error page"
// @Failure 410 {string} string "HTML error page"
// @Router /checkout/{token}/change [post]
func HandleCheckoutChangeAsset(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if c.Method() != fiber.MethodPost {
			return checkoutMutationPostRequired(c)
		}
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		recordCheckoutOrigin(c, deps, session)
		lang := checkoutLanguage(c)
		if selection := c.FormValue("selection"); selection != "" && selection != checkoutSelection(*session) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if session.AwaitingCheckoutConfirmations(time.Now()) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if paymentSessionTerminal(*session) {
			if session.Status == models.PaymentStatusPaid {
				return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/return/success", lang, ""))
			}
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutPayerState(*session, time.Now()), deps, session)
		}
		if paymentSessionAggregatePartial(*session) {
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutPayerState(*session, time.Now()), deps, session)
		}
		if isSessionExpired(session) {
			return expireAndRenderCheckout(c, deps, session, lang)
		}
		previous := *session
		updatedSession, err := deps.PaymentRepo.ResetSelection(c.Context(), session.SessionToken)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if err != nil {
			return renderPaymentError(c, fiber.StatusInternalServerError, checkoutText(lang, "badAsset"))
		}
		notifyCheckoutSelection(deps, previous, updatedSession)
		return c.Redirect().To(checkoutLocalizedURL(updatedSession.SessionToken, "", lang, ""))
	}
}

// HandleCheckoutPay renders the payment instruction page.
// @Summary Show payment instructions
// @Description Renders the QR code, payment address, selected chain, asset, and amount for a checkout session.
// @Tags Payments
// @Produce html
// @Param token path string true "Payment session token"
// @Success 200 {string} string "HTML payment page"
// @Failure 404 {string} string "HTML error page"
// @Failure 410 {string} string "HTML error page"
// @Router /checkout/{token}/pay [get]
func HandleCheckoutPay(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		recordCheckoutOrigin(c, deps, session)
		lang := checkoutLanguage(c)
		if isSessionExpired(session) && !paymentSessionTerminal(*session) {
			return expireAndRenderCheckout(c, deps, session, lang)
		}
		if session.Status == models.PaymentStatusPaid {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/return/success", lang, ""))
		}
		checkoutState := checkoutPayerState(*session, time.Now())
		if checkoutState.Terminal {
			return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutState, deps, session)
		}
		if checkoutState.Payable && session.SelectedChainID != nil {
			available, reason, availabilityErr := paymentNetworkDepositAvailability(c.Context(), deps.NetworkOperationalStateRepo, *session.SelectedChainID)
			if availabilityErr != nil {
				return renderPaymentError(c, fiber.StatusServiceUnavailable, checkoutNetworkAvailabilityError)
			}
			if !available {
				return renderPaymentError(c, fiber.StatusServiceUnavailable, reason)
			}
		}
		if session.Status == models.PaymentStatusPending {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "", lang, ""))
		}

		if session.SelectedChainID == nil || session.SelectedSymbol == "" || session.DepositAddress == "" {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "", lang, ""))
		}
		amountDisplay := formatPaymentAmount(checkoutAmountDue(*session), session.SelectedDecimals, session.SelectedSymbol)
		if models.IsDonationLinkType(session.LinkType) {
			amountDisplay = strings.ToUpper(strings.TrimSpace(session.SelectedSymbol))
			if session.MatchedAmountRaw != "" {
				amountDisplay = formatPaymentAmount(session.MatchedAmountRaw, session.SelectedDecimals, session.SelectedSymbol)
			}
		}
		selection := checkoutSelection(*session)
		qrURL := "/checkout/" + session.SessionToken + "/qr.svg?selection=" + selection
		productName, productDesc, productLogo := lookupCheckoutProduct(c.Context(), deps, session.ProductID)
		selectedLogoURL := ""
		if deps.AssetRegistry != nil {
			selectedLogoURL = deps.AssetRegistry.LogoURL(session.SelectedSymbol)
		}
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		return c.Render("gateway/pay", fiber.Map{
			"Session":              session,
			"CheckoutSelection":    selection,
			"Locale":               CheckoutMenu(lang, "/checkout/"+session.SessionToken+"/pay", ""),
			"QRCodeURL":            qrURL,
			"PaymentURI":           paymentURI(*session),
			"ChainName":            checkoutChainName(*session.SelectedChainID),
			"ChainLogoURL":         asset.ChainLogoURL(*session.SelectedChainID),
			"AmountDisplay":        amountDisplay,
			"AggregatePartial":     paymentSessionAggregatePartial(*session),
			"IsDonation":           models.IsDonationLinkType(session.LinkType),
			"ExpiresAtUnix":        checkoutExpiresAtUnix(session),
			"ProductName":          productName,
			"ProductDescription":   productDesc,
			"ProductLogoURL":       productLogo,
			"SelectedAssetLogoURL": selectedLogoURL,
			"CheckoutState":        checkoutState,
			"StatusMode":           checkoutState.Mode,
			"StatusTitle":          checkoutText(lang, checkoutState.TitleKey),
			"StatusBody":           checkoutText(lang, checkoutState.BodyKey),
			"CheckoutURL":          checkoutLocalizedURL(session.SessionToken, "", lang, ""),
			"ChangeAssetURL":       checkoutLocalizedURL(session.SessionToken, "/change", lang, ""),
			"CancelURL":            checkoutLocalizedURL(session.SessionToken, "/cancel", lang, ""),
		})
	}
}

// HandleCheckoutSocket streams live checkout status updates over WebSocket.
// @Summary Subscribe checkout status
// @Description Opens a WebSocket connection that emits payment status changes for the checkout session.
// @Tags Payments
// @Param token path string true "Payment session token"
// @Router /checkout/{token}/ws [get]
func HandleCheckoutSocket(deps PaymentHandlerDeps) fiber.Handler {
	upgrader := websocket.FastHTTPUpgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
	}
	return func(c fiber.Ctx) error {
		if deps.PaymentHub == nil {
			return c.SendStatus(fiber.StatusServiceUnavailable)
		}
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return c.SendStatus(fiber.StatusNotFound)
		}
		if isSessionExpired(session) && !paymentSessionTerminal(*session) {
			if err := markPaymentCanceledOrExpired(c.Context(), deps, session, models.PaymentStatusExpired); err != nil {
				return c.SendStatus(fiber.StatusInternalServerError)
			}
			if session.Status == models.PaymentStatusExpired {
				return c.SendStatus(fiber.StatusGone)
			}
		}
		initial := checkoutRealtimeEvent(*session, time.Now())
		selection := c.Query("selection")
		if selection != "" && selection != initial.Selection {
			return c.SendStatus(fiber.StatusConflict)
		}
		// An unbound status subscriber does not own an address watch.
		watch := selection != "" && !initial.Terminal && deps.WatchCheckout != nil
		return upgrader.Upgrade(c.RequestCtx(), func(conn *websocket.Conn) {
			if watch {
				release := deps.WatchCheckout(*session, false)
				defer release()
			}
			deps.PaymentHub.Subscribe(session.SessionToken, conn, initial)
		})
	}
}

// HandleCheckoutQRCode returns the QR code PNG for a checkout session.
// @Summary Get checkout QR code
// @Description Returns a PNG QR code containing the payment URI or deposit address.
// @Tags Payments
// @Produce png
// @Param token path string true "Payment session token"
// @Success 200 {file} binary "PNG QR code"
// @Failure 404 {string} string "Not found"
// @Failure 500 {string} string "QR generation failed"
// @Router /checkout/{token}/qr.png [get]
func HandleCheckoutQRCode(deps PaymentHandlerDeps) fiber.Handler {
	return handleCheckoutQRCode(deps, func(c fiber.Ctx, payload string) error {
		png, err := qrcode.Encode(payload, qrcode.Medium, 300)
		if err != nil {
			return c.SendStatus(fiber.StatusInternalServerError)
		}
		c.Set("Content-Type", "image/png")
		return c.Send(png)
	})
}

// HandleCheckoutQRCodeSVG returns the branded QR code shown on the payment page.
// @Summary Get checkout QR code as SVG
// @Description Returns a vector QR code containing the payment URI or deposit address, with an empty centre for the asset logo.
// @Tags Payments
// @Produce image/svg+xml
// @Param token path string true "Payment session token"
// @Success 200 {file} binary "SVG QR code"
// @Failure 404 {string} string "Not found"
// @Failure 500 {string} string "QR generation failed"
// @Router /checkout/{token}/qr.svg [get]
func HandleCheckoutQRCodeSVG(deps PaymentHandlerDeps) fiber.Handler {
	return handleCheckoutQRCode(deps, func(c fiber.Ctx, payload string) error {
		svg, err := checkoutQRCodeSVG(payload)
		if err != nil {
			return c.SendStatus(fiber.StatusInternalServerError)
		}
		c.Set("Content-Type", "image/svg+xml")
		return c.SendString(svg)
	})
}

func handleCheckoutQRCode(deps PaymentHandlerDeps, send func(fiber.Ctx, string) error) fiber.Handler {
	return func(c fiber.Ctx) error {
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return c.SendStatus(fiber.StatusNotFound)
		}
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		if selection := c.Query("selection"); selection != "" && (selection != checkoutSelection(*session) || paymentSessionTerminal(*session) || isSessionExpired(session)) {
			return c.SendStatus(fiber.StatusConflict)
		}
		if session.AwaitingCheckoutConfirmations(time.Now()) {
			return c.SendStatus(fiber.StatusConflict)
		}
		if !paymentSessionTerminal(*session) && session.SelectedChainID != nil {
			available, reason, availabilityErr := paymentNetworkDepositAvailability(c.Context(), deps.NetworkOperationalStateRepo, *session.SelectedChainID)
			if availabilityErr != nil {
				return c.Status(fiber.StatusServiceUnavailable).SendString(checkoutNetworkAvailabilityError)
			}
			if !available {
				return c.Status(fiber.StatusServiceUnavailable).SendString(reason)
			}
		}
		payload := paymentURI(*session)
		if payload == "" {
			payload = session.DepositAddress
		}
		return send(c, payload)
	}
}

// HandleCheckoutStatus returns the current checkout payment status.
// @Summary Get checkout status
// @Description Returns whether the checkout session is paid and the next hosted checkout paths.
// @Tags Payments
// @Produce json
// @Param token path string true "Payment session token"
// @Success 200 {object} types.PaymentStatusResponse
// @Failure 404 {object} types.ErrorResponse
// @Router /checkout/{token}/status.json [get]
func HandleCheckoutStatus(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return c.Status(fiber.StatusNotFound).JSON(fiber.Map{"success": false})
		}
		if isSessionExpired(session) && !paymentSessionTerminal(*session) {
			if err := markPaymentCanceledOrExpired(c.Context(), deps, session, models.PaymentStatusExpired); err != nil {
				return c.Status(fiber.StatusInternalServerError).JSON(fiber.Map{
					"success": false,
					"message": "could not expire checkout session",
				})
			}
		}
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		if selection := c.Query("selection"); selection != "" && !paymentSessionTerminal(*session) {
			if selection != checkoutSelection(*session) {
				return c.Status(fiber.StatusConflict).JSON(fiber.Map{"success": false, "selection_changed": true})
			}
			// A disconnected pay page requests one check. Unbound API reads
			// (even with a watch header) cannot start a watcher.
			if c.Get("X-Checkout-Watch") == "1" && deps.WatchCheckout != nil {
				deps.WatchCheckout(*session, true)
			}
		}
		return c.JSON(checkoutStatusPayload(*session, time.Now()))
	}
}

// HandleCheckoutCancelResult lets the payer revisit an existing cancellation.
// This read path never calls Cancel, sends a webhook or follows a merchant URL.
func HandleCheckoutCancelResult(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil || session == nil || session.Status != models.PaymentStatusCanceled {
			return checkoutMutationPostRequired(c)
		}
		return renderCanceledCheckout(c, deps, session, checkoutLanguage(c))
	}
}

func renderCanceledCheckout(c fiber.Ctx, deps PaymentHandlerDeps, session *models.PaymentSession, lang string) error {
	title, message := checkoutText(lang, "cancelTitle"), checkoutText(lang, "cancelBody")
	return c.Render("gateway/payment_result", checkoutPaymentResultViewData(c, lang, deps.AssetRegistry, checkoutResultBrandForSession(c.Context(), deps, session), session, title, message, session.Status, "canceled"))
}

// HandleCheckoutCancel cancels a checkout session.
// @Summary Cancel checkout
// @Description Cancels the hosted checkout session, sends a payment_failed webhook when applicable, and redirects to the merchant cancel URL.
// @Tags Payments
// @Produce html
// @Param token path string true "Payment session token"
// @Success 200 {string} string "Rendered canceled result page"
// @Success 303 {string} string "Redirect to merchant cancel URL"
// @Failure 404 {string} string "HTML error page"
// @Router /checkout/{token}/cancel [post]
func HandleCheckoutCancel(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		if c.Method() != fiber.MethodPost {
			return checkoutMutationPostRequired(c)
		}
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		recordCheckoutOrigin(c, deps, session)
		lang := checkoutLanguage(c)
		if selection := c.FormValue("selection"); selection != "" && selection != checkoutSelection(*session) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if session.AwaitingCheckoutConfirmations(time.Now()) {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if !paymentSessionTerminal(*session) && !isSessionExpired(session) {
			if paymentSessionAggregatePartial(*session) {
				return renderCheckoutStateResultWithDeps(c, fiber.StatusOK, checkoutPayerState(*session, time.Now()), deps, session)
			}
			var changed bool
			session, changed, err = deps.PaymentRepo.Cancel(c.Context(), session.SessionToken)
			if err != nil {
				return renderPaymentError(c, fiber.StatusInternalServerError, checkoutText(lang, "cancelError"))
			}
			if changed {
				notifyPaymentCancellation(c.Context(), deps, session)
			}
		}
		// The deadline can also pass while Cancel is waiting for the row lock.
		if isSessionExpired(session) && !paymentSessionTerminal(*session) {
			if err := markPaymentCanceledOrExpired(c.Context(), deps, session, models.PaymentStatusExpired); err != nil {
				return renderPaymentError(c, fiber.StatusInternalServerError, checkoutText(lang, "failedBody"))
			}
		}
		// A concurrent settlement or expiry wins over a stale cancel page.
		if session.Status != models.PaymentStatusCanceled {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if session.CancelURL != "" && types.ValidCheckoutReturnURL(session.CancelURL) {
			return c.Redirect().To(session.CancelURL)
		}
		return renderCanceledCheckout(c, deps, session, lang)
	}
}

// HandleCheckoutSuccessReturn redirects successful checkout sessions back to the merchant.
// @Summary Return after successful payment
// @Description Redirects a paid checkout session to the merchant success URL or renders the built-in success page.
// @Tags Payments
// @Produce html
// @Param token path string true "Payment session token"
// @Success 302 {string} string "Redirect to merchant success URL or rendered result page"
// @Failure 404 {string} string "HTML error page"
// @Router /checkout/{token}/return/success [get]
func HandleCheckoutSuccessReturn(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		session, err := deps.PaymentRepo.FindByToken(c.Context(), c.Params("token"))
		if err != nil {
			return renderPaymentError(c, fiber.StatusNotFound, checkoutText(checkoutLanguage(c), "sessionMissing"))
		}
		lang := checkoutLanguage(c)
		if session.Status != models.PaymentStatusPaid {
			return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
		}
		if session.SuccessURL != "" && types.ValidCheckoutReturnURL(session.SuccessURL) {
			return c.Redirect().To(session.SuccessURL)
		}
		title, message := checkoutText(lang, "successTitle"), checkoutText(lang, "received")
		return c.Render("gateway/payment_result", checkoutPaymentResultViewData(c, lang, deps.AssetRegistry, checkoutResultBrandForSession(c.Context(), deps, session), session, title, message, session.Status, "success"))
	}
}

func resolvePaymentDomain(c fiber.Ctx, repo paymentDomainLookup, params types.PaymentCreateParams) (*models.Domain, error) {
	apiKey := strings.TrimSpace(c.Get("X-API-Key"))
	if apiKey == "" {
		auth := strings.TrimSpace(c.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			apiKey = strings.TrimSpace(auth[7:])
		}
	}
	if apiKey != "" {
		return lookupPaymentDomain(repo, types.DomainParams{Context: params.Context, APIKey: &apiKey})
	}
	return nil, errors.New("X-API-Key header or Authorization: Bearer <key> is required")
}

func paymentIdempotencyKey(c fiber.Ctx, params types.PaymentCreateParams) string {
	key := strings.TrimSpace(c.Get("Idempotency-Key"))
	if key != "" {
		return key
	}
	if params.OrderID == nil {
		return ""
	}
	return "order:" + strings.TrimSpace(*params.OrderID)
}

func ensureCheckoutWalletAddresses(ctx context.Context, deps PaymentHandlerDeps, session *models.PaymentSession) *models.PaymentSession {
	if session == nil || deps.WalletRepo == nil || deps.PaymentRepo == nil || deps.Blockchains == nil {
		return session
	}
	if err := deps.WalletRepo.EnsureAllAddresses(ctx, session.WalletID, deps.Blockchains); err != nil {
		return session
	}
	refreshed, err := deps.PaymentRepo.FindByToken(ctx, session.SessionToken)
	if err != nil {
		return session
	}
	return refreshed
}

func ensureCheckoutPickerWalletAddresses(ctx context.Context, deps PaymentHandlerDeps, session *models.PaymentSession) *models.PaymentSession {
	if session == nil || deps.AssetRegistry == nil {
		return session
	}
	for _, assetInfo := range deps.AssetRegistry.ListAll() {
		if !checkoutAssetAllowedForSession(*session, assetInfo) {
			continue
		}
		if paymentDepositAddressForChain(session.Wallet, assetInfo.GetChainID()) == "" {
			return ensureCheckoutWalletAddresses(ctx, deps, session)
		}
	}
	return session
}

func checkoutAssetGroups(ctx context.Context, deps PaymentHandlerDeps, session models.PaymentSession) []CheckoutAssetGroup {
	if deps.AssetRegistry == nil {
		return nil
	}
	assets := deps.AssetRegistry.ListAll()
	bySymbol := make(map[string]CheckoutAssetGroup)
	seenChains := make(map[string]map[constants.ChainID]struct{})
	availabilityByChain := make(map[constants.ChainID]paymentNetworkDepositAvailabilityResult)
	for _, assetInfo := range assets {
		if !checkoutAssetAllowedForSession(session, assetInfo) {
			continue
		}
		if paymentDepositAddressForChain(session.Wallet, assetInfo.GetChainID()) == "" {
			continue
		}
		available, _, err := cachedPaymentNetworkDepositAvailability(ctx, deps.NetworkOperationalStateRepo, availabilityByChain, assetInfo.GetChainID())
		if err != nil || !available {
			continue
		}
		symbol := canonicalSymbol(deps.AssetRegistry, assetInfo.GetSymbol())
		group, ok := bySymbol[symbol]
		if !ok {
			group = CheckoutAssetGroup{
				Symbol:        symbol,
				Name:          checkoutGroupName(symbol),
				AmountDisplay: "",
				URL:           "/checkout/" + session.SessionToken + "?asset=" + url.QueryEscape(symbol),
				LogoURL:       deps.AssetRegistry.LogoURL(symbol),
			}
			seenChains[symbol] = make(map[constants.ChainID]struct{})
		}
		seenChains[symbol][assetInfo.GetChainID()] = struct{}{}
		group.ChainCount = len(seenChains[symbol])
		bySymbol[symbol] = group
	}
	groups := make([]CheckoutAssetGroup, 0, len(bySymbol))
	for _, group := range bySymbol {
		groups = append(groups, group)
	}
	sort.Slice(groups, func(i, j int) bool {
		return groups[i].Symbol < groups[j].Symbol
	})
	return groups
}

func checkoutAssetOptions(ctx context.Context, deps PaymentHandlerDeps, session models.PaymentSession, selectedSymbol string) []CheckoutAssetOption {
	if deps.AssetRegistry == nil {
		return nil
	}
	selectedSymbol = canonicalSymbol(deps.AssetRegistry, selectedSymbol)
	assets := deps.AssetRegistry.ListAll()
	options := make([]CheckoutAssetOption, 0, len(assets))
	availabilityByChain := make(map[constants.ChainID]paymentNetworkDepositAvailabilityResult)
	for _, assetInfo := range assets {
		if !checkoutAssetAllowedForSession(session, assetInfo) {
			continue
		}
		groupSymbol := canonicalSymbol(deps.AssetRegistry, assetInfo.GetSymbol())
		if selectedSymbol != "" && !strings.EqualFold(groupSymbol, selectedSymbol) {
			continue
		}
		addressAvailable := paymentDepositAddressForChain(session.Wallet, assetInfo.GetChainID()) != ""
		networkAvailable, networkUnavailableReason, availabilityErr := cachedPaymentNetworkDepositAvailability(ctx, deps.NetworkOperationalStateRepo, availabilityByChain, assetInfo.GetChainID())
		unavailableReason := ""
		if availabilityErr != nil {
			unavailableReason = checkoutNetworkAvailabilityError
		} else if !networkAvailable {
			unavailableReason = networkUnavailableReason
		} else if !addressAvailable {
			unavailableReason = "address"
		}
		token := ""
		if !assetInfo.IsNative() {
			token = assetInfo.GetIdentifier()
		}
		options = append(options, CheckoutAssetOption{
			ChainID:           int64(assetInfo.GetChainID()),
			ChainName:         checkoutChainName(assetInfo.GetChainID()),
			ChainLogoURL:      asset.ChainLogoURL(assetInfo.GetChainID()),
			GroupSymbol:       groupSymbol,
			Symbol:            assetInfo.GetSymbol(),
			Name:              assetInfo.GetName(),
			Token:             token,
			Decimals:          assetInfo.GetDecimals(),
			AmountRaw:         "",
			AmountDisplay:     "",
			Native:            assetInfo.IsNative(),
			Available:         addressAvailable && networkAvailable && availabilityErr == nil,
			QuoteAvailable:    false,
			UnavailableReason: unavailableReason,
			LogoURL:           deps.AssetRegistry.LogoURL(assetInfo.GetSymbol()),
		})
	}
	sort.Slice(options, func(i, j int) bool {
		if options[i].ChainName == options[j].ChainName {
			return options[i].Token < options[j].Token
		}
		return options[i].ChainName < options[j].ChainName
	})
	return options
}

// checkoutAssetAllowedForSession keeps the hosted picker and the selection
// mutation on the same x402 exact compatibility boundary. Normal checkout
// sessions retain the complete asset catalog. x402 sessions require a token
// contract/mint on a network supported by the exact EVM or SVM mechanisms;
// native assets cannot be represented by the current session-driven seller
// payment requirement.
func checkoutAssetAllowedForSession(session models.PaymentSession, assetInfo asset.Asset) bool {
	if !session.X402Enabled {
		return true
	}
	if assetInfo == nil || assetInfo.IsNative() || strings.TrimSpace(assetInfo.GetIdentifier()) == "" {
		return false
	}
	if assetInfo.GetChainType() != asset.ChainEVM && assetInfo.GetChainType() != asset.ChainSolana {
		return false
	}
	_, supported := x402svc.CheckoutNetworkForChain(assetInfo.GetChainID())
	return supported
}

func findCheckoutAsset(registry *asset.Registry, chainID constants.ChainID, symbol string, token string) (asset.Asset, error) {
	if registry == nil {
		return nil, errors.New("Selected asset is not available.")
	}
	if token != "" {
		if assetInfo, ok := registry.Get(chainID, token); ok && strings.EqualFold(assetInfo.GetSymbol(), symbol) {
			return assetInfo, nil
		}
		return nil, errors.New("Selected asset is not available.")
	}
	if assetInfo, ok := registry.GetNative(chainID); ok && strings.EqualFold(assetInfo.GetSymbol(), symbol) {
		return assetInfo, nil
	}
	return nil, errors.New("Selected asset is not available.")
}

// checkoutCanonicalSymbol is the registry-unaware fallback used only in contexts without a Registry.
// Prefer registry.CanonicalSymbol() wherever deps.AssetRegistry is available.
func checkoutCanonicalSymbol(symbol string) string {
	switch strings.ToUpper(strings.TrimSpace(symbol)) {
	case "WBTC":
		return "BTC"
	case "WETH":
		return "ETH"
	case "WCHZ":
		return "CHZ"
	case "WBNB":
		return "BNB"
	default:
		return strings.ToUpper(strings.TrimSpace(symbol))
	}
}

// canonicalSymbol resolves via the registry when available, falling back to the static map.
func canonicalSymbol(registry interface{ CanonicalSymbol(string) string }, symbol string) string {
	if registry != nil {
		return registry.CanonicalSymbol(symbol)
	}
	return checkoutCanonicalSymbol(symbol)
}

func checkoutGroupName(symbol string) string {
	switch checkoutCanonicalSymbol(symbol) {
	case "BTC":
		return "Bitcoin"
	case "ETH":
		return "Ether"
	case "CHZ":
		return "Chiliz"
	default:
		return checkoutCanonicalSymbol(symbol)
	}
}

func checkoutExpectedAmountRaw(ctx context.Context, oracle pricing.PriceOracle, session models.PaymentSession, assetInfo asset.Asset) (string, error) {
	amountRaw, _, _, err := checkoutExpectedQuote(ctx, oracle, session, assetInfo)
	return amountRaw, err
}

var errCheckoutPriceUnavailable = errors.New("We couldn't get a price for this asset. Please try again later.")

func checkoutPriceUnavailableMessage(lang string) string {
	return checkoutText(lang, "priceError")
}

func checkoutExpectedQuote(ctx context.Context, oracle pricing.PriceOracle, session models.PaymentSession, assetInfo asset.Asset) (string, string, string, error) {
	amount := strings.TrimSpace(session.Amount)
	currency := strings.ToUpper(strings.TrimSpace(session.Currency))
	symbol := strings.ToUpper(strings.TrimSpace(assetInfo.GetSymbol()))
	if currency == "" {
		currency = "USD"
	}
	if strings.EqualFold(currency, symbol) || strings.EqualFold(currency, checkoutCanonicalSymbol(symbol)) {
		raw, err := types.DecimalToRaw(amount, assetInfo.GetDecimals())
		return raw, "1", "fixed", err
	}
	if oracle == nil {
		return "", "", "", errCheckoutPriceUnavailable
	}
	fiatAmount, ok := new(big.Rat).SetString(amount)
	if !ok || fiatAmount.Sign() <= 0 {
		return "", "", "", errors.New("invalid payment amount")
	}
	price, err := oracle.Price(ctx, symbol, currency)
	if err != nil || price == nil || price.Sign() <= 0 {
		// Transport errors can contain a provider URL and request parameters.
		// Keep them out of both public responses and stored retry records.
		log.Printf("checkout price unavailable symbol=%q currency=%q error_type=%T", symbol, currency, err)
		return "", "", "", errCheckoutPriceUnavailable
	}
	tokenAmount := new(big.Rat).Quo(fiatAmount, price)
	raw, err := ratToRawCeil(tokenAmount, assetInfo.GetDecimals())
	if err != nil {
		return "", "", "", err
	}
	return raw, formatRatDecimal(price, 18), "price_oracle", nil
}

func ratToRawCeil(value *big.Rat, decimals uint8) (string, error) {
	if value == nil || value.Sign() <= 0 {
		return "", errors.New("amount must be greater than zero")
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	scaled := new(big.Rat).Mul(value, new(big.Rat).SetInt(scale))
	numerator := new(big.Int).Set(scaled.Num())
	denominator := scaled.Denom()
	raw := new(big.Int).Quo(numerator, denominator)
	if new(big.Int).Rem(numerator, denominator).Sign() > 0 {
		raw.Add(raw, big.NewInt(1))
	}
	if raw.Sign() <= 0 {
		return "", errors.New("amount must be greater than zero")
	}
	return raw.String(), nil
}

func formatRatDecimal(value *big.Rat, precision int) string {
	if value == nil {
		return ""
	}
	if precision < 0 {
		precision = 18
	}
	formatted := value.FloatString(precision)
	formatted = strings.TrimRight(formatted, "0")
	formatted = strings.TrimRight(formatted, ".")
	if formatted == "" {
		return "0"
	}
	return formatted
}

func formatPaymentAmount(raw string, decimals uint8, symbol string) string {
	return formatRawDecimal(raw, decimals) + " " + strings.ToUpper(strings.TrimSpace(symbol))
}

func checkoutChainName(chainID constants.ChainID) string {
	if chainID == constants.TRONTestnet {
		return "tron-nile"
	}
	return constants.ChainName(chainID)
}

func formatRawDecimal(raw string, decimals uint8) string {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "0"
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return raw
		}
	}
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return "0"
	}
	if decimals == 0 {
		return value
	}
	precision := int(decimals)
	var whole string
	var fraction string
	if len(value) <= precision {
		whole = "0"
		fraction = strings.Repeat("0", precision-len(value)) + value
	} else {
		split := len(value) - precision
		whole = value[:split]
		fraction = value[split:]
	}
	fraction = strings.TrimRight(fraction, "0")
	if fraction == "" {
		return whole
	}
	return whole + "." + fraction
}

func paymentDepositAddressForChain(wallet models.Wallet, chainID constants.ChainID) string {
	address := walletAddressForChain(wallet, chainID)
	if address == "" {
		return ""
	}
	switch chainID {
	case constants.Solana:
		if strings.HasPrefix(strings.ToLower(address), "0x") {
			return ""
		}
	case constants.Bitcoin:
		if strings.HasPrefix(strings.ToLower(address), "0x") {
			return ""
		}
	case constants.TRON, constants.TRONTestnet:
		if strings.HasPrefix(strings.ToLower(address), "0x") {
			return ""
		}
	default:
		if !strings.HasPrefix(strings.ToLower(address), "0x") {
			return ""
		}
	}
	return address
}

func renderCheckoutWithError(c fiber.Ctx, deps PaymentHandlerDeps, session *models.PaymentSession, message string) error {
	return renderCheckoutWithErrorStatus(c, deps, session, fiber.StatusBadRequest, message)
}

func renderCheckoutWithErrorStatus(c fiber.Ctx, deps PaymentHandlerDeps, session *models.PaymentSession, status int, message string) error {
	session = ensureCheckoutPickerWalletAddresses(c.Context(), deps, session)
	lang := checkoutLanguage(c)
	selectedSymbol := strings.ToUpper(strings.TrimSpace(c.FormValue("symbol")))
	productName, productDesc, productLogo := lookupCheckoutProduct(c.Context(), deps, session.ProductID)
	return c.Status(status).Render("gateway/checkout", fiber.Map{
		"Session":            session,
		"Locale":             CheckoutMenu(lang, "/checkout/"+session.SessionToken, selectedSymbol),
		"AssetGroups":        checkoutAssetGroups(c.Context(), deps, *session),
		"SelectedSymbol":     selectedSymbol,
		"Assets":             checkoutAssetOptions(c.Context(), deps, *session, selectedSymbol),
		"IsDonation":         models.IsDonationLinkType(session.LinkType),
		"ExpiresAtUnix":      checkoutExpiresAtUnix(session),
		"Error":              localizedNetworkReason(lang, message),
		"ProductName":        productName,
		"ProductDescription": productDesc,
		"ProductLogoURL":     productLogo,
		"CheckoutURL":        checkoutLocalizedURL(session.SessionToken, "", lang, ""),
		"SelectURL":          checkoutLocalizedURL(session.SessionToken, "/select", lang, ""),
	})
}

func localizedNetworkReason(lang, reason string) string {
	switch reason {
	case checkoutNetworkAvailabilityError:
		return checkoutText(lang, "networkUnavailable")
	case "This network is temporarily under maintenance.":
		return checkoutText(lang, "networkMaintenance")
	case "Deposits are temporarily disabled for this network.":
		return checkoutText(lang, "networkDisabled")
	default:
		return reason // operator-supplied maintenance note
	}
}

func renderPaymentError(c fiber.Ctx, status int, message string) error {
	lang := checkoutLanguage(c)
	return c.Status(status).Render("gateway/payment_result", checkoutPaymentResultViewData(c, lang, nil, checkoutResultBrand{}, nil, checkoutText(lang, "paymentUnavailable"), localizedNetworkReason(lang, message), "error", "error"))
}

func renderCheckoutStateResultWithDeps(c fiber.Ctx, status int, state checkoutPaymentState, deps PaymentHandlerDeps, sessions ...*models.PaymentSession) error {
	var session *models.PaymentSession
	if len(sessions) > 0 {
		session = sessions[0]
	}
	return renderCheckoutStateResultWithBrand(c, status, state, deps.AssetRegistry, checkoutResultBrandForSession(c.Context(), deps, session), session)
}

func renderCheckoutStateResultWithBrand(c fiber.Ctx, status int, state checkoutPaymentState, registry *asset.Registry, brand checkoutResultBrand, session *models.PaymentSession) error {
	lang := checkoutLanguage(c)
	title, body := checkoutText(lang, state.TitleKey), checkoutText(lang, state.BodyKey)
	resultKind := "error"
	if state.Status == checkoutStateCanceled {
		resultKind = "canceled"
	}
	if state.Paid {
		resultKind = "success"
	}
	return c.Status(status).Render("gateway/payment_result", checkoutPaymentResultViewData(c, lang, registry, brand, session, title, body, state.Status, resultKind))
}

func checkoutPaymentResultViewData(c fiber.Ctx, lang string, registry *asset.Registry, brand checkoutResultBrand, session *models.PaymentSession, title string, message string, status string, resultKind string) fiber.Map {
	// A language change must never replay a cancellation or create a second
	// payment-link session. Only link to read-only checkout routes.
	path := ""
	if c.Method() == fiber.MethodGet && strings.HasPrefix(c.Path(), "/checkout/") {
		path = c.Path()
	} else if session != nil {
		path = "/checkout/" + session.SessionToken + "/pay"
	}
	data := fiber.Map{
		"Locale":      CheckoutMenu(lang, path, ""),
		"Title":       title,
		"Message":     message,
		"Status":      status,
		"StatusLabel": checkoutResultStatusLabel(status, resultKind, lang),
		"ResultKind":  resultKind,
	}
	if session == nil {
		data["CheckoutURL"] = "/"
		return data
	}
	if brand.Name != "" {
		data["ProductName"] = brand.Name
	}
	data["ProductDescription"] = brand.Description
	if brand.LogoURL != "" {
		data["ProductLogoURL"] = brand.LogoURL
	}
	data["Session"] = session
	data["CheckoutURL"] = checkoutLocalizedURL(session.SessionToken, "", lang, "")
	data["ReceiptRefs"] = checkoutReceiptRefs(session, lang)
	data["OrderID"] = strings.TrimSpace(session.OrderID)
	data["Amount"] = strings.TrimSpace(session.Amount)
	data["Currency"] = strings.TrimSpace(session.Currency)
	data["AmountDisplay"] = checkoutResultAmountDisplay(session)
	data["IsDonation"] = models.IsDonationLinkType(session.LinkType)
	if selected := strings.TrimSpace(session.SelectedSymbol); selected != "" {
		selected = strings.ToUpper(selected)
		data["SelectedSymbol"] = selected
		data["SelectedAssetLogoURL"] = checkoutResultAssetLogoURL(registry, selected)
	}
	if session.SelectedChainID != nil {
		data["ChainName"] = chainLabel(*session.SelectedChainID)
		data["ChainLogoURL"] = asset.ChainLogoURL(*session.SelectedChainID)
	}
	return data
}

func checkoutResultStatusLabel(status, resultKind, lang string) string {
	key := map[string]string{
		models.PaymentStatusPaid: "completed", models.PaymentStatusCanceled: "canceled",
		models.PaymentStatusExpired: "expired", models.PaymentStatusFailed: "failed",
		models.PaymentStatusUnderpaid: "underpaid", models.PaymentStatusOverpaid: "overpaid",
		models.PaymentStatusPartialPaid: "partial",
	}[strings.TrimSpace(status)]
	if key == "" {
		switch resultKind {
		case "success":
			key = "completed"
		case "canceled":
			key = "canceled"
		default:
			key = "actionRequired"
		}
	}
	return checkoutText(lang, key)
}

func checkoutResultBrandForSession(ctx context.Context, deps PaymentHandlerDeps, session *models.PaymentSession) checkoutResultBrand {
	if session == nil {
		return checkoutResultBrand{}
	}
	name, description, logoURL := lookupCheckoutProduct(ctx, deps, session.ProductID)
	return checkoutResultBrand{
		Name:        strings.TrimSpace(name),
		Description: strings.TrimSpace(description),
		LogoURL:     strings.TrimSpace(logoURL),
	}
}

func checkoutResultAmountDisplay(session *models.PaymentSession) string {
	if session == nil {
		return ""
	}
	switch session.Status {
	case models.PaymentStatusPaid,
		models.PaymentStatusExpired,
		models.PaymentStatusUnderpaid,
		models.PaymentStatusOverpaid,
		models.PaymentStatusPartialPaid:
		if positiveTokenAmountRaw(session.MatchedAmountRaw) && strings.TrimSpace(session.SelectedSymbol) != "" {
			return formatPaymentAmount(session.MatchedAmountRaw, session.SelectedDecimals, session.SelectedSymbol)
		}
	}
	// Expected amounts describe the checkout request, not money that was
	// received. They are safe to present as paid only after the session itself
	// reached the paid state. Failed, canceled, expired, and exception outcomes
	// without a matched amount must not claim that the requested amount was paid.
	if session.Status != models.PaymentStatusPaid {
		return ""
	}
	if positiveTokenAmountRaw(session.ExpectedAmountRaw) && strings.TrimSpace(session.SelectedSymbol) != "" {
		return formatPaymentAmount(session.ExpectedAmountRaw, session.SelectedDecimals, session.SelectedSymbol)
	}
	amount := strings.TrimSpace(session.Amount)
	if amount == "" {
		return ""
	}
	currency := strings.ToUpper(strings.TrimSpace(session.Currency))
	if currency == "" {
		return amount
	}
	return amount + " " + currency
}

func checkoutResultAssetLogoURL(registry *asset.Registry, symbol string) string {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return ""
	}
	if registry != nil {
		if logoURL := strings.TrimSpace(registry.LogoURL(symbol)); logoURL != "" {
			return logoURL
		}
	}
	return asset.CoinLogoURLFromSlug(symbol)
}

func checkoutReceiptRefs(session *models.PaymentSession, lang string) []fiber.Map {
	if session == nil {
		return nil
	}
	refs := []fiber.Map{
		{"ID": "receiptPaymentID", "Label": checkoutText(lang, "paymentID"), "Value": session.ID.String()},
		{"ID": "receiptSessionToken", "Label": checkoutText(lang, "trackID"), "Value": strings.TrimSpace(session.SessionToken)},
	}
	if orderID := strings.TrimSpace(session.OrderID); orderID != "" {
		refs = append(refs, fiber.Map{"ID": "receiptOrderID", "Label": checkoutText(lang, "orderID"), "Value": orderID})
	}
	if session.TxHash != nil {
		if txHash := strings.TrimSpace(*session.TxHash); txHash != "" {
			refs = append(refs, fiber.Map{"ID": "receiptTxHash", "Label": checkoutText(lang, "transaction"), "Value": txHash})
		}
	}
	return refs
}

func expireAndRenderCheckout(c fiber.Ctx, deps PaymentHandlerDeps, session *models.PaymentSession, lang string) error {
	if err := markPaymentCanceledOrExpired(c.Context(), deps, session, models.PaymentStatusExpired); err != nil {
		return renderPaymentError(c, fiber.StatusInternalServerError, checkoutText(lang, "failedBody"))
	}
	// A verified transfer may have won the race with the expiry row lock.
	if session.AwaitingCheckoutConfirmations(time.Now()) {
		return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/pay", lang, ""))
	}
	if session.Status == models.PaymentStatusPaid && c.Method() == fiber.MethodPost {
		return c.Redirect().To(checkoutLocalizedURL(session.SessionToken, "/return/success", lang, ""))
	}
	statusCode := fiber.StatusOK
	if session.Status == models.PaymentStatusExpired {
		statusCode = fiber.StatusGone
	}
	return renderCheckoutStateResultWithDeps(c, statusCode, checkoutPayerState(*session, time.Now()), deps, session)
}

func markPaymentCanceledOrExpired(ctx context.Context, deps PaymentHandlerDeps, session *models.PaymentSession, status string) error {
	if session == nil || paymentSessionTerminal(*session) {
		return nil
	}
	if deps.PaymentRepo == nil {
		err := errors.New("payment repository is not configured")
		log.Printf("checkout status update payment_id=%s error=%v", session.ID, err)
		return err
	}
	if status == models.PaymentStatusExpired {
		updatedSession, changed, err := deps.PaymentRepo.Expire(ctx, session.SessionToken)
		if err != nil {
			log.Printf("checkout expiration payment_id=%s error=%v", session.ID, err)
			return err
		}
		if updatedSession != nil {
			*session = *updatedSession
		}
		if changed {
			if deps.CancelCheckoutWatch != nil {
				deps.CancelCheckoutWatch(*session)
			}
			deps.PaymentHub.Broadcast(session.SessionToken, CheckoutUpdate(session))
			deps.PaymentHub.NotifyMerchant(session.MerchantID)
			deliverPaymentWebhook(ctx, deps, session)
		}
		return nil
	}
	_, _, err := deps.PaymentRepo.Cancel(ctx, session.SessionToken)
	return err
}

func deliverPaymentWebhook(ctx context.Context, deps PaymentHandlerDeps, session *models.PaymentSession) {
	if session == nil || session.WebhookEvent == "" || session.WebhookSentAt != nil {
		return
	}
	if deps.MoneyEventOutboxRepo != nil {
		ownedByOutbox, err := deps.MoneyEventOutboxRepo.HasAggregateEvent(ctx, "payment", session.ID.String(), session.WebhookEvent)
		if err != nil {
			log.Printf("payment canonical outbox lookup payment_id=%s error=%v", session.ID, err)
			return
		}
		if ownedByOutbox {
			return
		}
	}
	deliveryCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if deps.WebhookDeliveryRepo != nil {
		if _, _, err := deps.WebhookDeliveryRepo.EnqueuePayment(deliveryCtx, session.Domain, *session); err != nil {
			log.Printf("payment webhook enqueue payment_id=%s error=%v", session.ID, err)
			if deps.PaymentRepo != nil {
				if markErr := deps.PaymentRepo.MarkWebhookAttempt(ctx, session.ID, false, err); markErr != nil {
					log.Printf("payment webhook attempt update payment_id=%s error=%v", session.ID, markErr)
				}
			}
		}
	}
}

func checkoutAmountDue(session models.PaymentSession) string {
	if paymentSessionAggregatePartial(session) {
		return session.ShortfallAmountRaw
	}
	return session.ExpectedAmountRaw
}

func paymentURI(session models.PaymentSession) string {
	if session.DepositAddress == "" || session.SelectedChainID == nil {
		return ""
	}
	if session.SelectedToken != nil && *session.SelectedToken != "" {
		return session.DepositAddress
	}
	amount := checkoutAmountDue(session)
	if models.IsDonationLinkType(session.LinkType) || strings.TrimSpace(amount) == "" {
		switch *session.SelectedChainID {
		case constants.Bitcoin:
			return "bitcoin:" + session.DepositAddress
		case constants.Solana:
			return "solana:" + session.DepositAddress
		case constants.TRON, constants.TRONTestnet:
			return session.DepositAddress
		default:
			return fmt.Sprintf("ethereum:%s@%d", session.DepositAddress, *session.SelectedChainID)
		}
	}
	switch *session.SelectedChainID {
	case constants.Bitcoin:
		return "bitcoin:" + session.DepositAddress + "?amount=" + url.QueryEscape(formatRawDecimal(amount, session.SelectedDecimals))
	case constants.Solana:
		return "solana:" + session.DepositAddress + "?amount=" + url.QueryEscape(formatRawDecimal(amount, session.SelectedDecimals))
	case constants.TRON, constants.TRONTestnet:
		return session.DepositAddress
	default:
		return fmt.Sprintf("ethereum:%s@%d?value=%s", session.DepositAddress, *session.SelectedChainID, amount)
	}
}

func isSessionExpired(session *models.PaymentSession) bool {
	return session != nil && checkoutDeadlinePassed(*session, time.Now())
}

func checkoutDeadlinePassed(session models.PaymentSession, now time.Time) bool {
	return !models.IsDonationLinkType(session.LinkType) && session.ExpiresAt != nil &&
		now.After(*session.ExpiresAt) && !session.AwaitingCheckoutConfirmations(now)
}

func checkoutExpiresAtUnix(session *models.PaymentSession) int64 {
	if session == nil || models.IsDonationLinkType(session.LinkType) || session.ExpiresAt == nil {
		return 0
	}
	return session.ExpiresAt.UnixMilli()
}

func paymentSessionTTL() time.Duration {
	return 30 * time.Minute
}

func baseURL(c fiber.Ctx) string {
	if configured := configuredPublicBaseURL(); configured != "" {
		return configured
	}
	return requestScheme(c) + "://" + sanitizedRequestHost(c.Host())
}

func configuredPublicBaseURL() string {
	for _, key := range []string{"PUBLIC_BASE_URL", "GATEWAY_BASE_URL", "APP_BASE_URL"} {
		value := strings.TrimSpace(os.Getenv(key))
		if value == "" {
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" {
			continue
		}
		if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
			continue
		}
		return strings.TrimRight(parsed.Scheme+"://"+parsed.Host, "/")
	}
	return ""
}

func requestScheme(c fiber.Ctx) string {
	proto := strings.ToLower(strings.TrimSpace(c.Get("X-Forwarded-Proto")))
	if proto == "http" || proto == "https" {
		return proto
	}
	if strings.EqualFold(c.Protocol(), "https") {
		return "https"
	}
	return "http"
}

func sanitizedRequestHost(host string) string {
	host = strings.TrimSpace(host)
	if host == "" || strings.ContainsAny(host, "\r\n\t /\\") {
		return "localhost"
	}
	parsed, err := url.Parse("//" + host)
	if err != nil || parsed.Host == "" || parsed.Host != host || parsed.User != nil {
		return "localhost"
	}
	return parsed.Host
}

func valueOrDefault(value *string, fallback string) string {
	if value == nil || strings.TrimSpace(*value) == "" {
		return fallback
	}
	return strings.TrimSpace(*value)
}

func uuidString(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

type InvoicePageData struct {
	Title                string
	OrderID              string
	MerchantName         string
	DomainURL            string
	ProductName          string
	ProductDescription   string
	ProductLogoURL       string
	Amount               string
	Currency             string
	AmountDisplay        string
	ReceivedDisplay      string
	CanPay               bool
	Status               string
	StatusLabel          string
	StatusClass          string
	IsPaid               bool
	Symbol               string
	SelectedAssetLogoURL string
	ChainName            string
	TxHash               string
	CreatedAt            string
	PaidAt               string
	CheckoutURL          string
}

// HandlePaymentInvoice renders a print-friendly invoice/receipt for a payment session.
func HandlePaymentInvoice(deps PaymentHandlerDeps) fiber.Handler {
	return func(c fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "private, no-store")
		token := c.Params("token")
		session, err := deps.PaymentRepo.FindByToken(c.Context(), token)
		if err != nil {
			return c.Status(fiber.StatusNotFound).SendString("Ödeme bulunamadı")
		}
		if !paymentSessionTerminal(*session) && session.SelectedChainID != nil {
			available, reason, availabilityErr := paymentNetworkDepositAvailability(c.Context(), deps.NetworkOperationalStateRepo, *session.SelectedChainID)
			if availabilityErr != nil {
				return renderPaymentError(c, fiber.StatusServiceUnavailable, checkoutNetworkAvailabilityError)
			}
			if !available {
				return renderPaymentError(c, fiber.StatusServiceUnavailable, reason)
			}
		}

		state := checkoutPayerState(*session, time.Now())
		productName, productDescription, productLogoURL := lookupCheckoutProduct(c.Context(), deps, session.ProductID)
		if productName == "" {
			productName = "Gateway Pay"
		}
		data := InvoicePageData{
			Title:              "Fatura #" + session.OrderID,
			OrderID:            session.OrderID,
			DomainURL:          session.Domain.DomainURL,
			ProductName:        productName,
			ProductDescription: productDescription,
			ProductLogoURL:     productLogoURL,
			Amount:             session.Amount,
			Currency:           strings.ToUpper(strings.TrimSpace(session.Currency)),
			AmountDisplay:      invoiceAmountDisplay(session),
			ReceivedDisplay:    checkoutResultAmountDisplay(session),
			Status:             state.Status,
			StatusLabel:        invoiceStatusLabel(state.Status),
			StatusClass:        invoiceStatusClass(state.Status),
			IsPaid:             state.Paid,
			CanPay:             !state.Terminal && state.Status != checkoutStateConfirming,
			Symbol:             strings.ToUpper(strings.TrimSpace(session.SelectedSymbol)),
			CreatedAt:          session.CreatedAt.Format("02.01.2006 15:04"),
			CheckoutURL:        "/checkout/" + session.SessionToken,
		}
		if models.IsDonationLinkType(session.LinkType) {
			// A variable-amount link has no agreed invoice total.
			data.AmountDisplay = data.ReceivedDisplay
		}
		if data.ReceivedDisplay == data.AmountDisplay {
			data.ReceivedDisplay = ""
		}
		if data.Symbol != "" {
			data.SelectedAssetLogoURL = checkoutResultAssetLogoURL(deps.AssetRegistry, data.Symbol)
		}
		if session.SelectedChainID != nil {
			data.ChainName = chainLabel(*session.SelectedChainID)
		}
		if session.TxHash != nil {
			data.TxHash = *session.TxHash
		}
		if session.PaidAt != nil {
			data.PaidAt = session.PaidAt.Format("02.01.2006 15:04")
		}

		return c.Render("invoice", data)
	}
}

func invoiceStatusLabel(status string) string {
	switch strings.TrimSpace(status) {
	case checkoutStateConfirming:
		return "Ödeme onaylanıyor"
	case models.PaymentStatusPaid:
		return "Tamamlandı"
	case models.PaymentStatusCanceled:
		return "İptal edildi"
	case models.PaymentStatusExpired:
		return "Süresi doldu"
	case models.PaymentStatusFailed:
		return "Başarısız"
	case models.PaymentStatusUnderpaid:
		return "Eksik ödeme"
	case models.PaymentStatusOverpaid:
		return "Fazla ödeme"
	case models.PaymentStatusPartialPaid:
		return "Kısmi ödeme"
	default:
		return "Ödeme bekleniyor"
	}
}

func invoiceAmountDisplay(session *models.PaymentSession) string {
	if session == nil {
		return ""
	}
	amount := strings.TrimSpace(session.Amount)
	currency := strings.ToUpper(strings.TrimSpace(session.Currency))
	if amount == "" {
		return currency
	}
	if currency == "" {
		return amount
	}
	return amount + " " + currency
}

func invoiceStatusClass(status string) string {
	switch strings.TrimSpace(status) {
	case models.PaymentStatusPaid:
		return "paid"
	case models.PaymentStatusCanceled, models.PaymentStatusExpired:
		return "canceled"
	case models.PaymentStatusFailed, models.PaymentStatusUnderpaid, models.PaymentStatusOverpaid:
		return "failed"
	default:
		return "pending"
	}
}
