package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
)

func TestSEP24RepositoryPersistsAndScopesOrderMapping(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	orderID := "00000000-0000-4000-8000-0000000000e1"
	if err := store.onramp.ReserveAndCreate(ctx, testCreateRecord(orderID, entity.PaymentMethodQRIS, 100_000, 40_000_000, testFutureExpiry()), 1_000_000_000); err != nil {
		t.Fatalf("creating order fixture: %v", err)
	}

	repository := NewSEP24Repository(store.db)
	principal := integrationAPIPrincipal()
	record := usecase.Sep24TransactionRecord{
		Principal: principal, TransactionID: "deposit-" + orderID, OrderID: orderID, Kind: usecase.Sep24KindDeposit,
	}
	if err := repository.Create(ctx, record); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	found, err := repository.Find(ctx, principal, record.TransactionID)
	if err != nil {
		t.Fatalf("Find() error = %v", err)
	}
	if found.OrderID != orderID || found.Kind != usecase.Sep24KindDeposit {
		t.Fatalf("mapping = %+v", found)
	}
	wrongPrincipal := usecase.OrderPrincipal{Kind: usecase.OrderPrincipalAPIClient, ClientID: "00000000-0000-4000-8000-0000000000c2", OwnerUserID: "00000000-0000-4000-8000-0000000000ab"}
	if _, err := repository.Find(ctx, wrongPrincipal, record.TransactionID); !errors.Is(err, usecase.ErrSEP24TransactionNotFound) {
		t.Fatalf("wrong-owner Find() error = %v, want %v", err, usecase.ErrSEP24TransactionNotFound)
	}
}

func TestSEP24RepositoryRejectsDirectionMismatch(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	orderID := "00000000-0000-4000-8000-0000000000e2"
	if err := store.onramp.ReserveAndCreate(ctx, testCreateRecord(orderID, entity.PaymentMethodQRIS, 100_000, 40_000_000, testFutureExpiry()), 1_000_000_000); err != nil {
		t.Fatalf("creating order fixture: %v", err)
	}

	repository := NewSEP24Repository(store.db)
	err := repository.Create(ctx, usecase.Sep24TransactionRecord{
		Principal: integrationAPIPrincipal(), TransactionID: "withdraw-" + orderID, OrderID: orderID, Kind: usecase.Sep24KindWithdraw,
	})
	if !errors.Is(err, usecase.ErrSEP24TransactionConflict) {
		t.Fatalf("Create() error = %v, want %v", err, usecase.ErrSEP24TransactionConflict)
	}
}

func testFutureExpiry() time.Time {
	return time.Now().UTC().Add(5 * time.Minute)
}

func TestSEP38QuoteIsConsumedInTheOrderTransaction(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	quotes := NewSEP38QuoteRepository(store.db)
	quoteID := "quote-00000000-0000-4000-8000-0000000000f1"
	createdAt := time.Date(2026, 8, 22, 1, 0, 0, 0, time.UTC)
	if err := quotes.Create(ctx, entity.SEP38Quote{
		ID: "00000000-0000-4000-8000-0000000000f1", QuoteID: quoteID, WalletAccount: "GACCOUNT",
		SellAsset: usecase.Sep38IDRAsset, BuyAsset: usecase.Sep38XLMAsset,
		SellAmount: "100000", BuyAmount: "40", Price: "2500", SpreadBPS: 0,
		DeliveryMethod: "xendit", ExpiresAt: createdAt.Add(10 * time.Minute), CreatedAt: createdAt, UpdatedAt: createdAt,
	}); err != nil {
		t.Fatalf("creating quote fixture: %v", err)
	}
	orderID := "00000000-0000-4000-8000-0000000000e3"
	record := testCreateRecord(orderID, entity.PaymentMethodQRIS, 100_000, 40_000_000, createdAt.Add(5*time.Minute))
	record.WalletAccount, record.QuoteID = "GACCOUNT", quoteID
	if err := store.onramp.ReserveAndCreate(ctx, record, 1_000_000_000); err != nil {
		t.Fatalf("ReserveAndCreate() error = %v", err)
	}
	stored, err := quotes.Find(ctx, "GACCOUNT", quoteID)
	if err != nil {
		t.Fatalf("Find(quote) error = %v", err)
	}
	if stored.ConsumedAt == nil {
		t.Fatal("quote was not consumed inside the order transaction")
	}

	// A second order cannot reuse the consumed quote, and the failed attempt
	// must not leave a partially created order behind.
	secondID := "00000000-0000-4000-8000-0000000000e4"
	replay := testCreateRecord(secondID, entity.PaymentMethodQRIS, 100_000, 40_000_000, createdAt.Add(5*time.Minute))
	replay.WalletAccount, replay.QuoteID = "GACCOUNT", quoteID
	if err := store.onramp.ReserveAndCreate(ctx, replay, 1_000_000_000); !errors.Is(err, usecase.ErrSEP38QuoteConsumed) {
		t.Fatalf("reused quote error = %v, want %v", err, usecase.ErrSEP38QuoteConsumed)
	}
	if countRows(t, store.db, &entity.OrderRecord{}) != 1 {
		t.Fatal("rejected quote consumption still created an order")
	}
}
