package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type SettlementRepository struct {
	db          *gorm.DB
	tx          txManager
	maxAttempts int
}

func NewSettlementRepository(db *gorm.DB, maxAttempts int) *SettlementRepository {
	return &SettlementRepository{db: db, tx: newTxManager(db), maxAttempts: maxAttempts}
}

// LeaseOutbox leases one message of the given topic. The payload is decoded
// into the job via the supplied decoder so multiple topics share the
// leasing machinery.
// AcquireSourceLock takes a session-level PostgreSQL advisory lock keyed by the
// Stellar source account. The lock is held on a dedicated connection so it
// spans the build/submit calls; concurrent workers get ErrSourceBusy and retry
// instead of racing the account sequence.
func (r *SettlementRepository) AcquireSourceLock(ctx context.Context, source string) (func(), error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("Stellar source account is required")
	}
	sqlDB, err := r.db.DB()
	if err != nil {
		return nil, fmt.Errorf("accessing database handle: %w", err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquiring source lock connection: %w", err)
	}
	var acquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", "stellar-source:"+source).Scan(&acquired); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("acquiring Stellar source lock: %w", err)
	}
	if !acquired {
		_ = conn.Close()
		return nil, usecase.ErrSourceBusy
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", "stellar-source:"+source)
			_ = conn.Close()
		})
	}
	return release, nil
}

func (r *SettlementRepository) LeaseOutbox(ctx context.Context, topic, workerID string, now time.Time, duration time.Duration, decode func([]byte) (usecase.Job, error)) (usecase.Job, error) {
	var job usecase.Job
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row entity.OutboxMessage
		jobErr := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("topic = ? AND processed_at IS NULL AND available_at <= ? AND attempts < ? AND (lease_until IS NULL OR lease_until < ?)",
				topic, now, r.maxAttempts, now).
			Order("available_at, created_at").First(&row).Error
		if errors.Is(jobErr, gorm.ErrRecordNotFound) {
			return usecase.ErrNoJob
		}
		if jobErr != nil {
			return fmt.Errorf("selecting outbox message: %w", jobErr)
		}
		leaseUntil := now.Add(duration)
		if err := tx.Model(&entity.OutboxMessage{}).Where("id = ?", row.ID).Updates(map[string]any{
			"lease_owner": workerID, "lease_until": leaseUntil,
		}).Error; err != nil {
			return fmt.Errorf("leasing outbox message: %w", err)
		}
		decoded, decodeErr := decode(row.Payload)
		if decodeErr != nil {
			return fmt.Errorf("invalid %s outbox payload", topic)
		}
		job = normalizeOutboxJob(row.ID, decoded)
		return nil
	})
	return job, err
}

func normalizeOutboxJob(rowID string, job usecase.Job) usecase.Job {
	if job.OutboxID == "" {
		job.OutboxID = rowID
	}
	return job
}

func (r *SettlementRepository) Lease(ctx context.Context, workerID string, now time.Time, duration time.Duration) (usecase.Job, error) {
	var job usecase.Job
	err := r.tx.do(ctx, func(tx *gorm.DB) error {
		var row entity.OutboxMessage
		err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("topic = ? AND processed_at IS NULL AND available_at <= ? AND attempts < ? AND (lease_until IS NULL OR lease_until < ?)",
				"stellar.settle_onramp", now, r.maxAttempts, now).
			Order("available_at, created_at").First(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return usecase.ErrNoJob
		}
		if err != nil {
			return fmt.Errorf("selecting settlement outbox message: %w", err)
		}
		leaseUntil := now.Add(duration)
		if err := tx.Model(&entity.OutboxMessage{}).Where("id = ?", row.ID).Updates(map[string]any{
			"lease_owner": workerID, "lease_until": leaseUntil,
		}).Error; err != nil {
			return fmt.Errorf("leasing settlement outbox message: %w", err)
		}
		var payload struct {
			IntentID string `json:"intent_id"`
		}
		if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.IntentID == "" {
			return errors.New("invalid settlement outbox payload")
		}
		job = usecase.Job{OutboxID: row.ID, IntentID: payload.IntentID}
		return nil
	})
	return job, err
}

