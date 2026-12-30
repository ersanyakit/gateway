package database

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"core/application"
	"core/constants"
	"core/models"
	"core/services/dbmigrations"
	"core/services/dbmigrations/testdb"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestAutoMigrateEnabledByEnvironment(t *testing.T) {
	t.Setenv("APP_ENV", "")
	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "")
	if !AutoMigrateEnabled() {
		t.Fatal("AutoMigrate should be enabled outside production")
	}

	t.Setenv("APP_ENV", "development")
	if !AutoMigrateEnabled() {
		t.Fatal("AutoMigrate should be enabled in development")
	}

	t.Setenv("APP_ENV", "production")
	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "")
	if AutoMigrateEnabled() {
		t.Fatal("AutoMigrate should be disabled by default in production")
	}

	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "true")
	if !AutoMigrateEnabled() {
		t.Fatal("explicit production AutoMigrate override should be honored")
	}
}

func TestAllowAutoMigrateInProductionRequiresBooleanTrue(t *testing.T) {
	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "yes")
	if !AllowAutoMigrateInProduction() {
		t.Fatal("yes should be accepted as a true boolean")
	}

	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "definitely")
	if AllowAutoMigrateInProduction() {
		t.Fatal("invalid boolean values must not enable production AutoMigrate")
	}
}

func TestChainStateCheckpointSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.ChainState{}) {
		t.Fatal("ChainState must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"ChainID":                 false,
		"LastProcessedBlock":      false,
		"LastProcessedHash":       false,
		"LastProcessedParentHash": false,
		"LastConfirmedBlock":      false,
		"ScannerStartBlock":       false,
		"ScannerStartPolicy":      false,
		"ContinuityStatus":        false,
		"ContinuityReason":        false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "chain_states" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require chain_states.%s", field)
		}
	}
}

func TestMoneyEventOutboxSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.MoneyEventOutbox{}) {
		t.Fatal("MoneyEventOutbox must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"EventID":        false,
		"IdempotencyKey": false,
		"PayloadJSON":    false,
		"Status":         false,
		"Sequence":       false,
		"LeaseToken":     false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "money_event_outboxes" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require money_event_outboxes.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_money_event_outboxes_event_id":          false,
		"ux_money_event_outboxes_idempotency_scope": false,
		"idx_money_event_outbox_aggregate_sequence": false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "money_event_outboxes" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require money_event_outboxes index %s", name)
		}
	}
}

