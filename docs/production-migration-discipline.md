# Production Migration Discipline

Gateway tracks schema changes with versioned GORM migration artifacts. Operators run the maintenance command during a maintenance window to reconcile the schema and data. A successful migration is one prerequisite for launch. It does not establish mainnet readiness.

## Current Artifact Registry

Versioned migration metadata lives in `services/dbmigrations`.

Every artifact must include an ID, model list, summary, forward-only plan, lock-impact note, backfill plan, rollback note, verification query description, and test command. `dbmigrations.Validate()` rejects incomplete metadata.

Current artifacts:

- `202606280001_provider_health_wallet_address_lookup`: `models.ProviderHealthSnapshot`, `models.WalletAddressLookup`; backfill owner `repositories.WalletAddressLookupRepo.BackfillWallets`.
- `202606280002_wallet_address_lifecycle_pool`: `models.WalletAddressReservation`, `models.WalletAddress`, `models.WalletAddressGapScanCursor`, `models.WalletAddressGapScanAnomaly`; backfill owner `repositories.WalletAddressRepo.BackfillWallets`.
- `202606280003_immutable_ledger_journal_projection`: `models.LedgerBalanceProjection`; backfill owner `repositories.LedgerRepo.RebuildBalanceProjections`.
- `202606280004_deposit_settlement_allocations`: `models.PaymentDepositAllocation`, `models.ChainFact`, `models.Deposit`, `models.PaymentSession`.
- `202606280005_durable_outbound_transaction_manager`: `models.OutboundTransaction`, `models.OutboundChainResourceReservation`.
- `202606290006_reliability_substrate_inbox_worker_leases`: `models.MoneyEventInbox`, `models.WorkerLease`.
- `202606290007_chain_scanner_continuity_governance`: `models.ChainState`, `models.Block`.
- `202606290008_webhook_ordering_resource_sequences`: `models.WebhookDelivery`, `models.WebhookResourceSequence`.
- `202606290009_merchant_api_security_controls`: `models.Domain`, `models.APIRateLimitCounter`.
- `202606290010_sweep_batching_gas_funding_recovery`: `models.SweepJob`.
- `202607130011_payment_asset_metadata_product_snapshot_notification_targets`: `models.Domain`, `models.Product`, `models.PaymentSession`.
- `202607130012_wallet_chiliz_spicy_partial_unique`: `models.Wallet`.
- `202607130013_network_operational_states`: `models.NetworkOperationalState`.
- `202607180014_canonical_block_money_event_sequence_invariants`: `models.Block`, `models.MoneyEventOutbox`, `models.WebhookDelivery`; preflight owner `services/dbmigrations.Prepare`.
- `202612290015_outbound_whitelist_address_case` adds `OutboundAddressWhitelist.CasePreserved` with a false default.
- `202612300016_transaction_locks` adds `models.TransactionLock`. Writers create a row on first use of a logical lock key. No backfill is needed.
- `202612300017_support_inbox` adds `models.SupportRequest` for support, token listing and partnership inquiries. Include these records in access controls and backups.
- `202612300018_payment_checkout_origin` adds nullable `checkout_ip` and `checkout_country_code` columns to `payment_sessions` for the first checkout visit. Leave historical values unknown. Restrict access to visitor addresses in the database and backups.
- `202612300019_checkout_pending_transfers` adds nullable `checkout_pending_transfers` (JSON in a text column) and `checkout_pending_until` (timestamp) to `payment_sessions`. The bounded list holds references to transfers verified within the original payment window. These transfers can receive confirmations for up to 24 hours after expiry. The deadline for new payments stays unchanged. Leave both columns null for existing sessions. This migration requires no block storage or historical backfill.
- `202612300020_platform_fees` adds `platform_fee_settings` and allows the `platform_fee` and `network_fee` entry types and the `platform_fees` account in `ledger_entries`. Rebuilding the ledger checks validates existing rows under a table lock. Earlier transactions are not charged.
- `202612300021_merchant_totp` adds `totp_secret`, `totp_last_step`, `totp_epoch` and `totp_recovery_hashes` to `merchants`. Existing accounts start with empty credentials and zero counters. Two-factor authentication remains off until enrollment. Keep the encryption key available across replicas and restores. Before reopening merchant access, verify that both password and OIDC sign-in require a second factor for an enrolled test account. Keep merchant access closed during a rollback to a version that cannot enforce this check.

Verification owner for all artifacts is `services/database.VerifySchema`.

## Production Gate

