package platform

import (
	"strings"
	"testing"
	"time"
)

func validWeek1Config() Week1Config {
	return Week1Config{
		APIKeyPepper: strings.Repeat("p", 32),
		Onramp: OnrampConfig{
			QuoteTTL:       5 * time.Minute,
			QuoteMaxAge:    2 * time.Minute,
			QuoteSpreadBPS: 0,
			MinIDR:         10_000,
			MaxIDR:         10_000_000,
			DeliveryAsset:  DeliveryAssetKXLM,
		},
		Offramp: OfframpConfig{
			DepositAccount: "GDEPOSIT",
			DepositExpiry:  24 * time.Hour,
			PayoutMode:     OfframpPayoutModeSimulated,
		},
		CoinMarketCap: CoinMarketCapConfig{
			BaseURL: "https://pro-api.coinmarketcap.com",
			APIKey:  "test-market-data-key",
			Timeout: 5 * time.Second,
		},
		Xendit: XenditConfig{
			BaseURL:       "https://api.xendit.co",
			SecretKey:     "xnd_development_test",
			CallbackToken: strings.Repeat("x", 32),
			APIVersion:    "2024-11-11",
			QRISChannel:   "QRIS",
			VAChannel:     "BRI_VIRTUAL_ACCOUNT",
			Timeout:       10 * time.Second,
		},
		Stellar: StellarConfig{
			HorizonURL:             "https://horizon-testnet.stellar.org",
			NetworkPassphrase:      "Test SDF Network ; September 2015",
			TreasuryAccount:        "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF",
			OperatingBufferStroops: 10_000_000,
			Timeout:                10 * time.Second,
		},
		Worker: WorkerConfig{
			PollInterval:      time.Second,
			LeaseDuration:     30 * time.Second,
			RetryDelay:        5 * time.Second,
			SubmissionTimeout: time.Minute,
			WebhookTimeout:    10 * time.Second,
			MaxAttempts:       5,
		},
	}
}

func TestWeek1ConfigRejectsUnsafeEnvironment(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Week1Config)
	}{
		{name: "production Xendit key", mutate: func(cfg *Week1Config) { cfg.Xendit.SecretKey = "xnd_production_secret" }},
		{name: "mainnet passphrase", mutate: func(cfg *Week1Config) {
			cfg.Stellar.NetworkPassphrase = "Public Global Stellar Network ; September 2015"
		}},
		{name: "invalid spread", mutate: func(cfg *Week1Config) { cfg.Onramp.QuoteSpreadBPS = 10_001 }},
		{name: "invalid amount range", mutate: func(cfg *Week1Config) { cfg.Onramp.MaxIDR = cfg.Onramp.MinIDR - 1 }},
		{name: "short API key pepper", mutate: func(cfg *Week1Config) { cfg.APIKeyPepper = "short" }},
		{name: "unknown delivery asset", mutate: func(cfg *Week1Config) { cfg.Onramp.DeliveryAsset = "usdc" }},
		{name: "native delivery without redemption account", mutate: func(cfg *Week1Config) {
			cfg.Onramp.DeliveryAsset = DeliveryAssetNativeXLM
			cfg.Stellar.RedemptionAccount = ""
		}},
		{name: "signer separation reuses issuer", mutate: func(cfg *Week1Config) {
			cfg.Onramp.DeliveryAsset = DeliveryAssetNativeXLM
			cfg.Stellar.RedemptionAccount = "GREDEMPTION"
			cfg.Offramp.DepositAccount = "GDEPOSIT"
			cfg.Stellar.RequireSignerSeparation = true
			cfg.Stellar.ReserveAccount = cfg.Stellar.TreasuryAccount
			cfg.Stellar.FeeAccount = "GFEE"
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validWeek1Config()
			tt.mutate(&cfg)
			if err := cfg.Validate("test"); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestWeek1ConfigAcceptsNativeAndKXLMDelivery(t *testing.T) {
	native := validWeek1Config()
	native.Onramp.DeliveryAsset = DeliveryAssetNativeXLM
	native.Stellar.RedemptionAccount = "GREDEMPTION"
	if err := native.Validate("test"); err != nil {
		t.Fatalf("native Validate() error = %v", err)
	}
	if native.Onramp.DeliveryAssetCode() != "XLM" || !native.Onramp.NativeDelivery() {
		t.Fatalf("native delivery = %q/%v", native.Onramp.DeliveryAssetCode(), native.Onramp.NativeDelivery())
	}

	kxlm := validWeek1Config()
	kxlm.Onramp.DeliveryAsset = DeliveryAssetKXLM
	if err := kxlm.Validate("test"); err != nil {
		t.Fatalf("kxlm Validate() error = %v", err)
	}
	if kxlm.Onramp.DeliveryAssetCode() != "KXLM" || kxlm.Onramp.NativeDelivery() {
		t.Fatalf("kxlm delivery = %q/%v", kxlm.Onramp.DeliveryAssetCode(), kxlm.Onramp.NativeDelivery())
	}
}

func TestWeek1ConfigRejectsUnsafeProductionNativeCustody(t *testing.T) {
	unsafe := validWeek1Config()
	unsafe.Onramp.DeliveryAsset = DeliveryAssetNativeXLM
	unsafe.Stellar.RedemptionAccount = "GREDEMPTION"
	if err := unsafe.Validate("production"); err == nil {
		t.Fatal("production native delivery without a reserve floor was accepted")
	}

	safe := unsafe
	safe.Stellar.MinimumReserveStroops = 10_000_000
	if err := safe.Validate("production"); err != nil {
		t.Fatalf("safe production Validate() error = %v", err)
	}
}

func TestWeek1ConfigValidatesSeparatedSignerRoles(t *testing.T) {
	cfg := validWeek1Config()
	cfg.Onramp.DeliveryAsset = DeliveryAssetNativeXLM
	cfg.Stellar.RedemptionAccount = "GREDEMPTION"
	cfg.Offramp.DepositAccount = "GDEPOSIT"
	cfg.Stellar.ReserveAccount = "GRESERVE"
	cfg.Stellar.FeeAccount = "GFEE"
	cfg.Stellar.RequireSignerSeparation = true
	if err := cfg.Validate("test"); err != nil {
		t.Fatalf("distinct roles Validate() error = %v", err)
	}

	cfg.Stellar.FeeAccount = cfg.Stellar.ReserveAccount
	if err := cfg.Validate("test"); err == nil {
		t.Fatal("reused fee/reserve account was accepted")
	}
}
