package repositories

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"core/constants"
	"core/models"
	webhooksvc "core/services/webhook"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type WebhookDeliveryRepo struct {
	db *gorm.DB
}

var (
	ErrWebhookReplayScopeDenied = errors.New("webhook delivery not found")
	ErrWebhookReplayNotReady    = errors.New("webhook delivery is not in a replayable state")
	ErrWebhookDeliveryConflict  = errors.New("webhook delivery event identity conflicts with existing row")
	ErrWebhookDeliveryLeaseLost = errors.New("webhook delivery lease is no longer owned by this worker")
)

type WebhookReplayParams struct {
	DeliveryID  uuid.UUID
	ActorEmail  string
	MerchantID  *uuid.UUID
	DomainID    *uuid.UUID
	RequestedAt time.Time
	FailedOnly  bool
}

func NewWebhookDeliveryRepo(db *gorm.DB) *WebhookDeliveryRepo {
	return &WebhookDeliveryRepo{db: db}
}

func (r *WebhookDeliveryRepo) Create(ctx context.Context, delivery *models.WebhookDelivery) error {
	return r.createWithDB(ctx, r.db, delivery)
}

func (r *WebhookDeliveryRepo) createWithDB(ctx context.Context, tx *gorm.DB, delivery *models.WebhookDelivery) error {
	if delivery.ID == uuid.Nil {
		delivery.ID = uuid.New()
	}
	if delivery.EventVersion == "" {
		delivery.EventVersion = "v1"
	}
	if delivery.Status == "" {
		delivery.Status = models.WebhookDeliveryStatusPending
	}
	now := time.Now()
	if delivery.CreatedAt.IsZero() {
		delivery.CreatedAt = now
	}
	delivery.UpdatedAt = now
	return tx.WithContext(ctx).Create(delivery).Error
}

func (r *WebhookDeliveryRepo) enqueueByEventID(ctx context.Context, eventID string, strictPayload bool, build func() *models.WebhookDelivery) (*models.WebhookDelivery, bool, error) {
	if eventID == "" || build == nil {
		return nil, false, gorm.ErrInvalidData
	}
	var delivery *models.WebhookDelivery
	created := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockTransactionKey(ctx, tx, "webhook-delivery:"+eventID); err != nil {
			return err
		}
		var existing models.WebhookDelivery
		err := tx.WithContext(ctx).
			Where(eq("event_id", eventID)).
			Clauses(clause.OrderBy{Expression: clause.CommaExpression{Exprs: []clause.Expression{
				ne("original_delivery_id", nil), field("original_delivery_id"), field("created_at"), field("id"),
			}}}).
			Take(&existing).Error
		if err == nil {
			candidate := build()
			if candidate == nil {
				return gorm.ErrInvalidData
			}
			candidate.EventID = eventID
			if !webhookDeliveryEventCompatible(existing, *candidate, strictPayload) {
				return ErrWebhookDeliveryConflict
			}
			delivery = &existing
			return nil
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		next := build()
		if next == nil {
			return gorm.ErrInvalidData
		}
		if next.ID == uuid.Nil {
			next.ID = uuid.New()
		}
		next.EventID = eventID
		if err := r.prepareWebhookDeliveryMetadata(ctx, tx, next); err != nil {
			return err
		}
		if err := r.createWithDB(ctx, tx, next); err != nil {
			return err
		}
		delivery = next
		created = true
		return nil
	})
	return delivery, created, err
}

func webhookDeliveryEventCompatible(existing, candidate models.WebhookDelivery, strictPayload bool) bool {
	if candidate.EventVersion == "" {
		candidate.EventVersion = constants.WebhookEventVersionV1
	}
	if candidate.IdempotencyKey == "" {
		candidate.IdempotencyKey = candidate.EventID
	}
	resourceType, resourceID := webhookDeliveryResource(&candidate)
	if existing.MerchantID != candidate.MerchantID ||
		existing.DomainID != candidate.DomainID ||
		strings.TrimSpace(existing.EventID) != strings.TrimSpace(candidate.EventID) ||
		strings.TrimSpace(existing.EventType) != strings.TrimSpace(candidate.EventType) ||
		strings.TrimSpace(existing.EventVersion) != strings.TrimSpace(candidate.EventVersion) ||
		strings.TrimSpace(existing.IdempotencyKey) != strings.TrimSpace(candidate.IdempotencyKey) ||
		strings.TrimSpace(existing.EntityType) != strings.TrimSpace(candidate.EntityType) ||
		!sameWebhookUUID(existing.EntityID, candidate.EntityID) ||
		!sameWebhookUUID(existing.PaymentID, candidate.PaymentID) ||
		!sameWebhookUUID(existing.TransactionID, candidate.TransactionID) ||
		strings.TrimSpace(existing.ResourceType) != strings.TrimSpace(resourceType) ||
		strings.TrimSpace(existing.ResourceID) != strings.TrimSpace(resourceID) {
		return false
	}
	if !strictPayload {
		return true
	}
	existingPayload, err := webhookBusinessPayload(existing.PayloadJSON)
	if err != nil {
		return false
	}
	candidatePayload, err := webhookBusinessPayload(candidate.PayloadJSON)
	return err == nil && existingPayload == candidatePayload
}

