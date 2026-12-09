package repository

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
	"github.com/febry3/kailopay-be/internal/usecase"
)

func TestSEP10ChallengeConsumeIsSingleUseUnderConcurrency(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	repository := NewSEP10Repository(store.db)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	challenge := entity.SEP10Challenge{
		ID:            "00000000-0000-4000-8000-000000000901",
		ChallengeHash: []byte("concurrent-challenge"),
		Account:       "GACCOUNT",
		ClientDomain:  "wallet.example.com",
		Network:       "stellar_testnet",
		HomeDomain:    "anchor.example.com",
		ExpiresAt:     now.Add(5 * time.Minute),
		CreatedAt:     now,
	}
	if err := repository.Create(ctx, challenge); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	stored, err := repository.FindByHash(ctx, challenge.ChallengeHash)
	if err != nil {
		t.Fatalf("FindByHash() error = %v", err)
	}
	if stored.ClientDomain != "wallet.example.com" {
		t.Fatalf("stored client domain = %q", stored.ClientDomain)
	}

	var wait sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			results <- repository.Consume(ctx, challenge.ID, now)
		}()
	}
	wait.Wait()
	close(results)

	var consumed, replayed int
	for err := range results {
		switch {
		case err == nil:
			consumed++
		case errors.Is(err, usecase.ErrSEP10ChallengeConsumed):
			replayed++
		default:
			t.Fatalf("Consume() error = %v", err)
		}
	}
	if consumed != 1 || replayed != 1 {
		t.Fatalf("consume results = %d success / %d replay, want 1/1", consumed, replayed)
	}
}

func TestSEP10RepositoryReportsAccountMemoUsage(t *testing.T) {
	store := newIntegrationStore(t)
	ctx := context.Background()
	repository := NewSEP10Repository(store.db)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	challenges := []entity.SEP10Challenge{
		{ID: "00000000-0000-4000-8000-000000000902", ChallengeHash: []byte("with-memo"), Account: "GACCOUNT", Memo: "42", Network: "stellar_testnet", HomeDomain: "anchor.example.com", ExpiresAt: now.Add(time.Minute), CreatedAt: now},
		{ID: "00000000-0000-4000-8000-000000000903", ChallengeHash: []byte("without-memo"), Account: "GACCOUNT", Network: "stellar_testnet", HomeDomain: "anchor.example.com", ExpiresAt: now.Add(time.Minute), CreatedAt: now},
	}
	for _, challenge := range challenges {
		if err := repository.Create(ctx, challenge); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := repository.Consume(ctx, challenge.ID, now); err != nil {
			t.Fatalf("Consume() error = %v", err)
		}
	}
	withMemo, withoutMemo, err := repository.MemoUsage(ctx, "GACCOUNT")
	if err != nil {
		t.Fatalf("MemoUsage() error = %v", err)
	}
	if !withMemo || !withoutMemo {
		t.Fatalf("MemoUsage() = %v/%v, want true/true", withMemo, withoutMemo)
	}
}