func (r *SettlementRepository) LoadIntent(ctx context.Context, intentID string) (usecase.Intent, error) {
	var row entity.StellarTransaction
	if err := r.db.WithContext(ctx).Where("intent_id = ? AND purpose = ?", intentID, "transfer").First(&row).Error; err != nil {
		return usecase.Intent{}, fmt.Errorf("finding settlement intent: %w", err)
	}
	amount, err := parseStroops(row.Amount)
	if err != nil {
		return usecase.Intent{}, err
	}
	transfer := usecase.Transfer{OrderID: row.OrderID, Amount: amount, AssetCode: row.AssetCode, AssetIssuer: row.AssetIssuer}
	if row.Source != nil {
		transfer.Source = *row.Source
	}
	if row.Destination != nil {
		transfer.Destination = *row.Destination
	}
	if row.RedemptionAccount != nil {
		transfer.RedemptionAccount = *row.RedemptionAccount
	}
	if row.ReserveAccount != nil {
		transfer.ReserveAccount = *row.ReserveAccount
	}
	if row.Memo != nil {
		transfer.Memo = *row.Memo
	}
	intent := usecase.Intent{IntentID: row.IntentID, Transfer: transfer}
	if row.TransactionHash != nil {
		intent.TransactionHash = *row.TransactionHash
	}
	return intent, nil
}