func sameWebhookUUID(left, right *uuid.UUID) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func webhookBusinessPayload(raw string) (string, error) {
	var payload map[string]any
	// Numeric payloads can exceed the precision of a float64. A rounded
	// comparison would treat two distinct event snapshots as identical.
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	if !json.Valid([]byte(raw)) || decoder.Decode(&payload) != nil || payload == nil {
		return "", gorm.ErrInvalidData
	}
	for _, field := range []string{
		"delivery_id",
		"resource_type",
		"resource_id",
		"sequence",
		"idempotency_key",
		"original_delivery_id",
		"replay_count",
		// Lifecycle producers can materialize the same durable event before
		// and after the relay observes it. These envelope timestamps are not
		// allowed to turn an identical EventID/business state into a second
		// event; the first immutable snapshot remains authoritative.
		"occurred_at",
		"updated_at",
	} {
		delete(payload, field)
	}
	canonical, err := json.Marshal(payload)
	return string(canonical), err
}

func (r *WebhookDeliveryRepo) prepareWebhookDeliveryMetadata(ctx context.Context, tx *gorm.DB, delivery *models.WebhookDelivery) error {
	if delivery == nil {
		return gorm.ErrInvalidData
	}
	if strings.TrimSpace(delivery.IdempotencyKey) == "" {
		delivery.IdempotencyKey = delivery.EventID
	}
	resourceType, resourceID := webhookDeliveryResource(delivery)
	if resourceType == "" || resourceID == "" {
		return enrichWebhookDeliveryPayload(delivery)
	}
	delivery.ResourceType = resourceType
	delivery.ResourceID = resourceID
	if delivery.Sequence > 0 {
		return enrichWebhookDeliveryPayload(delivery)
	}
	lockKey := fmt.Sprintf("webhook-resource-sequence:%s:%s:%s", delivery.DomainID, resourceType, resourceID)
	if err := lockTransactionKey(ctx, tx, lockKey); err != nil {
		return err
	}
	var sequence models.WebhookResourceSequence
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Where(clause.And(eq("domain_id", delivery.DomainID), eq("resource_type", resourceType), eq("resource_id", resourceID))).
		First(&sequence).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		sequence = models.WebhookResourceSequence{
			ID:           uuid.New(),
			MerchantID:   delivery.MerchantID,
			DomainID:     delivery.DomainID,
			ResourceType: resourceType,
			ResourceID:   resourceID,
			LastSequence: 1,
		}
		if err := tx.WithContext(ctx).Create(&sequence).Error; err != nil {
			return err
		}
		delivery.Sequence = 1
		return enrichWebhookDeliveryPayload(delivery)
	}
	if err != nil {
		return err
	}
	sequence.LastSequence++
	sequence.UpdatedAt = time.Now()
	if err := tx.WithContext(ctx).Save(&sequence).Error; err != nil {
		return err
	}
	delivery.Sequence = sequence.LastSequence
	return enrichWebhookDeliveryPayload(delivery)
}

func enrichWebhookDeliveryPayload(delivery *models.WebhookDelivery) error {
	if delivery == nil || strings.TrimSpace(delivery.PayloadJSON) == "" {
		return nil
	}
	body, err := webhooksvc.EnrichPayloadJSON([]byte(delivery.PayloadJSON), webhooksvc.DeliveryMetadata{
		DeliveryID:     delivery.ID.String(),
		ResourceType:   delivery.ResourceType,
		ResourceID:     delivery.ResourceID,
		Sequence:       delivery.Sequence,
		IdempotencyKey: delivery.IdempotencyKey,
		ReplayCount:    delivery.ReplayCount,
	})
	if err != nil {
		return err
	}
	delivery.PayloadJSON = string(body)
	return nil
}

func webhookDeliveryResource(delivery *models.WebhookDelivery) (string, string) {
	resourceType := strings.TrimSpace(delivery.ResourceType)
	resourceID := strings.TrimSpace(delivery.ResourceID)
	if resourceType == "" {
		resourceType = strings.TrimSpace(delivery.EntityType)
	}
	if resourceID == "" {
		if delivery.EntityID != nil {
			resourceID = delivery.EntityID.String()
		} else if delivery.PaymentID != nil {
			resourceID = delivery.PaymentID.String()
			if resourceType == "" {
				resourceType = "payment"
			}
		} else if delivery.TransactionID != nil {
			resourceID = delivery.TransactionID.String()
			if resourceType == "" {
				resourceType = "transaction"
			}
		}
	}
	return resourceType, resourceID
}

