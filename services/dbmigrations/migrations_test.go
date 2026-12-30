package dbmigrations

import (
	"reflect"
	"strings"
	"testing"

	"core/models"
)

func TestMigrationArtifactsUseGORMModels(t *testing.T) {
	if err := Validate(); err != nil {
		t.Fatalf("validate migration artifacts: %v", err)
	}
	latest, err := LatestID()
	if err != nil {
		t.Fatalf("latest id: %v", err)
	}
	if latest != "202612300021_merchant_totp" {
		t.Fatalf("latest id = %q, want merchant TOTP migration", latest)
	}

	artifacts := Artifacts()
	for id, expected := range map[string][]any{
		canonicalBlockMoneyEventSequenceMigrationID:    {&models.Block{}, &models.MoneyEventOutbox{}, &models.WebhookDelivery{}, &models.NetworkOperationalState{}},
		"202612290015_outbound_whitelist_address_case": {&models.OutboundAddressWhitelist{}},
		"202612300016_transaction_locks":               {&models.TransactionLock{}},
		"202612300017_support_inbox":                   {&models.SupportRequest{}},
		"202612300018_payment_checkout_origin":         {&models.PaymentSession{}},
		"202612300019_checkout_pending_transfers":      {&models.PaymentSession{}},
		"202612300020_platform_fees":                   {&models.PlatformFeeSetting{}, &models.LedgerEntry{}},
		latest:                                         {&models.Merchant{}},
	} {
		modelTypes := map[reflect.Type]bool{}
		for _, artifact := range artifacts {
			if artifact.ID != id {
				continue
			}
			for _, model := range artifact.Models {
				modelTypes[reflect.TypeOf(model)] = true
			}
		}
		for _, want := range expected {
			if !modelTypes[reflect.TypeOf(want)] {
				t.Fatalf("migration %s missing model %T", id, want)
			}
		}
	}
}

func TestCanonicalBlockMigrationGatesAffectedNetworksBeforeReconciliation(t *testing.T) {
	steps := canonicalBlockMoneyEventSequencePreflight()
	position := make(map[string]int, len(steps))
	byName := make(map[string]GORMStep, len(steps))
	for index, step := range steps {
		position[step.Name] = index
		byName[step.Name] = step
	}

	ensure, ok := byName["ensure_network_operational_state_gate_schema"]
	if !ok || ensure.Apply == nil {
		t.Fatal("canonical migration must safely create the durable gate table before AutoMigrate")
	}
	gate, ok := byName["gate_ambiguous_chains_for_authoritative_replay"]
	if !ok {
		t.Fatal("canonical migration is missing the affected-chain maintenance gate")
	}
	if position[gate.Name] >= position["reconcile_duplicate_canonical_heights"] {
		t.Fatal("affected chains must be durably gated before duplicate canonical rows are reconciled")
	}
	if strings.Join(gate.RequiredTables, ",") != "blocks,network_operational_states" {
		t.Fatalf("gate required tables = %v, want blocks and network_operational_states", gate.RequiredTables)
	}
	if gate.Apply == nil || position[ensure.Name] >= position[gate.Name] {
		t.Fatal("the safety gate must be available before enforcing maintenance")
	}
	for _, token := range []string{
		canonicalBlockMoneyEventSequenceMigrationID,
		"authoritative scanner replay",
		"money-state reconciliation",
		"operator must acknowledge",
	} {
		if !strings.Contains(canonicalBlockMaintenanceReason, token) {
			t.Fatalf("maintenance gate reason missing %q", token)
		}
	}
}

func TestMigrationArtifactsValidatePreAutoMigrateSteps(t *testing.T) {
	artifact := Artifacts()[len(Artifacts())-1]
	artifact.PreAutoMigrate = []GORMStep{{
		Name:           "missing_action",
		RequiredTables: []string{"blocks"},
	}}
	if err := ValidateArtifacts([]Artifact{artifact}); err == nil {
		t.Fatal("pre-auto-migrate step without a GORM action should be invalid")
	}

	artifact.PreAutoMigrate = canonicalBlockMoneyEventSequencePreflight()
	artifact.PreAutoMigrate[0].RequiredTables = []string{""}
	if err := ValidateArtifacts([]Artifact{artifact}); err == nil {
		t.Fatal("pre-auto-migrate step with blank required table should be invalid")
	}
}

func TestMigrationArtifactsRequireGovernanceMetadata(t *testing.T) {
	artifact := Artifacts()[0]
	artifact.ID = "202606300001_missing_forward_plan"
	artifact.ForwardPlan = ""

	if err := ValidateArtifacts([]Artifact{artifact}); err == nil {
		t.Fatal("migration artifact without forward plan should be invalid")
	}

	artifact = Artifacts()[0]
	artifact.ID = "202606300002_missing_verification_query"
	artifact.VerificationQuery = ""
	if err := ValidateArtifacts([]Artifact{artifact}); err == nil {
		t.Fatal("migration artifact without verification query should be invalid")
	}
}