func (r *SettlementRepository) MarkSubmitted(ctx context.Context, intentID, hash string, now time.Time) error {
	res := r.db.WithContext(ctx).Model(&entity.StellarTransaction{}).
		Where("intent_id = ? AND transaction_hash IS NULL AND status IN ?", intentID, []string{"pending", "unknown"}).
		Updates(map[string]any{
			"transaction_hash": hash, "status": "submitted", "attempt_count": gorm.Expr("attempt_count + 1"), "updated_at": now,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("settlement submit fence rejected intent %s", intentID)
	}
	return nil
}

func (r *SettlementRepository) Confirm(ctx context.Context, intentID, hash string, ledgerAt time.Time) error {
	return r.tx.do(ctx, func(tx *gorm.DB) error {
		var stellar entity.StellarTransaction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("intent_id = ?", intentID).First(&stellar).Error; err != nil {
			return err
		}
		if stellar.Status == "confirmed" {
			return nil
		}
		if stellar.TransactionHash == nil || *stellar.TransactionHash != hash {
			return errors.New("settlement hash mismatch")
		}
		now := time.Now().UTC()
		if err := tx.Model(&entity.StellarTransaction{}).Where("id = ?", stellar.ID).Updates(map[string]any{
			"status": "confirmed", "ledger_at": ledgerAt, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		var reservation entity.TreasuryReservation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("order_id = ?", stellar.OrderID).First(&reservation).Error; err != nil {
			return err
		}
		var order entity.OrderRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", stellar.OrderID).First(&order).Error; err != nil {
			return err
		}
		if order.Status != string(entity.OrderStatusStellarProcessing) {
			return entity.ErrInvalidOrderState
		}
		if reservation.Status == "reserved" {
			if err := recordConfirmedReserve(tx, order, reservation, intentID, now); err != nil {
				return err
			}
			if err := tx.Model(&entity.TreasuryReservation{}).Where("id = ?", reservation.ID).Updates(map[string]any{
				"status": "consumed", "consumed_at": now, "updated_at": now,
			}).Error; err != nil {
				return err
			}
			if err := tx.Model(&entity.TreasuryAccount{}).Where("id = ?", reservation.TreasuryID).
				Update("reserved_stroops", gorm.Expr("reserved_stroops - ?", reservation.AmountStroops)).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&entity.OrderRecord{}).Where("id = ?", order.ID).Updates(map[string]any{
			"status": entity.OrderStatusCompleted, "version": order.Version + 1, "completed_at": now, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		if err := tx.Model(&entity.SEP24Transaction{}).Where("order_id = ?", stellar.OrderID).
			Updates(map[string]any{"stellar_transaction_id": hash}).Error; err != nil {
			return fmt.Errorf("recording SEP-24 settlement transaction: %w", err)
		}
		if err := appendSettlementEvent(tx, order, now); err != nil {
			return err
		}
		return tx.Model(&entity.OutboxMessage{}).Where("topic = ? AND aggregate_id = ? AND processed_at IS NULL", "stellar.settle_onramp", order.ID).
			Updates(map[string]any{"processed_at": now, "lease_owner": nil, "lease_until": nil, "last_error": nil}).Error
	})
}

func (r *SettlementRepository) MarkUnknown(ctx context.Context, intentID, safeError string) error {
	return r.db.WithContext(ctx).Model(&entity.StellarTransaction{}).Where("intent_id = ?", intentID).
		Updates(map[string]any{"status": "unknown", "last_error": safeError, "updated_at": time.Now().UTC()}).Error
}

func (r *SettlementRepository) FailPermanent(ctx context.Context, intentID, safeError string) error {
	return r.tx.do(ctx, func(tx *gorm.DB) error {
		var stellar entity.StellarTransaction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("intent_id = ?", intentID).First(&stellar).Error; err != nil {
			return err
		}
		var order entity.OrderRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", stellar.OrderID).First(&order).Error; err != nil {
			return err
		}
		if order.Status != string(entity.OrderStatusStellarProcessing) {
			return entity.ErrInvalidOrderState
		}
		now := time.Now().UTC()
		if err := tx.Model(&entity.StellarTransaction{}).Where("id = ?", stellar.ID).Updates(map[string]any{
			"status": "failed", "last_error": safeError, "updated_at": now,
		}).Error; err != nil {
			return err
		}
		// Keep the paid-order reservation held until an operator refunds, retries,
		// or explicitly releases inventory. Confirmed settlement is the only
		// automatic consume path.
		res := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).Updates(map[string]any{
			"status": entity.OrderStatusStellarFailed, "failure_code": "stellar_permanent_failure", "failure_stage": "stellar",
			"failure_retryable": false, "version": order.Version + 1, "updated_at": now,
		})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return entity.ErrInvalidOrderState
		}
		if err := appendOrderEvent(tx, order.ID, order.Version+1, "stellar.failed", order.Status, string(entity.OrderStatusStellarFailed), now); err != nil {
			return err
		}
		return tx.Model(&entity.OutboxMessage{}).Where("topic = ? AND aggregate_id = ? AND processed_at IS NULL", "stellar.settle_onramp", stellar.OrderID).
			Updates(map[string]any{"processed_at": now, "lease_owner": nil, "lease_until": nil, "last_error": safeError}).Error
	})
}

func (r *SettlementRepository) RetryLater(ctx context.Context, intentID string, availableAt time.Time, safeError string) error {
	var stellar entity.StellarTransaction
	if err := r.db.WithContext(ctx).Select("order_id").Where("intent_id = ?", intentID).First(&stellar).Error; err != nil {
		return err
	}
	var msg entity.OutboxMessage
	if err := r.db.WithContext(ctx).Where("topic = ? AND aggregate_id = ? AND processed_at IS NULL", "stellar.settle_onramp", stellar.OrderID).First(&msg).Error; err != nil {
		return fmt.Errorf("finding settlement outbox message: %w", err)
	}
	return r.RecordOutboxFailure(ctx, msg.ID, availableAt, safeError)
}

// RecordOutboxFailure records a processing failure, increments the attempt
// budget, and dead-letters the row when the budget is exhausted. Lease pickup
// alone does not consume attempts.
func (r *SettlementRepository) RecordOutboxFailure(ctx context.Context, outboxID string, availableAt time.Time, safeError string) error {
	var msg entity.OutboxMessage
	if err := r.db.WithContext(ctx).Where("id = ? AND processed_at IS NULL", outboxID).First(&msg).Error; err != nil {
		return fmt.Errorf("finding outbox message: %w", err)
	}
	attempts := msg.Attempts + 1
	backoff := time.Duration(1<<minInt(attempts, 6)) * 5 * time.Second
	if backoff > time.Hour {
		backoff = time.Hour
	}
	if backoff < 5*time.Second {
		backoff = 5 * time.Second
	}
	candidate := time.Now().UTC().Add(backoff)
	if availableAt.After(candidate) {
		candidate = availableAt
	}
	updates := map[string]any{
		"attempts": attempts, "available_at": candidate, "lease_owner": nil, "lease_until": nil, "last_error": safeError,
	}
	exhausted := r.maxAttempts > 0 && attempts >= r.maxAttempts
	if exhausted {
		updates["processed_at"] = time.Now().UTC()
		updates["last_error"] = "dead_letter: " + safeError
	}
	if err := r.db.WithContext(ctx).Model(&entity.OutboxMessage{}).Where("id = ? AND processed_at IS NULL", outboxID).Updates(updates).Error; err != nil {
		return err
	}
	if exhausted && msg.Topic == "stellar.settle_onramp" {
		return r.failSettlementAfterDeadLetter(ctx, msg.AggregateID, safeError)
	}
	return nil
}

func (r *SettlementRepository) failSettlementAfterDeadLetter(ctx context.Context, orderID, safeError string) error {
	var stellar entity.StellarTransaction
	if err := r.db.WithContext(ctx).Where("order_id = ? AND purpose = ?", orderID, "transfer").First(&stellar).Error; err != nil {
		return fmt.Errorf("finding settlement intent after dead-letter: %w", err)
	}
	var order entity.OrderRecord
	if err := r.db.WithContext(ctx).Where("id = ?", orderID).First(&order).Error; err != nil {
		return err
	}
	if order.Status != string(entity.OrderStatusStellarProcessing) {
		return nil
	}
	return r.FailPermanent(ctx, stellar.IntentID, "dead_letter: "+safeError)
}

// RequeueDeadLetter clears a dead-lettered outbox row so an operator can replay it.
func (r *SettlementRepository) RequeueDeadLetter(ctx context.Context, outboxID string, now time.Time) error {
	result := r.db.WithContext(ctx).Exec(`
		UPDATE outbox_messages
		SET processed_at = NULL, attempts = 0, available_at = ?, lease_owner = NULL, lease_until = NULL, last_error = ?
		WHERE id = ? AND processed_at IS NOT NULL AND last_error LIKE ?`,
		now.UTC(), "requeued after dead-letter", outboxID, "dead_letter:%")
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("outbox message is not a replayable dead-letter")
	}
	return nil
}

