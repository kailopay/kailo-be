package repository

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
	"gorm.io/gorm"
)

func nativeCreateRecord(orderID string, stroops entity.Stroops, now time.Time) usecase.CreateRecord {
	record := testCreateRecord(orderID, entity.PaymentMethodQRIS, 100_000, stroops, now.Add(5*time.Minute))
	record.AssetCode = usecase.NativeXLMAssetCode
	record.AssetIssuer = ""
	record.RedemptionAccount = "GREDEMPTIONACCOUNT"
	record.ReserveAccount = "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF"
	return record
}

func reserveTreasury(t *testing.T, db *gorm.DB) entity.TreasuryAccount {
	t.Helper()
	var treasury entity.TreasuryAccount
	if err := db.First(&treasury).Error; err != nil {
		t.Fatalf("loading treasury: %v", err)
	}
	return treasury
}

func loadReservePosition(t *testing.T, db *gorm.DB, treasuryID string) reservePosition {
	t.Helper()
	position, err := reservePositionFor(db, treasuryID)
	if err != nil {
		t.Fatalf("reservePositionFor() error = %v", err)
	}
	return position
}

func TestNativeDeliveryReservesFullAmountAndConsumesLedgerOnConfirm(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	orderID := "00000000-0000-4000-8000-00000000a001"

	if err := store.onramp.ReserveAndCreate(ctx, nativeCreateRecord(orderID, 40_000_000, now), 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	order := loadOrder(t, store.db, orderID)
	if order.AssetCode != usecase.NativeXLMAssetCode || order.AssetIssuer != "" {
		t.Fatalf("order asset = %q/%q, want native XLM without issuer", order.AssetCode, order.AssetIssuer)
	}
	if order.DeliveryRedemptionAccount != "GREDEMPTIONACCOUNT" || order.DeliveryReserveAccount == "" {
		t.Fatalf("delivery accounts = %q/%q", order.DeliveryRedemptionAccount, order.DeliveryReserveAccount)
	}
	treasury := reserveTreasury(t, store.db)
	var reservation entity.TreasuryReservation
	if err := store.db.Where("order_id = ?", orderID).First(&reservation).Error; err != nil {
		t.Fatalf("loading reservation: %v", err)
	}
	if reservation.AmountStroops != 40_000_000+10_000 {
		t.Fatalf("reservation = %d, want delivered amount plus fee buffer", reservation.AmountStroops)
	}
	position := loadReservePosition(t, store.db, treasury.ID)
	if position.Balance != 1_000_000_000 || position.Pending != reservation.AmountStroops || position.Outstanding != 0 {
		t.Fatalf("position = %+v", position)
	}

	if _, err := store.onramp.AttachCheckout(ctx, orderID, usecase.Checkout{ProviderID: "pr-" + orderID,
		Method: entity.PaymentMethodQRIS, Status: "PENDING", PresentationType: "qr", PresentationValue: "qr://x",
		ExpiresAt: timePtr(now.Add(5 * time.Minute))}); err != nil {
		t.Fatalf("AttachCheckout() error = %v", err)
	}
	if err := store.onramp.ConfirmPaymentAndEnqueue(ctx, usecase.PaymentConfirmation{EventID: "evt-" + orderID,
		EventType: "payment.capture", PayloadHash: "hash-" + orderID,
		Expected: usecase.ExpectedPayment{OrderID: orderID, ProviderID: "pr-" + orderID, Amount: 100_000,
			Currency: "IDR", Channel: "QRIS"}}); err != nil {
		t.Fatalf("ConfirmPaymentAndEnqueue() error = %v", err)
	}
	intentID := "stellar-onramp-" + orderID
	if err := store.settlement.MarkSubmitted(ctx, intentID, "native-hash-"+orderID, now); err != nil {
		t.Fatalf("MarkSubmitted() error = %v", err)
	}
	if err := store.settlement.Confirm(ctx, intentID, "native-hash-"+orderID, now); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if order := loadOrder(t, store.db, orderID); order.Status != string(entity.OrderStatusCompleted) {
		t.Fatalf("order status = %q, want completed", order.Status)
	}
	if err := store.db.Where("order_id = ?", orderID).First(&reservation).Error; err != nil {
		t.Fatalf("reloading reservation: %v", err)
	}
	if reservation.Status != "consumed" {
		t.Fatalf("reservation status = %q, want consumed", reservation.Status)
	}
	position = loadReservePosition(t, store.db, treasury.ID)
	if position.Pending != 0 || position.Balance != 1_000_000_000-(40_000_000+10_000) || position.Outstanding != 0 {
		t.Fatalf("confirmed position = %+v", position)
	}
}

func TestNativeDeliveryFailureHoldsReservationAndLedger(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	orderID := "00000000-0000-4000-8000-00000000a002"

	if err := store.onramp.ReserveAndCreate(ctx, nativeCreateRecord(orderID, 40_000_000, now), 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	if _, err := store.onramp.AttachCheckout(ctx, orderID, usecase.Checkout{ProviderID: "pr-" + orderID,
		Method: entity.PaymentMethodQRIS, Status: "PENDING", PresentationType: "qr", PresentationValue: "qr://x",
		ExpiresAt: timePtr(now.Add(5 * time.Minute))}); err != nil {
		t.Fatalf("AttachCheckout() error = %v", err)
	}
	if err := store.onramp.ConfirmPaymentAndEnqueue(ctx, usecase.PaymentConfirmation{EventID: "evt-" + orderID,
		EventType: "payment.capture", PayloadHash: "hash-" + orderID,
		Expected: usecase.ExpectedPayment{OrderID: orderID, ProviderID: "pr-" + orderID, Amount: 100_000,
			Currency: "IDR", Channel: "QRIS"}}); err != nil {
		t.Fatalf("ConfirmPaymentAndEnqueue() error = %v", err)
	}
	intentID := "stellar-onramp-" + orderID
	if err := store.settlement.MarkSubmitted(ctx, intentID, "failed-hash-"+orderID, now); err != nil {
		t.Fatalf("MarkSubmitted() error = %v", err)
	}
	if err := store.settlement.FailPermanent(ctx, intentID, "Stellar transaction rejected"); err != nil {
		t.Fatalf("FailPermanent() error = %v", err)
	}
	if order := loadOrder(t, store.db, orderID); order.Status != string(entity.OrderStatusStellarFailed) {
		t.Fatalf("order status = %q, want stellar_failed", order.Status)
	}
	treasury := reserveTreasury(t, store.db)
	position := loadReservePosition(t, store.db, treasury.ID)
	if position.Balance != 1_000_000_000 || position.Pending != 40_000_000+10_000 || position.Outstanding != 0 {
		t.Fatalf("held position = %+v", position)
	}
	var reservation entity.TreasuryReservation
	if err := store.db.Where("order_id = ?", orderID).First(&reservation).Error; err != nil {
		t.Fatalf("loading reservation: %v", err)
	}
	if reservation.Status != "reserved" {
		t.Fatalf("reservation status = %q, want reserved", reservation.Status)
	}
}

func TestConcurrentNativeDeliveriesCannotOverCommitReserve(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	orders := []string{"00000000-0000-4000-8000-00000000a003", "00000000-0000-4000-8000-00000000a004"}
	errs := make([]error, len(orders))
	var waitGroup sync.WaitGroup
	for index, orderID := range orders {
		waitGroup.Add(1)
		go func(index int, orderID string) {
			defer waitGroup.Done()
			errs[index] = store.onramp.ReserveAndCreate(ctx, nativeCreateRecord(orderID, 40_000_000, now), 50_000_000)
		}(index, orderID)
	}
	waitGroup.Wait()

	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
			continue
		}
		if err != usecase.ErrInsufficientLiquidity {
			t.Fatalf("ReserveAndCreate() error = %v, want insufficient liquidity", err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful native deliveries = %d, want exactly 1", successes)
	}
	if count := countRows(t, store.db, &entity.OrderRecord{}); count != 1 {
		t.Fatalf("orders = %d, want 1", count)
	}
}

func TestReserveReconciliationReportsPendingAndShortfall(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	orderID := "00000000-0000-4000-8000-00000000a005"
	if err := store.onramp.ReserveAndCreate(ctx, nativeCreateRecord(orderID, 40_000_000, now), 100_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	reader := NewReserveRepository(store.db)
	service, err := usecase.NewReserveUsecase(reader, usecase.StellarTestnetNetwork,
		"GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF", 70_000_000, 0, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewReserveUsecase() error = %v", err)
	}
	reconciliation, err := service.Reconcile(ctx)
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	if reconciliation.ReserveBalanceStroops != 100_000_000 || reconciliation.PendingDeliveriesStroops != 40_010_000 {
		t.Fatalf("reconciliation = %+v", reconciliation)
	}
	if reconciliation.ShortfallStroops != 10_010_000 || reconciliation.InvariantHolds {
		t.Fatalf("shortfall = %d, holds = %v; want reported shortfall", reconciliation.ShortfallStroops, reconciliation.InvariantHolds)
	}
	if err := service.EnsureFloor(ctx); err == nil {
		t.Fatal("EnsureFloor() accepted a reserve that reserves more than its balance")
	}
}

func TestKXLMObligationReleasedWhenSellRetirementConfirms(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	onrampID := "00000000-0000-4000-8000-00000000a006"
	if err := store.onramp.ReserveAndCreate(ctx, testCreateRecord(onrampID, entity.PaymentMethodQRIS, 100_000, 40_000_000, now.Add(5*time.Minute)), 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	treasury := reserveTreasury(t, store.db)
	if position := loadReservePosition(t, store.db, treasury.ID); position.Outstanding != 40_000_000 {
		t.Fatalf("KXLM issuance obligation = %d, want 40000000", position.Outstanding)
	}
	reserveService, err := usecase.NewReserveUsecase(NewReserveRepository(store.db), usecase.StellarTestnetNetwork,
		"GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF", 0, 0, func() time.Time { return now })
	if err != nil {
		t.Fatalf("NewReserveUsecase() error = %v", err)
	}
	if reconciliation, err := reserveService.Reconcile(ctx); err != nil || !reconciliation.InvariantHolds {
		t.Fatalf("invariant after KXLM issuance = %+v/%v", reconciliation, err)
	}

	offrampID := "00000000-0000-4000-8000-00000000a007"
	offramp := NewOfframpRepository(store.db, testDestination(9), "stellar_testnet")
	if err := offramp.CreateOfframp(ctx, offrampRecord(offrampID, 40_000_000, now)); err != nil {
		t.Fatalf("CreateOfframp() error = %v", err)
	}
	payment := usecase.ObservedPayment{TransactionHash: "deposit-" + offrampID, To: testDestination(9),
		AssetCode: usecase.KXLMAssetCode, AssetIssuer: "GISSUER", Amount: 40_000_000,
		Memo: usecase.OfframpDepositMemo(offrampID), LedgerAt: now}
	if err := offramp.RecordAssetReceived(ctx, offrampID, payment); err != nil {
		t.Fatalf("RecordAssetReceived() error = %v", err)
	}
	intentID := "stellar-retire-" + offrampID
	if err := offramp.SaveRetirementHash(ctx, intentID, "burn-"+offrampID, now); err != nil {
		t.Fatalf("SaveRetirementHash() error = %v", err)
	}
	if err := offramp.ConfirmRetirement(ctx, intentID, "burn-"+offrampID, now); err != nil {
		t.Fatalf("ConfirmRetirement() error = %v", err)
	}
	position := loadReservePosition(t, store.db, treasury.ID)
	if position.Outstanding != 0 {
		t.Fatalf("outstanding obligation after redemption = %d, want 0", position.Outstanding)
	}
	if position.Balance != 1_000_000_000 {
		t.Fatalf("reserve balance changed on redemption = %d", position.Balance)
	}
	if reconciliation, err := reserveService.Reconcile(ctx); err != nil || !reconciliation.InvariantHolds {
		t.Fatalf("invariant after KXLM redemption = %+v/%v", reconciliation, err)
	}
}

func timePtr(value time.Time) *time.Time { return &value }