func (r *WebhookDeliveryRepo) EnqueueTransaction(ctx context.Context, domain models.Domain, txModel models.Transaction) (*models.WebhookDelivery, bool, error) {
	if txModel.MerchantID == nil || txModel.DomainID == nil || txModel.ID == uuid.Nil || txModel.UniqueHash == "" || txModel.EventType == "" {
		return nil, false, gorm.ErrInvalidData
	}
	eventID := webhooksvc.TransactionEventID(txModel)
	if eventID == "" {
		return nil, false, gorm.ErrInvalidData
	}
	body, err := webhooksvc.TransactionPayloadJSON(txModel, webhooksvc.DeliveryMetadata{})
	if err != nil {
		return nil, false, err
	}
	return r.enqueueByEventID(ctx, eventID, false, func() *models.WebhookDelivery {
		mode, target, subject := notificationSnapshot(domain)
		return &models.WebhookDelivery{
			MerchantID:       *txModel.MerchantID,
			DomainID:         *txModel.DomainID,
			TransactionID:    &txModel.ID,
			EventType:        txModel.EventType,
			EventVersion:     constants.WebhookEventVersionV1,
			EntityType:       "transaction",
			EntityID:         &txModel.ID,
			PayloadJSON:      string(body),
			NotificationMode: mode,
			TargetURL:        target,
			TargetSubject:    subject,
			Status:           models.WebhookDeliveryStatusPending,
		}
	})
}

func (r *WebhookDeliveryRepo) EnqueuePayment(ctx context.Context, domain models.Domain, session models.PaymentSession) (*models.WebhookDelivery, bool, error) {
	if session.ID == uuid.Nil || session.WebhookEvent == "" {
		return nil, false, gorm.ErrInvalidData
	}
	eventID := webhooksvc.PaymentEventID(session)
	if eventID == "" {
		return nil, false, gorm.ErrInvalidData
	}
	body, err := webhooksvc.PaymentPayloadJSON(session, webhooksvc.DeliveryMetadata{})
	if err != nil {
		return nil, false, err
	}
	return r.enqueueByEventID(ctx, eventID, false, func() *models.WebhookDelivery {
		mode, target, subject := notificationSnapshot(domain)
		return &models.WebhookDelivery{
			MerchantID:       session.MerchantID,
			DomainID:         session.DomainID,
			PaymentID:        &session.ID,
			EventType:        session.WebhookEvent,
			EventVersion:     constants.WebhookEventVersionV1,
			EntityType:       "payment",
			EntityID:         &session.ID,
			PayloadJSON:      string(body),
			NotificationMode: mode,
			TargetURL:        target,
			TargetSubject:    subject,
			Status:           models.WebhookDeliveryStatusPending,
		}
	})
}

// EnqueueMoneyEvent translates a canonical money-event outbox record into the
// shared webhook/NATS delivery queue without rebuilding its payload. EventID is
// the durable idempotency boundary, matching transaction and payment enqueueing.
func (r *WebhookDeliveryRepo) EnqueueMoneyEvent(ctx context.Context, domain models.Domain, event models.MoneyEventOutbox) (*models.WebhookDelivery, bool, error) {
	eventID := strings.TrimSpace(event.EventID)
	eventType := strings.TrimSpace(event.EventType)
	aggregateType := strings.TrimSpace(event.AggregateType)
	aggregateID := strings.TrimSpace(event.AggregateID)
	idempotencyKey := strings.TrimSpace(event.IdempotencyKey)
	payloadJSON := strings.TrimSpace(event.PayloadJSON)
	if eventID == "" ||
		eventType == "" ||
		aggregateType == "" ||
		aggregateID == "" ||
		idempotencyKey == "" ||
		payloadJSON == "" ||
		event.MerchantID == uuid.Nil ||
		event.DomainID == uuid.Nil ||
		domain.ID != event.DomainID ||
		domain.MerchantID != event.MerchantID {
		return nil, false, gorm.ErrInvalidData
	}

	eventVersion := strings.TrimSpace(event.EventVersion)
	if eventVersion == "" {
		eventVersion = constants.WebhookEventVersionV1
	}
	var entityID *uuid.UUID
	if parsed, err := uuid.Parse(aggregateID); err == nil {
		entityID = &parsed
	}
	var paymentID *uuid.UUID
	if strings.EqualFold(aggregateType, "payment") && entityID != nil {
		parsed := *entityID
		paymentID = &parsed
	}
	var transactionID *uuid.UUID
	if strings.EqualFold(aggregateType, "transaction") && entityID != nil {
		parsed := *entityID
		transactionID = &parsed
	}

	return r.enqueueByEventID(ctx, eventID, true, func() *models.WebhookDelivery {
		mode, target, subject := notificationSnapshot(domain)
		return &models.WebhookDelivery{
			MerchantID:       event.MerchantID,
			DomainID:         event.DomainID,
			PaymentID:        paymentID,
			TransactionID:    transactionID,
			EventType:        eventType,
			EventVersion:     eventVersion,
			EntityType:       aggregateType,
			EntityID:         entityID,
			ResourceType:     aggregateType,
			ResourceID:       aggregateID,
			IdempotencyKey:   idempotencyKey,
			PayloadJSON:      payloadJSON,
			NotificationMode: mode,
			TargetURL:        target,
			TargetSubject:    subject,
			Status:           models.WebhookDeliveryStatusPending,
		}
	})
}

