// routes/router.go
package routes

import (
	"context"
	"core/api/handlers"
	"core/api/middleware"
	configurations "core/application/configuration"
	"core/asset"
	"core/blockchain"
	"core/constants"
	"core/integrations/woocommerce"
	"core/models"
	"core/repositories"
	"core/services/networkops"
	"core/services/pricing"
	"core/services/providerhealth"
	"core/services/realtime"
	services "core/services/system"
	"core/services/txrescan"
	webhooksvc "core/services/webhook"
	x402svc "core/services/x402"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/bytedance/sonic"
	fiber "github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/cors"
	"github.com/gofiber/fiber/v3/middleware/paginate"
	staticmw "github.com/gofiber/fiber/v3/middleware/static"
	"github.com/gofiber/template/html/v3"
	"gorm.io/gorm"

	_ "core/docs"

	"github.com/gofiber/contrib/v3/swaggo"
)

// swag init ile üretilen dosyalar

type Router struct {
	fiber         *fiber.App
	db            *gorm.DB
	blockchains   *blockchain.ChainFactory
	assetRegistry *asset.Registry

	MerchantRepo                *repositories.MerchantRepo
	DomainRepo                  *repositories.DomainRepo
	WalletRepo                  *repositories.WalletRepo
	ChainStateRepo              *repositories.ChainStateRepo
	ChainFactRepo               *repositories.ChainFactRepo
	DepositRepo                 *repositories.DepositRepo
	TransactionRepo             *repositories.TransactionRepo
	PaymentRepo                 *repositories.PaymentRepo
	ProductRepo                 *repositories.ProductRepo
	WithdrawalRepo              *repositories.WithdrawalRequestRepo
	LedgerRepo                  *repositories.LedgerRepo
	IdempotencyRepo             *repositories.IdempotencyRepo
	MoneyEventOutboxRepo        *repositories.MoneyEventOutboxRepo
	MoneyEventInboxRepo         *repositories.MoneyEventInboxRepo
	WorkerLeaseRepo             *repositories.WorkerLeaseRepo
	WebhookDeliveryRepo         *repositories.WebhookDeliveryRepo
	SweepJobRepo                *repositories.SweepJobRepo
	OutboundTransactionRepo     *repositories.OutboundTransactionRepo
	ReconciliationRepo          *repositories.ReconciliationRepo
	RefundRepo                  *repositories.RefundRepo
	ActivityLogRepo             *repositories.ActivityLogRepo
	OutboundPolicyRepo          *repositories.OutboundPolicyRepo
	PlatformFeeRepo             *repositories.PlatformFeeRepo
	ProviderHealthRepo          *repositories.ProviderHealthRepo
	NetworkOperationalStateRepo *repositories.NetworkOperationalStateRepo
	WalletAddressLookupRepo     *repositories.WalletAddressLookupRepo
	AdminRepo                   *repositories.AdminRepo
	MerchantService             *services.MerchantService
	WalletService               *services.WalletService
	DomainService               *services.DomainService
	PaymentHub                  *realtime.PaymentHub
	TxRescanService             *txrescan.Service
	CheckoutWatchers            map[constants.ChainID]*txrescan.CheckoutWatcher
}

func newHTTPApp(devMode bool) *fiber.App {
	sonicAPI := sonic.Config{EscapeHTML: false}.Froze()
	engine := html.New("./views", ".html")
	engine.Reload(devMode)
	engine.Debug(devMode)

	// Fiber reads the request line and headers into one per-connection buffer.
	// Localhost apps on different ports share cookies, including on OIDC redirects.
	readBufferSize := 8 << 10
	if devMode {
		readBufferSize = 64 << 10
	}
	return fiber.New(fiber.Config{
		JSONEncoder:     sonicAPI.Marshal,   // use sonic for JSON encoding
		JSONDecoder:     sonicAPI.Unmarshal, // use sonic for JSON decoding
		ServerHeader:    constants.PRODUCT_NAME,
		AppName:         constants.PRODUCT_NAME + " " + constants.PRODUCT_VERSION,
		Views:           engine,
		ReadBufferSize:  readBufferSize,
		WriteBufferSize: 8192,
		CaseSensitive:   true,
		StrictRouting:   true,
		Immutable:       true,
		BodyLimit:       4 * 1024 * 1024, // 4MB
		ReadTimeout:     middleware.HTTPReadTimeout(),
		WriteTimeout:    middleware.HTTPWriteTimeout(),
		IdleTimeout:     middleware.HTTPIdleTimeout(),
	})
}

