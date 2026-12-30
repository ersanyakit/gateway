# Gateway - Multi-Chain Crypto Payment Gateway and Wallet Provider Infrastructure

Language: **English** | [Türkçe](README.tr.md)

Gateway is a Go-based **B2B crypto payment gateway**, **multi-chain cryptocurrency payment processor**, and **wallet-provider infrastructure platform**. It helps merchants accept crypto payments, lets developers generate user-level multi-chain wallet addresses, and gives wallet or exchange-style products a shared money core for deposits, payments, payouts, refunds, sweeps, webhooks, ledgers, and reconciliation.

Gateway combines hosted checkout, static deposit addresses, a merchant API, HMAC-signed webhooks, checkout address monitoring, ledger-backed balances, finality gates, sweep operations, refund and payout workflows, provider health checks, and production readiness controls in one Go application. The stack is built with Go Fiber v3, GORM, PostgreSQL, Trust Wallet Core, Tailwind CSS, and server-rendered merchant, admin, invoice, and checkout views.

Primary search intent covered by this README: `crypto payment gateway`, `multi-chain payment gateway`, `cryptocurrency payment processor`, `wallet provider API`, `merchant crypto checkout`, `static deposit address`, `blockchain payment gateway`, `HMAC webhook payment API`, `Go payment gateway`, `PostgreSQL ledger reconciliation`.

[Comparison of six payment providers and Gateway findings (Turkish)](docs/audits/kripto-odeme-karsilastirmasi.md) · [Integration guide](docs/integration-guide.md) · [Database maintenance](docs/production-migration-discipline.md) · [Feature coverage and limits (Turkish)](docs/feature-coverage.tr.md) · [WooCommerce plugin (Turkish)](integrations/woocommerce/README.md)

## Upgrading this release

Drain old writers and follow the [schema and balance maintenance procedure](docs/production-migration-discipline.md). Verify non-EVM withdrawal addresses and token identifiers against the original trusted records and re-enter them, including wildcard entries. Toggling an old entry alone does not revalidate it.

Legacy `/merchant.create` registrations lowercased passwords before hashing. Affected users can sign in with the stored lowercase spelling and rotate their password, or reset it. Current login checks preserve case. A development bootstrap never overwrites `.bootstrap_admin_password`. Set `ADMIN_PASSWORD` when starting with an empty database and a previous bootstrap file.

## What Does Gateway Do?

Gateway is designed for merchant, wallet, and exchange-style teams that need crypto payment infrastructure without building every chain, wallet, payment verification, ledger, and webhook component from scratch.

- Provides hosted checkout, invoice/payment links, static deposit addresses, and a `/api/v1` merchant API.
- Brings together address generation, address validation, transfer/sweep preparation, and checkout address monitoring for Bitcoin, Ethereum, TRON, Solana, Avalanche, BNB Chain, Base, Arbitrum, Unichain, and Chiliz.
- Hardens the integration contract with API keys, API secrets, HMAC signatures, timestamp checks, permission scopes, IP allowlists, and idempotency.
- Connects on-chain transaction events to durable chain facts, deposit processing, finality gates, ledger posting, payment matching, and a money event outbox.
- Sends signed webhook events to merchant systems and manages failed delivery records with retry, replay, and operator diagnostics surfaces.
- Exposes merchant and admin portals for domains, products, wallets, payments, webhooks, withdrawals, refunds, sweeps, and recovery operations.
- Makes money-movement risk visible through production readiness checks, provider health, migration discipline, signer policy, metrics, and observability controls.

## Problems It Solves

| Problem | Gateway Solution | Result |
| --- | --- | --- |
| Merchants want to accept crypto payments without building a separate checkout, wallet, payment verification, and webhook stack for every chain. | Hosted checkout, payment sessions, static deposit addresses, merchant API, and a multi-chain asset registry are built into one product. | Merchant integration becomes faster and less error-prone. |
| User-level deposit addresses are risky to generate and track manually. | Trust Wallet Core derives addresses for each wallet. A merchant can submit a known transaction hash for verification. | The gateway checks wallet ownership before crediting a deposit. |
| Teams cannot clearly answer whether an on-chain payment arrived, how many confirmations it has, or whether it was underpaid or overpaid. | Payment sessions, expected amounts, asset/chain matching, finality workers, and payment status events are used. | Payment state is visible to merchants, admins, and webhook consumers. |
| Network retries can create duplicate payments for the same order. | `Idempotency-Key` support works with request payload fingerprints. | Client retries become safer and duplicate invoice risk is reduced. |
| Merchant systems can miss money events when webhook callbacks fail. | Durable webhook delivery records, HMAC signatures, retry, replay, and diagnostics surfaces are provided. | Merchant callback delivery can be inspected and replayed. |
| Balances become hard to reconcile when transaction rows are treated as the only source of truth. | Ledger-derived balances, reserve reconciliation jobs, and the money event outbox provide a clearer accounting path. | Balance authority is explicit and drift/recovery work is visible. |
| Withdrawals, refunds, and sweeps carry private key, fee, nonce/UTXO, and operational approval risks. | Signer mode guards, chain resource policy, sweep jobs, refund/payout lifecycle states, and readiness gates separate the risky boundaries. | Controlled beta limits stay clear and production custody claims remain evidence-gated. |
| "Production-ready payment gateway" claims are often vague. | Controlled launch readiness levels, `/api/v1/common/readiness`, `/metrics`, runbooks, and audit documents define the current maturity level. | The line between beta, production gateway, wallet-provider custody, and exchange-grade tracking stays explicit. |

## Who Is It For?

- **Merchant and dealer teams:** Businesses that want to accept crypto, issue checkout links, generate static deposit addresses, and update their own systems through webhooks.
- **Developer integrators:** Teams that need a crypto payment API with API keys, HMAC signing, idempotency, hosted checkout, static wallets, and webhook contracts.
- **Wallet and exchange-style product teams:** Platforms that need user-level multi-chain deposit wallets, ledgers, reconciliation, withdrawals, refunds, sweeps, and provider health in one money core.
- **Operations and security teams:** Teams that need visibility into money movement, webhook backlog, signer readiness, provider lag, migration state, reconciliation drift, and admin recovery.

