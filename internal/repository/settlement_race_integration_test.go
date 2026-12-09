package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
)

func TestConcurrentSettlementMarkSubmittedOnlyOneWins(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	future := time.Now().UTC().Add(5 * time.Minute)
	orderID := "00000000-0000-4000-8000-000000000901"

	if err := store.onramp.ReserveAndCreate(ctx, testCreateRecord(orderID, entity.PaymentMethodQRIS, 100_000, 40_000_000, future), 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	checkout := usecase.Checkout{ProviderID: "pr-" + orderID, Method: entity.PaymentMethodQRIS, Status: "PENDING",
		PresentationType: "qr", PresentationValue: "qr://x", ExpiresAt: &future}
	if _, err := store.onramp.AttachCheckout(ctx, orderID, checkout); err != nil {
		t.Fatalf("AttachCheckout() error = %v", err)
	}
	if err := store.onramp.ConfirmPaymentAndEnqueue(ctx, usecase.PaymentConfirmation{EventID: "evt-" + orderID, EventType: "payment.capture", PayloadHash: "hash-" + orderID,
		Expected: usecase.ExpectedPayment{OrderID: orderID, ProviderID: "pr-" + orderID, Amount: 100_000, Currency: "IDR", Channel: "QRIS"}}); err != nil {
		t.Fatalf("ConfirmPaymentAndEnqueue() error = %v", err)
	}

	intentID := "stellar-onramp-" + orderID
	var wg sync.WaitGroup
	errs := make([]error, 2)
	hashes := []string{"hash-a", "hash-b"}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = store.settlement.MarkSubmitted(ctx, intentID, hashes[i], time.Now().UTC())
		}(i)
	}
	wg.Wait()

	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("MarkSubmitted winners = %d, want 1 (errs=%v)", wins, errs)
	}

	var tx entity.StellarTransaction
	if err := store.db.Where("intent_id = ?", intentID).First(&tx).Error; err != nil {
		t.Fatalf("load tx: %v", err)
	}
	if tx.TransactionHash == nil || (*tx.TransactionHash != "hash-a" && *tx.TransactionHash != "hash-b") {
		t.Fatalf("transaction hash = %v, want winning hash", tx.TransactionHash)
	}
}