func TestWebhookOrderingSchemaIsRegistered(t *testing.T) {
	for _, want := range []any{&models.WebhookDelivery{}, &models.WebhookResourceSequence{}} {
		if !autoMigrateModelsIncludes(want) {
			t.Fatalf("%T must be registered in AutoMigrate models", want)
		}
	}

	requiredColumns := map[string]map[string]bool{
		"webhook_deliveries": {
			"ResourceType": false, "ResourceID": false, "Sequence": false, "IdempotencyKey": false,
			"NotificationMode": false, "TargetSubject": false, "LeaseToken": false,
		},
		"webhook_resource_sequences": {
			"ID": false, "MerchantID": false, "DomainID": false,
			"ResourceType": false, "ResourceID": false, "LastSequence": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := requiredColumns[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range requiredColumns {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]bool{
		"ux_webhook_resource_sequence":        false,
		"idx_webhook_delivery_resource_order": false,
	}
	for _, index := range requiredSchemaIndexes() {
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require webhook ordering index %s", name)
		}
	}
}

func TestMerchantAPISecuritySchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.APIRateLimitCounter{}) {
		t.Fatal("APIRateLimitCounter must be registered in AutoMigrate models")
	}

	requiredColumns := map[string]map[string]bool{
		"domains": {
			"APIScopes": false, "APIIPAllowlist": false, "APISecretLastRotatedAt": false,
			"APISecretRevokedAt": false, "APISecretRotationPolicy": false,
		},
		"api_rate_limit_counters": {
			"ID": false, "KeyHash": false, "Count": false, "ResetAt": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := requiredColumns[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range requiredColumns {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]bool{
		"idx_api_rate_limit_counters_key_hash": false,
		"idx_api_rate_limit_counters_reset_at": false,
	}
	for _, index := range requiredSchemaIndexes() {
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require API security index %s", name)
		}
	}
}

func TestReliabilitySubstrateSchemaIsRegistered(t *testing.T) {
	for _, want := range []any{&models.MoneyEventInbox{}, &models.WorkerLease{}} {
		if !autoMigrateModelsIncludes(want) {
			t.Fatalf("%T must be registered in AutoMigrate models", want)
		}
	}

	requiredColumns := map[string]map[string]bool{
		"money_event_inboxes": {
			"ID": false, "EventID": false, "ConsumerName": false, "IdempotencyScope": false,
			"Status": false, "Attempts": false, "MaxAttempts": false, "LockedUntil": false,
			"ProcessedAt": false, "LastError": false, "FailureCategory": false, "EvidenceJSON": false,
		},
		"worker_leases": {
			"ID": false, "LeaseKey": false, "OwnerID": false, "Purpose": false, "Status": false,
			"Attempts": false, "LeaseUntil": false, "AcquiredAt": false, "LastHeartbeat": false,
			"ReleasedAt": false, "LastError": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := requiredColumns[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range requiredColumns {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]map[string]bool{
		"money_event_inboxes": {
			"ux_money_event_inbox_consumer_event":       false,
			"idx_money_event_inbox_consumer_status":     false,
			"idx_money_event_inboxes_idempotency_scope": false,
			"idx_money_event_inboxes_locked_until":      false,
		},
		"worker_leases": {
			"ux_worker_leases_key":          false,
			"idx_worker_leases_owner_id":    false,
			"idx_worker_leases_status":      false,
			"idx_worker_leases_lease_until": false,
		},
	}
	for _, index := range requiredSchemaIndexes() {
		indexes, ok := requiredIndexes[index.table]
		if !ok {
			continue
		}
		if _, ok := indexes[index.name]; ok {
			indexes[index.name] = true
		}
	}
	for table, indexes := range requiredIndexes {
		for name, found := range indexes {
			if !found {
				t.Fatalf("VerifySchema does not require %s index %s", table, name)
			}
		}
	}
}

func TestBlockSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.Block{}) {
		t.Fatal("Block must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"ChainID":          false,
		"Number":           false,
		"Hash":             false,
		"ParentHash":       false,
		"Processed":        false,
		"Canonical":        false,
		"Status":           false,
		"ReorgedAt":        false,
		"SupersededByHash": false,
		"CorrectionReason": false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "blocks" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require blocks.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_blocks_chain_hash":           false,
		"ux_blocks_chain_number_hash":    false,
		"ux_blocks_one_canonical_height": false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "blocks" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require blocks index %s", name)
		}
	}
}

func TestLedgerEntrySchemaConstraintsAreRequired(t *testing.T) {
	required := map[string]bool{
		"ledger_entries_entry_type_check": false,
		"ledger_entries_account_check":    false,
		"ledger_entries_direction_check":  false,
		"ledger_entries_status_check":     false,
	}
	for _, constraint := range requiredSchemaConstraints() {
		if constraint.table != "ledger_entries" {
			continue
		}
		if _, ok := required[constraint.name]; ok {
			required[constraint.name] = true
		}
	}
	for name, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require ledger_entries constraint %s", name)
		}
	}
}

func TestLedgerGuardRequired(t *testing.T) {
	db := testdb.Open(t)
	if err := db.Callback().Update().Remove(models.LedgerUpdateGuard); err != nil {
		t.Fatal(err)
	}
	if err := VerifySchema(t.Context(), db); err == nil || !strings.Contains(err.Error(), "ledger mutation guards") {
		t.Fatal("VerifySchema must reject a missing update guard")
	}
}

func TestLedgerEntryImmutabilityGuardRejectsMutationsWithoutModelHooks(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	if err := db.AutoMigrate(&models.LedgerEntry{}); err != nil {
		t.Fatalf("automigrate ledger entries: %v", err)
	}
	row := databaseTestLedgerEntry("raw-trigger-" + uuid.NewString())
	if err := db.WithContext(ctx).Create(&row).Error; err != nil {
		t.Fatalf("seed ledger row: %v", err)
	}
	if err := db.WithContext(ctx).Model(&row).UpdateColumn("description", "raw update").Error; !errors.Is(err, models.ErrLedgerEntryAppendOnly) {
		t.Fatalf("raw update err = %v, want append-only guard error", err)
	}
	if err := db.WithContext(ctx).Session(&gorm.Session{SkipHooks: true}).Delete(&row).Error; !errors.Is(err, models.ErrLedgerEntryAppendOnly) {
		t.Fatalf("raw delete err = %v, want append-only guard error", err)
	}

	if err := WithLedgerEntryMutationAllowed(ctx, db, func(tx *gorm.DB) error {
		if err := tx.Model(&row).Update("description", "migration update").Error; err != nil {
			return err
		}
		return tx.Delete(&row).Error
	}); err != nil {
		t.Fatalf("scoped migration mutation: %v", err)
	}

	next := databaseTestLedgerEntry("raw-trigger-after-" + uuid.NewString())
	if err := db.WithContext(ctx).Create(&next).Error; err != nil {
		t.Fatalf("seed second ledger row: %v", err)
	}
	if err := db.WithContext(ctx).Model(&next).UpdateColumn("description", "leaked update").Error; !errors.Is(err, models.ErrLedgerEntryAppendOnly) {
		t.Fatalf("post-helper raw update err = %v, want append-only guard error", err)
	}
}

func TestLedgerEntryCheckConstraintsIncludeSweepValues(t *testing.T) {
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.LedgerEntry{}); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileLedgerEntryCheckConstraints(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{models.LedgerEntryTypeSweepHold, models.LedgerEntryTypeSweepRelease, models.LedgerEntryTypeSweepDebit} {
		row := databaseTestLedgerEntry(uuid.NewString())
		row.EntryType = kind
		row.Account = models.LedgerAccountSweepTransit
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	invalid := databaseTestLedgerEntry(uuid.NewString())
	invalid.EntryType = "unknown"
	if err := db.Create(&invalid).Error; err == nil {
		t.Fatal("invalid ledger entry accepted")
	}
}

func TestApplyGORMMigrationsReconcilesLedgerCheckConstraints(t *testing.T) {
	sourceBytes, err := os.ReadFile("database.go")
	if err != nil {
		t.Fatalf("read database.go: %v", err)
	}
	source := string(sourceBytes)
	preparePosition := strings.Index(source, "dbmigrations.Prepare(ctx, db)")
	autoMigratePosition := strings.Index(source, "db.WithContext(ctx).AutoMigrate(autoMigrateModels()...)")
	if preparePosition < 0 || autoMigratePosition < 0 || preparePosition > autoMigratePosition {
		t.Fatal("ApplyGORMMigrations must run versioned data preflight before AutoMigrate creates invariant indexes")
	}
	if !strings.Contains(source, "ReconcileLedgerEntryCheckConstraints(ctx, db)") {
		t.Fatal("ApplyGORMMigrations must reconcile ledger check constraints after AutoMigrate")
	}
	if !strings.Contains(source, "models.RegisterLedgerGuards(db)") {
		t.Fatal("ApplyGORMMigrations must register ledger entry guards")
	}
	if !strings.Contains(source, "ReconcileWalletChilizSpicyAddressIndex(ctx, db)") {
		t.Fatal("ApplyGORMMigrations must reconcile the optional Chiliz Spicy wallet address index after AutoMigrate")
	}
}

func TestReconcileWalletChilizSpicyAddressIndexUpgradesFullUniqueIndex(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	if err := db.WithContext(ctx).AutoMigrate(&models.Merchant{}, &models.Domain{}, &models.Wallet{}); err != nil {
		t.Fatalf("automigrate wallet tables: %v", err)
	}
	if err := db.WithContext(ctx).Migrator().DropIndex(&models.Wallet{}, walletChilizSpicyIndexName); err != nil {
		t.Fatalf("drop partial wallet index: %v", err)
	}
	type legacyWallet struct {
		ChilizSpicyAddress string `gorm:"uniqueIndex:idx_wallets_chiliz_spicy_address"`
	}
	if err := db.WithContext(ctx).Table("wallets").Migrator().CreateIndex(&legacyWallet{}, walletChilizSpicyIndexName); err != nil {
		t.Fatalf("create stale full wallet index: %v", err)
	}

	if err := ReconcileWalletChilizSpicyAddressIndex(ctx, db); err != nil {
		t.Fatalf("reconcile wallet index: %v", err)
	}
	merchantID := uuid.New()
	domainID := uuid.New()
	if err := db.WithContext(ctx).Create(&models.Merchant{
		ID: merchantID, Name: "Optional Spicy Address", Email: "optional-spicy-" + merchantID.String() + "@example.test", IsActive: true,
	}).Error; err != nil {
		t.Fatalf("seed merchant: %v", err)
	}
	if err := db.WithContext(ctx).Create(&models.Domain{
		ID: domainID, MerchantID: merchantID, DomainURL: "optional-spicy.example.test", APIKey: "pk_" + domainID.String(), APISecret: "secret", HDAccountID: 4242,
	}).Error; err != nil {
		t.Fatalf("seed domain: %v", err)
	}
	wallets := make([]models.Wallet, 0, 2)
	for i := uint32(1); i <= 2; i++ {
		walletID := uuid.New()
		suffix := strings.ReplaceAll(walletID.String(), "-", "")
		wallets = append(wallets, models.Wallet{
			ID: walletID, MerchantID: merchantID, DomainID: domainID, HDAccountID: 4242, HDAddressId: i,
			ProductID: "wallet:" + suffix, UserID: "user:" + suffix,
			BitcoinAddress: "btc-" + suffix, EthereumAddress: "eth-" + suffix,
			AvalancheAddress: "avax-" + suffix, BinanceAddress: "bnb-" + suffix,
			BaseAddress: "base-" + suffix, ArbitrumAddress: "arb-" + suffix,
			UnichainAddress: "uni-" + suffix, TronAddress: "tron-" + suffix,
			SolanaAddress: "sol-" + suffix, ChilizAddress: "chz-" + suffix,
			ChilizSpicyAddress: "",
		})
	}
	if err := db.WithContext(ctx).Create(&wallets).Error; err != nil {
		t.Fatalf("create wallets with empty optional addresses: %v", err)
	}
	if err := db.WithContext(ctx).Model(&models.Wallet{}).Where(clause.Eq{Column: "id", Value: wallets[0].ID}).Update("chiliz_spicy_address", "spicy-duplicate").Error; err != nil {
		t.Fatalf("set first non-empty spicy address: %v", err)
	}
	if err := db.WithContext(ctx).Model(&models.Wallet{}).Where(clause.Eq{Column: "id", Value: wallets[1].ID}).Update("chiliz_spicy_address", "spicy-duplicate").Error; err == nil {
		t.Fatal("partial unique index must reject duplicate non-empty Chiliz Spicy addresses")
	}
}

func TestLedgerBalanceProjectionSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.LedgerBalanceProjection{}) {
		t.Fatal("LedgerBalanceProjection must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"ID":                     false,
		"ScopeType":              false,
		"ScopeKey":               false,
		"MerchantID":             false,
		"DomainID":               false,
		"WalletID":               false,
		"ChainID":                false,
		"Token":                  false,
		"TokenFingerprint":       false,
		"Symbol":                 false,
		"Decimals":               false,
		"Account":                false,
		"BalanceRaw":             false,
		"SourceLedgerEntryCount": false,
		"ProjectedAt":            false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "ledger_balance_projections" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require ledger_balance_projections.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_ledger_balance_projection_scope":         false,
		"idx_ledger_balance_projections_scope_key":   false,
		"idx_ledger_balance_projections_merchant_id": false,
		"idx_ledger_balance_projections_wallet_id":   false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "ledger_balance_projections" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require ledger_balance_projections index %s", name)
		}
	}
}

func TestOutboundHoldSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]bool{
		"SweepJobID": false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "ledger_entries" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require ledger_entries.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"idx_ledger_entries_sweep_job_id": false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "ledger_entries" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require ledger_entries index %s", name)
		}
	}
}

func TestSweepJobRecoverySchemaColumnsAreRequired(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.SweepJob{}) {
		t.Fatal("SweepJob must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"TransactionUniqueHash":  false,
		"Status":                 false,
		"Attempts":               false,
		"MaxAttempts":            false,
		"LastError":              false,
		"FailureCategory":        false,
		"NextRunAt":              false,
		"LockedUntil":            false,
		"SweepTxHash":            false,
		"BatchID":                false,
		"BatchKey":               false,
		"BatchOrdinal":           false,
		"BatchSize":              false,
		"BatchPolicy":            false,
		"PrefundAttempts":        false,
		"PrefundMaxAttempts":     false,
		"PrefundLastError":       false,
		"PrefundFailureCategory": false,
		"PrefundLastAttemptAt":   false,
		"PrefundedAt":            false,
		"OperatorAction":         false,
		"OperatorNote":           false,
		"RecoveryAction":         false,
		"RecoveredAt":            false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "sweep_jobs" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require sweep_jobs.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"idx_sweep_jobs_transaction_unique_hash":  false,
		"idx_sweep_jobs_batch_id":                 false,
		"idx_sweep_jobs_batch_key":                false,
		"idx_sweep_jobs_failure_category":         false,
		"idx_sweep_jobs_prefund_failure_category": false,
		"idx_sweep_jobs_prefund_last_attempt_at":  false,
		"idx_sweep_jobs_operator_action":          false,
		"idx_sweep_jobs_recovery_action":          false,
		"idx_sweep_jobs_recovered_at":             false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "sweep_jobs" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require sweep_jobs index %s", name)
		}
	}
}

func TestOutboundTransactionManagerSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.OutboundTransaction{}) {
		t.Fatal("OutboundTransaction must be registered in AutoMigrate models")
	}
	if !autoMigrateModelsIncludes(&models.OutboundChainResourceReservation{}) {
		t.Fatal("OutboundChainResourceReservation must be registered in AutoMigrate models")
	}

	required := map[string]map[string]bool{
		"outbound_transactions": {
			"ID":                   false,
			"IdempotencyKey":       false,
			"ResourceType":         false,
			"ResourceID":           false,
			"MerchantID":           false,
			"DomainID":             false,
			"WalletID":             false,
			"ChainID":              false,
			"ChainName":            false,
			"Token":                false,
			"Symbol":               false,
			"Decimals":             false,
			"AmountRaw":            false,
			"ToAddress":            false,
			"Status":               false,
			"TxHash":               false,
			"Attempts":             false,
			"MaxAttempts":          false,
			"LockedUntil":          false,
			"NextRunAt":            false,
			"SignedAt":             false,
			"BroadcastAttemptedAt": false,
			"BroadcastedAt":        false,
			"FinalizedAt":          false,
			"FeePolicyJSON":        false,
			"ReplacementParentID":  false,
			"ReplacementReason":    false,
			"ReplacesTxHash":       false,
			"ErrorCategory":        false,
			"ErrorDetail":          false,
			"ActorID":              false,
			"CorrelationID":        false,
		},
		"outbound_chain_resource_reservations": {
			"ID":                    false,
			"OutboundTransactionID": false,
			"ResourceType":          false,
			"ResourceKey":           false,
			"Status":                false,
			"ChainID":               false,
			"ChainName":             false,
			"WalletID":              false,
			"WalletAddress":         false,
			"OwnerType":             false,
			"OwnerID":               false,
			"Intent":                false,
			"Nonce":                 false,
			"UTXOTxID":              false,
			"UTXOVout":              false,
			"UTXOValueRaw":          false,
			"LeaseExpiresAt":        false,
			"ConsumedAt":            false,
			"ReleasedAt":            false,
			"TxHash":                false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := required[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range required {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]map[string]bool{
		"outbound_transactions": {
			"ux_outbound_transactions_idempotency_key": false,
			"idx_outbound_transactions_resource":       false,
			"idx_outbound_transactions_status":         false,
			"idx_outbound_transactions_tx_hash":        false,
			"idx_outbound_transactions_locked_until":   false,
			"idx_outbound_transactions_next_run_at":    false,
		},
		"outbound_chain_resource_reservations": {
			"idx_outbound_chain_resource_reservations_resource_key":           false,
			"idx_outbound_resource_type_status":                               false,
			"idx_outbound_resource_owner":                                     false,
			"idx_outbound_chain_resource_reservations_outbound_trans7563aee7": false,
		},
	}
	for _, index := range requiredSchemaIndexes() {
		indexes, ok := requiredIndexes[index.table]
		if !ok {
			continue
		}
		if _, ok := indexes[index.name]; ok {
			indexes[index.name] = true
		}
	}
	for table, indexes := range requiredIndexes {
		for name, found := range indexes {
			if !found {
				t.Fatalf("VerifySchema does not require %s index %s", table, name)
			}
		}
	}
}

func TestOutboundLifecycleSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]map[string]bool{
		"withdrawal_requests": {
			"BroadcastedAt":  false,
			"FinalizedAt":    false,
			"IdempotencyKey": false,
			"CorrelationID":  false,
		},
		"refunds": {
			"WalletID":       false,
			"Chain":          false,
			"Token":          false,
			"Symbol":         false,
			"Decimals":       false,
			"ToAddress":      false,
			"BroadcastedAt":  false,
			"FinalizedAt":    false,
			"IdempotencyKey": false,
			"CorrelationID":  false,
		},
		"idempotency_keys": {
			"ResourceType": false,
			"ResourceID":   false,
		},
		"activity_logs": {
			"DomainID":      false,
			"ActorRole":     false,
			"Decision":      false,
			"Reason":        false,
			"BeforeStatus":  false,
			"AfterStatus":   false,
			"CorrelationID": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := required[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range required {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]bool{
		"idx_withdrawal_requests_idempotency_key": false,
		"idx_withdrawal_requests_correlation_id":  false,
		"idx_withdrawal_requests_broadcasted_at":  false,
		"idx_withdrawal_requests_finalized_at":    false,
		"idx_refunds_wallet_id":                   false,
		"idx_refunds_idempotency_key":             false,
		"idx_refunds_correlation_id":              false,
		"idx_refunds_broadcasted_at":              false,
		"idx_refunds_finalized_at":                false,
		"idx_idempotency_keys_resource_id":        false,
		"idx_activity_logs_domain_id":             false,
		"idx_activity_logs_actor_role":            false,
		"idx_activity_logs_decision":              false,
		"idx_activity_logs_before_status":         false,
		"idx_activity_logs_after_status":          false,
		"idx_activity_logs_correlation_id":        false,
	}
	for _, index := range requiredSchemaIndexes() {
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require lifecycle index %s", name)
		}
	}
}

func TestOutboundPolicySchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.OutboundPolicySetting{}) {
		t.Fatal("OutboundPolicySetting must be registered in AutoMigrate models")
	}
	if !autoMigrateModelsIncludes(&models.OutboundAddressWhitelist{}) {
		t.Fatal("OutboundAddressWhitelist must be registered in AutoMigrate models")
	}

	required := map[string]map[string]bool{
		"outbound_policy_settings": {
			"MerchantID":         false,
			"DomainID":           false,
			"Chain":              false,
			"Token":              false,
			"WhitelistRequired":  false,
			"EmergencyFrozen":    false,
			"MaxAmountRaw":       false,
			"VelocityLimitRaw":   false,
			"VelocityWindowSecs": false,
		},
		"outbound_address_whitelists": {
			"MerchantID":    false,
			"DomainID":      false,
			"Chain":         false,
			"Token":         false,
			"CasePreserved": false,
			"Address":       false,
			"IsActive":      false,
		},
		"admins": {
			"Role": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := required[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range required {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]bool{
		"idx_outbound_policy_settings_merchant_id":    false,
		"idx_outbound_policy_settings_domain_id":      false,
		"idx_outbound_policy_settings_chain":          false,
		"idx_outbound_policy_settings_token":          false,
		"idx_outbound_address_whitelists_merchant_id": false,
		"idx_outbound_address_whitelists_domain_id":   false,
		"idx_outbound_address_whitelists_chain":       false,
		"idx_outbound_address_whitelists_token":       false,
		"idx_outbound_address_whitelists_address":     false,
		"idx_outbound_address_whitelists_is_active":   false,
		"idx_admins_role":                             false,
	}
	for _, index := range requiredSchemaIndexes() {
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require outbound policy index %s", name)
		}
	}
}

func TestNetworkOperationalStateSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.NetworkOperationalState{}) {
		t.Fatal("NetworkOperationalState must be registered in AutoMigrate models")
	}

	requiredColumns := map[string]bool{
		"ID": false, "ChainID": false, "Mode": false, "Reason": false,
		"UpdatedBy": false, "CreatedAt": false, "UpdatedAt": false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "network_operational_states" {
			continue
		}
		if _, ok := requiredColumns[column.field]; ok {
			requiredColumns[column.field] = true
		}
	}
	for field, found := range requiredColumns {
		if !found {
			t.Fatalf("VerifySchema does not require network_operational_states.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_network_operational_states_chain_id": false,
		"idx_network_operational_states_mode":    false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "network_operational_states" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require network_operational_states index %s", name)
		}
	}

	foundConstraint := false
	for _, constraint := range requiredSchemaConstraints() {
		if constraint.table == "network_operational_states" && constraint.name == "network_operational_states_mode_check" {
			foundConstraint = true
			break
		}
	}
	if !foundConstraint {
		t.Fatal("VerifySchema does not require network operational mode check constraint")
	}
}

func TestProviderHealthSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.ProviderHealthSnapshot{}) {
		t.Fatal("ProviderHealthSnapshot must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"ID":                  false,
		"ChainID":             false,
		"ChainName":           false,
		"ProviderLabel":       false,
		"ProviderURLHash":     false,
		"Reachable":           false,
		"Status":              false,
		"LatestHeight":        false,
		"HeadHash":            false,
		"ResponseLatencyMS":   false,
		"LagFromReference":    false,
		"ErrorCategory":       false,
		"ErrorDetail":         false,
		"Selected":            false,
		"FailoverReason":      false,
		"ConsecutiveFailures": false,
		"CheckedAt":           false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "provider_health_snapshots" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require provider_health_snapshots.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_provider_health_chain_provider":               false,
		"idx_provider_health_snapshots_chain_id":          false,
		"idx_provider_health_snapshots_chain_name":        false,
		"idx_provider_health_snapshots_provider_url_hash": false,
		"idx_provider_health_snapshots_status":            false,
		"idx_provider_health_snapshots_error_category":    false,
		"idx_provider_health_snapshots_selected":          false,
		"idx_provider_health_snapshots_checked_at":        false,
	}
	for _, index := range requiredSchemaIndexes() {
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require provider health index %s", name)
		}
	}
}

func TestPaymentOutcomeSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]bool{
		"LinkType":             false,
		"PaymentOutcome":       false,
		"PaymentOutcomeReason": false,
		"MatchedAmountRaw":     false,
		"ShortfallAmountRaw":   false,
		"ExcessAmountRaw":      false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "payment_sessions" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require payment_sessions.%s", field)
		}
	}
}

func TestPaymentDepositAllocationSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]bool{
		"ID":                        false,
		"PaymentSessionID":          false,
		"TransactionUniqueHash":     false,
		"ObservedAddress":           false,
		"ObservedAddressNormalized": false,
		"AmountRaw":                 false,
		"MemoStatus":                false,
		"Status":                    false,
		"ReorgedAt":                 false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "payment_deposit_allocations" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require payment_deposit_allocations.%s", field)
		}
	}
}

func TestProductLinkTypeSchemaColumnIsRequired(t *testing.T) {
	required := map[string]bool{
		"LinkType": false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "products" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require products.%s", field)
		}
	}
}

func TestReorgCorrectionSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]map[string]bool{
		"chain_facts": {
			"Status":              false,
			"ReorgedAt":           false,
			"SupersededByEventID": false,
			"CorrectionReason":    false,
		},
		"deposits": {
			"ReorgedAt":           false,
			"SupersededByEventID": false,
			"CorrectionReason":    false,
		},
		"transactions": {
			"OriginalEventID":    false,
			"OriginalResourceID": false,
			"CorrectionReason":   false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := required[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range required {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}
}

func TestScopedReconciliationSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]bool{
		"MerchantID":              false,
		"DomainID":                false,
		"ScopeKey":                false,
		"ResourceType":            false,
		"ResourceID":              false,
		"AffectedResourceIDsJSON": false,
		"EvidenceJSON":            false,
		"Outcome":                 false,
		"NextRunAt":               false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "reconciliation_jobs" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require reconciliation_jobs.%s", field)
		}
	}
	requiredIndexes := map[string]bool{
		"idx_reconciliation_jobs_merchant_id":   false,
		"idx_reconciliation_jobs_domain_id":     false,
		"idx_reconciliation_jobs_scope_key":     false,
		"idx_reconciliation_jobs_resource_type": false,
		"idx_reconciliation_jobs_resource_id":   false,
		"idx_reconciliation_jobs_outcome":       false,
		"idx_reconciliation_jobs_next_run_at":   false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "reconciliation_jobs" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require reconciliation_jobs index %s", name)
		}
	}
}

func TestWalletAddressLifecycleSchemaColumnsAreRequired(t *testing.T) {
	required := map[string]map[string]bool{
		"wallet_address_reservations": {
			"ReservedAt": false,
			"AssignedAt": false,
			"ExpiresAt":  false,
			"ReleasedAt": false,
			"RetiredAt":  false,
			"CreatedAt":  false,
			"UpdatedAt":  false,
		},
		"wallet_addresses": {
			"Source":        false,
			"ReservationID": false,
			"ReservedAt":    false,
			"AssignedAt":    false,
			"ActivatedAt":   false,
			"UsedAt":        false,
			"ExpiresAt":     false,
			"ReleasedAt":    false,
			"RetiredAt":     false,
			"CreatedAt":     false,
			"UpdatedAt":     false,
		},
		"wallet_address_gap_scan_cursors": {
			"ChainName":    false,
			"AnomalyCount": false,
			"LastAnomaly":  false,
			"ScannedAt":    false,
			"CreatedAt":    false,
			"UpdatedAt":    false,
		},
		"wallet_address_gap_scan_anomalies": {
			"ChainName": false,
			"Purpose":   false,
			"Address":   false,
			"Detail":    false,
			"CreatedAt": false,
			"UpdatedAt": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := required[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range required {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}
}

func TestApplyGORMMigrationsEntrypointExists(t *testing.T) {
	if reflect.ValueOf(ApplyGORMMigrations).IsNil() {
		t.Fatal("ApplyGORMMigrations must be available for GORM-managed migration jobs")
	}
}

func TestEmbeddedMigrationArtifactsAreValid(t *testing.T) {
	if err := dbmigrations.Validate(); err != nil {
		t.Fatalf("embedded migration artifacts are invalid: %v", err)
	}
	latest, err := dbmigrations.LatestID()
	if err != nil {
		t.Fatalf("latest migration id: %v", err)
	}
	if latest != "202612300021_merchant_totp" {
		t.Fatalf("latest migration id = %q, want merchant TOTP migration", latest)
	}
}

func TestApplyGORMMigrationsAppliesBlankDatabase(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()

	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatalf("apply migrations to blank database: %v", err)
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatalf("repeat migrations on complete schema: %v", err)
	}
	if err := VerifySchema(ctx, db); err != nil {
		t.Fatalf("verify blank database schema: %v", err)
	}
}

func TestApplyGORMMigrationsUpgradesPartialSchema(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()

	if err := db.WithContext(ctx).AutoMigrate(
		&models.ChainState{},
		&models.Domain{},
		&models.WebhookDelivery{},
		&models.SweepJob{},
	); err != nil {
		t.Fatalf("seed partial schema: %v", err)
	}

	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatalf("upgrade partial schema: %v", err)
	}
	if err := VerifySchema(ctx, db); err != nil {
		t.Fatalf("verify upgraded schema: %v", err)
	}
}

func TestMerchantTOTPUpgradePreservesExistingAccounts(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	merchant := models.Merchant{ID: uuid.New(), Name: "Legacy", Email: "legacy@example.test"}
	if err := db.Create(&merchant).Error; err != nil {
		t.Fatal(err)
	}
	// Remove the columns in reverse verification order to exercise each check
	// and recreate a merchant that predates two-factor authentication.
	for _, field := range []string{"TOTPRecoveryHashes", "TOTPEpoch", "TOTPLastStep", "TOTPSecret"} {
		if err := db.Migrator().DropColumn(&models.Merchant{}, field); err != nil {
			t.Fatal(err)
		}
		if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "merchants."+field+" is missing") {
			t.Fatalf("expected missing %s column, got %v", field, err)
		}
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	var upgraded models.Merchant
	if err := db.Where(map[string]any{
		"id": merchant.ID, "email": merchant.Email, "is_active": true,
		"totp_secret": "", "totp_last_step": 0, "totp_epoch": 0, "totp_recovery_hashes": "",
	}).First(&upgraded).Error; err != nil {
		t.Fatalf("legacy merchant must start with two-factor authentication disabled: %v", err)
	}
	upgraded.TOTPSecret, upgraded.TOTPRecoveryHashes = "test-ciphertext", "test-hashes"
	upgraded.TOTPLastStep, upgraded.TOTPEpoch = 100, 2
	if err := db.Save(&upgraded).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	var restored models.Merchant
	if err := db.First(&restored, merchant.ID).Error; err != nil {
		t.Fatal(err)
	}
	if restored.TOTPSecret != upgraded.TOTPSecret || restored.TOTPRecoveryHashes != upgraded.TOTPRecoveryHashes ||
		restored.TOTPLastStep != upgraded.TOTPLastStep || restored.TOTPEpoch != upgraded.TOTPEpoch {
		t.Fatal("repeat migration changed existing merchant enrollment")
	}
}

func TestApplyGORMMigrationsAddsNullableCheckoutColumns(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, column := range []struct{ field, name string }{
		{"CheckoutIP", "checkout_ip"},
		{"CheckoutCountryCode", "checkout_country_code"},
		{"CheckoutPendingTransfers", "checkout_pending_transfers"},
		{"CheckoutPendingUntil", "checkout_pending_until"},
	} {
		field, name := column.field, column.name
		if err := db.Migrator().DropColumn(&models.PaymentSession{}, field); err != nil {
			t.Fatal(err)
		}
		if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "payment_sessions."+field+" is missing") {
			t.Fatalf("expected missing %s column, got %v", field, err)
		}
		if err := ApplyGORMMigrations(ctx, db); err != nil {
			t.Fatalf("restore %s: %v", field, err)
		}
		col, err := keyColumn(db, &models.PaymentSession{}, name)
		if err != nil {
			t.Fatal(err)
		}
		if field == "CheckoutPendingTransfers" && !strings.EqualFold(col.DatabaseTypeName(), "text") {
			t.Fatalf("payment_sessions.%s must store JSON in text, got %s", name, col.DatabaseTypeName())
		}
		if nullable, ok := col.Nullable(); !ok || !nullable {
			t.Fatalf("payment_sessions.%s must allow NULL for historical rows", name)
		}
	}
}