func NewRouter(db *gorm.DB) *Router {
	devMode := isDevelopmentEnv()
	r := &Router{
		CheckoutWatchers: make(map[constants.ChainID]*txrescan.CheckoutWatcher),
		db:               db,
		fiber:            newHTTPApp(devMode),
		assetRegistry:    configurations.NewAssetRegistry(),
		blockchains:      configurations.NewChainFactory(),
	}

	opsLogger := middleware.NewOperationalLogger()
	r.fiber.Use(middleware.RequestID())
	r.fiber.Use(middleware.TraceContext("gateway"))
	r.fiber.Use(middleware.RequestLogger(opsLogger))
	r.fiber.Use(middleware.RecoverPanic(opsLogger))
	r.fiber.Use(middleware.SecurityHeaders())

	r.fiber.Use(paginate.New(
		paginate.Config{
			PageKey:      "page",
			LimitKey:     "limit",
			DefaultPage:  1,
			DefaultLimit: constants.DEFAULT_LIMIT,
			MaxLimit:     constants.MAXIMUM_LIMIT,
		},
	))

	allowedOrigins := middleware.AllowedCORSOrigins()
	r.fiber.Use(cors.New(cors.Config{
		AllowOriginsFunc: func(origin string) bool {
			return middleware.IsOriginAllowed(origin, allowedOrigins)
		},
		AllowMethods: []string{"POST", "GET", "OPTIONS", "PUT", "DELETE"},
		AllowHeaders: []string{
			"Accept", "Authorization", "Content-Type", "Content-Length",
			"X-API-Key", "X-API-Secret", "X-Gateway-Signature", "X-Gateway-Timestamp", "X-Gateway-Event",
			"PAYMENT-SIGNATURE",
			"X-Portal-JWT", "Token", "session", "Origin", "Host", "Connection",
			"Accept-Encoding", "Accept-Language", "X-Requested-With",
			"AMP-Redirect-To", "__amp_source_origin", "Access-Control-Allow-Origin",
		},
		ExposeHeaders: []string{
			"PAYMENT-REQUIRED", "PAYMENT-RESPONSE",
			"AMP-Redirect-To",
			"Access-Control-Allow-Origin",
			"AMP-Access-Control-Allow-Source-Origin",
			"Access-Control-Allow-Source-Origin",
		},
		AllowCredentials: true,
	}))

	r.fiber.Use("/api/v1", middleware.RateLimitAPIKeyWithStore(repositories.NewAPIRateLimitRepo(r.db)))

	x402Config, x402ConfigErr := x402svc.LoadConfigFromEnv()
	if x402ConfigErr != nil {
		log.Printf("[x402] seller middleware disabled: %v", x402ConfigErr)
	} else if x402Config.Enabled && len(x402Config.Routes) > 0 {
		r.fiber.Use(x402svc.NewMiddleware(x402Config))
		log.Printf("[x402] seller middleware enabled routes=%d networks=%v", len(x402Config.Routes), x402Config.Networks)
	}

	r.ChainStateRepo = repositories.NewChainStateRepo(r.db)
	r.NetworkOperationalStateRepo = repositories.NewNetworkOperationalStateRepo(r.db)
	r.ChainFactRepo = repositories.NewChainFactRepo(r.db)
	r.DepositRepo = repositories.NewDepositRepo(r.db)
	r.TransactionRepo = repositories.NewTransactionRepo(r.db)
	r.PaymentRepo = repositories.NewPaymentRepo(r.db)
	if x402ConfigErr == nil {
		r.fiber.Use(x402svc.NewCheckoutMiddleware(x402Config, func(ctx context.Context, token string) (x402svc.CheckoutPayment, error) {
			return resolveX402CheckoutPayment(ctx, r.PaymentRepo, r.NetworkOperationalStateRepo, token)
		}))
		log.Printf("[x402] session-driven checkout middleware mounted")
	}
	r.ProductRepo = repositories.NewProductRepo(r.db)
	r.WithdrawalRepo = repositories.NewWithdrawalRequestRepo(r.db)
	r.LedgerRepo = repositories.NewLedgerRepo(r.db)
	r.IdempotencyRepo = repositories.NewIdempotencyRepo(r.db)
	r.MoneyEventOutboxRepo = repositories.NewMoneyEventOutboxRepo(r.db)
	r.MoneyEventInboxRepo = repositories.NewMoneyEventInboxRepo(r.db)
	r.WorkerLeaseRepo = repositories.NewWorkerLeaseRepo(r.db)
	r.WebhookDeliveryRepo = repositories.NewWebhookDeliveryRepo(r.db)
	r.SweepJobRepo = repositories.NewSweepJobRepo(r.db)
	r.OutboundTransactionRepo = repositories.NewOutboundTransactionRepo(r.db)
	r.ReconciliationRepo = repositories.NewReconciliationRepo(r.db)
	r.RefundRepo = repositories.NewRefundRepo(r.db)
	r.ActivityLogRepo = repositories.NewActivityLogRepo(r.db)
	r.OutboundPolicyRepo = repositories.NewOutboundPolicyRepo(r.db)
	r.PlatformFeeRepo = repositories.NewPlatformFeeRepo(r.db)
	handlers.SetPlatformFeeRepo(r.PlatformFeeRepo)
	r.ProviderHealthRepo = repositories.NewProviderHealthRepo(r.db)
	r.WalletAddressLookupRepo = repositories.NewWalletAddressLookupRepo(r.db)
	r.AdminRepo = repositories.NewAdminRepo(r.db)
	r.PaymentHub = realtime.NewPaymentHub()
	// Merchant and admin actions record their audit entry after the operation.
	// Invalidate both the activity feed and the affected panel in other tabs.
	r.ActivityLogRepo.OnMerchantActivity = r.PaymentHub.NotifyMerchant
	r.MerchantRepo = repositories.NewMerchantRepo(r.db, r.blockchains)
	r.MerchantService = services.NewMerchantService(r.MerchantRepo)

	r.DomainRepo = repositories.NewDomainRepo(r.MerchantRepo)
	r.DomainService = services.NewDomainService(r.DomainRepo)

	r.WalletRepo = repositories.NewWalletRepo(r.DomainRepo)
	r.WalletService = services.NewWalletService(r.WalletRepo)

	staticAssetConfig := staticmw.Config{
		CacheDuration: 30 * time.Second,
		MaxAge:        300,
		Compress:      true,
	}
	if devMode {
		staticAssetConfig.CacheDuration = -1
		staticAssetConfig.MaxAge = 0
		staticAssetConfig.Compress = false
		staticAssetConfig.ModifyResponse = func(c fiber.Ctx) error {
			c.Set(fiber.HeaderCacheControl, "no-store")
			return nil
		}
	}
	r.fiber.Use("/assets", staticmw.New("./views/assets", staticAssetConfig))
	r.fiber.Use("/static", staticmw.New("./static", staticAssetConfig))

	legacyCommandAccess := middleware.RequireLegacyCommandAccess()
	r.fiber.Post(constants.CMD_MERCHANT_CREATE.String(), legacyCommandAccess, handlers.HandleMerchantCreate(r.MerchantService))
	r.fiber.Post(constants.CMD_MERCHANT_FETCH.String(), legacyCommandAccess, handlers.HandleMerchantFetch(r.MerchantService))

	r.fiber.Post(constants.CMD_MERCHANT_DOMAIN_CREATE.String(), legacyCommandAccess, handlers.HandleDomainCreate(r.DomainService, r.PaymentHub))
	r.fiber.Post(constants.CMD_DOMAIN_DEPOSIT_SUMMARY.String(), legacyCommandAccess, handlers.HandleDomainDepositSummary(r.TransactionRepo))

	r.fiber.Post(constants.CMD_MERCHANT_FETCH_BY_ID.String(), legacyCommandAccess, handlers.HandleMerchantFindById(r.MerchantService))
	r.fiber.Post(constants.CMD_MERCHANT_FETCH_BY_EMAIL.String(), legacyCommandAccess, handlers.HandleMerchantFindByEmail(r.MerchantService))

	r.fiber.Post(constants.CMD_MERCHANT_DELETE_BY_ID.String(), legacyCommandAccess, handlers.HandleMerchantDeleteById(r.MerchantService))
	r.fiber.Post(constants.CMD_MERCHANT_DELETE_BY_EMAIL.String(), legacyCommandAccess, handlers.HandleMerchantDeleteByEmail(r.MerchantService))

	r.fiber.Post(constants.CMD_MERCHANT_WALLET_CREATE.String(), legacyCommandAccess, handlers.HandleWalletCreate(r.WalletService, r.PaymentHub))
	r.fiber.Post(constants.CMD_WITHDRAW.String(), legacyCommandAccess, handlers.HandleWithdraw(r.WalletRepo, r.blockchains))
	r.fiber.Post(constants.CMD_SWEEP.String(), legacyCommandAccess, handlers.HandleSweep(r.WalletRepo, r.blockchains))

	portalJWT := middleware.PortalMutationJWT()
	// First-time visitors can submit either merchant form from the home dialog.
	r.fiber.Get("/", portalJWT, handlers.HandleDealerHome())
	for path, handler := range handlers.CatalogHandlers(r.assetRegistry) {
		r.fiber.Get(path, portalJWT, handler)
	}
	r.fiber.Post("/help/contact", middleware.RequireSameOrigin(), middleware.RateLimitSupport(), portalJWT, handlers.HandleSupportCreate(r.db))
	r.fiber.Get("/downloads/gateway-crypto.zip", woocommerce.Download)
	r.fiber.Get("/tools/link-qr/:token.png", middleware.RateLimitCheckout(), handlers.HandleLinkQR())
	r.fiber.Use("/dealer", portalJWT)
	r.fiber.Use("/merchant", portalJWT)
	r.fiber.Use("/admin", portalJWT)

	priceOracle := pricing.NewCoinGecko()
	dealerDeps := handlers.DealerDeps{
		MerchantService:             r.MerchantService,
		DomainRepo:                  r.DomainRepo,
		DomainService:               r.DomainService,
		WalletRepo:                  r.WalletRepo,
		ProductRepo:                 r.ProductRepo,
		PaymentRepo:                 r.PaymentRepo,
		WithdrawalRepo:              r.WithdrawalRepo,
		RefundRepo:                  r.RefundRepo,
		LedgerRepo:                  r.LedgerRepo,
		SweepJobRepo:                r.SweepJobRepo,
		OutboundRepo:                r.OutboundTransactionRepo,
		TransactionRepo:             r.TransactionRepo,
		ReconciliationRepo:          r.ReconciliationRepo,
		WebhookDeliveryRepo:         r.WebhookDeliveryRepo,
		MoneyEventOutboxRepo:        r.MoneyEventOutboxRepo,
		MoneyEventInboxRepo:         r.MoneyEventInboxRepo,
		WorkerLeaseRepo:             r.WorkerLeaseRepo,
		ActivityLogRepo:             r.ActivityLogRepo,
		OutboundPolicyRepo:          r.OutboundPolicyRepo,
		PlatformFeeRepo:             r.PlatformFeeRepo,
		AdminRepo:                   r.AdminRepo,
		ChainStateRepo:              r.ChainStateRepo,
		ProviderHealthRepo:          r.ProviderHealthRepo,
		NetworkOperationalStateRepo: r.NetworkOperationalStateRepo,
		WalletAddressLookupRepo:     r.WalletAddressLookupRepo,
		AssetRegistry:               r.assetRegistry,
		Blockchains:                 r.blockchains,
		TxRescanService:             func() *txrescan.Service { return r.TxRescanService },
		Notifier:                    webhooksvc.NewNotifier(),
		PaymentHub:                  r.PaymentHub,
		CancelCheckoutWatch:         r.CancelCheckoutWatch,
		PriceOracle:                 priceOracle,
	}
	registerMerchantPortal := func(prefix string) {
		r.fiber.Get(prefix+"/login", handlers.HandleDealerLogin())
		r.fiber.Post(prefix+"/login", middleware.RateLimitMerchantLogin(), handlers.HandleDealerLoginSubmit(r.MerchantService, r.ActivityLogRepo))
		r.fiber.Get(prefix+"/2fa/verify", handlers.HandleMerchantTOTPVerify(dealerDeps))
		r.fiber.Post(prefix+"/2fa/verify", handlers.HandleMerchantTOTPVerify(dealerDeps))
		r.fiber.Get(prefix+"/register", handlers.HandleDealerRegister())
		r.fiber.Post(prefix+"/register", handlers.HandleDealerRegisterSubmit(dealerDeps))
		r.fiber.Get(prefix, handlers.HandleDealerDashboard(dealerDeps))
		r.fiber.Get(prefix+"/live", handlers.HandleDealerLive(dealerDeps))
		r.fiber.Get(prefix+"/dashboard", handlers.HandleDealerDashboard(dealerDeps))
		r.fiber.Get(prefix+"/dashboard/settings/security", handlers.HandleMerchantSecurity(dealerDeps))
		r.fiber.Post(prefix+"/dashboard/settings/security", handlers.HandleMerchantSecurity(dealerDeps))
		r.fiber.Get(prefix+"/dashboard/:section/:subsection", handlers.HandleDealerDashboard(dealerDeps))
		r.fiber.Get(prefix+"/dashboard/:section", handlers.HandleDealerDashboard(dealerDeps))
		r.fiber.Get(prefix+"/domains", handlers.HandleDealerDashboard(dealerDeps))
		r.fiber.Post(prefix+"/domains", handlers.HandleDealerDomainCreate(r.MerchantService, r.DomainService, r.ActivityLogRepo))
		r.fiber.Post(prefix+"/products", handlers.HandleDealerProductCreate(dealerDeps))
		r.fiber.Post(prefix+"/products/:id/update", handlers.HandleDealerProductUpdate(dealerDeps))
		r.fiber.Post(prefix+"/invoices", handlers.HandleDealerInvoiceCreate(dealerDeps))
		r.fiber.Post(prefix+"/withdrawals", handlers.HandleDealerWithdrawalCreate(dealerDeps))
		r.fiber.Post(prefix+"/withdrawals/validate-address", handlers.HandleDealerWithdrawalAddress(dealerDeps))
		r.fiber.Post(prefix+"/rescan", handlers.HandleDealerTxRescan(dealerDeps))
		r.fiber.Post(prefix+"/wallets/:id/fill-address", handlers.HandleDealerFillWalletAddress(dealerDeps))
		r.fiber.Post(prefix+"/domains/:id/test-webhook", handlers.HandleDealerWebhookTest(dealerDeps))
		r.fiber.Post(prefix+"/domains/:id/update", handlers.HandleDealerDomainUpdate(dealerDeps))
		r.fiber.Post(prefix+"/domains/:id/update-webhook", handlers.HandleDealerDomainUpdateWebhook(dealerDeps))
		r.fiber.Post(prefix+"/domains/:id/rotate-api-secret", handlers.HandleDealerDomainRotateAPISecret(dealerDeps))
		r.fiber.Post(prefix+"/settings", handlers.HandleDealerSettingsUpdate(dealerDeps))
		r.fiber.Get(prefix+"/onboarding", handlers.HandleDealerOnboarding())
		r.fiber.Get(prefix+"/logout", handlers.HandleDealerLogout(r.MerchantService, r.ActivityLogRepo))
	}
	registerMerchantPortal("/dealer")
	registerMerchantPortal("/merchant")
	r.fiber.Get("/auth/oidc/login", handlers.HandleOIDCLogin())
	r.fiber.Get("/auth/oidc/callback", handlers.HandleOIDCCallback(r.MerchantService, r.ActivityLogRepo, dealerDeps))
	r.fiber.Get("/admin/auth/oidc/login", handlers.HandleAdminOIDCLogin())
	r.fiber.Get("/admin/login", handlers.HandleAdminLogin())
	r.fiber.Post("/admin/login", middleware.RateLimitAdminAuth(), handlers.HandleAdminLoginSubmit(r.AdminRepo))
	r.fiber.Get("/admin/logout", handlers.HandleAdminLogout())
	r.fiber.Get("/admin/2fa/setup", handlers.HandleAdminTOTPSetup(r.AdminRepo))
	r.fiber.Post("/admin/2fa/setup", middleware.RateLimitAdminAuth(), handlers.HandleAdminTOTPSetupSubmit(r.AdminRepo))
	r.fiber.Get("/admin/2fa/verify", handlers.HandleAdminTOTPVerify(r.AdminRepo))
	r.fiber.Post("/admin/2fa/verify", middleware.RateLimitAdminAuth(), handlers.HandleAdminTOTPVerifySubmit(r.AdminRepo))
	r.fiber.Use("/admin", handlers.RequireAdmin(r.AdminRepo))
	r.fiber.Get("/admin/live", handlers.HandleAdminLive(dealerDeps))
	r.fiber.Get("/admin/support", handlers.HandleAdminSupport(r.db, r.AdminRepo))
	r.fiber.Post("/admin/support/:id/close", middleware.RequireSameOrigin(), handlers.HandleAdminSupportClose(r.db, r.AdminRepo))
	r.fiber.Get("/admin/admins", handlers.HandleAdminManageAdmins(dealerDeps))
	r.fiber.Post("/admin/admins", handlers.HandleAdminCreateAdmin(dealerDeps))
	r.fiber.Post("/admin/admins/:id/role", handlers.HandleAdminUpdateAdminRole(dealerDeps))
	r.fiber.Post("/admin/admins/:id/toggle", handlers.HandleAdminToggleAdmin(dealerDeps))
	r.fiber.Post("/admin/admins/:id/reset-totp", handlers.HandleAdminResetTOTP(dealerDeps))
	r.fiber.Post("/admin/merchants/:id/toggle", handlers.HandleAdminMerchantToggle(dealerDeps))
	r.fiber.Get("/admin/links", handlers.HandleAdminDashboard(dealerDeps))
	r.fiber.Get("/admin/security", handlers.HandleAdminDashboard(dealerDeps))
	r.fiber.Post("/admin/security/2fa/enable", handlers.HandleAdminTOTPEnable(dealerDeps))
	r.fiber.Get("/admin/security/2fa/disable", handlers.HandleAdminTOTPDisableConfirm(dealerDeps))
	r.fiber.Post("/admin/security/2fa/disable", handlers.HandleAdminTOTPDisableSubmit(dealerDeps))
	r.fiber.Post("/admin/security/outbound-policy", handlers.HandleAdminOutboundPolicyUpdate(dealerDeps))
	r.fiber.Post("/admin/security/outbound-whitelist", handlers.HandleAdminOutboundWhitelistCreate(dealerDeps))
	r.fiber.Post("/admin/security/outbound-whitelist/:id/toggle", handlers.HandleAdminOutboundWhitelistToggle(dealerDeps))
	r.fiber.Post("/admin/fees", handlers.HandleAdminPlatformFeeUpdate(dealerDeps))
	r.fiber.Post("/admin/networks/state", handlers.HandleAdminNetworkOperationalStateUpdate(dealerDeps))
	r.fiber.Post("/admin/withdrawals/:id/approve", handlers.HandleAdminWithdrawalApprove(dealerDeps))
	r.fiber.Post("/admin/withdrawals/:id/reject", handlers.HandleAdminWithdrawalReject(dealerDeps))
	r.fiber.Post("/admin/refunds/:id/approve", handlers.HandleAdminRefundApprove(dealerDeps))
	r.fiber.Post("/admin/refunds/:id/reject", handlers.HandleAdminRefundReject(dealerDeps))
	r.fiber.Post("/admin/rescan", handlers.HandleAdminTxRescan(dealerDeps))
	r.fiber.Post("/admin/webhooks/:id/replay", handlers.HandleAdminWebhookReplay(dealerDeps))
	r.fiber.Post("/admin/money-event-outbox/:id/retry", handlers.HandleAdminMoneyEventOutboxRetry(dealerDeps))
	r.fiber.Get("/admin/sweep/live-balance", handlers.HandleAdminSweepLiveBalance(dealerDeps))
	r.fiber.Get("/admin/recover/live-balance", handlers.HandleAdminSweepLiveBalance(dealerDeps))
	r.fiber.Get("/admin/recover/:chain_id", handlers.HandleAdminDashboard(dealerDeps))
	r.fiber.Get("/admin/recover/:chain_id/:asset", handlers.HandleAdminDashboard(dealerDeps))
	r.fiber.Post("/admin/recover", handlers.HandleAdminRecoverFunds(dealerDeps))
	r.fiber.Post("/admin/sweep", handlers.HandleAdminSweepEnqueue(dealerDeps))
	r.fiber.Post("/admin/test-links", handlers.HandleAdminTestPaymentLinkCreate(dealerDeps))
	r.fiber.Post("/admin/test-deposit", handlers.HandleAdminTestDeposit(dealerDeps))
	r.fiber.Get("/admin/merchants/:id", handlers.HandleAdminMerchantDetail(dealerDeps))
	r.fiber.Get("/admin", handlers.HandleAdminDashboard(dealerDeps))
	r.fiber.Get("/admin/:section", handlers.HandleAdminDashboard(dealerDeps))

	paymentDeps := handlers.PaymentHandlerDeps{
		WatchCheckout: func(p models.PaymentSession, once bool) func() {
			if p.SelectedChainID != nil {
				if watcher := r.CheckoutWatchers[*p.SelectedChainID]; watcher != nil {
					return watcher.Watch(p, once)
				}
			}
			return func() {}
		},
		DomainRepo:                  r.DomainRepo,
		WalletRepo:                  r.WalletRepo,
		PaymentRepo:                 r.PaymentRepo,
		WebhookDeliveryRepo:         r.WebhookDeliveryRepo,
		MoneyEventOutboxRepo:        r.MoneyEventOutboxRepo,
		ProductRepo:                 r.ProductRepo,
		AssetRegistry:               r.assetRegistry,
		Blockchains:                 r.blockchains,
		PriceOracle:                 priceOracle,
		Notifier:                    webhooksvc.NewNotifier(),
		PaymentHub:                  r.PaymentHub,
		CancelCheckoutWatch:         r.CancelCheckoutWatch,
		IdempotencyRepo:             r.IdempotencyRepo,
		NetworkOperationalStateRepo: r.NetworkOperationalStateRepo,
		RequireSignature:            true,
	}
	checkoutSameOrigin := middleware.RequireSameOrigin()
	r.fiber.Post("/payments/create", middleware.RateLimitPaymentCreate(), handlers.HandlePaymentCreate(paymentDeps))
	r.fiber.Get("/payment-links/:token", handlers.HandlePaymentLink(dealerDeps))
	r.fiber.Get("/checkout/:token", middleware.RateLimitCheckout(), handlers.HandleCheckout(paymentDeps))
	r.fiber.Post("/checkout/:token/select", checkoutSameOrigin, middleware.RateLimitCheckout(), handlers.HandleCheckoutSelectAsset(paymentDeps))
	r.fiber.Get("/checkout/:token/change", checkoutPostOnly)
	r.fiber.Post("/checkout/:token/change", checkoutSameOrigin, middleware.RateLimitCheckout(), handlers.HandleCheckoutChangeAsset(paymentDeps))
	r.fiber.Get("/checkout/:token/pay", middleware.RateLimitCheckout(), handlers.HandleCheckoutPay(paymentDeps))
	r.fiber.Get("/checkout/:token/ws", handlers.HandleCheckoutSocket(paymentDeps))
	r.fiber.Get("/checkout/:token/qr.png", handlers.HandleCheckoutQRCode(paymentDeps))
	r.fiber.Get("/checkout/:token/qr.svg", handlers.HandleCheckoutQRCodeSVG(paymentDeps))
	r.fiber.Get("/checkout/:token/status.json", handlers.HandleCheckoutStatus(paymentDeps))
	r.fiber.Get("/checkout/:token/cancel", middleware.RateLimitCheckout(), handlers.HandleCheckoutCancelResult(paymentDeps))
	r.fiber.Post("/checkout/:token/cancel", checkoutSameOrigin, middleware.RateLimitCheckout(), handlers.HandleCheckoutCancel(paymentDeps))
	r.fiber.Get("/checkout/:token/return/success", handlers.HandleCheckoutSuccessReturn(paymentDeps))
	r.fiber.Get("/invoice/:token", handlers.HandlePaymentInvoice(paymentDeps))

	v1Deps := handlers.V1APIDeps{
		DomainRepo:                  r.DomainRepo,
		WalletRepo:                  r.WalletRepo,
		PaymentRepo:                 r.PaymentRepo,
		ProductRepo:                 r.ProductRepo,
		WithdrawalRepo:              r.WithdrawalRepo,
		RefundRepo:                  r.RefundRepo,
		LedgerRepo:                  r.LedgerRepo,
		TransactionRepo:             r.TransactionRepo,
		WebhookDeliveryRepo:         r.WebhookDeliveryRepo,
		MoneyEventOutboxRepo:        r.MoneyEventOutboxRepo,
		SweepJobRepo:                r.SweepJobRepo,
		OutboundRepo:                r.OutboundTransactionRepo,
		ReconciliationRepo:          r.ReconciliationRepo,
		ActivityLogRepo:             r.ActivityLogRepo,
		OutboundPolicyRepo:          r.OutboundPolicyRepo,
		NetworkOperationalStateRepo: r.NetworkOperationalStateRepo,
		ProviderHealthRepo:          r.ProviderHealthRepo,
		WalletAddressLookupRepo:     r.WalletAddressLookupRepo,
		AssetRegistry:               r.assetRegistry,
		Blockchains:                 r.blockchains,
		PriceOracle:                 priceOracle,
		Notifier:                    webhooksvc.NewNotifier(),
		PaymentHub:                  r.PaymentHub,
		CancelCheckoutWatch:         r.CancelCheckoutWatch,
		IdempotencyRepo:             r.IdempotencyRepo,
		TxRescanService:             func() *txrescan.Service { return r.TxRescanService },
	}

	// ── Common API ───────────────────────────────────────────────────────────
	r.fiber.Get("/api/v1/common/status", handlers.HandleV1CommonStatus(v1Deps))
	r.fiber.Get("/api/v1/common/readiness", handlers.HandleV1CommonReadiness(v1Deps))
	r.fiber.Get("/api/v1/common/balance", handlers.HandleV1CommonBalance(v1Deps))
	r.fiber.Get("/api/v1/common/prices", handlers.HandleV1CommonPrices(v1Deps))
	r.fiber.Get("/api/v1/common/currencies", handlers.HandleV1CommonCurrencies(v1Deps))
	r.fiber.Get("/api/v1/common/assets", handlers.HandleV1CommonAssets(v1Deps))
	r.fiber.Get("/api/v1/common/qrcode", handlers.HandleV1CommonAddressQRCode())
	r.fiber.Get("/api/v1/common/fiat-currencies", handlers.HandleV1CommonFiatCurrencies(v1Deps))
	r.fiber.Get("/api/v1/common/networks", handlers.HandleV1CommonNetworks(v1Deps))
	r.fiber.Get("/metrics", handlers.HandleOperationalMetrics(handlers.OperationalMetricsDeps{
		WebhookDeliveryRepo:     r.WebhookDeliveryRepo,
		MoneyEventOutboxRepo:    r.MoneyEventOutboxRepo,
		MoneyEventInboxRepo:     r.MoneyEventInboxRepo,
		WorkerLeaseRepo:         r.WorkerLeaseRepo,
		SweepJobRepo:            r.SweepJobRepo,
		OutboundTransactionRepo: r.OutboundTransactionRepo,
		WithdrawalRepo:          r.WithdrawalRepo,
		RefundRepo:              r.RefundRepo,
		ReconciliationRepo:      r.ReconciliationRepo,
		ChainStateRepo:          r.ChainStateRepo,
		ProviderHealthRepo:      r.ProviderHealthRepo,
		WalletAddressLookupRepo: r.WalletAddressLookupRepo,
		Blockchains:             r.blockchains,
	}))

	// ── Wallet provider API ─────────────────────────────────────────────────
	r.fiber.Post("/api/v1/wallet/create", handlers.HandleV1WalletCreate(v1Deps))
	r.fiber.Get("/api/v1/wallet/info", handlers.HandleV1WalletInfo(v1Deps))
	r.fiber.Get("/api/v1/wallet/addresses", handlers.HandleV1WalletInfo(v1Deps))
	r.fiber.Get("/api/v1/wallet/list", handlers.HandleV1WalletList(v1Deps))
	r.fiber.Get("/api/v1/wallet/balance", handlers.HandleV1WalletBalance(v1Deps))
	r.fiber.Get("/api/v1/wallets", handlers.HandleV1WalletList(v1Deps))

	// ── Payment API ──────────────────────────────────────────────────────────
	r.fiber.Post("/api/v1/payment/create", handlers.HandleV1PaymentCreate(v1Deps))
	r.fiber.Post("/api/v1/payment/white-label", handlers.HandleV1PaymentWhiteLabel(v1Deps))
	r.fiber.Post("/api/v1/payment/link/create", handlers.HandleV1PaymentLinkCreate(v1Deps))
	r.fiber.Get("/api/v1/payment/links", handlers.HandleV1PaymentLinks(v1Deps))
	r.fiber.Post("/api/v1/payment/link/deactivate", handlers.HandleV1PaymentLinkDeactivate(v1Deps))
	r.fiber.Post("/api/v1/payment/static-address", handlers.HandleV1PaymentStaticAddressCreate(v1Deps))
	r.fiber.Get("/api/v1/payment/static-addresses", handlers.HandleV1PaymentStaticAddressList(v1Deps))
	r.fiber.Get("/api/v1/payment/info", handlers.HandleV1PaymentInfo(v1Deps))
	r.fiber.Post("/api/v1/payment/cancel", handlers.HandleV1PaymentCancel(v1Deps))
	r.fiber.Get("/api/v1/payment/history", handlers.HandleV1PaymentHistory(v1Deps))
	r.fiber.Get("/api/v1/payment/statistics", handlers.HandleV1PaymentStatistics(v1Deps))
	r.fiber.Get("/api/v1/payment/currencies", handlers.HandleV1PaymentCurrencies(v1Deps))
	r.fiber.Get("/api/v1/payment/assets", handlers.HandleV1PaymentAssets(v1Deps))
	r.fiber.Get("/api/v1/payment/status-table", handlers.HandleV1PaymentStatusTable(v1Deps))

	r.fiber.Get("/api/v1/webhook/deliveries", handlers.HandleV1WebhookDeliveries(v1Deps))
	r.fiber.Post("/api/v1/webhook/replay", handlers.HandleV1WebhookReplay(v1Deps))

	// ── Transaction API ──────────────────────────────────────────────────────
	r.fiber.Post("/api/v1/transaction/rescan", handlers.HandleV1TransactionRescan(v1Deps))

	// ── Payout API ───────────────────────────────────────────────────────────
	r.fiber.Post("/api/v1/payout/create", handlers.HandleV1PayoutCreate(v1Deps))
	r.fiber.Get("/api/v1/payout/info", handlers.HandleV1PayoutInfo(v1Deps))
	r.fiber.Get("/api/v1/payout/history", handlers.HandleV1PayoutHistory(v1Deps))
	r.fiber.Get("/api/v1/payout/status-table", handlers.HandleV1PayoutStatusTable(v1Deps))

	// ── Refund API ───────────────────────────────────────────────────────────
	r.fiber.Post("/api/v1/refund/create", handlers.HandleV1RefundCreate(v1Deps))
	r.fiber.Get("/api/v1/refund/info", handlers.HandleV1RefundInfo(v1Deps))
	r.fiber.Get("/api/v1/refund/history", handlers.HandleV1RefundHistory(v1Deps))

	r.registerDocumentationRoutes()
	return r
}

