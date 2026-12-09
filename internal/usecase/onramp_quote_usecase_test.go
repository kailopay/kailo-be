package usecase

import (
	"errors"
	"testing"
	"time"

	"github.com/febry3/kailopay-be/internal/entity"
)

func TestQuotePolicyCreatesExactRoundedDownQuote(t *testing.T) {
	now := time.Date(2026, 8, 20, 1, 0, 0, 0, time.UTC)
	policy := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute, SpreadBPS: 0}

	quote, err := policy.Create(now, entity.IDR(100_000), MarketPrice{IDRPerXLM: "2500", ObservedAt: now})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if quote.AssetAmount != entity.Stroops(400_000_000) {
		t.Fatalf("AssetAmount = %d, want 400000000", quote.AssetAmount)
	}
	if quote.Rate != "2500" || quote.AdjustedRate != "2500" || !quote.ExpiresAt.Equal(now.Add(5*time.Minute)) {
		t.Fatalf("quote = %+v", quote)
	}
}

func TestQuotePolicyAppliesSpreadBeforeRoundingDown(t *testing.T) {
	now := time.Date(2026, 8, 20, 1, 0, 0, 0, time.UTC)
	policy := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute, SpreadBPS: 100}

	quote, err := policy.Create(now, entity.IDR(100_000), MarketPrice{IDRPerXLM: "2500", ObservedAt: now})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if quote.AssetAmount != entity.Stroops(396_039_603) || quote.AdjustedRate != "2525" {
		t.Fatalf("quote = %+v", quote)
	}
}

func TestQuotePolicyRejectsStaleAndMalformedPrices(t *testing.T) {
	now := time.Date(2026, 8, 20, 1, 0, 0, 0, time.UTC)
	policy := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute}
	tests := []struct {
		name   string
		market MarketPrice
		want   error
	}{
		{name: "stale", market: MarketPrice{IDRPerXLM: "2500", ObservedAt: now.Add(-3 * time.Minute)}, want: ErrStalePrice},
		{name: "malformed", market: MarketPrice{IDRPerXLM: "NaN", ObservedAt: now}, want: ErrInvalidPrice},
		{name: "zero", market: MarketPrice{IDRPerXLM: "0", ObservedAt: now}, want: ErrInvalidPrice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := policy.Create(now, entity.IDR(100_000), tt.market); !errors.Is(err, tt.want) {
				t.Fatalf("Create() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestQuotePolicySpreadDirection(t *testing.T) {
	now := time.Date(2026, 8, 20, 1, 0, 0, 0, time.UTC)
	market := MarketPrice{IDRPerXLM: "2500", ObservedAt: now}
	midPolicy := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute, SpreadBPS: 0}
	spreadPolicy := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute, SpreadBPS: 100}

	buyMid, err := midPolicy.Create(now, entity.IDR(100_000), market)
	if err != nil {
		t.Fatalf("mid buy: %v", err)
	}
	sellMid, err := midPolicy.CreateReverse(now, entity.Stroops(400_000_000), market)
	if err != nil {
		t.Fatalf("mid sell: %v", err)
	}

	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "buy gives fewer stroops than mid-market",
			run: func(t *testing.T) {
				q, err := spreadPolicy.Create(now, entity.IDR(100_000), market)
				if err != nil {
					t.Fatalf("Create() error = %v", err)
				}
				if q.AssetAmount >= buyMid.AssetAmount {
					t.Fatalf("buy asset amount = %d, want less than mid-market %d", q.AssetAmount, buyMid.AssetAmount)
				}
				if q.AdjustedRate != "2525" {
					t.Fatalf("adjusted rate = %s, want 2525", q.AdjustedRate)
				}
			},
		},
		{
			name: "sell pays less IDR than mid-market",
			run: func(t *testing.T) {
				q, err := spreadPolicy.CreateReverse(now, entity.Stroops(400_000_000), market)
				if err != nil {
					t.Fatalf("CreateReverse() error = %v", err)
				}
				if q.FiatAmount >= sellMid.FiatAmount {
					t.Fatalf("sell fiat amount = %d, want less than mid-market %d", q.FiatAmount, sellMid.FiatAmount)
				}
				if q.AdjustedRate != "2475" {
					t.Fatalf("adjusted rate = %s, want 2475", q.AdjustedRate)
				}
			},
		},
		{
			name: "spread of 10000 bps is rejected",
			run: func(t *testing.T) {
				bad := QuotePolicy{TTL: 5 * time.Minute, MaxAge: 2 * time.Minute, SpreadBPS: 10_000}
				if _, err := bad.Create(now, entity.IDR(100_000), market); !errors.Is(err, ErrInvalidQuote) {
					t.Fatalf("Create() error = %v, want ErrInvalidQuote", err)
				}
				if _, err := bad.CreateReverse(now, entity.Stroops(400_000_000), market); !errors.Is(err, ErrInvalidQuote) {
					t.Fatalf("CreateReverse() error = %v, want ErrInvalidQuote", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, tt.run)
	}
}
