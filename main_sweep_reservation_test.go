package main

import (
	"core/constants"
	"core/models"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExecuteAutoSweepDepositWithJobBoundsNativeAndTokenAmounts(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "executeAutoSweepDepositWithJob")
	for _, token := range []string{
		"chain.WithdrawToken(ctx, *userDetails, *txModel.Token, txModel.Amount, reserveAddr)",
		"chains.EstimateNativeTransferFee(",
		"checkSweepWallet(chain, userWallet, userDetails)",
		"checkSweepWallet(chain, reserveWallet, reserveDetails)",
		"chain.Withdraw(ctx, *userDetails, intent.Amount, reserveAddr)",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("executeAutoSweepDepositWithJob missing sweep transfer token %q", token)
		}
	}
	if strings.Contains(body, "chain.SweepERC20To(") || strings.Contains(body, "chain.SweepTo(") {
		t.Fatal("executeAutoSweepDepositWithJob must not use full-token sweep; ledger amount stays txModel.Amount")
	}
}

func TestLifecycleWebhookCrashRecoveryCannotLeapfrogCanonicalAggregate(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "enqueueLifecycleWebhook")
	for _, token := range []string{
		"outbox.FindByEventID(ctx, payload.EventID)",
		"return event.ID",
		"outbox.HasAggregate(ctx, payload.EntityType, payload.EntityID)",
		"direct enqueue blocked for reconciliation",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("enqueueLifecycleWebhook missing canonical ordering guard %q", token)
		}
	}
	if strings.Contains(body, "EnqueueMoneyEvent") {
		t.Fatal("canonical lifecycle bridge must leave delivery creation to the ordered relay")
	}
	ownershipIndex := strings.Index(body, "outbox.HasAggregate")
	fallbackIndex := strings.Index(body, "WebhookDeliveryRepo.EnqueueLifecycle")
	if ownershipIndex < 0 || fallbackIndex < 0 || ownershipIndex > fallbackIndex {
		t.Fatal("aggregate ownership must be checked before the legacy direct-delivery fallback")
	}
}

func TestExecuteAutoSweepDepositWithJobRequiresDurableJobAndLedgerRepo(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "executeAutoSweepDepositWithJob")
	for _, token := range []string{
		"job == nil",
		"job.ID == uuid.Nil",
		"coreApplication.CORE.Router.LedgerRepo == nil",
		"repositories.ErrLedgerReservationRequired",
		"LedgerRepo.CreateSweepHold(ctx, *job, *txModel)",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("executeAutoSweepDepositWithJob missing durable job/ledger guard token %q", token)
		}
	}
}

func TestSweepSchedulingUsesDurableJobFromFinalizedPaths(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	finalityBody := extractMainSweepFunctionBody(t, source, "finalizePendingTransactions")
	for _, token := range []string{
		"handlePaymentDeposit(ctx, notifier, finalized)",
		"enqueueSweepJob(ctx, finalized)",
	} {
		if !strings.Contains(finalityBody, token) {
			t.Fatalf("pending-finality path missing durable sweep scheduling token %q", token)
		}
	}
}

func TestEnqueueSweepJobSkipsReserveWalletsAndEmitsRequestedOnlyOnCreate(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "enqueueSweepJob")
	for _, token := range []string{
		"userWallet.HDAddressId == 0",
		"SweepJobRepo.EnqueueForTransaction(ctx, *txModel)",
		"if created && job != nil",
		"constants.WebhookEventSweepRequestedV1",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("enqueueSweepJob missing idempotent scheduling token %q", token)
		}
	}
	skipIndex := strings.Index(body, "userWallet.HDAddressId == 0")
	enqueueIndex := strings.Index(body, "SweepJobRepo.EnqueueForTransaction(ctx, *txModel)")
	eventIndex := strings.Index(body, "constants.WebhookEventSweepRequestedV1")
	createdIndex := strings.Index(body, "if created && job != nil")
	if skipIndex == -1 || enqueueIndex == -1 || skipIndex > enqueueIndex {
		t.Fatal("enqueueSweepJob must skip reserve/non-user wallets before creating sweep jobs")
	}
	if createdIndex == -1 || eventIndex == -1 || createdIndex > eventIndex {
		t.Fatal("sweep.requested.v1 must only be emitted when EnqueueForTransaction creates a new job")
	}
}