// SweepExhaustedOutbox dead-letters unprocessed rows that already exhausted
// their attempt budget, including rows left behind by older lease accounting.
func (r *SettlementRepository) SweepExhaustedOutbox(ctx context.Context, now time.Time) (int, error) {
	if r.maxAttempts <= 0 {
		return 0, nil
	}
	var rows []entity.OutboxMessage
	if err := r.db.WithContext(ctx).
		Where("processed_at IS NULL AND attempts >= ?", r.maxAttempts).
		Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("listing exhausted outbox messages: %w", err)
	}
	swept := 0
	for _, row := range rows {
		if err := r.RecordOutboxFailure(ctx, row.ID, now, "attempt budget exhausted"); err != nil {
			return swept, err
		}
		swept++
	}
	return swept, nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// FinishOutbox marks a generic-topic outbox message processed without a
// domain transition of its own (used by jobs whose effect lives elsewhere).
func (r *SettlementRepository) FinishOutbox(ctx context.Context, topic, aggregateID string, now time.Time) error {
	return r.db.WithContext(ctx).Model(&entity.OutboxMessage{}).
		Where("topic = ? AND aggregate_id = ? AND processed_at IS NULL", topic, aggregateID).
		Updates(map[string]any{"processed_at": now.UTC(), "lease_owner": nil, "lease_until": nil}).Error
}

