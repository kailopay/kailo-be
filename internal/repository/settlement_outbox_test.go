package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/febry3/kailopay-be/internal/usecase"
)

func TestNormalizeOutboxJobUsesPersistedRowID(t *testing.T) {
	job := normalizeOutboxJob("outbox-1", usecase.Job{IntentID: "intent-1"})
	if job.OutboxID != "outbox-1" || job.IntentID != "intent-1" {
		t.Fatalf("job = %#v, want persisted outbox id and decoded intent", job)
	}
}

func TestNormalizeOutboxJobPreservesDecoderID(t *testing.T) {
	job := normalizeOutboxJob("outbox-1", usecase.Job{OutboxID: "decoded-id", IntentID: "intent-1"})
	if job.OutboxID != "decoded-id" {
		t.Fatalf("job.OutboxID = %q, want decoder value", job.OutboxID)
	}
}

func TestSettlementSourceLockIsExclusiveAndReleasable(t *testing.T) {
	store := newIntegrationStore(t)
	repository := NewSettlementRepository(store.db, 3)
	ctx := context.Background()
	source := "GACCOUNT-SOURCE"
	release, err := repository.AcquireSourceLock(ctx, source)
	if err != nil {
		t.Fatalf("AcquireSourceLock() error = %v", err)
	}
	if _, err := repository.AcquireSourceLock(ctx, source); !errors.Is(err, usecase.ErrSourceBusy) {
		t.Fatalf("second lock error = %v, want source busy", err)
	}
	release()
	release()
	secondRelease, err := repository.AcquireSourceLock(ctx, source)
	if err != nil {
		t.Fatalf("AcquireSourceLock(after release) error = %v", err)
	}
	secondRelease()
}