Application startup keeps `AutoMigrate` disabled when `APP_ENV=production` unless an operator explicitly sets `ALLOW_AUTOMIGRATE_IN_PRODUCTION=true`. That override is a launch blocker and readiness reports it as unhealthy.

Production readiness also requires:

- `GATEWAY_DB_MIGRATION_VERSION` equals `dbmigrations.LatestID()`.
- `services/database.VerifySchema` passes.
- The migration artifact registry validates through `dbmigrations.Validate()`.
- Repository tests for the changed tables pass.

## Standalone maintenance command

1. Rehearse on a restored copy of the target database. Measure index rebuild time, disk space and backfill duration. Verify a restore and record the old migration version, the writer versions and journal totals. Review any custom constraints, triggers and database grants.
2. Use a dedicated migration role. Confirm the target `DATABASE_URL` and `APP_ENV=production`. The standard build accepts existing PostgreSQL URLs and keyword DSNs with `DATABASE_DRIVER=postgres` or the driver unset. A local `sqlite:///absolute/path/to/gateway-dev.db` selects a single-writer file. Changing drivers does not transfer data between stores.
3. Stop **all writers** before the final backup and keep them stopped through verification and reconciliation. Include every API replica, listener, worker, scheduled job, administrative tool and external integration with write access. The previous release and the new `transaction_locks` protocol do not coordinate. A rolling upgrade with overlapping writers can duplicate operations.
4. Capture a consistent backup and confirm the restore procedure is available. Review unknown chain IDs. The controlled migration stops on unsupported checkpoints and preserves them for investigation. Development startup may remove them, so never run a development migration against the production store.
5. Run the following commands in order, stopping at the first failure. These operations start no network listeners, signers or background workers.

```sh
go run ./cmd/gateway-db migrate
go run ./cmd/gateway-db verify
go run ./cmd/gateway-db rebuild-balances
```

`migrate` runs legacy-data preparation, GORM model migration, index and constraint reconciliation, then schema verification. The steps can commit independently. If interrupted, inspect the last completed step and the affected records before retrying. `verify` checks the installed schema without repairing it. `rebuild-balances` first verifies the schema and then rebuilds balance projections from the journal. Run the rebuild during this upgrade even if the schema already matches.

Before enabling payouts and refunds, obtain the original verified addresses for Solana, TRON and Bitcoin. Re-enter them through the administrator whitelist form with their original capitalization. Check global entries too. Historical entries lost case information and no longer authorize non-EVM transfers. Toggling their active flag cannot recover the original address. Keep affected withdrawals disabled if the original cannot be verified.

After verification and backfills, set `GATEWAY_DB_MIGRATION_VERSION=202612300021_merchant_totp` in the deployment configuration for this release. Check that the value matches the version printed by `gateway-db verify`. The command leaves deployment configuration unchanged.

Retire all previous writers before the rebuild. In particular, older versions folded case-sensitive token identifiers. New versions preserve exact Base58 identities, and reads fall back to the journal when legacy rows are present. Compare the resulting wallet, domain and merchant balances against the journal before reopening traffic. Rebuilding is repeatable. Avoid a mixed-version rollback that writes the old keys again.

## Database access and ledger protection

The application uses GORM models, structured clauses and the Migrator API. Go model hooks create UUIDs. A fresh database needs no UUID extension. The server driver preserves PostgreSQL JSON storage. Leave legacy extensions in place until all dependencies, including historical column defaults, have been reviewed.

`services/dbdriver.Open` registers create, update and delete callbacks for the append-only journal. `VerifySchema` checks callback registration on that GORM connection. Other clients can bypass application callbacks. This release installs no database trigger and does not remove pre-existing PostgreSQL ledger triggers. Check any existing trigger and its permissions during rehearsal, including its effect on maintenance operations.

Use separate runtime and migration roles. Limit the runtime role to permissions needed for journal reads, inserts and row locks. Exercise the reversal and restoration paths with that role on a disposable copy. Restrict update, delete, truncate and schema changes. Revoke direct journal writes from external clients. On SQLite, restrict filesystem access to the database directory, including the journal and WAL files.

## GORM Apply Path

A controlled migration job should open a production GORM connection, validate the versioned artifact registry, and run the GORM migration entrypoint that also reconciles schema guards:

```go
ctx := context.Background()
db, err := dbdriver.Open(os.Getenv("DATABASE_DRIVER"), os.Getenv("DATABASE_URL"), nil)
if err != nil {
    return err
}

if err := dbmigrations.Validate(); err != nil {
    return err
}
if err := database.ApplyGORMMigrations(ctx, db); err != nil {
    return err
}
if err := database.VerifySchema(ctx, db); err != nil {
    return err
}
```

