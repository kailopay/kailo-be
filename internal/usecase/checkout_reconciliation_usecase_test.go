package usecase

import (
	"context"
	"testing"
)

type checkoutReconcileRepositoryFake struct {
	candidates []CheckoutReconcileCandidate
	expected   ExpectedPayment
	confirmed  []PaymentConfirmation
	failed     []string
}

func (f *checkoutReconcileRepositoryFake) ListCheckoutUnknown(context.Context, int) ([]CheckoutReconcileCandidate, error) {
	return f.candidates, nil
}

func (f *checkoutReconcileRepositoryFake) ExpectedPaymentForOrder(_ context.Context, orderID string) (ExpectedPayment, error) {
	if orderID != f.expected.OrderID {
		return ExpectedPayment{}, ErrOrderNotFound
	}
	return f.expected, nil
}

func (f *checkoutReconcileRepositoryFake) ConfirmPaymentAndEnqueue(_ context.Context, confirmation PaymentConfirmation) error {
	f.confirmed = append(f.confirmed, confirmation)
	return nil
}

func (f *checkoutReconcileRepositoryFake) FailCheckout(_ context.Context, orderID, reason string) error {
	f.failed = append(f.failed, orderID+":"+reason)
	return nil
}

func (f *checkoutReconcileRepositoryFake) MarkCheckoutUnknown(context.Context, string, string) error {
	return nil
}

type checkoutReconcileGatewayFake struct {
	byProvider map[string]PaymentState
	byRef      map[string]PaymentState
	err        error
}

func (f checkoutReconcileGatewayFake) GetPaymentState(_ context.Context, checkoutID string) (PaymentState, error) {
	if f.err != nil {
		return PaymentState{}, f.err
	}
	if state, ok := f.byProvider[checkoutID]; ok {
		return state, nil
	}
	return PaymentState{}, ErrOrderNotFound
}

func (f checkoutReconcileGatewayFake) FindPaymentSessionByReference(_ context.Context, referenceID string) (PaymentState, error) {
	if f.err != nil {
		return PaymentState{}, f.err
	}
	if state, ok := f.byRef[referenceID]; ok {
		return state, nil
	}
	return PaymentState{}, ErrOrderNotFound
}

func TestCheckoutReconciliationConfirmsByStoredProviderID(t *testing.T) {
	repository := &checkoutReconcileRepositoryFake{
		candidates: []CheckoutReconcileCandidate{{OrderID: "order-1", ProviderCheckoutID: "ps-1"}},
		expected:   ExpectedPayment{OrderID: "order-1", Amount: 100_000, Currency: "IDR"},
	}
	gateway := checkoutReconcileGatewayFake{byProvider: map[string]PaymentState{
		"ps-1": {ProviderID: "ps-1", ReferenceID: "order-1", Status: "COMPLETED", Currency: "IDR", Amount: 100_000},
	}}
	service, err := NewCheckoutReconciliationUsecase(repository, gateway, CheckoutReconciliationConfig{BatchSize: 10})
	if err != nil {
		t.Fatalf("NewCheckoutReconciliationUsecase() error = %v", err)
	}
	resolved, err := service.RunOnce(context.Background())
	if err != nil {
		t.Fatalf("RunOnce() error = %v", err)
	}
	if resolved != 1 || len(repository.confirmed) != 1 || repository.confirmed[0].Expected.OrderID != "order-1" {
		t.Fatalf("resolved=%d confirmed=%+v", resolved, repository.confirmed)
	}
}

func TestCheckoutReconciliationFindsSessionByOrderReference(t *testing.T) {
	repository := &checkoutReconcileRepositoryFake{
		candidates: []CheckoutReconcileCandidate{{OrderID: "order-2"}},
		expected:   ExpectedPayment{OrderID: "order-2", Amount: 50_000, Currency: "IDR"},
	}
	gateway := checkoutReconcileGatewayFake{byRef: map[string]PaymentState{
		"order-2": {ProviderID: "ps-2", ReferenceID: "order-2", Status: "SUCCEEDED", Currency: "IDR", Amount: 50_000},
	}}
	service, _ := NewCheckoutReconciliationUsecase(repository, gateway, CheckoutReconciliationConfig{BatchSize: 10})
	resolved, err := service.RunOnce(context.Background())
	if err != nil || resolved != 1 {
		t.Fatalf("RunOnce() = %d, %v", resolved, err)
	}
	if repository.confirmed[0].Expected.ProviderID != "ps-2" {
		t.Fatalf("expected provider id = %q", repository.confirmed[0].Expected.ProviderID)
	}
}

func TestCheckoutReconciliationLeavesUnknownProviderStateAlone(t *testing.T) {
	repository := &checkoutReconcileRepositoryFake{
		candidates: []CheckoutReconcileCandidate{{OrderID: "order-3"}},
		expected:   ExpectedPayment{OrderID: "order-3", Amount: 10_000, Currency: "IDR"},
	}
	gateway := checkoutReconcileGatewayFake{}
	service, _ := NewCheckoutReconciliationUsecase(repository, gateway, CheckoutReconciliationConfig{BatchSize: 10})
	resolved, err := service.RunOnce(context.Background())
	if err != nil || resolved != 0 {
		t.Fatalf("RunOnce() = %d, %v", resolved, err)
	}
	if len(repository.confirmed) != 0 || len(repository.failed) != 0 {
		t.Fatalf("unexpected state change: confirmed=%d failed=%v", len(repository.confirmed), repository.failed)
	}
}

func TestCheckoutReconciliationFailsMismatchedAmount(t *testing.T) {
	repository := &checkoutReconcileRepositoryFake{
		candidates: []CheckoutReconcileCandidate{{OrderID: "order-4", ProviderCheckoutID: "ps-4"}},
		expected:   ExpectedPayment{OrderID: "order-4", Amount: 10_000, Currency: "IDR"},
	}
	gateway := checkoutReconcileGatewayFake{byProvider: map[string]PaymentState{
		"ps-4": {ProviderID: "ps-4", ReferenceID: "order-4", Status: "COMPLETED", Currency: "IDR", Amount: 999},
	}}
	service, _ := NewCheckoutReconciliationUsecase(repository, gateway, CheckoutReconciliationConfig{BatchSize: 10})
	resolved, err := service.RunOnce(context.Background())
	if err != nil || resolved != 1 {
		t.Fatalf("RunOnce() = %d, %v", resolved, err)
	}
	if len(repository.confirmed) != 0 || len(repository.failed) != 1 {
		t.Fatalf("mismatched payment was not failed: %+v", repository.failed)
	}
}

func TestCheckoutReconciliationRejectsInvalidConfig(t *testing.T) {
	if _, err := NewCheckoutReconciliationUsecase(nil, checkoutReconcileGatewayFake{}, CheckoutReconciliationConfig{BatchSize: 1}); err == nil {
		t.Fatal("nil repository accepted")
	}
	if _, err := NewCheckoutReconciliationUsecase(&checkoutReconcileRepositoryFake{}, nil, CheckoutReconciliationConfig{BatchSize: 1}); err == nil {
		t.Fatal("nil gateway accepted")
	}
	if _, err := NewCheckoutReconciliationUsecase(&checkoutReconcileRepositoryFake{}, checkoutReconcileGatewayFake{}, CheckoutReconciliationConfig{}); err == nil {
		t.Fatal("zero batch size accepted")
	}
}