func TestCheckoutPendingTransfersUpgradePreservesExistingSessions(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"CheckoutPendingTransfers", "CheckoutPendingUntil"} {
		if err := db.Migrator().DropColumn(&models.PaymentSession{}, field); err != nil {
			t.Fatal(err)
		}
	}
	merchant := models.Merchant{ID: uuid.New(), Name: "Migration", Email: "migration@example.test"}
	domain := models.Domain{ID: uuid.New(), MerchantID: merchant.ID, DomainURL: "example.test", HDAccountID: 1}
	wallet := models.Wallet{ID: uuid.New(), MerchantID: merchant.ID, DomainID: domain.ID, HDAccountID: 1, HDAddressId: 1}
	for _, row := range []any{&merchant, &domain, &wallet} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	session := models.PaymentSession{
		ID: uuid.New(), SessionToken: "existing", OrderID: "before-upgrade",
		MerchantID: merchant.ID, DomainID: domain.ID, WalletID: wallet.ID,
		Amount: "1", Currency: "USD", Status: models.PaymentStatusAwaitingPayment,
	}
	if err := db.Omit("CheckoutPendingTransfers", "CheckoutPendingUntil").Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	var got models.PaymentSession
	if err := db.Where(clause.Eq{Column: "checkout_pending_transfers", Value: nil}).
		Where(clause.Eq{Column: "checkout_pending_until", Value: nil}).
		First(&got, session.ID).Error; err != nil {
		t.Fatalf("historical payment must retain NULL pending fields: %v", err)
	}
	if got.Status != session.Status || got.OrderID != session.OrderID {
		t.Fatal("upgrade changed the historical payment")
	}
	until := time.Now().UTC().Truncate(time.Second).Add(time.Hour)
	pending := []models.CheckoutPendingTransfer{{TxHash: "tx", LogIndex: "0", AmountRaw: "100", ConfirmationsRequired: 3}}
	if err := db.Model(&got).Updates(models.PaymentSession{CheckoutPendingTransfers: pending, CheckoutPendingUntil: &until}).Error; err != nil {
		t.Fatal(err)
	}
	var restored models.PaymentSession
	if err := db.First(&restored, session.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.CheckoutPendingTransfers, pending) || restored.CheckoutPendingUntil == nil || !restored.CheckoutPendingUntil.Equal(until) {
		t.Fatal("pending references or deadline did not survive a database round trip")
	}
}

func TestVerifySchemaReportsMissingIndexDrift(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()

	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}
	if err := db.WithContext(ctx).Migrator().DropIndex(&models.APIRateLimitCounter{}, "idx_api_rate_limit_counters_reset_at"); err != nil {
		t.Fatalf("drop test index: %v", err)
	}

	err := VerifySchema(ctx, db)
	if err == nil {
		t.Fatal("VerifySchema should fail when a required index is missing")
	}
	if !strings.Contains(err.Error(), "api_rate_limit_counters index idx_api_rate_limit_counters_reset_at is missing") {
		t.Fatalf("VerifySchema error = %q, want missing index detail", err.Error())
	}
}