## Core Features

- Multi-chain HD wallet/address generation and address validation
- Hosted crypto checkout, invoice/payment links, QR codes, and websocket payment status
- Static deposit address API and user-level wallet infrastructure
- Merchant portal for domains, API credentials, products, invoices, withdrawals, and webhooks
- Admin panel for merchants, withdrawals, refunds, sweeps, webhook replay, recovery, and admin users
- `/api/v1` merchant API with API key, bearer token, HMAC request signing, permission scopes, and IP allowlists
- Idempotent payment creation and duplicate request protection
- Address lookups for open Bitcoin, EVM, Solana and TRON checkouts
- Durable chain facts, deposit fact processing, transaction finality, and payment matching
- Webhook delivery, retry, replay, diagnostics, and signed callback events
- Opt-in x402 v2 seller middleware for static HTTP resources and dynamic hosted checkout payments using exact EVM/Solana schemes
- Ledger, withdrawal request, refund, sweep job, price quote, provider health, and activity log models
- CoinGecko price service integration and custom token price overrides
- Prometheus-compatible `/metrics`, request observability, and readiness endpoints
- Swagger/OpenAPI output and integration documentation

## Supported Networks and Assets

Chain records live in `application/configuration/chains.go`. Asset records live in `application/configuration/assets.go`.

Supported networks:

- Bitcoin
- Ethereum
- TRON and TRON Nile testnet
- Solana
- Avalanche C-Chain
- BNB Chain
- Chiliz and Chiliz Spicy testnet
- Base
- Arbitrum One
- Unichain

Example registered assets:

- Native assets: BTC, ETH, TRX, SOL, AVAX, BNB, CHZ
- Stablecoins and wrapped tokens: USDT, USDC, WBTC, WETH, WBNB, WAVAX, WCHZ, WSOL
- ERC-20, SPL, and TRC-20 token records
- Project-specific registered tokens: TBT, CHZINU, PEPPER, COOLVIBES
- Wrapped token aliases: WBTC -> BTC, WETH -> ETH, WBNB -> BNB, WAVAX -> AVAX, WCHZ -> CHZ, WSOL -> SOL

## Payment Flow

1. A merchant account is created through the merchant portal, admin portal, or internal endpoints.
2. A merchant domain is configured with API key, API secret, webhook URL, webhook secret, and permission scopes.
3. The merchant creates an invoice/payment session through `/api/v1/payment/create`, hosted checkout, or the portal.
4. The customer selects a supported network and asset on the checkout screen.
5. Gateway creates the deposit address, expected amount, QR code, and realtime status channel for the payment session.
6. The gateway looks up incoming transfers for the selected address and asset, every five seconds while the pay page is open and less often after it closes.
7. The gateway independently verifies the transaction, destination, asset, amount, wallet ownership and required confirmations.
8. When the payment session matches the expected amount and asset, payment status is updated. Underpaid, overpaid, partial paid, or succeeded events can be emitted.
9. Ledger entries, deposit lifecycle, sweep/refund/payout jobs, and money event outbox flows progress idempotently.
10. The webhook notifier sends a signed event to the merchant callback URL. Failed attempts are managed through retry and replay.

### When deposit detection runs

An open payment page is checked every five seconds. Tabs with the same payment selection share a subscription on each server. After the last tab closes, the gateway keeps checking a payable checkout in the background: every 30 seconds in the first hour, then every 5 to 15 minutes. It also checks static addresses, and expired or canceled checkouts for 24 hours. A transfer to a closed checkout is recorded as a deposit but does not reopen the payment. Cancellation and a final outcome end tracking. A customer changing assets starts a new watch when the new pay page opens.

For aggregate payments, each finalized installment reduces the amount shown on the form and in QR codes that support amounts. The payment deadline stops new transfers. If an included transfer with at least one confirmation was verified before the deadline, the gateway can recheck that transaction for up to 24 more hours. A mempool transaction alone does not qualify.

There is no global chain scan, persistent scan cursor or block archive for checkout. Address providers see the public address being checked. Each check considers up to 10 candidate hashes. Provider delays, rate limits and bounded history can hide an older transfer. Automatic lookup covers direct native payments and supported token transfers. It excludes internal native transfers through contracts and wallets created through the wallet-provider API.

For a missed transfer or a standalone wallet, submit the known hash in the portal or use signed `POST /api/v1/transaction/rescan` with the `transaction:rescan` scope. The operation checks that one transaction and can record canonical block evidence. Confirm the payment outcome before fulfillment. See [checkout discovery, providers and recovery](docs/chain-fact-boundary.md).

### Checkout visitor IP and country

Payment links and hosted checkout sessions record the first available visitor IP while the payment is open. Creating a payment through the API does not record the merchant server's IP. The merchant and admin panels keep showing this address after cancellation. A country is an estimate based on the network address. Private and loopback addresses have no country. Closed payments without a recorded IP remain blank.

By default Gateway uses the direct connection. Behind a reverse proxy, set `CHECKOUT_TRUSTED_PROXY_CIDRS` to a comma-separated list of the proxy addresses in CIDR notation. Only include proxies you control. Each proxy must append its peer to `X-Forwarded-For` or remove that header and overwrite `X-Real-IP`. Gateway reads the chain from right to left until the first untrusted address.