func (r *WebhookDeliveryRepo) EnqueueLifecycle(ctx context.Context, domain models.Domain, payload webhooksvc.LifecyclePayload) (*models.WebhookDelivery, bool, error) {
	if strings.TrimSpace(payload.EventID) == "" ||
		strings.TrimSpace(payload.EventType) == "" ||
		strings.TrimSpace(payload.EntityType) == "" ||
		strings.TrimSpace(payload.EntityID) == "" {
		return nil, false, gorm.ErrInvalidData
	}
	body, err := payload.Body()
	if err != nil {
		return nil, false, err
	}
	return r.enqueueByEventID(ctx, payload.EventID, true, func() *models.WebhookDelivery {
		mode, target, subject := notificationSnapshot(domain)
		return &models.WebhookDelivery{
			MerchantID:       domain.MerchantID,
			DomainID:         domain.ID,
			EventType:        payload.EventType,
			EventVersion:     payload.EventVersion,
			EntityType:       payload.EntityType,
			EntityID:         payload.EntityUUID(),
			PayloadJSON:      string(body),
			NotificationMode: mode,
			TargetURL:        target,
			TargetSubject:    subject,
			Status:           models.WebhookDeliveryStatusPending,
		}
	})
}

func notificationTarget(domain models.Domain) string {
	if domain.UsesNATS() {
		return domain.NATSURL
	}
	return domain.WebhookURL
}

func notificationSnapshot(domain models.Domain) (mode, target, subject string) {
	mode = domain.EffectiveNotificationMode()
	target = notificationTarget(domain)
	if mode == models.DomainNotificationNATS {
		subject = domain.EffectiveNATSSubject()
	}
	return strings.TrimSpace(mode), strings.TrimSpace(target), strings.TrimSpace(subject)
}

