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

	// Automatic-redemption schema: delivery-role columns and the append-only
	// reserve ledger are defined by migrations, not GORM.
	for _, column := range []struct{ table, name string }{
		{"orders", "delivery_redemption_account"},
		{"orders", "delivery_reserve_account"},
		{"stellar_transactions", "redemption_account"},
		{"stellar_transactions", "reserve_account"},
	} {
		if !columnExists(t, store, column.table, column.name) {
			t.Fatalf("column %s.%s is missing from the migrated schema", column.table, column.name)
		}
	}
	if !tableExists(t, store, "reserve_ledger_entries") {
		t.Fatal("reserve_ledger_entries table is missing from the migrated schema")
	}
	assertCheckAllowsEntryType(t, store)
}

func columnExists(t *testing.T, store *integrationStore, table, column string) bool {
	t.Helper()
	var count int64
	if err := store.db.Raw(`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ? AND column_name = ?`, table, column).Scan(&count).Error; err != nil {
		t.Fatalf("checking column %s.%s: %v", table, column, err)
	}
	return count > 0
}

func tableExists(t *testing.T, store *integrationStore, table string) bool {
	t.Helper()
	var count int64
	if err := store.db.Raw(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = ?`, table).Scan(&count).Error; err != nil {
		t.Fatalf("checking table %s: %v", table, err)
	}
	return count > 0
}

func assertCheckAllowsEntryType(t *testing.T, store *integrationStore) {
	t.Helper()
	var def string
	err := store.db.Raw(`SELECT pg_get_constraintdef(c.oid) FROM pg_constraint c JOIN pg_class t ON t.oid = c.conrelid WHERE t.relname = 'reserve_ledger_entries' AND c.conname = 'reserve_ledger_entries_entry_type_check'`).Scan(&def).Error
	if err != nil || def == "" {
		t.Fatalf("reserve ledger entry-type constraint missing: %v", err)
	}
	for _, entryType := range []string{"credit", "debit", "pending_delivery", "pending_release", "obligation", "obligation_release", "adjustment"} {
		if !strings.Contains(def, entryType) {
			t.Fatalf("reserve ledger constraint %q missing %q", def, entryType)
		}
	}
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