func TestShouldAttemptSweepPrefundUsesParentJobRetryWindow(t *testing.T) {
	t.Setenv("SWEEP_PREFUND_RETRY_AFTER", "10m")
	if !shouldAttemptSweepPrefund(nil) {
		t.Fatal("nil job should allow prefund attempt")
	}

	now := time.Now()
	if !shouldAttemptSweepPrefund(&models.SweepJob{}) {
		t.Fatal("job without prefunded_at should allow prefund attempt")
	}
	if shouldAttemptSweepPrefund(&models.SweepJob{PrefundedAt: &now}) {
		t.Fatal("recent prefund should suppress duplicate prefund attempt")
	}
	if shouldAttemptSweepPrefund(&models.SweepJob{PrefundLastAttemptAt: &now}) {
		t.Fatal("recent failed prefund attempt should suppress duplicate prefund attempt")
	}
	old := now.Add(-11 * time.Minute)
	if !shouldAttemptSweepPrefund(&models.SweepJob{PrefundedAt: &old, PrefundLastAttemptAt: &old}) {
		t.Fatal("prefund older than retry window should allow another attempt")
	}
}

func TestExecuteAutoSweepDepositReservesPrefundAttemptBeforeFunding(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "executeAutoSweepDepositWithJob")
	reserveIndex := strings.Index(body, "reserveSweepPrefundAttempt(ctx, job)")
	prefundIndex := strings.Index(body, "chain.PrefundGas(ctx, *reserveDetails, userDetails.Address)")
	if reserveIndex == -1 || prefundIndex == -1 {
		t.Fatal("token sweep prefund must reserve durable prefund attempt before funding broadcast")
	}
	if reserveIndex > prefundIndex {
		t.Fatal("prefund attempt reservation must happen before PrefundGas")
	}
}

func TestSweepPrefundMaxAttemptsHonorsEnv(t *testing.T) {
	t.Setenv("SWEEP_PREFUND_MAX_ATTEMPTS", "5")
	if got := sweepPrefundMaxAttempts(); got != 5 {
		t.Fatalf("prefund max attempts = %d, want 5", got)
	}
	t.Setenv("SWEEP_PREFUND_MAX_ATTEMPTS", "0")
	if got := sweepPrefundMaxAttempts(); got != 3 {
		t.Fatalf("invalid prefund max attempts = %d, want fallback", got)
	}
}

func TestSweepJobLockTimeoutCannotExpireBeforeExecutionTimeout(t *testing.T) {
	t.Setenv("SWEEP_JOB_LOCK_TIMEOUT", "10s")
	if got := sweepJobLockTimeout(); got <= sweepJobExecutionTimeout {
		t.Fatalf("lock timeout = %s, must exceed execution timeout %s", got, sweepJobExecutionTimeout)
	}
	t.Setenv("SWEEP_JOB_LOCK_TIMEOUT", "91s")
	if got := sweepJobLockTimeout(); got != sweepJobExecutionTimeout+30*time.Second {
		t.Fatalf("lock timeout = %s, want execution timeout plus safety buffer", got)
	}
}

func TestFinalizeProcessingTransfersRequiresFinalityEvidence(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "finalizeProcessingTransfers")
	for _, token := range []string{
		"outboundTerminalTransaction(ctx, router.TxRescanService",
		"continue",
		"models.WithdrawalStatusFinalized",
		"constants.WebhookEventPayoutFinalizedV1",
		"constants.WebhookEventPayoutFailedV1",
		"constants.WebhookEventRefundSucceededV1",
		"constants.WebhookEventRefundFailedV1",
		"openOutboundLifecycleReconciliation",
		"terminalTx.Status == models.TransactionStatusFailed",
		"MarkResourceFinalized(ctx, models.OutboundResourceWithdrawal",
		"MarkResourceFinalized(ctx, models.OutboundResourceRefund",
		"MarkResourceTerminalFailed(ctx, models.OutboundResourceWithdrawal",
		"MarkResourceTerminalFailed(ctx, models.OutboundResourceRefund",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("finalizeProcessingTransfers missing finality evidence token %q", token)
		}
	}
	finalityIndex := strings.Index(body, "outboundTerminalTransaction(ctx, router.TxRescanService")
	refundFinalityIndex := strings.LastIndex(body, "outboundTerminalTransaction(ctx, router.TxRescanService")
	withdrawalFinalizeIndex := strings.Index(body, "router.WithdrawalRepo.FinalizeProcessingWithLedger")
	refundFinalizeIndex := strings.Index(body, "router.RefundRepo.MarkSucceededWithLedger")
	if finalityIndex == -1 || withdrawalFinalizeIndex == -1 || refundFinalizeIndex == -1 {
		t.Fatal("finalizer is missing finality checks or terminal update calls")
	}
	if refundFinalityIndex <= withdrawalFinalizeIndex || refundFinalityIndex > refundFinalizeIndex {
		t.Fatal("refund finalization must independently verify the outbound transaction before ledger debit")
	}
	if finalityIndex > withdrawalFinalizeIndex {
		t.Fatal("withdrawal finalization must be gated by finality evidence before ledger debit")
	}
}