Country lookup runs locally with [iploc](https://github.com/phuslu/iploc). Update the module and rebuild to refresh the data. This product includes [IP2Location LITE data](https://lite.ip2location.com/database/ip-country) available from [IP2Location](https://www.ip2location.com/) under [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/).

## Product Readiness

Gateway is currently positioned for controlled merchant/dealer beta evaluation. Production payment gateway, wallet-provider custody, and exchange-grade tracking claims are gated by separate readiness levels. In particular, production custody must not rely on an in-process software signer. KMS, HSM, MPC, Vault, or an equivalent external signer adapter, reconciliation evidence, compliance scope, and operational runbooks must be completed before holding high-volume customer funds.

Detailed readiness and operating boundaries:

- [Controlled Launch Readiness](docs/controlled-launch-readiness.md)
- [Product Readiness Audit](docs/product-readiness-audit.md)
- [Payment Gateway Wallet Provider Audit](docs/payment-gateway-wallet-provider-audit.md)
- [Integration Guide](docs/integration-guide.md)
- [Money Path Observability Runbook](docs/money-path-observability-runbook.md)
- [Sweep Operations Runbook](docs/sweep-operations-runbook.md)

## Developer Documentation

Developer-focused contribution and extension notes live in [Developer Guide](docs/developer-guide.md). It covers the local development loop, code ownership boundaries, common change checklists, migrations, workers, API changes, asset/chain additions, tests, and PR expectations.

## Project Structure

```text
.
├── api/
│   ├── handlers/          # HTTP handlers for checkout, merchant portal, admin, and v1 API
│   ├── middleware/        # Security headers, observability, CORS, and rate limiting
│   ├── router/            # Action router helpers
│   └── routes/            # Fiber routes and Swagger routes
├── application/
│   └── configuration/     # Chain factory and asset registry configuration
├── asset/                 # Asset types, deployment records, and registry
├── blockchain/            # Chain interface, factory, walletcore provider, and chain implementations
├── constants/             # Command, product, webhook event, and chain constants
├── contracts/             # ERC20 and Multicall bindings
├── docs/                  # Integration, readiness, runbook, audit, and Swagger/OpenAPI output
├── helpers/               # Encryption, credentials, and utility helpers
├── models/                # GORM models
├── repositories/          # Database access layer
├── services/              # Deposit, pricing, realtime, reconciliation, tx rescan, system, and webhook services
├── static/                # Chain and coin images
├── types/                 # Request/response DTOs
├── views/                 # Merchant portal, admin, gateway, and invoice HTML views
└── workers/               # Background worker supervision and shutdown
```

## Requirements

- Go `1.25.4+`
- A writable local directory for SQLite, or an existing PostgreSQL server
- Node.js and npm, used for Tailwind CSS output
- Git submodule support and Trust Wallet Core source code
- Native Trust Wallet Core library build, including CGo, clang/cmake, and `scripts/build_wallet_core.sh`
- Access to the chain RPC and the address index for each enabled network

## Installation

Clone the repository with the Trust Wallet Core submodule:

```bash
git clone --recurse-submodules <repo-url> gateway
cd gateway
```

If the repository was cloned without submodules or the submodule directory is empty, run:

```bash
git submodule update --init --recursive third_party/trustwallet/wallet-core
```

If submodule URL metadata needs to be refreshed in an existing clone, run:

```bash
git submodule sync --recursive
git submodule update --init --recursive third_party/trustwallet/wallet-core
```

After the submodule is ready, this file should exist:

```bash
test -f third_party/trustwallet/wallet-core/samples/go/go.mod
```

Because `go.mod` contains `replace tw => ./third_party/trustwallet/wallet-core/samples/go`, running `go mod download`, `go test`, or `go run .` before initializing the submodule will fail with:

```text
tw@v0.0.0: replacement directory ./third_party/trustwallet/wallet-core/samples/go does not exist
```

The fix is to initialize the submodule, not to use the fallback:

```bash
git submodule update --init --recursive third_party/trustwallet/wallet-core
```

Trust Wallet Core is required for this project. Mnemonic validation, HD private key derivation, chain address generation, and money movement signing paths depend on Trust Wallet Core. The `walletcorefallback` build tag is only for narrow local debugging and must not be used for payments, withdrawals, refunds, sweeps, or production runs.

Install dependencies and build the native Trust Wallet Core libraries:

```bash
go mod download
npm install
./scripts/build_wallet_core.sh
npm run build:css
```

On macOS, `./scripts/build_wallet_core.sh` runs `tools/install-sys-dependencies-mac`. On Linux, it runs `tools/install-sys-dependencies-linux`. Then it runs Trust Wallet dependency, Rust dependency, native generated file, and CMake build steps. Wallet generation and transfer signing should not be expected to work before this build completes.

Prepare the `.env` file:

```bash
cp .env.sample .env
```

Minimal local `.env` example:

```env
DATABASE_DRIVER=sqlite
DATABASE_URL=sqlite:///absolute/path/to/gateway-dev.db
PORT=":3001"
APP_ENV=development
GATEWAY_LOG_FORMAT=text
GATEWAY_LOG_LEVEL=info
HTTP_READ_TIMEOUT=15s
HTTP_WRITE_TIMEOUT=30s
HTTP_IDLE_TIMEOUT=60s
CORS_ALLOWED_ORIGINS=http://localhost:3001
ALLOW_PRIVATE_WEBHOOK_URLS=true
ALLOW_AUTOMIGRATE_IN_PRODUCTION=false
SIGNER_MODE=software
ALLOW_SOFTWARE_SIGNER_IN_PRODUCTION=false
METRICS_BEARER_TOKEN=
# PROVIDER_HEALTH_INTERVAL=1m
PROVIDER_HEALTH_TIMEOUT=8s
PROVIDER_HEALTH_STALE_LAG_BLOCKS=3
PROVIDER_FAILOVER_STRATEGY=prefer_healthy
MASTER_KEY=32-byte-or-longer-secret
PORTAL_JWT_SECRET=32-byte-or-longer-portal-jwt-secret
MNEMONIC_PHRASE="your bip39 mnemonic phrase"
ADMIN_EMAIL=admin@example.com
ADMIN_PASSWORD=change-this-password
ADMIN_NAME=Gateway Admin
TRON_GRPC_ENDPOINTS=grpc.trongrid.io:50051
TRON_TESTNET_JSONRPC_URLS=https://nile.trongrid.io/jsonrpc
TRON_TESTNET_HTTP_ENDPOINTS=https://nile.trongrid.io
TRON_TESTNET_GRPC_ENDPOINTS=grpc.nile.trongrid.io:50051
TRON_TESTNET_SWEEP_ADDRESS=
```

Replace the sample SQLite path with an absolute path in an existing, private directory outside the web root. Run a single local writer. The standard build also accepts existing PostgreSQL URLs or keyword DSNs. For an existing server, keep its `DATABASE_URL` and clear `DATABASE_DRIVER` or set it to `postgres`. Switching the driver selects another database and leaves existing data in place.

Run database migrations:

```bash
go run . -migrate
```

Add seed data:

```bash
go run . -seed
```

Run migration and seed together:

```bash
go run . -install
```

Start the application:

```bash
go run .
```

For development with automatic Go and HTML reloads, use Air:

```bash
go install github.com/air-verse/air@latest
npm run dev
```

Air runs the app on the `PORT=:3001` value from `.env`. Open the browser through the Air proxy at `http://localhost:3000` for auto-refresh. With `APP_ENV=development`, Fiber reloads HTML templates on every render and disables static asset caching. If you change `PORT`, also update `proxy.app_port` in `.air.toml`. If you are changing Tailwind source CSS, run the watcher in a second terminal:

```bash
npm run dev:css
```

Temporary port override example:

```bash
PORT=:3001 go run .
```

`go run .` loads the `.env` file during application startup. Environment variables already set in the shell take precedence over `.env` values. `PORT` must use Fiber listen-address format, for example `:3001`.

## Environment Variables

Parameter formats:

| Format | Description |
| --- | --- |
| Duration | Uses Go duration format. Example: `30s`, `5m`, `1h`. |
| RPC list | Comma-separated URL list. Example: `https://rpc-1,https://rpc-2`. |
| Amount/raw unit | Gas, fee, prefund, and transfer policy values are in the smallest unit of the chain, such as wei, sun, lamports, or sat/vbyte. |
| Chain name | In environment variable names, chain names are uppercase and dashes become underscores. Example: `CHILIZ_SPICY_RPC_URLS`. |

Required or critical variables:

| Variable | Description |
| --- | --- |
| `DATABASE_DRIVER` | Optional. Use `sqlite` for a local file or `postgres` / `postgresql` for the server driver. Omit to infer the driver from the URL. |
| `DATABASE_URL` | Required. Use `sqlite:///absolute/path/to/gateway-dev.db`, a PostgreSQL URL, or a PostgreSQL `key=value` DSN. |
| `PORT` | Fiber listen address. Example: `:3001`. |
| `APP_ENV` | Runtime environment. Some security checks become stricter when set to `production`. Use `development` for local work. |
| `ALLOW_PRIVATE_WEBHOOK_URLS` | Allows webhook delivery to `localhost`, `127.0.0.1`, or private network IPs during local development. Ignored when `APP_ENV=production`. |
| `ALLOW_AUTOMIGRATE_IN_PRODUCTION` | Default is `false`. Startup `AutoMigrate` does not run in production unless this is temporarily enabled in a controlled maintenance window. |
| `GATEWAY_DB_MIGRATION_VERSION` | Evidence of the latest applied versioned GORM migration artifact. In production, it must match `services/dbmigrations.LatestID()`. |
| `SIGNER_MODE` | `software`, `kms`, `hsm`, `mpc`, `vault`, or another external custody mode. `software` is for development only; production signing and watch-only address derivation fail closed without an active external custody adapter. |
| `ALLOW_SOFTWARE_SIGNER_IN_PRODUCTION` | Legacy risk marker. Even if `true`, software signing is not allowed under `APP_ENV=production` and does not pass production readiness. |
| `METRICS_BEARER_TOKEN` | Bearer token for the `/metrics` Prometheus endpoint. Required in production; if empty, the endpoint returns `503`. |
| `PROVIDER_HEALTH_INTERVAL` | Periodic probes run in production, normally every `1m`. In development they are off unless you set an interval, `PROVIDER_HEALTH_REQUIRE_HASH=1` or `PROVIDER_FAILOVER_STRATEGY=fail_closed`. Reserve checks and withdrawal verification run independently. |
| `PROVIDER_HEALTH_TIMEOUT` | Timeout for a single provider probe. Default: `8s`. |
| `PROVIDER_HEALTH_STALE_LAG_BLOCKS` | Block/slot lag threshold used to mark a provider stale/degraded relative to the reference head in the same chain. Default: `3`. |
| `PROVIDER_FAILOVER_STRATEGY` | `observe` only reports. `prefer_healthy` moves healthy providers earlier in `RPCs()`. `fail_closed` also enables periodic health checks in development. |
| `PROVIDER_HEALTH_REQUIRE_HASH` | If `true`, provider snapshots without hash evidence are marked degraded. Hash evidence may remain unavailable for some chain families. |
| `PORTAL_JWT_SECRET` | JWT signing secret for merchant/admin portal mutations. Must be stable in production. Falls back to `DEALER_SESSION_SECRET`, `SESSION_SECRET`, or `MASTER_KEY` when missing. |
| `DEALER_SESSION_SECRET` / `SESSION_SECRET` | Fallback secrets for merchant/admin session signing. Production must not fall back to random runtime secrets. |
| `MASTER_KEY` | Used for API secret, webhook secret, and credential encryption. |
| `MNEMONIC_PHRASE` | Mnemonic used by Trust Wallet Core for BIP39 validation, HD wallet generation, and development signing. Under `APP_ENV=production`, the application process does not use mnemonic/private-key helpers; production custody must stay behind the external adapter boundary. |
| `ADMIN_EMAIL` | Bootstrap admin account email. |
| `ADMIN_PASSWORD` | Bootstrap admin account password. |
| `ADMIN_NAME` | Bootstrap admin display name. |

Optional service variables:

| Variable | Default / Description |
| --- | --- |
| `GATEWAY_LOG_FORMAT` | `json` or `text`. If empty, production uses `json`; other environments use `text`. |
| `GATEWAY_LOG_LEVEL` | `debug`, `info`, `warn`, or `error`. Default: `info`. |
| `HTTP_READ_TIMEOUT` | HTTP request read timeout. Default: `15s`. |
| `HTTP_WRITE_TIMEOUT` | HTTP response write timeout. Default: `30s`. |
| `HTTP_IDLE_TIMEOUT` | Keep-alive idle timeout. Default: `60s`. |
| `CORS_ALLOWED_ORIGINS` | Comma-separated allowed origin list. Empty-origin requests are allowed. |
| `API_KEY_RATE_LIMIT_PER_MINUTE` | Per-minute limit for `/api/v1`. Default: `120`. |
| `X402_ENABLED` | Enables generic static x402 seller routes. Payment-link x402 is configured per link in the merchant panel/API. Default: `false`. |
| `X402_FACILITATOR_URL` | x402 facilitator URL. Default: `https://x402.org/facilitator` (testnet facilitator). |
| `X402_NETWORKS` / `X402_NETWORK` | Comma-separated CAIP-2 networks accepted by x402. Default: `eip155:84532` (Base Sepolia). This integration supports EVM (`eip155:*`) and Solana (`solana:*`) exact payments. |
| `X402_PAY_TO` | Fixed receiving address for generic static x402 routes. A network-specific override can be set with `X402_PAY_TO_EIP155_84532` or `X402_PAY_TO_SOLANA_<reference>`. Do not set this for payment-link mode. |
| `X402_PRICE` | Fixed exact-scheme price for generic static routes, for example `$0.001`. |
| `X402_ROUTES` | Comma-, semicolon-, or newline-separated generic static route patterns, for example `GET /your-paid-route`. Only registered application routes should be listed. |
| `X402_ROUTE_DESCRIPTION` / `X402_SERVICE_NAME` | Optional metadata included in x402 payment requirements. |
| `X402_SYNC_FACILITATOR_ON_START` | Synchronizes facilitator-supported schemes on startup. Default: `true`; required for facilitator-provided Solana fee-payer metadata. |
| `X402_TIMEOUT` | Timeout for facilitator verification and settlement. Default: `30s`. |
| `WEBHOOK_RETRY_INTERVAL` | Webhook retry worker interval. Default: `30s`. |
| `WEBHOOK_MAX_ATTEMPTS` | Maximum webhook delivery attempts. |
| `WEBHOOK_RETRY_BACKOFF_BASE` | Initial duration for webhook retry exponential backoff. |
| `WEBHOOK_RETRY_BACKOFF_MAX` | Maximum duration for webhook retry exponential backoff. |
| `WEBHOOK_DELIVERY_CLAIM_TIMEOUT` | Timeout for claimed webhook delivery locks. |
| `TRANSACTION_FINALITY_INTERVAL` | Pending transaction finality worker interval. Default: `20s`. |
| `DEPOSIT_FACT_INTERVAL` | Processing interval for stored deposit facts, default `10s`. Active checkout lookups run independently. |
| `SWEEP_JOB_INTERVAL` | Sweep worker interval. Default: `15s`. |
| `SWEEP_JOB_LOCK_TIMEOUT` | Sweep job lock timeout. Values below the minimum execution timeout are raised to the safe minimum. |
| `SWEEP_PREFUND_RETRY_AFTER` | Wait time before retrying a failed sweep prefund. Default: `10m`. |
| `RECONCILIATION_INTERVAL` | Ledger/reserve reconciliation worker interval. Default: `5m`. |
| `RESERVE_RECONCILIATION_LIMIT` | Reserve reconciliation batch limit. Default: `200`, maximum: `1000`. |
| `GATEWAY_SHUTDOWN_TIMEOUT` | Graceful shutdown timeout. Default: `5s`. |
| `GATEWAY_VERBOSE_EVENTS` | Enables detailed chain event logs. Accepts `true`, `1`, `yes`, `on`, or `verbose`. |
| `FINALITY_CONFIRMATIONS_DEFAULT` | Default confirmation fallback. |
| `CHAIN_<id>_CONFIRMATIONS` | Chain ID-specific confirmation override. |
| `<CHAIN_NAME>_CONFIRMATIONS` | Chain slug-specific confirmation override. Example: `ETHEREUM_CONFIRMATIONS`. |
| `CHAIN_<id>_WATCH_INDEX_URL` | Optional address index for Bitcoin (Esplora API base), TRON (TronGrid root), Chiliz (Blockscout API endpoint) or other EVM networks (SQD dataset root). Solana uses its regular RPC. |
| `CHAIN_<id>_WATCH_RPC_URL` | Pin ERC-20 discovery to a dedicated `eth_getLogs` endpoint. With only an index override, EVM discovery uses that index for both tokens and native transfers. Verification uses regular chain RPCs. |
| `COINGECKO_BASE_URL` | CoinGecko API URL. Default: `https://api.coingecko.com/api/v3`. |
| `COINGECKO_CACHE_TTL` | Price cache duration. |
| `COINGECKO_RATE_LIMIT_COOLDOWN` | Cooldown after CoinGecko rate limits. |
| `COINGECKO_API_KEY` | CoinGecko API key. |
| `PRICE_<SYMBOL>_<CURRENCY>` | Custom token price when CoinGecko does not provide it. Example: `PRICE_PEPPER_USD=0.0001`. |
| `OIDC_AUTHORITY` / `OIDC_ISSUER_URL` | OIDC discovery authority/issuer URL. |
| `OIDC_AUTH_URL` | OIDC authorization endpoint override. |
| `OIDC_TOKEN_URL` | OIDC token endpoint override. |
| `OIDC_USERINFO_URL` | OIDC userinfo endpoint override. |
| `OIDC_CLIENT_ID` | Client ID for merchant portal OIDC login. |
| `OIDC_CLIENT_SECRET` | Client secret for merchant portal OIDC login. |
| `OIDC_REDIRECT_URI` | OIDC callback URL. |
| `OIDC_PROVIDER_NAME` | OIDC provider name. |
| `OIDC_SCOPES` | OIDC scope list. |
| `OIDC_PROMPT` | OIDC prompt parameter. |

RPC variables:

| Format | Description |
| --- | --- |
| `<CHAIN_NAME>_RPC_URLS` | Comma-separated RPC list. Example: `ETHEREUM_RPC_URLS`. |
| `CHAIN_<id>_RPC_URLS` | Chain ID-specific RPC list. Example: `CHAIN_1_RPC_URLS`. |
| `BSC_RPC_URLS`, `BINANCE_RPC_URLS` | BNB Chain alias RPC variables. |
| `BITCOIN_RPC_URLS` / `CHAIN_0_RPC_URLS` | Bitcoin endpoints. Include an Esplora-compatible API for address and transaction queries. |
| `TRON_JSONRPC_URLS` | TRON JSON-RPC endpoint list. |
| `TRON_HTTP_ENDPOINT` / `TRON_HTTP_ENDPOINTS` | TRON HTTP API endpoint settings. |
| `TRON_GRPC_ENDPOINT` / `TRON_GRPC_ENDPOINTS` | TRON gRPC endpoints for provider health checks. |
| `TRON_TESTNET_JSONRPC_URLS` | TRON Nile testnet JSON-RPC endpoint list. Override this to use Shasta or another TRON testnet. |
| `TRON_TESTNET_HTTP_ENDPOINT` / `TRON_TESTNET_HTTP_ENDPOINTS` | TRON Nile testnet HTTP API endpoint settings. Override this to use Shasta or another TRON testnet. |
| `TRON_TESTNET_GRPC_ENDPOINT` / `TRON_TESTNET_GRPC_ENDPOINTS` | TRON testnet gRPC endpoints for provider health checks. |
| `TRON_PRO_API_KEY` | Optional TRON API access key. |

Gas, fee, sweep, and prefund settings:

| Variable | Description |
| --- | --- |
| `EVM_GAS_THRESHOLD_WEI` | EVM wallet gas threshold. |
| `EVM_GAS_PREFUND_WEI` | EVM prefund amount. |
| `EVM_MAX_GAS_PRICE_WEI` | Upper bound for EVM gas price policy. |
| `<CHAIN_NAME>_SWEEP_ADDRESS` | Chain-specific sweep target address. Example: `ETHEREUM_SWEEP_ADDRESS`. |
| `EVM_SWEEP_ADDRESS` | Fallback sweep address for all EVM chains. |
| `SWEEP_ADDRESS` | General sweep fallback address for Bitcoin, EVM, Solana, and TRON. |
| `BITCOIN_SWEEP_ADDRESS` / `BTC_SWEEP_ADDRESS` | Bitcoin sweep target address. |
| `BITCOIN_MIN_FEE_RATE_SAT_PER_VBYTE` | Lower bound for Bitcoin fee rate. Default: `1`. |
| `BITCOIN_MAX_FEE_RATE_SAT_PER_VBYTE` | Upper bound for Bitcoin fee rate. Default: `10000`. |
| `BITCOIN_FEE_RATE_SAT_PER_VBYTE` | Bitcoin transaction fee rate. Default: `10`. |
| `TRON_GAS_THRESHOLD_SUN` | TRON gas threshold. |
| `TRON_GAS_PREFUND_SUN` | TRON prefund amount. |
| `TRON_TRC20_FEE_LIMIT_SUN` | TRC-20 transfer fee limit. Default: `50000000`. |
| `TRON_NATIVE_SWEEP_FEE_SUN` | TRON native sweep fee reserve. Default: `1100000`. |
| `TRON_SWEEP_ADDRESS` / `TRX_SWEEP_ADDRESS` | TRON sweep target address. |
| `TRON_TESTNET_SWEEP_ADDRESS` / `TRX_TESTNET_SWEEP_ADDRESS` / `NILE_SWEEP_ADDRESS` / `TRON_NILE_SWEEP_ADDRESS` / `SHASTA_SWEEP_ADDRESS` | TRON testnet sweep target address. |
| `SOLANA_GAS_THRESHOLD_LAMPORTS` | Solana gas threshold. |
| `SOLANA_GAS_PREFUND_LAMPORTS` | Solana prefund amount. |
| `SOLANA_TRANSFER_FEE_LAMPORTS` | Solana transfer fee. Default: `5000`. |
| `SOLANA_SWEEP_ADDRESS` | Solana sweep target address. |

## HTTP Interfaces

Main web screens:

- `/` - Merchant portal home
- `/products/plugins` and `/downloads/gateway-crypto.zip` – WooCommerce setup and plugin package
- `/help/guides` and `/help/status` – setup guides and payment tracking
- `/help/contact` and `/admin/support` – public contact form and restricted support inbox
- `/merchant/login` - Merchant portal login
- `/merchant/register` - Merchant registration
- `/merchant/dashboard` - Merchant dashboard
- `/merchant/onboarding` - Onboarding screen
- `/admin/login` - Admin login
- `/admin` - Admin dashboard
- `/payment-links/:token` - Payment link
- `/checkout/:token` - Checkout screen
- `/checkout/:token/pay` - Payment screen
- `/checkout/:token/ws` - Checkout websocket status channel
- `/checkout/:token/qr.png` - Payment QR code
- `/checkout/:token/status.json` - Checkout status JSON
- `/invoice/:token` - Invoice screen

## x402 HTTP Payments

The gateway can act as an opt-in x402 v2 seller for existing Fiber routes and for the hosted checkout flow. x402 is disabled by default and does not replace the merchant API key, HMAC, or portal authentication flows.

The integration uses the official [`x402-foundation/x402` Go SDK](https://github.com/x402-foundation/x402/tree/main/go) through a Fiber-to-`net/http` adapter. It supports the `exact` scheme for EVM and Solana networks:

Protocol references: [`HTTP 402 core concepts`](https://docs.x402.org/core-concepts/http-402) and the [`seller quickstart`](https://docs.x402.org/getting-started/quickstart-for-sellers).

1. An unpaid request receives `402 Payment Required` with a Base64-encoded `PAYMENT-REQUIRED` header.
2. The buyer signs the payment and retries with `PAYMENT-SIGNATURE`.
3. The facilitator verifies and settles the payment.
4. A successful response includes `PAYMENT-RESPONSE` settlement details.

There are two seller modes:

- Generic static resources: protect only the routes in `X402_ROUTES`; `X402_PAY_TO` and `X402_PRICE` are fixed deployment values.
- Payment links: enable x402 while creating the link in the merchant panel, or send `x402_enabled` to the payment-link API. The checkout asset selection supplies the network and token; the middleware loads the `PaymentSession` by checkout token and dynamically uses `DepositAddress` as `payTo`, `SelectedToken` as the asset, and `ExpectedAmountRaw` as the amount. `X402_PAY_TO`, `X402_PRICE`, and checkout route env variables are not used.

Enable it with deployment configuration (the default Base Sepolia values are intended for testing):

```env
X402_ENABLED=true
X402_FACILITATOR_URL=https://x402.org/facilitator
X402_NETWORKS=eip155:84532
X402_PAY_TO=0x1111111111111111111111111111111111111111
X402_PRICE=$0.001
X402_ROUTES=GET /payment-links/*
X402_SYNC_FACILITATOR_ON_START=true
X402_TIMEOUT=30s
```

For a merchant payment link, select x402 in the link creation form (fixed-amount links only):

```json
{
  "x402_enabled": true
}
```

The network is derived from the token asset selected in checkout, so there is no duplicate network setting on the payment link. x402 exact checkout requires a selected token asset (for example USDC); native ETH/SOL/BTC selections and donation links continue through the regular checkout payment flow.

`X402_ROUTES` must point to generic routes that are actually registered by the gateway. Multiple generic routes can be separated with commas, semicolons, or newlines. The payment-link checkout route is mounted automatically and is controlled by the link's x402 setting. Generic multi-network resources use `X402_NETWORKS` in CAIP-2 form and can provide network-specific receivers such as `X402_PAY_TO_SOLANA_<genesis-hash>`.

The middleware synchronizes the facilitator-supported scheme list on startup by default; this is needed for facilitator-provided Solana fee-payer metadata. Set `X402_SYNC_FACILITATOR_ON_START=false` only when startup must not contact the facilitator and the configured networks do not need that metadata. Request-time verification and settlement still use the configured facilitator. If x402 is enabled with invalid configuration, the middleware is not attached and the configuration error is logged. Generic x402 settlements go directly to the resource server. Checkout transfers use the session’s deposit address. If the pay page stays closed, verify a known transfer using the transaction rescan action.

Legacy/internal command endpoint examples:

- `POST merchant.create`
- `POST merchant.fetch`
- `POST merchant.domain.create`
- `POST merchant.wallet.create`
- `POST system.withdraw`
- `POST system.sweep`
- `POST /payments/create`

## V1 Merchant API

Detailed integration guide: [`docs/integration-guide.md`](docs/integration-guide.md)

`/api/v1` read endpoints use an API key or bearer token:

```http
X-API-Key: <domain-api-key>
```

or:

```http
Authorization: Bearer <domain-api-key>
```

POST endpoints that create money movement or operations also require HMAC signing:

```http
X-API-Key: <domain-api-key>
X-API-Secret: <domain-api-secret>
X-Gateway-Timestamp: <unix_seconds>
X-Gateway-Signature: sha256=<hmac_sha256(method + path/query + timestamp + raw_body)>
```

Common endpoints:

- `GET /api/v1/common/status`
- `GET /api/v1/common/readiness`
- `GET /api/v1/common/balance`
- `GET /api/v1/common/prices`
- `GET /api/v1/common/currencies`
- `GET /api/v1/common/fiat-currencies`
- `GET /api/v1/common/networks`

Wallet provider endpoints:

- `POST /api/v1/wallet/create`
- `GET /api/v1/wallet/info`
- `GET /api/v1/wallet/addresses`
- `GET /api/v1/wallet/list`
- `GET /api/v1/wallet/balance`
- `GET /api/v1/wallets`

Payment endpoints:

- `POST /api/v1/payment/create`
- `POST /api/v1/payment/white-label`
- `POST /api/v1/payment/link/create`
- `GET /api/v1/payment/links`
- `POST /api/v1/payment/link/deactivate`
- `POST /api/v1/payment/cancel`
- `POST /api/v1/payment/static-address`
- `GET /api/v1/payment/static-addresses`
- `GET /api/v1/payment/info`
- `GET /api/v1/payment/history`
- `GET /api/v1/payment/statistics`
- `GET /api/v1/payment/currencies`
- `GET /api/v1/payment/status-table`
- `GET /api/v1/webhook/deliveries`
- `POST /api/v1/webhook/replay`

Filter history by date, order, user, chain, asset and status. Use `format=csv` to download the current page. Signed cancellation requires `payment:cancel` and signed replay requires `webhook:manage`.

Payout endpoints:

- `POST /api/v1/payout/create`
- `GET /api/v1/payout/info`
- `GET /api/v1/payout/history`
- `GET /api/v1/payout/status-table`

Refund endpoints:

- `POST /api/v1/refund/create`
- `GET /api/v1/refund/info`
- `GET /api/v1/refund/history`

Example payment creation request:

```bash
curl -X POST http://localhost:3001/api/v1/payment/create \
  -H "Content-Type: application/json" \
  -H "X-API-Key: <api-key>" \
  -H "X-API-Secret: <api-secret>" \
  -H "X-Gateway-Timestamp: <unix_seconds>" \
  -H "X-Gateway-Signature: sha256=<signature>" \
  -H "Idempotency-Key: order-2024-001" \
  -d '{
    "order_id": "ORD-2024-001",
    "amount": "25.00",
    "currency": "USD",
    "description": "Product purchase",
    "user_id": "customer_42",
    "success_url": "https://example.com/success",
    "cancel_url": "https://example.com/cancel"
  }'
```

Example static address creation request:

```bash
curl -X POST http://localhost:3001/api/v1/payment/static-address \
  -H "Content-Type: application/json" \
  -H "X-API-Key: <api-key>" \
  -H "X-API-Secret: <api-secret>" \
  -H "X-Gateway-Timestamp: <unix_seconds>" \
  -H "X-Gateway-Signature: sha256=<signature>" \
  -d '{
    "user_id": "customer_42",
    "chain_id": 1,
    "symbol": "USDT",
    "label": "Main wallet"
}'
```

Example wallet provider wallet creation request:

```bash
curl -X POST http://localhost:3001/api/v1/wallet/create \
  -H "Content-Type: application/json" \
  -H "X-API-Key: <api-key>" \
  -H "X-API-Secret: <api-secret>" \
  -H "X-Gateway-Timestamp: <unix_seconds>" \
  -H "X-Gateway-Signature: sha256=<signature>" \
  -d '{
    "user_id": "customer_42",
    "product_id": "wallet"
  }'
```

## Swagger

Swagger UI:

- `/swagger/*`
- `/docs/*`

Regenerate Swagger output:

```bash
swag init -g main.go -o docs
```

## Database

In development, migrations are managed by `AutoMigrate` in `services/database/database.go` for these main tables:

- `chain_states`
- `blocks`
- `chain_facts`
- `deposits`
- `domains`
- `merchants`
- `transactions`
- `ledger_entries`
- `transaction_locks`
- `support_requests`
- `wallets`
- `products`
- `payment_sessions`
- `idempotency_keys`
- `money_event_outboxes`
- `webhook_deliveries`
- `sweep_jobs`
- `withdrawal_requests`
- `refunds`
- `price_quotes`
- `reconciliation_jobs`
- `activity_logs`
- `provider_health_snapshots`
- `wallet_address_lookups`
- `admins`

Gateway generates new UUIDs in Go. The GORM driver preserves existing PostgreSQL JSON storage. The SQLite driver uses one connection per pool for local work. The `sqliteonly` build tag excludes the server driver. For a local test run, leave `TEST_DATABASE_URL` unset and use `go test -tags sqliteonly ./...`.

In production, startup normally runs `VerifySchema`. Back up the database, rehearse on a copy and stop **all** writers before migrating. Old and new releases coordinate writes differently. GORM callbacks protect ledger writes within Gateway. Keep direct database writers restricted and verify any pre-existing ledger triggers separately. Follow the [migration and balance checklist](docs/production-migration-discipline.md) before restoring traffic.

## Workers

The application starts these background processes:

- One startup pass to fill missing addresses and verify wallet ownership records
- Bootstrap admin account creation
- Webhook retry worker
- Payment session expiry worker
- Deposit fact processing worker
- Pending transaction finality worker
- Ledger/reserve reconciliation worker
- One deposit watcher for each registered network

An active checkout normally checks the selected address every five seconds and backs off after provider errors. The WebSocket subscription keeps the watch active. When disconnected, the pay page can request a single check through a status poll. Background checks cover addresses with no open page. Only a verified transfer meeting the confirmation requirement enters the deposit transaction. Merchant and checkout updates follow a successful commit. Existing fact processing, outbound confirmation, reconciliation and provider health checks run separately.

Use `GET /api/v1/common/readiness` to validate gateway and wallet-provider readiness in live environments. The endpoint checks database access, production migration policy and `GATEWAY_DB_MIGRATION_VERSION` evidence, signer generation gates, backlog/drift state, all chain records, registered chain workers, Trust Wallet Core HD wallet derivation, and latest provider health snapshots. It returns `503` when dependencies are missing or broken. Provider health workers do not store raw RPC URLs or expose them through readiness/metric output. A healthy worker does not guarantee that a particular address index has caught up.

Use `GET /metrics` for Prometheus-compatible operational metrics. The endpoint returns gauges for money event outbox backlog, webhook delivery backlog, sweep job backlog, withdrawal/refund backlog, reconciliation drift, chain worker count, chain state block/slot, provider health/lag/latency/failover, wallet address lookup row count, migration/signer readiness, and external signer adapter readiness. In production, `Authorization: Bearer <METRICS_BEARER_TOKEN>` is required. Runbook: `docs/money-path-observability-runbook.md`.

Every HTTP response carries `X-Request-ID`. Request logs are limited to method, path, route, status, duration, error type, and request id. Query strings, request bodies, `Authorization`, API keys, signatures, and secret values are not logged. Panics return a sanitized `500` response with `request_id`.

## Security Notes

- Load `MASTER_KEY` and session secrets from the production secret manager. Use `MNEMONIC_PHRASE` only for local development and tests.
- After [migrating the database](docs/production-migration-discipline.md), run `./gateway -check-production` to verify settings, schema and external address derivation on each network. This command sends no transactions. See the [launch checks](docs/controlled-launch-readiness.md) and the [server setup](docs/production-deployment.md).
- Production startup requires current migration evidence and refuses to run with `ALLOW_AUTOMIGRATE_IN_PRODUCTION=true`.
- `/metrics` should be exposed in production only behind a private network or reverse proxy allowlist and must require `METRICS_BEARER_TOKEN`.
- Production custody cannot use in-process software signing or local private-key signing. Do not hold high-volume customer funds before KMS/HSM/MPC/Vault or an equivalent external signer adapter completes chain-specific signing.
- Admin passwords must be strong and unique.
- Merchant portal/admin forms and public API endpoints must be additionally validated with portal JWT, rate limit, and reverse proxy settings before production.
- Webhook signatures are designed to be verified through `X-Gateway-Signature`, `X-Gateway-Timestamp`, and `X-Gateway-Event` headers.
- Public access must use HTTPS, secure cookie settings, and a restricted CORS origin list.

## Development Commands

Go tests:

```bash
go test ./...
```

Exchange webhook/balance integration smoke test:

```bash
cd ../exchange
./scripts/smoke_gateway_deposit.sh
```

This test does not require admin login. Gateway decrypts the domain webhook secret, sends a signed BTC deposit to the exchange callback, and verifies that the balance increases in the exchange database.

If the Trust Wallet Core submodule is not ready, first run `git submodule update --init --recursive third_party/trustwallet/wallet-core`. If the native build is not ready, run `./scripts/build_wallet_core.sh`. The `walletcorefallback` build tag is only for narrow local debugging and must not be used for production wallet generation or transfer signing.

CSS build:

```bash
npm run build:css
```

Swagger build:

```bash
swag init -g main.go -o docs
```

Migration:

```bash
go run . -migrate
```

Application:

```bash
go run .
```

## Adding a New Chain or Token

To add a new chain:

1. Add a chain implementation under `blockchain/chains/` or use the existing EVM-compatible implementation.
2. Add chain ID and slug information to `constants/chains.go`.
3. Register the chain in the factory inside `application/configuration/chains.go`.
4. Implement a bounded lookup for the selected recipient in `services/txrescan` and test transaction verification, confirmation and cancellation.
5. Add the corresponding chain image under `static/chains/`.

To add a new token:

1. Register the token type with the appropriate constructor in `asset/`.
2. Add the record to `application/configuration/assets.go`.
3. Validate token symbol, decimals, token address/mint, and chain ID.
4. Add the corresponding image under `static/coins/` if needed.

## Roadmap

See `ROADMAP.md` for the detailed technical audit and prioritized development work. Before production use, finality gates, reorg handling, portal JWT, Redis-backed rate limiting, webhook URL re-validation, structured logging, and KMS/Vault integration should be evaluated carefully.
