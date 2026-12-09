package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
)

func TestMigratedSchemaAcceptsKXLMEndToEnd(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

	// On-ramp KXLM order: proves orders.asset_code + order_financials.asset_code
	// accept the issued asset under versioned SQL migrations.
	onrampID := "00000000-0000-4000-8000-0000000000e1"
	if err := store.onramp.ReserveAndCreate(ctx, testCreateRecord(onrampID, entity.PaymentMethodQRIS, 100_000, 40_000_000, now.Add(5*time.Minute)), 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate(KXLM on-ramp) error = %v", err)
	}
	onramp, err := store.onramp.Get(ctx, integrationAPIPrincipal(), onrampID)
	if err != nil {
		t.Fatalf("Get(on-ramp) error = %v", err)
	}
	if onramp.AssetCode != usecase.KXLMAssetCode {
		t.Fatalf("on-ramp asset code = %q, want %q", onramp.AssetCode, usecase.KXLMAssetCode)
	}

	// Off-ramp KXLM order: proves off-ramp creation persists KXLM under migrations.
	offrampRepo := NewOfframpRepository(store.db, testDestination(9), "stellar_testnet")
	offrampID := "00000000-0000-4000-8000-0000000000e2"
	if err := offrampRepo.CreateOfframp(ctx, offrampRecord(offrampID, 40_000_000, now)); err != nil {
		t.Fatalf("CreateOfframp(KXLM off-ramp) error = %v", err)
	}
	offramp, err := offrampRepo.Get(ctx, integrationAPIPrincipal(), offrampID)
	if err != nil {
		t.Fatalf("Get(off-ramp) error = %v", err)
	}
	if offramp.AssetCode != usecase.KXLMAssetCode {
		t.Fatalf("off-ramp asset code = %q, want %q", offramp.AssetCode, usecase.KXLMAssetCode)
	}

	// Stellar transaction KXLM row: proves stellar_transactions.asset_code accepts
	// the issued asset (migration authority, not AutoMigrate).
	tx := entity.StellarTransaction{
		ID:        "00000000-0000-4000-8000-0000000000f1",
		OrderID:   onrampID,
		IntentID:  "intent-kxlm-1",
		Purpose:   "transfer",
		Network:   "stellar_testnet",
		AssetCode: usecase.KXLMAssetCode,
		Amount:    "400000000",
		Status:    "pending",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.db.WithContext(ctx).Create(&tx).Error; err != nil {
		t.Fatalf("insert KXLM stellar_transactions row: %v", err)
	}
	var got entity.StellarTransaction
	if err := store.db.WithContext(ctx).Where("id = ?", tx.ID).First(&got).Error; err != nil {
		t.Fatalf("reload stellar_transactions row: %v", err)
	}
	if got.AssetCode != usecase.KXLMAssetCode {
		t.Fatalf("stellar transaction asset code = %q, want %q", got.AssetCode, usecase.KXLMAssetCode)
	}

	// Historical native XLM remains accepted.
	xlmTx := tx
	xlmTx.ID = "00000000-0000-4000-8000-0000000000f2"
	xlmTx.OrderID = offrampID
	xlmTx.IntentID = "intent-xlm-1"
	xlmTx.AssetCode = usecase.NativeXLMAssetCode
	if err := store.db.WithContext(ctx).Create(&xlmTx).Error; err != nil {
		t.Fatalf("insert historical XLM stellar_transactions row: %v", err)
	}

	// Schema agreement: versioned SQL migrations (not AutoMigrate) define the
	// accepted asset codes for the money path.
	assertCheckAllowsKXLM(t, store, "orders", "orders_asset_code_check")
	assertCheckAllowsKXLM(t, store, "stellar_transactions", "stellar_transactions_asset_code_check")
	assertCheckAllowsKXLM(t, store, "order_financials", "order_financials_asset_code_check")
}

func assertCheckAllowsKXLM(t *testing.T, store *integrationStore, table, constraint string) {
	t.Helper()
	var def string
	err := store.db.Raw(`
		SELECT pg_get_constraintdef(c.oid)
		FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		WHERE t.relname = ? AND c.conname = ?
	`, table, constraint).Scan(&def).Error
	if err != nil {
		t.Fatalf("loading constraint %s.%s: %v", table, constraint, err)
	}
	if def == "" {
		t.Fatalf("constraint %s.%s not found", table, constraint)
	}
	if !strings.Contains(def, "KXLM") || !strings.Contains(def, "XLM") {
		t.Fatalf("constraint %s.%s = %q, want both XLM and KXLM", table, constraint, def)
	}
}