func TestProcessSweepJobsDefersReleaseUntilVerifiedFinality(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "processSweepJobs")
	if !strings.Contains(body, "sweep broadcast missing transaction hash") || strings.Contains(body, ".MarkSucceeded(") || strings.Contains(body, ".PostSweepRelease(") || strings.Contains(body, "WebhookEventSweepSucceededV1") {
		t.Fatal("sweep broadcast must require a hash and cannot settle funds")
	}
	finalizer := extractMainSweepFunctionBody(t, string(sourceBytes), "finalizeSweepTransfers")
	verify := strings.Index(finalizer, "outboundTerminalTransaction(")
	apply := strings.Index(finalizer, ".FinalizeSweep(")
	if verify < 0 || apply < verify {
		t.Fatal("sweep release must follow verified network finality")
	}
}

func TestProcessSweepJobsSchedulesMissingFinalizedSweepsBeforeClaim(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "processSweepJobs")
	scheduleIndex := strings.Index(body, "scheduleMissingFinalizedSweepJobs(ctx, router)")
	claimIndex := strings.Index(body, "router.SweepJobRepo.ClaimDue(ctx, 25, sweepJobLockTimeout())")
	if scheduleIndex == -1 || claimIndex == -1 {
		t.Fatal("processSweepJobs must schedule missing finalized sweeps before claim")
	}
	if scheduleIndex > claimIndex {
		t.Fatal("missing finalized sweeps must be scheduled before ClaimDue")
	}
}

func TestSweepDeadLetterUnclassifiedFailureOpensReconciliation(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "releaseSweepHoldOnPreBroadcastDeadLetter")
	if !strings.Contains(body, "\"sweep_dead_letter_broadcast_uncertain\"") {
		t.Fatal("unclassified sweep dead-letter failures must open reconciliation")
	}
}

func TestProcessSweepJobsDeadLettersBroadcastUncertainBeforeRetry(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "processSweepJobs")
	for _, token := range []string{
		"sweepFailureBroadcastUncertain(err)",
		"markSweepBroadcastUncertainAndReconcile(ctx, router, job, txModel, \"sweep_broadcast_uncertain\", err)",
		"markSweepBroadcastUncertainAndReconcile(ctx, router, job, txModel, \"sweep_broadcast_missing_tx_hash\", err)",
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("processSweepJobs missing broadcast-uncertain guard token %q", token)
		}
	}

	executeStart := strings.Index(body, "result, err := executeSweepJob")
	if executeStart == -1 {
		t.Fatal("processSweepJobs missing executeSweepJob call")
	}
	executeErrBranch := body[executeStart:]
	uncertainIndex := strings.Index(executeErrBranch, "sweepFailureBroadcastUncertain(err)")
	failedIndex := strings.Index(executeErrBranch, "router.SweepJobRepo.MarkFailed(ctx, job.ID, err)")
	if uncertainIndex == -1 || failedIndex == -1 || uncertainIndex > failedIndex {
		t.Fatal("processSweepJobs must route broadcast-uncertain failures before retryable MarkFailed")
	}
}

func TestProcessSweepJobsRoutesRecoveredProcessingToReconciliationBeforeExecution(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "processSweepJobs")
	staleIndex := strings.Index(body, "job.Status == models.SweepJobStatusProcessing")
	if staleIndex == -1 {
		t.Fatal("processSweepJobs must detect reclaimed stale processing jobs")
	}
	reconcileIndex := strings.Index(body, "\"sweep_stale_processing_recovered\"")
	executeIndex := strings.Index(body, "result, err := executeSweepJob")
	if reconcileIndex == -1 || executeIndex == -1 {
		t.Fatal("processSweepJobs missing stale reconciliation or execute call")
	}
	if staleIndex > executeIndex || reconcileIndex > executeIndex {
		t.Fatal("stale processing jobs must reconcile before executeSweepJob")
	}
}

func TestProcessSweepJobsHandlesBroadcastUncertainMarkFailuresAndReloadFallback(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	helper := extractMainSweepFunctionBody(t, string(sourceBytes), "markSweepBroadcastUncertainAndReconcile")
	for _, token := range []string{
		"MarkBroadcastUncertain(ctx, job.ID, err)",
		"if markErr != nil",
		"\"sweep_broadcast_uncertain_mark_failed\"",
		"if findErr != nil",
		"fallback.Status = models.SweepJobStatusDeadLetter",
	} {
		if !strings.Contains(helper, token) {
			t.Fatalf("broadcast uncertainty helper missing %q", token)
		}
	}
}

