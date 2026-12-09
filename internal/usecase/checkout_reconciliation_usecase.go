package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// CheckoutReconciliationRepository lists and resolves orders left in the
// checkout_unknown state after a provider call whose outcome could not be
// observed.
type CheckoutReconciliationRepository interface {
	ListCheckoutUnknown(ctx context.Context, limit int) ([]CheckoutReconcileCandidate, error)
	ExpectedPaymentForOrder(ctx context.Context, orderID string) (ExpectedPayment, error)
	ConfirmPaymentAndEnqueue(ctx context.Context, confirmation PaymentConfirmation) error
	FailCheckout(ctx context.Context, orderID, reason string) error
	MarkCheckoutUnknown(ctx context.Context, orderID, reason string) error
}

// CheckoutReconciliationGateway recovers provider state either from a stored
// provider identifier or, when none was persisted, by the order reference.
type CheckoutReconciliationGateway interface {
	GetPaymentState(ctx context.Context, checkoutID string) (PaymentState, error)
	FindPaymentSessionByReference(ctx context.Context, referenceID string) (PaymentState, error)
}

type CheckoutReconciliationConfig struct {
	BatchSize int
}

type CheckoutReconciliationUsecase struct {
	repository CheckoutReconciliationRepository
	gateway    CheckoutReconciliationGateway
	config     CheckoutReconciliationConfig
}

func NewCheckoutReconciliationUsecase(repository CheckoutReconciliationRepository, gateway CheckoutReconciliationGateway, config CheckoutReconciliationConfig) (*CheckoutReconciliationUsecase, error) {
	if repository == nil || gateway == nil || config.BatchSize <= 0 || config.BatchSize > 100 {
		return nil, errors.New("valid checkout reconciliation dependencies and configuration are required")
	}
	return &CheckoutReconciliationUsecase{repository: repository, gateway: gateway, config: config}, nil
}

// RunOnce reconciles one bounded batch. A provider that still has no record
// leaves the order untouched so a later tick can retry without double-paying.
func (s *CheckoutReconciliationUsecase) RunOnce(ctx context.Context) (int, error) {
	candidates, err := s.repository.ListCheckoutUnknown(ctx, s.config.BatchSize)
	if err != nil {
		return 0, err
	}
	resolved := 0
	var firstErr error
	for _, candidate := range candidates {
		ok, err := s.reconcile(ctx, candidate)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ok {
			resolved++
		}
	}
	return resolved, firstErr
}

func (s *CheckoutReconciliationUsecase) reconcile(ctx context.Context, candidate CheckoutReconcileCandidate) (bool, error) {
	state, err := s.providerState(ctx, candidate)
	if err != nil {
		if errors.Is(err, ErrOrderNotFound) {
			// The provider has no session yet. Leave the order recoverable.
			return false, nil
		}
		return false, fmt.Errorf("reconciling order %s: %w", candidate.OrderID, err)
	}
	expected, err := s.repository.ExpectedPaymentForOrder(ctx, candidate.OrderID)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(state.ReferenceID) != "" && state.ReferenceID != candidate.OrderID {
		_ = s.repository.FailCheckout(ctx, candidate.OrderID, "provider reference mismatch")
		return true, nil
	}
	if state.Currency != expected.Currency || state.Amount != expected.Amount {
		_ = s.repository.FailCheckout(ctx, candidate.OrderID, "provider amount mismatch")
		return true, nil
	}
	switch state.Status {
	case "COMPLETED", "SUCCEEDED":
		providerID := strings.TrimSpace(state.ProviderID)
		expected.ProviderID = providerID
		if err := s.repository.ConfirmPaymentAndEnqueue(ctx, PaymentConfirmation{
			EventID: "reconcile:" + candidate.OrderID, EventType: "checkout.reconciled",
			Expected: expected, Actual: state,
		}); err != nil {
			return false, fmt.Errorf("confirming reconciled payment: %w", err)
		}
		return true, nil
	case "FAILED", "EXPIRED", "CANCELLED":
		_ = s.repository.FailCheckout(ctx, candidate.OrderID, "provider reported "+strings.ToLower(state.Status))
		return true, nil
	default:
		// Still pending at the provider: keep the order in checkout_unknown.
		return false, nil
	}
}

func (s *CheckoutReconciliationUsecase) providerState(ctx context.Context, candidate CheckoutReconcileCandidate) (PaymentState, error) {
	for _, providerID := range []string{candidate.ProviderCheckoutID, candidate.ProviderPaymentRequestID} {
		if providerID = strings.TrimSpace(providerID); providerID != "" {
			return s.gateway.GetPaymentState(ctx, providerID)
		}
	}
	return s.gateway.FindPaymentSessionByReference(ctx, candidate.OrderID)
}
