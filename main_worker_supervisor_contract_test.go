package main

import (
	"os"
	"strings"
	"testing"
)

func TestProviderHealthIsIdleLocallyUnlessRequired(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"", ""}, {"APP_ENV", "production"}, {"PROVIDER_FAILOVER_STRATEGY", "fail_closed"},
		{"PROVIDER_HEALTH_REQUIRE_HASH", "true"}, {"PROVIDER_HEALTH_INTERVAL", "5m"},
	} {
		t.Setenv("APP_ENV", "development")
		t.Setenv("PROVIDER_FAILOVER_STRATEGY", "prefer_healthy")
		t.Setenv("PROVIDER_HEALTH_REQUIRE_HASH", "")
		t.Setenv("PROVIDER_HEALTH_INTERVAL", "")
		if tc.key != "" {
			t.Setenv(tc.key, tc.value)
		}
		if periodicProviderHealthEnabled() != (tc.key != "") {
			t.Fatalf("unexpected background probe policy for %q", tc.key)
		}
	}
}

func TestMainPeriodicWorkersAreOwnedBySupervisor(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	for _, token := range []string{
		"buildGatewayWorkerSupervisor",
		"WorkerSupervisor.Start(mainCtx)",
		"WorkerSupervisor.Stop(workerCtx)",
		"startWebhookRetryWorker(ctx, notifier)",
		"supervisedWorker(\"deposit-facts\", startDepositFactWorker)",
		"supervisedWorker(\"sweep-jobs\", startSweepJobWorker)",
		"supervisedWorker(\"transfer-finalization\", startTransferFinalizationWorker)",
	} {
		if !strings.Contains(source, token) {
			t.Fatalf("main.go missing supervisor token %q", token)
		}
	}
	for _, token := range []string{
		"go startWebhookRetryWorker",
		"go startSessionExpiryWorker",
		"go startTransactionFinalityWorker",
		"go startDepositFactWorker",
		"go startOutboundTransactionWorker",
		"go startSweepJobWorker",
		"go startReconciliationWorker",
		"go startTransferFinalizationWorker",
		"go startProviderHealthWorker",
	} {
		if strings.Contains(source, token) {
			t.Fatalf("main.go still starts periodic worker directly with %q", token)
		}
	}
}