func TestPrepareSweepOutboundRoutesRecoveredBroadcastAttemptToOperatorAction(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	body := extractMainSweepFunctionBody(t, string(sourceBytes), "prepareSweepOutbound")
	for _, token := range []string{
		"outboundTx.Status == models.OutboundStatusBroadcastAttempted",
		`strings.TrimSpace(outboundTx.TxHash) == ""`,
		`MarkNeedsOperatorAction(ctx, outboundTx.ID, "broadcast_recovery_required", err.Error())`,
		`openSweepLedgerReconciliation(ctx, job, &txModel, "sweep_outbound_broadcast_attempt_recovered", err)`,
	} {
		if !strings.Contains(body, token) {
			t.Fatalf("prepareSweepOutbound missing recovered broadcast-attempt guard token %q", token)
		}
	}
	recoveryIndex := strings.Index(body, "outboundTx.Status == models.OutboundStatusBroadcastAttempted")
	reserveIndex := strings.Index(body, "ReserveSequence(ctx, *outboundTx")
	if recoveryIndex == -1 || reserveIndex == -1 || recoveryIndex > reserveIndex {
		t.Fatal("recovered sweep broadcast attempts must be routed to operator action before reserving/broadcasting again")
	}
}

func TestOutboundTransactionWorkerPersistsHashBeforeLifecycleBroadcastEvent(t *testing.T) {
	sourceBytes, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(sourceBytes)
	workerBody := extractMainSweepFunctionBody(t, source, "executeOutboundTransaction")
	for _, token := range []string{
		"MarkBroadcastAttempted(ctx, outbound.ID)",
		"apiHandlers.ExecuteReservedWalletTransfer",
		"MarkBroadcasted(ctx, outbound.ID, txHash)",
		"ConsumeResource(ctx, reservation.ID, txHash)",
		"recordOutboundBroadcast(ctx, outbound, txHash)",
		"OutboundTransferFailureBroadcastUncertain(err)",
		`MarkNeedsOperatorAction(ctx, outbound.ID, "broadcast_uncertain", errText)`,
	} {
		if !strings.Contains(workerBody, token) {
			t.Fatalf("executeOutboundTransaction missing durable outbound token %q", token)
		}
	}
	markIndex := strings.Index(workerBody, "MarkBroadcasted(ctx, outbound.ID, txHash)")
	eventIndex := strings.Index(workerBody, "recordOutboundBroadcast(ctx, outbound, txHash)")
	if markIndex == -1 || eventIndex == -1 || markIndex > eventIndex {
		t.Fatal("outbound worker must persist tx hash before lifecycle broadcast events")
	}

	recordBody := extractMainSweepFunctionBody(t, source, "recordOutboundBroadcast")
	for _, token := range []string{
		"WithdrawalRepo.RecordBroadcast",
		"RefundRepo.RecordBroadcast",
		"constants.WebhookEventPayoutBroadcastV1",
		"constants.WebhookEventRefundBroadcastV1",
	} {
		if !strings.Contains(recordBody, token) {
			t.Fatalf("recordOutboundBroadcast missing lifecycle token %q", token)
		}
	}
}

func TestSweepFailureBroadcastUncertainClassifiesPostBroadcastErrors(t *testing.T) {
	for _, errText := range []string{
		"ethereum tx broadcast failed: context deadline exceeded",
		"solana tx broadcast failed: rpc unavailable",
		"replacement transaction underpriced",
		"nonce too low",
		"transaction already known in mempool",
	} {
		if !sweepFailureBroadcastUncertain(errors.New(errText)) {
			t.Fatalf("expected broadcast-uncertain classification for %q", errText)
		}
	}
	for _, errText := range []string{
		"ledger reservation is required before outbound transfer",
		"wallet not found",
		"resource reservation failed: chain resource already reserved",
	} {
		if sweepFailureBroadcastUncertain(errors.New(errText)) {
			t.Fatalf("expected pre-broadcast classification for %q", errText)
		}
	}
}

func TestSweepAmountUsesOnlyThisDeposit(t *testing.T) {
	for _, tc := range []struct {
		id   constants.ChainID
		raw  string
		fee  int64
		want string
	}{
		{constants.Ethereum, "1000000000000000000", 42000, "999999999999958000"},
		{constants.Solana, "5100", 5000, "100"},
		{constants.TRON, "1200000", 100000, "1100000"},
		{constants.TRONTestnet, "70000", 0, "70000"},
		{constants.Bitcoin, "1000", 454, "546"},
		{constants.Bitcoin, "1000", 455, ""},
		{constants.Ethereum, "5", 0, ""},
		{constants.Solana, "50", 50, ""},
		{constants.Ethereum, "100", -1, ""},
	} {
		got, err := sweepNetAmount(tc.id, tc.raw, big.NewInt(tc.fee))
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Fatalf("net amount for %+v: %s %v", tc, got, err)
		}
	}
}

func extractMainSweepFunctionBody(t *testing.T, source, functionName string) string {
	t.Helper()
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, "main.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == functionName && f.Body != nil {
			return source[set.Position(f.Body.Pos()).Offset:set.Position(f.Body.End()).Offset]
		}
	}
	t.Fatalf("function %s not found", functionName)
	return ""
}