// HasActivePaymentDelivery reports whether a payment already has work in the
// durable delivery queue. Bridges use it to avoid inserting a second legacy row
// that could bypass the resource-ordered canonical delivery.
func (r *WebhookDeliveryRepo) HasActivePaymentDelivery(ctx context.Context, paymentID uuid.UUID) (bool, error) {
	if r == nil || r.db == nil {
		return false, gorm.ErrInvalidDB
	}
	if paymentID == uuid.Nil {
		return false, gorm.ErrInvalidData
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var row models.WebhookDelivery
	err := r.db.WithContext(ctx).
		Select("id").
		Where(eq("payment_id", paymentID)).
		Where(in("status", []string{
			models.WebhookDeliveryStatusPending,
			models.WebhookDeliveryStatusProcessing,
			models.WebhookDeliveryStatusFailed,
		})).
		First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// HasPaymentDeliveryForEvent returns whether this payment lifecycle event has
// ever entered the durable queue and whether one equivalent canonical/legacy
// delivery already succeeded. Bridges use this to repair legacy source state
// without bypassing an existing dead-letter row or sending a second payload.
func (r *WebhookDeliveryRepo) HasPaymentDeliveryForEvent(ctx context.Context, paymentID uuid.UUID, eventType string) (bool, bool, error) {
	if r == nil || r.db == nil {
		return false, false, gorm.ErrInvalidDB
	}
	eventType = strings.TrimSpace(eventType)
	if paymentID == uuid.Nil || eventType == "" {
		return false, false, gorm.ErrInvalidData
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var rows []models.WebhookDelivery
	if err := r.db.WithContext(ctx).
		Select("event_type", "status").
		Where(eq("payment_id", paymentID)).
		Find(&rows).Error; err != nil {
		return false, false, err
	}
	found := false
	for _, row := range rows {
		if !webhooksvc.MoneyEventTypesEquivalent(row.EventType, eventType) {
			continue
		}
		found = true
		if row.Status == models.WebhookDeliveryStatusSucceeded {
			return true, true, nil
		}
	}
	return found, false, nil
}

// MarkAttempt accepts an outcome only from the worker that owns the current
// processing lease. ClaimDue rotates LeaseToken on every claim/reclaim, so an
// expired worker cannot commit after another worker has taken ownership.
func (r *WebhookDeliveryRepo) MarkAttempt(ctx context.Context, id, leaseToken uuid.UUID, delivered bool, lastErr error) error {
	if r == nil || r.db == nil {
		return gorm.ErrInvalidDB
	}
	if id == uuid.Nil || leaseToken == uuid.Nil {
		return gorm.ErrInvalidData
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var current models.WebhookDelivery
	if err := r.db.WithContext(ctx).First(&current, eq("id", id)).Error; err != nil {
		return err
	}
	if current.Status != models.WebhookDeliveryStatusProcessing ||
		current.LeaseToken == nil ||
		*current.LeaseToken != leaseToken {
		return ErrWebhookDeliveryLeaseLost
	}

	updates := map[string]any{
		"attempts":    increment("attempts"),
		"lease_token": nil,
		"updated_at":  time.Now(),
	}
	if delivered {
		now := time.Now()
		updates["status"] = models.WebhookDeliveryStatusSucceeded
		updates["delivered_at"] = &now
		updates["last_error"] = ""
		updates["failure_category"] = ""
		updates["next_retry_at"] = nil
		updates["operator_action"] = ""
	} else {
		status, operatorAction := webhookDeliveryFailureState(current.Attempts, lastErr)
		updates["status"] = status
		if lastErr != nil {
			updates["last_error"] = webhooksvc.SanitizeDeliveryError(lastErr)
			updates["failure_category"] = webhooksvc.FailureCategory(lastErr)
		}
		if status == models.WebhookDeliveryStatusDeadLetter {
			updates["next_retry_at"] = nil
		} else {
			next := time.Now().Add(webhookRetryBackoff(current.Attempts + 1))
			updates["next_retry_at"] = &next
		}
		updates["operator_action"] = operatorAction
	}
	result := r.db.WithContext(ctx).
		Model(&models.WebhookDelivery{}).
		Where(clause.And(eq("id", id), eq("status", models.WebhookDeliveryStatusProcessing), eq("lease_token", leaseToken))).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrWebhookDeliveryLeaseLost
	}
	return nil
}

func webhookDeliveryFailureState(currentAttempts uint, lastErr error) (string, string) {
	if isPermanentDeliveryError(lastErr) || currentAttempts+1 >= webhookMaxAttempts() {
		return models.WebhookDeliveryStatusDeadLetter, "replay_or_investigate"
	}
	return models.WebhookDeliveryStatusFailed, "waiting_retry"
}

func webhookMaxAttempts() uint {
	return uintFromEnv("WEBHOOK_MAX_ATTEMPTS", 8)
}

func webhookDeliveryClaimTimeout() time.Duration {
	timeout := durationFromEnv("WEBHOOK_DELIVERY_CLAIM_TIMEOUT", 2*time.Minute)
	// Main claims five rows and the delivery boundary permits up to twenty
	// seconds per row. A shorter lease can expire before the final row is sent.
	if timeout < 2*time.Minute {
		return 2 * time.Minute
	}
	return timeout
}

// Compare all ordering keys, including ID to break timestamp ties. The same
// order determines both the claim owner and the latest delivery per domain.
func earlierDelivery(left, right string) clause.Expression {
	return clause.Lt{
		Column: []clause.Column{column(left + ".updated_at"), column(left + ".created_at"), column(left + ".id")},
		Value:  []any{column(right + ".updated_at"), column(right + ".created_at"), column(right + ".id")},
	}
}

func dueDeliveries(tx *gorm.DB, now time.Time) *gorm.DB {
	return tx.Model(&models.WebhookDelivery{}).
		Where(in("status", webhookReplayActiveStatuses())).
		Where(clause.Or(eq("next_retry_at", nil), lte("next_retry_at", now)))
}

func duplicateDelivery(tx *gorm.DB, now time.Time) clause.Expression {
	// A live lease takes priority over an older pending duplicate, even when
	// claiming the lease has just advanced the owner's updated_at timestamp.
	owner := aliasedTable(tx.Model(&models.WebhookDelivery{}), "webhook_deliveries", "owner").
		Select("id").
		Where(in("owner.status", webhookReplayActiveStatuses())).
		Where(nonBlank("owner.event_id")).
		Where(comparison{trimmed("owner.event_id"), opEqual, trimmed("webhook_deliveries.event_id")}).
		Where(clause.Or(
			earlierDelivery("owner", "webhook_deliveries"),
			clause.And(eq("owner.status", models.WebhookDeliveryStatusProcessing), gt("owner.next_retry_at", now)),
		))
	return existsQuery(owner)
}

func priorDeliveryUnacknowledged(tx *gorm.DB) clause.Expression {
	// Replays acknowledge their original event. Historical rows without event
	// IDs are correlated by the root delivery ID instead.
	root := func(table string) clause.Expression {
		return scalarFunction{scalarCoalesce, []any{column(table + ".original_delivery_id"), column(table + ".id")}}
	}
	ack := aliasedTable(tx.Model(&models.WebhookDelivery{}), "webhook_deliveries", "ack").
		Select("id").
		Where(eq("ack.domain_id", column("prior.domain_id"))).
		Where(eq("ack.resource_type", column("prior.resource_type"))).
		Where(eq("ack.resource_id", column("prior.resource_id"))).
		Where(eq("ack.status", models.WebhookDeliveryStatusSucceeded)).
		Where(clause.Or(
			clause.And(nonBlank("prior.event_id"), eq("ack.event_id", column("prior.event_id"))),
			clause.And(
				clause.Or(eq("prior.event_id", nil), clause.Not(nonBlank("prior.event_id"))),
				comparison{root("ack"), opEqual, root("prior")},
			),
		))
	prior := aliasedTable(tx.Model(&models.WebhookDelivery{}), "webhook_deliveries", "prior").
		Select("id").
		Where(eq("prior.domain_id", column("webhook_deliveries.domain_id"))).
		Where(nonBlank("prior.resource_type")).
		Where(nonBlank("prior.resource_id")).
		Where(eq("prior.resource_type", column("webhook_deliveries.resource_type"))).
		Where(eq("prior.resource_id", column("webhook_deliveries.resource_id"))).
		Where(gt("prior.sequence", 0)).
		Where(lt("prior.sequence", column("webhook_deliveries.sequence"))).
		Where(clause.Not(existsQuery(ack)))
	return existsQuery(prior)
}

// ClaimDue assigns every returned row a fresh ownership token. Callers must
// pass that exact token to MarkAttempt after the external delivery finishes.
func (r *WebhookDeliveryRepo) ClaimDue(ctx context.Context, limit int, lockFor time.Duration) ([]models.WebhookDelivery, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	now := time.Now()
	var rows []models.WebhookDelivery
	lockDuration := webhookDeliveryClaimTimeout()
	if lockFor > 0 {
		lockDuration = lockFor
	}
	lockUntil := now.Add(lockDuration)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Suppress duplicates outside the batch as well. Recheck ownership
		// during the locking read in case another claim committed meanwhile.
		if err := dueDeliveries(tx, now).Where(duplicateDelivery(tx, now)).Updates(map[string]any{
			"status":           models.WebhookDeliveryStatusDeadLetter,
			"last_error":       "duplicate webhook delivery event_id suppressed before delivery",
			"failure_category": "duplicate",
			"next_retry_at":    nil,
			"lease_token":      nil,
			"operator_action":  "duplicate_suppressed",
			"updated_at":       now,
		}).Error; err != nil {
			return err
		}
		if err := dueDeliveries(tx, now).
			Where(clause.Not(duplicateDelivery(tx, now))).
			Where(clause.Not(priorDeliveryUnacknowledged(tx))).
			Order(asc("updated_at")).Order(asc("created_at")).Order(asc("id")).
			Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate, Options: clause.LockingOptionsSkipLocked}).
			Limit(limit).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for i := range rows {
			leaseToken := uuid.New()
			rows[i].Status = models.WebhookDeliveryStatusProcessing
			rows[i].NextRetryAt = &lockUntil
			rows[i].LeaseToken = &leaseToken
			if err := tx.Model(&models.WebhookDelivery{}).
				Where(eq("id", rows[i].ID)).
				Updates(map[string]any{
					"status":          models.WebhookDeliveryStatusProcessing,
					"operator_action": "delivery_in_progress",
					"next_retry_at":   lockUntil,
					"lease_token":     leaseToken,
					"updated_at":      now,
				}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return rows, err
}

func eligibleMerchantReplay(row models.WebhookDelivery) bool {
	return (row.Status == models.WebhookDeliveryStatusFailed || row.Status == models.WebhookDeliveryStatusDeadLetter) &&
		row.FailureCategory != "duplicate" && row.OperatorAction != "duplicate_suppressed"
}

func (r *WebhookDeliveryRepo) EnqueueReplay(ctx context.Context, params WebhookReplayParams) (*models.WebhookDelivery, bool, error) {
	if r == nil || r.db == nil {
		return nil, false, gorm.ErrInvalidDB
	}
	if params.FailedOnly && (params.MerchantID == nil || params.DomainID == nil) ||
		params.MerchantID != nil && *params.MerchantID == uuid.Nil ||
		params.DomainID != nil && *params.DomainID == uuid.Nil {
		return nil, false, ErrWebhookReplayScopeDenied
	}
	scope := func(db *gorm.DB) *gorm.DB {
		if params.MerchantID != nil {
			db = db.Where(eq("merchant_id", *params.MerchantID))
		}
		if params.DomainID != nil {
			db = db.Where(eq("domain_id", *params.DomainID))
		}
		return db
	}
	if params.DeliveryID == uuid.Nil {
		return nil, false, gorm.ErrInvalidData
	}
	now := params.RequestedAt
	if now.IsZero() {
		now = time.Now()
	}
	actor := webhooksvc.SanitizeDeliveryText(strings.TrimSpace(params.ActorEmail))

	var delivery *models.WebhookDelivery
	created := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var selected models.WebhookDelivery
		if err := tx.Scopes(scope).Select("id", "original_delivery_id").Take(&selected, eq("id", params.DeliveryID)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) && (params.MerchantID != nil || params.DomainID != nil) {
				return ErrWebhookReplayScopeDenied
			}
			return err
		}

		rootID := selected.ID
		if selected.OriginalDeliveryID != nil {
			rootID = *selected.OriginalDeliveryID
		}
		var root models.WebhookDelivery
		if err := tx.Scopes(scope).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Take(&root, eq("id", rootID)).Error; err != nil {
			return err
		}
		if root.OriginalDeliveryID != nil {
			return ErrWebhookReplayNotReady
		}
		if params.FailedOnly {
			if !eligibleMerchantReplay(root) {
				return ErrWebhookReplayNotReady
			}
			if selected.ID != root.ID {
				// Lock the parent first. Check the requested replay again under
				// lock so that a worker cannot acknowledge it between checks.
				var child models.WebhookDelivery
				if err := tx.Scopes(scope).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
					Select("status", "event_id", "failure_category", "operator_action").
					Where(eq("original_delivery_id", root.ID)).Take(&child, eq("id", selected.ID)).Error; err != nil {
					return err
				}
				if child.EventID != root.EventID || !eligibleMerchantReplay(child) {
					return ErrWebhookReplayNotReady
				}
			}
		}
		switch root.Status {
		case models.WebhookDeliveryStatusPending,
			models.WebhookDeliveryStatusProcessing,
			models.WebhookDeliveryStatusFailed:
			// The original delivery still owns retry responsibility. Creating a
			// replay with the same EventID/sequence would either race it or be
			// duplicate-suppressed by ClaimDue, so return the active original.
			delivery = &root
			return nil
		case models.WebhookDeliveryStatusSucceeded,
			models.WebhookDeliveryStatusDeadLetter:
			// Terminal rows may be replayed explicitly by an operator.
		default:
			return ErrWebhookReplayNotReady
		}

		var existing models.WebhookDelivery
		statuses := webhookReplayActiveStatuses()
		if params.FailedOnly {
			// A prior successful replay already acknowledged this event.
			statuses = append(statuses, models.WebhookDeliveryStatusSucceeded)
		}
		err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).
			Where(eq("merchant_id", root.MerchantID)).
			Where(eq("domain_id", root.DomainID)).
			Where(eq("original_delivery_id", root.ID)).Where(in("status", statuses)).
			Order(desc("created_at")).
			First(&existing).Error
		if err == nil {
			if existing.Status == models.WebhookDeliveryStatusSucceeded {
				return ErrWebhookReplayNotReady
			}
			delivery = &existing
			return nil
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		replay := newWebhookReplayDelivery(root, actor, now)
		if err := r.createWithDB(ctx, tx, &replay); err != nil {
			return err
		}
		delivery = &replay
		created = true
		return tx.Model(&models.WebhookDelivery{}).Scopes(scope).
			Where(eq("id", root.ID)).
			Updates(map[string]any{
				"replay_count":        increment("replay_count"),
				"replay_requested_by": actor,
				"replay_requested_at": &now,
				"operator_action":     "replay_queued",
				"updated_at":          now,
			}).Error
	})
	return delivery, created, err
}

