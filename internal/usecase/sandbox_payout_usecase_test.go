package usecase

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSandboxPayoutWorkerCompletesOnlyInSimulatedMode(t *testing.T) {
	store := &sandboxPayoutRepositoryFake{}
	now := time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)
	worker, err := NewSandboxPayoutWorker(store, SandboxPayoutSimulated, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewSandboxPayoutWorker() error = %v", err)
	}
	if err := worker.RunOnce(context.Background(), Job{OutboxID: "outbox-1", IntentID: "order-1"}); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if store.calls != 1 || store.reference != "sandbox-payout-order-1" {
		t.Fatalf("payout call = %+v, want one deterministic completion", store)
	}

	disabled, err := NewSandboxPayoutWorker(store, SandboxPayoutDisabled, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewSandboxPayoutWorker(disabled) error = %v", err)
	}
	if err := disabled.RunOnce(context.Background(), Job{OutboxID: "outbox-2", IntentID: "order-2"}); !errors.Is(err, ErrSandboxPayoutDisabled) {
		t.Fatalf("disabled RunOnce() error = %v, want disabled", err)
	}
	if store.calls != 1 {
		t.Fatal("disabled payout worker called the repository")
	}
}

func TestSandboxPayoutWorkerRejectsIncompleteJob(t *testing.T) {
	worker, err := NewSandboxPayoutWorker(&sandboxPayoutRepositoryFake{}, SandboxPayoutSimulated, time.Now)
	if err != nil {
		t.Fatalf("NewSandboxPayoutWorker() error = %v", err)
	}
	if err := worker.RunOnce(context.Background(), Job{OutboxID: "", IntentID: "order-1"}); !errors.Is(err, ErrSandboxPayoutInvalid) {
		t.Fatalf("RunOnce() error = %v, want invalid job", err)
	}
}

type sandboxPayoutRepositoryFake struct {
	calls     int
	orderID   string
	outboxID  string
	reference string
	when      time.Time
}

func (f *sandboxPayoutRepositoryFake) CompleteSandboxPayout(_ context.Context, orderID, outboxID, reference string, now time.Time) error {
	f.calls++
	f.orderID, f.outboxID, f.reference, f.when = orderID, outboxID, reference, now
	return nil
}

type payoutGatewayFake struct {
	reference string
	simulated bool
	err       error
	calls     int
}

func (f *payoutGatewayFake) Payout(context.Context, string) (PayoutResult, error) {
	f.calls++
	return PayoutResult{Reference: f.reference, Simulated: f.simulated}, f.err
}

func TestPayoutWorkerUsesTheGatewayPort(t *testing.T) {
	repository := &sandboxPayoutRepositoryFake{}
	gateway := &payoutGatewayFake{reference: "provider-ref-1", simulated: false}
	worker, err := NewPayoutWorker(repository, gateway, SandboxPayoutSimulated, time.Now)
	if err != nil {
		t.Fatalf("NewPayoutWorker() error = %v", err)
	}
	if err := worker.RunOnce(context.Background(), Job{IntentID: "order-1", OutboxID: "outbox-1"}); err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if gateway.calls != 1 || repository.reference != "provider-ref-1" {
		t.Fatalf("gateway calls = %d, reference = %q", gateway.calls, repository.reference)
	}

	realWorker, err := NewPayoutWorker(repository, RealPayoutGateway{}, SandboxPayoutDisabled, time.Now)
	if err != nil {
		t.Fatalf("NewPayoutWorker(real) error = %v", err)
	}
	if err := realWorker.RunOnce(context.Background(), Job{IntentID: "order-1", OutboxID: "outbox-1"}); !errors.Is(err, ErrSandboxPayoutDisabled) {
		t.Fatalf("RunOnce(disabled) error = %v", err)
	}
}