func TestVerifySchemaReportsStaleFinancialPartialIndexShapes(t *testing.T) {
	type staleBlock struct {
		ChainID, Number int64 `gorm:"index:ux_blocks_one_canonical_height"`
	}
	type staleEvent struct {
		AggregateType, AggregateID string `gorm:"uniqueIndex:ux_money_event_outbox_aggregate_sequence,where:sequence > 0"`
		Sequence                   int64  `gorm:"uniqueIndex:ux_money_event_outbox_aggregate_sequence,where:sequence > 0"`
	}
	db := testdb.Open(t)
	ctx := context.Background()

	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatalf("apply migrations: %v", err)
	}

	if err := db.WithContext(ctx).Migrator().DropIndex(&models.Block{}, canonicalBlockHeightIndexName); err != nil {
		t.Fatalf("drop canonical block index: %v", err)
	}
	if err := db.WithContext(ctx).Table("blocks").Migrator().CreateIndex(&staleBlock{}, canonicalBlockHeightIndexName); err != nil {
		t.Fatalf("create stale canonical block index: %v", err)
	}
	if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "blocks index "+canonicalBlockHeightIndexName+" is missing or stale") {
		t.Fatalf("VerifySchema canonical index error = %v", err)
	}

	if err := db.WithContext(ctx).Migrator().DropIndex(&models.Block{}, canonicalBlockHeightIndexName); err != nil {
		t.Fatalf("drop stale canonical block index: %v", err)
	}
	if err := db.WithContext(ctx).Migrator().CreateIndex(&models.Block{}, canonicalBlockHeightIndexName); err != nil {
		t.Fatalf("restore canonical block index: %v", err)
	}
	if err := db.WithContext(ctx).Migrator().DropIndex(&models.MoneyEventOutbox{}, moneyEventAggregateSequenceIndexName); err != nil {
		t.Fatalf("drop money event sequence index: %v", err)
	}
	if err := db.WithContext(ctx).Table("money_event_outboxes").Migrator().CreateIndex(&staleEvent{}, moneyEventAggregateSequenceIndexName); err != nil {
		t.Fatalf("create stale money event sequence index: %v", err)
	}
	if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "money_event_outboxes index "+moneyEventAggregateSequenceIndexName+" is missing or stale") {
		t.Fatalf("VerifySchema money-event index error = %v", err)
	}
}

func TestWalletAddressLookupSchemaIsRegistered(t *testing.T) {
	if !autoMigrateModelsIncludes(&models.WalletAddressLookup{}) {
		t.Fatal("WalletAddressLookup must be registered in AutoMigrate models")
	}

	required := map[string]bool{
		"ID":                false,
		"ChainID":           false,
		"ChainName":         false,
		"Address":           false,
		"NormalizedAddress": false,
		"Asset":             false,
		"MerchantID":        false,
		"DomainID":          false,
		"WalletID":          false,
		"ProductID":         false,
		"UserID":            false,
		"Source":            false,
	}
	for _, column := range requiredSchemaColumns() {
		if column.table != "wallet_address_lookups" {
			continue
		}
		if _, ok := required[column.field]; ok {
			required[column.field] = true
		}
	}
	for field, found := range required {
		if !found {
			t.Fatalf("VerifySchema does not require wallet_address_lookups.%s", field)
		}
	}

	requiredIndexes := map[string]bool{
		"ux_wallet_address_lookup_chain_address":        false,
		"idx_wallet_address_lookups_chain_id":           false,
		"idx_wallet_address_lookups_normalized_address": false,
		"idx_wallet_address_lookups_wallet_id":          false,
	}
	for _, index := range requiredSchemaIndexes() {
		if index.table != "wallet_address_lookups" {
			continue
		}
		if _, ok := requiredIndexes[index.name]; ok {
			requiredIndexes[index.name] = true
		}
	}
	for name, found := range requiredIndexes {
		if !found {
			t.Fatalf("VerifySchema does not require wallet_address_lookups index %s", name)
		}
	}
}