func webhookReplayActiveStatuses() []string {
	return []string{
		models.WebhookDeliveryStatusPending,
		models.WebhookDeliveryStatusProcessing,
		models.WebhookDeliveryStatusFailed,
	}
}

func newWebhookReplayDelivery(root models.WebhookDelivery, actor string, now time.Time) models.WebhookDelivery {
	return models.WebhookDelivery{
		MerchantID:         root.MerchantID,
		DomainID:           root.DomainID,
		PaymentID:          root.PaymentID,
		TransactionID:      root.TransactionID,
		EventID:            root.EventID,
		EventType:          root.EventType,
		EventVersion:       root.EventVersion,
		EntityType:         root.EntityType,
		EntityID:           root.EntityID,
		ResourceType:       root.ResourceType,
		ResourceID:         root.ResourceID,
		Sequence:           root.Sequence,
		IdempotencyKey:     root.IdempotencyKey,
		PayloadJSON:        root.PayloadJSON,
		NotificationMode:   root.NotificationMode,
		TargetURL:          root.TargetURL,
		TargetSubject:      root.TargetSubject,
		Status:             models.WebhookDeliveryStatusPending,
		OriginalDeliveryID: &root.ID,
		ReplayCount:        root.ReplayCount + 1,
		ReplayRequestedBy:  actor,
		ReplayRequestedAt:  &now,
		OperatorAction:     "delivery_pending",
	}
}

