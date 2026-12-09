package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

type SandboxPayoutMode string

const (
	SandboxPayoutDisabled  SandboxPayoutMode = "disabled"
	SandboxPayoutSimulated SandboxPayoutMode = "simulated"
	SandboxPayoutTopic                       = "payout.simulate_offramp"
)

var (
	ErrSandboxPayoutDisabled = errors.New("sandbox payout simulator is disabled")
	ErrSandboxPayoutInvalid  = errors.New("invalid sandbox payout job")
	ErrRealPayoutUnavailable = errors.New("real payout adapter is not configured")
)

// PayoutResult is the provider outcome for one off-ramp disbursement.
type PayoutResult struct {
	Reference string
	Simulated bool
}

// PayoutGateway separates the sandbox simulator from a future real
// disbursement adapter. Only the simulated implementation ships today.
type PayoutGateway interface {
	Payout(ctx context.Context, orderID string) (PayoutResult, error)
}

// SimulatedPayoutGateway completes the order without moving money.
type SimulatedPayoutGateway struct{}

func (SimulatedPayoutGateway) Payout(_ context.Context, orderID string) (PayoutResult, error) {
	return PayoutResult{Reference: SandboxPayoutReference(orderID), Simulated: true}, nil
}

// RealPayoutGateway is the seam for a production disbursement provider. It
// fails closed until a regulated provider adapter is implemented.
type RealPayoutGateway struct{}

func (RealPayoutGateway) Payout(context.Context, string) (PayoutResult, error) {
	return PayoutResult{}, ErrRealPayoutUnavailable
}

type SandboxPayoutRepository interface {
	CompleteSandboxPayout(ctx context.Context, orderID, outboxID, reference string, now time.Time) error
}

type SandboxPayoutWorker struct {
	Repository SandboxPayoutRepository
	Gateway    PayoutGateway
	Mode       SandboxPayoutMode
	Now        func() time.Time
}

func NewSandboxPayoutWorker(repository SandboxPayoutRepository, mode SandboxPayoutMode, now func() time.Time) (*SandboxPayoutWorker, error) {
	gateway := PayoutGateway(SimulatedPayoutGateway{})
	if mode == SandboxPayoutDisabled {
		gateway = RealPayoutGateway{}
	}
	return NewPayoutWorker(repository, gateway, mode, now)
}

func NewPayoutWorker(repository SandboxPayoutRepository, gateway PayoutGateway, mode SandboxPayoutMode, now func() time.Time) (*SandboxPayoutWorker, error) {
	if repository == nil || gateway == nil || now == nil || mode != SandboxPayoutDisabled && mode != SandboxPayoutSimulated {
		return nil, errors.New("valid payout configuration is required")
	}
	return &SandboxPayoutWorker{Repository: repository, Gateway: gateway, Mode: mode, Now: now}, nil
}

func (w SandboxPayoutWorker) RunOnce(ctx context.Context, job Job) error {
	if w.Mode == SandboxPayoutDisabled {
		return ErrSandboxPayoutDisabled
	}
	orderID := strings.TrimSpace(job.IntentID)
	if orderID == "" || strings.TrimSpace(job.OutboxID) == "" {
		return ErrSandboxPayoutInvalid
	}
	result, err := w.Gateway.Payout(ctx, orderID)
	if err != nil {
		return fmt.Errorf("payout adapter failed: %w", err)
	}
	if strings.TrimSpace(result.Reference) == "" {
		return ErrSandboxPayoutInvalid
	}
	if err := w.Repository.CompleteSandboxPayout(ctx, orderID, job.OutboxID, result.Reference, w.Now().UTC()); err != nil {
		return fmt.Errorf("completing sandbox payout: %w", err)
	}
	return nil
}

func SandboxPayoutReference(orderID string) string {
	return "sandbox-payout-" + strings.TrimSpace(orderID)
}