func (r *Router) CancelCheckoutWatch(p models.PaymentSession) {
	if p.SelectedChainID != nil {
		if watcher := r.CheckoutWatchers[*p.SelectedChainID]; watcher != nil {
			watcher.Cancel(p)
		}
	}
}

func (r *Router) registerDocumentationRoutes() {
	swaggerCfg := swaggo.Config{
		Title:                "Gateway API",
		DeepLinking:          true,
		PersistAuthorization: false,
		DocExpansion:         "list",
		WithCredentials:      false,
	}
	r.fiber.Get("/swagger/*", swaggo.New(swaggerCfg))
	r.fiber.Get("/docs/integration-guide.md", handlers.HandleIntegrationGuide())
	r.fiber.Get("/docs/money-event-catalog.md", handlers.HandleMoneyEventCatalog())
	r.fiber.Get("/docs/*", swaggo.New(swaggerCfg))
}

func isDevelopmentEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("APP_ENV"))) {
	case "", "development", "dev", "local":
		return true
	default:
		return false
	}
}

func checkoutPostOnly(c fiber.Ctx) error {
	c.Set("Allow", fiber.MethodPost)
	return c.Status(fiber.StatusMethodNotAllowed).SendString("method not allowed")
}

func (r *Router) GetFiber() *fiber.App {
	return r.fiber
}