Data backfills must stay in Go/GORM code where the ownership rules are tested. For wallet lookup, `WalletAddressLookupRepo.BackfillWallets` loads wallets in bounded batches, normalizes addresses by chain family, and rejects conflicting ownership. For ledger projections, `LedgerRepo.RebuildBalanceProjections` derives rows only from active numeric `ledger_entries`.

## Lock And Index Strategy

Keep all writers offline until the job is complete. GORM can rebuild indexes and constraints on large tables. Review the estimated lock window for `webhook_deliveries`, `blocks`, `chain_facts`, `ledger_entries`, `outbound_transactions`, `sweep_jobs` and `api_rate_limit_counters` during rehearsal.

`VerifySchema` checks required columns, named indexes and constraints, explicit non-null chain IDs, the transaction lock primary key and the registered ledger callbacks. For the three financial partial indexes below, GORM's `GetIndexes` exposes uniqueness and column membership. It cannot verify the filter predicate. A same-name index with the same unique columns and an incorrect predicate can pass verification. Migration reapplies these partial indexes from their model tags. On a disposable copy, exercise both the allowed and rejected cases after migration.

| Index | Must succeed | Must reject |
| --- | --- | --- |
| `idx_wallets_chiliz_spicy_address` | Two distinct wallets with empty Chiliz Spicy addresses | The same nonempty address on two wallets |
| `ux_blocks_one_canonical_height` | Distinct historical blocks at the same chain and height | Two canonical blocks at that chain and height |
| `ux_money_event_outbox_aggregate_sequence` | Two events with distinct idempotency keys and sequence zero | Duplicate positive sequence for the same merchant, domain and aggregate type and ID |

## Backfills and network gates

- Backfills must be bounded, resumable, and conflict-aware; ownership conflicts stop the job and require operator review.
- `202607180014_canonical_block_money_event_sequence_invariants` creates or verifies the small `network_operational_states` safety table before reconciling duplicate canonical history. Every affected chain is set to `maintenance` in the same transaction, which blocks deposits, withdrawals, refunds, and sweeps while authoritative replay repairs money state.
- A migration-created maintenance gate is intentionally sticky. Its reason names the migration and requires authoritative scanner replay, money-state reconciliation, and operator acknowledgement. Migration or replay code must never switch it back to `active`; a privileged administrator reviews the evidence and explicitly reactivates the network from `/admin/networks`.

## Operator Checklist

- Confirm `APP_ENV=production` and `ALLOW_AUTOMIGRATE_IN_PRODUCTION` is unset or false.
- Run `go test gorm_policy_test.go` and `go test -count=1 ./models ./services/dbmigrations ./services/database ./repositories`. Run the same suite against a [separate test server](developer-guide.md#testing) for PostgreSQL compatibility and concurrency checks.
- Verify the backup, stop all writers, run the maintenance command and confirm the recorded schema and journal checks.
- Run `LedgerRepo.RebuildBalanceProjections` after applying `202606280003_immutable_ledger_journal_projection`.
- Run wallet address lookup and lifecycle backfills after their artifacts if the deployment is upgrading an existing wallet table.
- For every chain whose `chain_states.continuity_status` is `rollback_required`, confirm `/admin/networks` shows `maintenance`, `updated_by=migration`, and the full migration reason before starting replay. Keep the gate closed until scanner replay and downstream transaction, deposit, payment, ledger, inbox, and reconciliation evidence agree; then require a privileged operator to acknowledge the evidence and explicitly select `active`.
- Confirm `dbmigrations.LatestID()` returns the artifact being recorded in production evidence.
- Set `GATEWAY_DB_MIGRATION_VERSION` to the latest artifact id after the migration and backfill pass.
- Start the app and verify `GET /api/v1/common/readiness` returns a healthy `migration.strategy` check.

## Rollback

Keep writers stopped on failure. Record the completed steps and preserve evidence before changing the target again. New tables can remain in place when the prior release has been tested against the upgraded schema. Check the prior release's locking, ledger, UUID, address-case and checkpoint assumptions before downgrading. Reconcile transfers awaiting confirmation before starting an older release that may expire those sessions. A code rollback alone cannot undo data reconciliation, changed constraints or rebuilt projections. If compatibility is uncertain, use the rehearsed restore or forward-repair procedure. Reconcile any events and external transfers since the backup before permitting writes again.