func (r *WebhookDeliveryRepo) ListDueLifecycle(ctx context.Context, limit int) ([]models.WebhookDelivery, error) {
	return r.ClaimDue(ctx, limit, 0)
}

const WebhookDeliveryPageLimit = 100

type WebhookDeliveryFilter struct {
	Status     string
	EventID    string
	ResourceID string
}

// ListByDomainPage reads only the columns used by the merchant API. Both
// count and page use the exact same tenant and resource predicates.
func (r *WebhookDeliveryRepo) ListByDomainPage(ctx context.Context, merchantID, domainID uuid.UUID, filter WebhookDeliveryFilter, page, limit int) ([]models.WebhookDelivery, int64, error) {
	if r == nil || r.db == nil {
		return nil, 0, gorm.ErrInvalidDB
	}
	limit = min(limit, WebhookDeliveryPageLimit)
	if merchantID == uuid.Nil || domainID == uuid.Nil || page < 1 || limit < 1 || page-1 > math.MaxInt/limit {
		return nil, 0, gorm.ErrInvalidData
	}
	db := r.db.WithContext(ctx)
	ownedRoot := aliasedTable(db.Model(&models.WebhookDelivery{}), "webhook_deliveries", "parent").
		Select("id").
		Where(eq("parent.id", column("webhook_deliveries.original_delivery_id"))).
		Where(eq("parent.merchant_id", merchantID)).
		Where(eq("parent.domain_id", domainID)).
		Where(eq("parent.original_delivery_id", nil))
	query := db.Model(&models.WebhookDelivery{}).
		Where(eq("merchant_id", merchantID)).Where(eq("domain_id", domainID)).
		Where(clause.Or(eq("original_delivery_id", nil), existsQuery(ownedRoot)))
	if filter.Status != "" {
		query = query.Where(eq("status", filter.Status))
	}
	if filter.EventID != "" {
		query = query.Where(eq("event_id", filter.EventID))
	}
	if filter.ResourceID != "" {
		query = query.Where(eq("resource_id", filter.ResourceID))
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []models.WebhookDelivery
	err := query.Select(
		"id", "event_id", "event_type", "event_version", "resource_type", "resource_id", "sequence",
		"status", "attempts", "failure_category", "next_retry_at", "delivered_at", "original_delivery_id",
		"replay_count", "created_at", "updated_at",
	).Order(desc("created_at")).Order(desc("id")).Limit(limit).Offset((page - 1) * limit).Find(&rows).Error
	return rows, total, err
}

func (r *WebhookDeliveryRepo) ListPage(ctx context.Context, page, limit int, status string) ([]models.WebhookDelivery, int64, error) {
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Model(&models.WebhookDelivery{})
	if status != "" {
		q = q.Where(eq("status", status))
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []models.WebhookDelivery
	err := q.Order(desc("updated_at")).
		Limit(limit).Offset((page - 1) * limit).
		Find(&rows).Error
	return rows, total, err
}

func (r *WebhookDeliveryRepo) LatestByMerchantDomains(ctx context.Context, merchantID uuid.UUID, domainIDs []uuid.UUID) (map[uuid.UUID]models.WebhookDelivery, error) {
	out := make(map[uuid.UUID]models.WebhookDelivery)
	if r == nil || r.db == nil || merchantID == uuid.Nil || len(domainIDs) == 0 {
		return out, nil
	}
	unique := make([]uuid.UUID, 0, len(domainIDs))
	seen := make(map[uuid.UUID]struct{}, len(domainIDs))
	for _, id := range domainIDs {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return out, nil
	}
	db := r.db.WithContext(ctx)
	newer := aliasedTable(db.Model(&models.WebhookDelivery{}), "webhook_deliveries", "newer").
		Select("id").
		Where(eq("newer.merchant_id", merchantID)).
		Where(eq("newer.domain_id", column("webhook_deliveries.domain_id"))).
		Where(earlierDelivery("webhook_deliveries", "newer"))
	var rows []models.WebhookDelivery
	if err := db.Where(eq("merchant_id", merchantID)).
		Where(in("domain_id", unique)).
		Where(clause.Not(existsQuery(newer))).
		Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.DomainID] = row
	}
	return out, nil
}

func (r *WebhookDeliveryRepo) CountByStatus(ctx context.Context, statuses ...string) (map[string]int64, error) {
	out := make(map[string]int64, len(statuses))
	for _, status := range statuses {
		out[status] = 0
	}
	if len(statuses) == 0 {
		return out, nil
	}
	var rows []struct {
		Status string
		Count  int64
	}
	err := r.db.WithContext(ctx).
		Model(&models.WebhookDelivery{}).
		Clauses(project(field("status"), rowCount("count"))).
		Where(in("status", statuses)).
		Clauses(clause.GroupBy{Columns: []clause.Column{column("status")}}).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.Status] = row.Count
	}
	return out, nil
}

func (r *WebhookDeliveryRepo) Find(ctx context.Context, id uuid.UUID) (*models.WebhookDelivery, error) {
	var row models.WebhookDelivery
	if err := r.db.WithContext(ctx).First(&row, eq("id", id)).Error; err != nil {
		return nil, err
	}
	return &row, nil
}