func databaseTestLedgerEntry(key string) models.LedgerEntry {
	now := time.Now()
	return models.LedgerEntry{
		ID:             uuid.New(),
		MerchantID:     uuid.New(),
		ChainID:        constants.Ethereum,
		Symbol:         "ETH",
		Decimals:       18,
		EntryType:      models.LedgerEntryTypeAdjustment,
		Account:        models.LedgerAccountMerchantAvailable,
		Direction:      models.LedgerDirectionCredit,
		Status:         models.LedgerStatusPosted,
		AmountRaw:      "1",
		IdempotencyKey: key,
		Reference:      key,
		PostedAt:       &now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
}

func TestWalletAddressLifecycleSchemaIsRegistered(t *testing.T) {
	for _, want := range []any{
		&models.WalletAddressReservation{},
		&models.WalletAddress{},
		&models.WalletAddressGapScanCursor{},
		&models.WalletAddressGapScanAnomaly{},
	} {
		if !autoMigrateModelsIncludes(want) {
			t.Fatalf("%T must be registered in AutoMigrate models", want)
		}
	}

	requiredColumns := map[string]map[string]bool{
		"wallet_address_reservations": {
			"ID": false, "MerchantID": false, "DomainID": false, "ProductID": false, "UserID": false,
			"HDAccountID": false, "HDAddressID": false, "Purpose": false, "LifecycleStatus": false, "ReusePolicy": false, "WalletID": false,
		},
		"wallet_addresses": {
			"ID": false, "ChainID": false, "ChainName": false, "Address": false, "NormalizedAddress": false,
			"MerchantID": false, "DomainID": false, "WalletID": false, "HDAccountID": false, "HDAddressID": false,
			"Purpose": false, "LifecycleStatus": false, "ReusePolicy": false,
		},
		"wallet_address_gap_scan_cursors": {
			"ID": false, "ChainID": false, "HDAccountID": false, "Purpose": false, "Lookahead": false,
			"LastScannedIndex": false, "HighestUsedIndex": false, "DiscoveredUsedIndexesJSON": false,
		},
		"wallet_address_gap_scan_anomalies": {
			"ID": false, "ChainID": false, "HDAccountID": false, "HDAddressID": false, "Category": false, "DetectedAt": false,
		},
	}
	for _, column := range requiredSchemaColumns() {
		fields, ok := requiredColumns[column.table]
		if !ok {
			continue
		}
		if _, ok := fields[column.field]; ok {
			fields[column.field] = true
		}
	}
	for table, fields := range requiredColumns {
		for field, found := range fields {
			if !found {
				t.Fatalf("VerifySchema does not require %s.%s", table, field)
			}
		}
	}

	requiredIndexes := map[string]map[string]bool{
		"wallet_address_reservations": {
			"ux_wallet_address_reservations_owner": false,
			"ux_wallet_address_reservations_hd":    false,
		},
		"wallet_addresses": {
			"ux_wallet_addresses_chain_address": false,
			"ux_wallet_addresses_hd_chain":      false,
		},
		"wallet_address_gap_scan_cursors": {
			"ux_wallet_address_gap_scan_scope": false,
		},
	}
	for _, index := range requiredSchemaIndexes() {
		indexes, ok := requiredIndexes[index.table]
		if !ok {
			continue
		}
		if _, ok := indexes[index.name]; ok {
			indexes[index.name] = true
		}
	}
	for table, indexes := range requiredIndexes {
		for name, found := range indexes {
			if !found {
				t.Fatalf("VerifySchema does not require %s index %s", table, name)
			}
		}
	}
}

func autoMigrateModelsIncludes(want any) bool {
	wantType := reflect.TypeOf(want)
	for _, model := range autoMigrateModels() {
		if reflect.TypeOf(model) == wantType {
			return true
		}
	}
	return false
}

func TestLedgerEntryMutationPermissionEndsAtNestedTransactionBoundary(t *testing.T) {
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.LedgerEntry{}); err != nil {
		t.Fatal(err)
	}
	row := databaseTestLedgerEntry(uuid.NewString())
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	err := db.Transaction(func(outer *gorm.DB) error {
		if err := WithLedgerEntryMutationAllowed(t.Context(), outer, func(scoped *gorm.DB) error {
			return scoped.Model(&row).Update("description", "approved migration").Error
		}); err != nil {
			return err
		}
		// A separate savepoint absorbs the expected error, so
		// the outer transaction can still commit the approved change.
		err := outer.Transaction(func(tx *gorm.DB) error {
			return tx.Model(&row).UpdateColumn("description", "unapproved mutation").Error
		})
		if !errors.Is(err, models.ErrLedgerEntryAppendOnly) {
			t.Fatalf("nested permission leaked, mutation returned %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var persisted models.LedgerEntry
	if err := db.Where(clause.Eq{Column: "id", Value: row.ID}).Take(&persisted).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.Description != "approved migration" {
		t.Fatalf("description = %q", persisted.Description)
	}
}

func TestReconcileChainStatesPreservesZeroBitcoinID(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	db := testdb.Open(t)
	if err := db.AutoMigrate(&models.ChainState{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropConstraint(&models.ChainState{}, chainIDCheck); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.ChainState{ChainID: -1}).Error; err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 2; pass++ {
		if err := ReconcileChainStates(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	var count int64
	if err := db.Model(&models.ChainState{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("unsupported checkpoint remained after reconciliation, count=%d err=%v", count, err)
	}
	btc := models.ChainState{ChainID: constants.Bitcoin, LastProcessedBlock: 123}
	if err := db.Create(&btc).Error; err != nil {
		t.Fatal(err)
	}
	if btc.ChainID != constants.Bitcoin {
		t.Fatalf("Bitcoin ID unexpectedly incremented to %d", btc.ChainID)
	}
	if err := db.Create(&models.ChainState{ChainID: constants.Ethereum}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.ChainState{ChainID: -1}).Error; err == nil {
		t.Fatal("invalid chain id passed the supported chain check")
	}
	var stored models.ChainState
	if err := db.Where(clause.Eq{Column: "chain_id", Value: constants.Bitcoin}).Take(&stored).Error; err != nil || stored.LastProcessedBlock != 123 {
		t.Fatalf("Bitcoin checkpoint %+v, err=%v", stored, err)
	}
}

func TestProductionMigrationsRepairLegacyChainIDAndDetectDrift(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	ctx := t.Context()
	db := testdb.Open(t)
	type serialCheckpoint struct {
		ChainID            int64 `gorm:"primaryKey;autoIncrement"`
		LastProcessedBlock int64
	}
	if err := db.Table("chain_states").Migrator().CreateTable(&serialCheckpoint{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Table("chain_states").Create(map[string]any{"chain_id": int64(constants.Bitcoin), "last_processed_block": 123}).Error; err != nil {
		t.Fatal(err)
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := VerifySchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	var bitcoin models.ChainState
	if err := db.Where(clause.Eq{Column: "chain_id", Value: constants.Bitcoin}).Take(&bitcoin).Error; err != nil || bitcoin.LastProcessedBlock != 123 {
		t.Fatalf("Bitcoin checkpoint changed during serial upgrade, got %+v err=%v", bitcoin, err)
	}
	if err := db.Table("chain_states").Create(map[string]any{"last_processed_block": 456}).Error; err == nil {
		t.Fatal("chain_states.chain_id still generates an implicit chain")
	}

	const check = chainIDCheck
	if err := db.Migrator().DropConstraint(&models.ChainState{}, check); err != nil {
		t.Fatal(err)
	}
	if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "chain_states.chain_id") {
		t.Fatalf("missing chain check went undetected, err=%v", err)
	}
	type staleCheckpoint struct {
		ChainID int64 `gorm:"check:chain_states_supported_chain_id_check,chain_id IN (0,1)"`
	}
	if err := db.Table("chain_states").Migrator().CreateConstraint(&staleCheckpoint{}, legacyChainIDCheck); err != nil {
		t.Fatal(err)
	}
	if err := VerifySchema(ctx, db); err == nil || !strings.Contains(err.Error(), "chain_states.chain_id") {
		t.Fatalf("stale chain check went undetected, err=%v", err)
	}
	if err := ApplyGORMMigrations(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.ChainState{ChainID: constants.Base}).Error; err != nil {
		t.Fatalf("supported chain rejected after repair: %v", err)
	}
	if err := db.Create(&models.ChainState{ChainID: -1}).Error; err == nil {
		t.Fatal("unsupported chain accepted after repair")
	}
}

func TestProductionRejectsUnknownChainBeforeChangingCheckpoints(t *testing.T) {
	db := testdb.Open(t)
	app := &application.App{DB: db}
	if err := db.AutoMigrate(&models.ChainState{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().DropConstraint(&models.ChainState{}, chainIDCheck); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.ChainState{ChainID: -1, LastProcessedBlock: 555, LastProcessedHash: "keep"}).Error; err != nil {
		t.Fatal(err)
	}
	t.Setenv("APP_ENV", "production")
	t.Setenv("ALLOW_AUTOMIGRATE_IN_PRODUCTION", "true")
	for _, apply := range []func() error{
		func() error { return ApplyGORMMigrations(t.Context(), db) },
		func() error { return Migrate(app) },
	} {
		if err := apply(); err == nil || !strings.Contains(err.Error(), "unsupported chain ID -1") {
			t.Fatalf("expected operator review before migration, got %v", err)
		}
		var legacy models.ChainState
		if err := db.Where(clause.Eq{Column: "chain_id", Value: -1}).Take(&legacy).Error; err != nil || legacy.LastProcessedBlock != 555 || legacy.LastProcessedHash != "keep" {
			t.Fatalf("unsupported checkpoint changed, got %+v err=%v", legacy, err)
		}
		if db.Migrator().HasTable(&models.Block{}) {
			t.Fatal("started migration despite unknown chain")
		}
	}
	t.Setenv("APP_ENV", "development")
	if err := Migrate(app); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.Model(&models.ChainState{}).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("development cleanup count=%d err=%v", count, err)
	}
}