func resolveX402CheckoutPayment(ctx context.Context, repo *repositories.PaymentRepo, networkStates *repositories.NetworkOperationalStateRepo, token string) (x402svc.CheckoutPayment, error) {
	token = strings.TrimSpace(token)
	if repo == nil || token == "" {
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}

	session, err := repo.FindByToken(ctx, token)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
		}
		return x402svc.CheckoutPayment{}, err
	}
	if session == nil || !session.X402Enabled || session.Status != models.PaymentStatusAwaitingPayment || session.AwaitingCheckoutConfirmations(time.Now()) {
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}
	if session.ExpiresAt != nil && time.Now().After(*session.ExpiresAt) {
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}
	if session.SelectedChainID == nil || session.SelectedToken == nil || strings.TrimSpace(*session.SelectedToken) == "" || strings.TrimSpace(session.DepositAddress) == "" || strings.TrimSpace(session.ExpectedAmountRaw) == "" {
		// Native assets and sessions before asset selection continue through the
		// existing hosted checkout page instead of being advertised as x402.
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}
	if err := networkops.RequireDeposits(ctx, networkStates, *session.SelectedChainID); err != nil {
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}
	network, ok := x402svc.CheckoutNetworkForChain(*session.SelectedChainID)
	if !ok {
		return x402svc.CheckoutPayment{}, x402svc.ErrCheckoutNotEligible
	}

	return x402svc.CheckoutPayment{
		Network: network,
		PayTo:   session.DepositAddress,
		Asset:   strings.TrimSpace(*session.SelectedToken),
		Amount:  strings.TrimSpace(session.ExpectedAmountRaw),
	}, nil
}

func (r *Router) Blockchains() *blockchain.ChainFactory {
	return r.blockchains
}

func (r *Router) AssetRegistry() *asset.Registry {
	return r.assetRegistry
}

func (r *Router) ProviderHealthService() *providerhealth.Service {
	return providerhealth.New(r.blockchains, r.ProviderHealthRepo, providerhealth.LoadConfigFromEnv())
}