// ResetSubmitted clears a persisted-but-rejected transaction hash so the next
// attempt rebuilds from the current account sequence. It must only be used for
// Horizon responses that prove the transaction was never applied.
func (r *SettlementRepository) ResetSubmitted(ctx context.Context, intentID, safeError string) error {
	res := r.db.WithContext(ctx).Model(&entity.StellarTransaction{}).
		Where("intent_id = ? AND status = ? AND transaction_hash IS NOT NULL", intentID, "submitted").
		Updates(map[string]any{"transaction_hash": nil, "status": "pending", "last_error": safeError, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("settlement reset fence rejected intent %s", intentID)
	}
	return nil
}

// ReleaseExpiredReservations releases inventory held by reservations whose
// expiry has passed. Only unpaid orders still awaiting payment expire; orders
// held for operator resolution, such as an unknown checkout outcome, keep
// their inventory reserved by design.
func (r *SettlementRepository) ReleaseExpiredReservations(ctx context.Context, now time.Time, limit int) (int, error) {
	released := 0
	err := r.tx.do(ctx, func(tx *gorm.DB) error {
		var reservations []entity.TreasuryReservation
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Joins("JOIN orders ON orders.id = treasury_reservations.order_id").
			Where("treasury_reservations.status = ? AND treasury_reservations.expires_at < ? AND orders.status IN ? AND (orders.failure_code IS NULL OR orders.failure_code <> ?)", "reserved", now, []string{string(entity.OrderStatusPaymentPending), string(entity.OrderStatusCreated)}, "checkout_unknown").
			Order("treasury_reservations.expires_at").Limit(limit).Find(&reservations).Error; err != nil {
			return fmt.Errorf("finding expired treasury reservations: %w", err)
		}
		for _, reservation := range reservations {
			var order entity.OrderRecord
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", reservation.OrderID).First(&order).Error; err != nil {
				return fmt.Errorf("locking expired order: %w", err)
			}
			if order.Status != string(entity.OrderStatusPaymentPending) && order.Status != string(entity.OrderStatusCreated) {
				continue
			}
			if order.FailureCode != nil && *order.FailureCode == "checkout_unknown" {
				continue
			}
			if err := recordReleasedReserve(tx, order, reservation, "reservation:expired:"+reservation.ID, now); err != nil {
				return err
			}
			if err := tx.Model(&entity.TreasuryReservation{}).Where("id = ?", reservation.ID).
				Updates(map[string]any{"status": "released", "released_at": now, "updated_at": now}).Error; err != nil {
				return fmt.Errorf("releasing treasury reservation: %w", err)
			}
			if err := tx.Model(&entity.TreasuryAccount{}).Where("id = ?", reservation.TreasuryID).
				Update("reserved_stroops", gorm.Expr("reserved_stroops - ?", reservation.AmountStroops)).Error; err != nil {
				return fmt.Errorf("restoring treasury balance: %w", err)
			}
			if err := tx.Model(&entity.OrderRecord{}).Where("id = ? AND version = ?", order.ID, order.Version).Updates(map[string]any{
				"status": entity.OrderStatusExpired, "version": order.Version + 1, "updated_at": now,
			}).Error; err != nil {
				return fmt.Errorf("expiring order: %w", err)
			}
			if err := appendOrderEvent(tx, order.ID, order.Version+1, "order.expired", order.Status, string(entity.OrderStatusExpired), now); err != nil {
				return err
			}
			released++
		}
		return nil
	})
	return released, err
}

func parseStroops(amount string) (entity.Stroops, error) {
	value, ok := new(big.Rat).SetString(amount)
	if !ok || value.Sign() <= 0 {
		return 0, errors.New("invalid settlement amount")
	}
	value.Mul(value, new(big.Rat).SetInt64(int64(entity.StroopsPerXLM)))
	if !value.IsInt() || !value.Num().IsInt64() {
		return 0, errors.New("settlement amount exceeds stroop precision")
	}
	return entity.Stroops(value.Num().Int64()), nil
}

func appendSettlementEvent(tx *gorm.DB, order entity.OrderRecord, now time.Time) error {
	previous, next := order.Status, string(entity.OrderStatusCompleted)
	return appendOrderEventFromSource(tx, order.ID, order.Version+1, "stellar.transfer_confirmed", previous, next, "worker", now)
}
