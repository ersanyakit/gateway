# Controlled Launch Readiness Evidence

Gateway readiness levels are intentionally separated. Passing one level does not imply the next.

## Before starting the service

Server setup, the bundled signer, backups and the first real transactions are described in [production deployment](production-deployment.md).

1. Apply and verify the [versioned migrations](production-migration-discipline.md) on the target database. Use the verified version for `GATEWAY_DB_MIGRATION_VERSION` and disable automatic migration.
2. Supply `APP_ENV=production`, `DATABASE_URL`, `ADMIN_PASSWORD`, `METRICS_BEARER_TOKEN`, persistent dashboard and portal secrets, and the external signer configuration. For the built-in adapter, use `SIGNER_MODE=first-party`, `CUSTODY_SIGNER_URL` and `CUSTODY_SIGNER_HMAC_SECRET`. Use HTTPS for remote signers. A local sidecar may use a loopback IP. Leave private keys and mnemonic phrases outside the gateway.
3. Run `./gateway -check-production` with the target service configuration and the native release binary. It checks signer health, requests a watch-only address at account/index 0/0 for every registered network, verifies the database schema and exits. It does not start workers, apply migrations, sign transactions or broadcast. The production server enforces the same gates before it listens. Investigate any nonzero exit before starting the service.
4. After startup, check `/api/v1/common/readiness` and the admin readiness page. Production requires fresh, reachable provider snapshots for the configured endpoints. A selected provider must be healthy. A snapshot expires after twice the probe interval plus the probe timeout. The startup command cannot check worker progress or prove transaction execution by the target signer.

## Level 1: Controlled Merchant/Dealer Beta

Required evidence:

- API auth, HMAC signing, idempotent payment creation, hosted checkout, and static address contracts are tested.
- Durable money event outbox and webhook delivery retry/replay are enabled.
- Ledger-derived balances are the only authoritative balance source.
- Deposit finality gates settlement.
- Admin recover/sweep requires security-level authorization.
- `/metrics` is protected in production.
- `/api/v1/common/readiness` is healthy for database, migration, signer policy, operational backlogs, chain registry, worker registry, wallet derivation, and provider health.

Pilot limits:

- Small merchant count.
- Small balance and withdrawal limits.
- Explicit chain/token allowlist.
- Daily manual reconciliation.
- Named monitoring owner and rollback owner.

## Level 2: Production Payment Gateway

Additional required evidence:

- External signer mode is implemented and tested locally. Before launch, verify watch-only address derivation and transaction signing with the target custody service on each enabled chain. Record the results and keep software signing disabled in production.
- Versioned GORM migration evidence is current through `GATEWAY_DB_MIGRATION_VERSION`.
- Money-path SLOs, alerts, and runbooks are reviewed.
- Backup/restore drill is completed.
- Webhook dead-letter/replay process is operator-tested.
- Withdrawal/refund/sweep policy, hold, broadcast, finality, and reconciliation evidence is reviewed.

## Level 3: Wallet-Provider Custody

Additional required evidence:

- Hot/warm/cold custody model is defined.
- Signer quorum, key recovery, seed/key backup, and incident access process are documented.
- AML/KYT, sanctions screening, travel-rule obligations, and case management are implemented or formally out of scope with risk owner.
- Customer balance, chain balance, and ledger reconciliation can be run on schedule and after incidents.

## Level 4: Exchange-Grade Tracking

Additional required evidence:

- Sharded or partitioned chain indexer design exists.
- Normalized wallet address lookup is backfilled and benchmarked for target address count.
- Durable event bus path is defined for high-volume ingestion.
- Archive/quorum provider strategy is defined.
- Reorg simulation and large wallet-set benchmark target are documented.
- Unsupported scale claims are explicitly rejected until the above evidence passes.

## Current Status

The gateway's external signer implementation includes an HTTP custody adapter and signing requests for EVM, Bitcoin, Solana and TRON. Local tests cover the adapter protocol and policy. A successful health check alone cannot establish that the deployed provider can sign for each enabled chain.

The platform can be evaluated for controlled beta evidence only. Production payment gateway, wallet-provider custody, and exchange-grade tracking remain blocked pending deployment-specific signer verification, operational drills, compliance scope, archive/quorum provider strategy, and scale benchmarks.
