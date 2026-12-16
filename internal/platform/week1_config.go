package platform

import (
	"errors"
	"net/url"
	"strings"
	"time"
)

const StellarTestnetPassphrase = "Test SDF Network ; September 2015"

const (
	OfframpPayoutModeDisabled  = "disabled"
	OfframpPayoutModeSimulated = "simulated"
)

const (
	DeliveryAssetNativeXLM = "native_xlm"
	DeliveryAssetKXLM      = "kxlm"

	SignerModeLocal    = "local"
	SignerModeExternal = "external"
)

type Week1Config struct {
	APIKeyPepper  string
	Onramp        OnrampConfig
	Offramp       OfframpConfig
	CoinMarketCap CoinMarketCapConfig
	Xendit        XenditConfig
	Stellar       StellarConfig
	Worker        WorkerConfig
}

// OfframpConfig holds the deposit-side settings. The deposit account secret
// is worker-only and never part of this shared struct.
type OfframpConfig struct {
	DepositAccount string
	DepositExpiry  time.Duration
	PayoutMode     string
}

type OnrampConfig struct {
	QuoteTTL       time.Duration
	QuoteMaxAge    time.Duration
	QuoteSpreadBPS int
	MinIDR         int64
	MaxIDR         int64
	// DeliveryAsset selects the Stellar asset delivered to the buyer.
	// "native_xlm" (default) delivers native XLM via an internal KXLM
	// issue+clawback redemption step; "kxlm" delivers the issued asset
	// directly and requires the buyer trustline.
	DeliveryAsset string
}

type CoinMarketCapConfig struct {
	BaseURL string
	APIKey  string
	Timeout time.Duration
}

type XenditConfig struct {
	BaseURL       string
	SecretKey     string
	CallbackToken string
	APIVersion    string
	QRISChannel   string
	VAChannel     string
	Timeout       time.Duration
}

type StellarConfig struct {
	HorizonURL              string
	NetworkPassphrase       string
	TreasuryAccount         string
	ReserveAccount          string
	FeeAccount              string
	RedemptionAccount       string
	MinimumReserveStroops   int64
	OperatingBufferStroops  int64
	MaxBaseFee              int64
	AllowClawback           bool
	RequireMultisig         bool
	RequireSignerSeparation bool
	SignerMode              string
	ExternalSignerURL       string
	AssetAuthRequired       bool
	AssetAuthRevocable      bool
	AssetClawbackEnabled    bool
	Timeout                 time.Duration
}

type WorkerConfig struct {
	PollInterval      time.Duration
	LeaseDuration     time.Duration
	RetryDelay        time.Duration
	SubmissionTimeout time.Duration
	WebhookTimeout    time.Duration
	MaxAttempts       int
}

func (cfg Week1Config) Validate(environment string) error {
	if len(cfg.APIKeyPepper) < 32 {
		return errors.New("API key pepper must be at least 32 bytes")
	}
	if cfg.Onramp.QuoteTTL <= 0 || cfg.Onramp.QuoteMaxAge <= 0 {
		return errors.New("quote durations must be positive")
	}
	if cfg.Onramp.QuoteSpreadBPS < 0 || cfg.Onramp.QuoteSpreadBPS > 10_000 {
		return errors.New("quote spread basis points are invalid")
	}
	if cfg.Onramp.MinIDR <= 0 || cfg.Onramp.MaxIDR < cfg.Onramp.MinIDR {
		return errors.New("onramp IDR range is invalid")
	}
	switch deliveryAsset(cfg.Onramp.DeliveryAsset) {
	case DeliveryAssetNativeXLM:
		if strings.TrimSpace(cfg.Stellar.RedemptionAccount) == "" {
			return errors.New("redemption account is required for native XLM delivery")
		}
	case DeliveryAssetKXLM:
	default:
		return errors.New("onramp delivery asset must be native_xlm or kxlm")
	}
	if cfg.Stellar.MinimumReserveStroops < 0 {
		return errors.New("minimum reserve must not be negative")
	}
	signerMode := strings.ToLower(strings.TrimSpace(cfg.Stellar.SignerMode))
	if signerMode == "" {
		signerMode = SignerModeLocal
	}
	if signerMode != SignerModeLocal && signerMode != SignerModeExternal {
		return errors.New("Stellar signer mode must be local or external")
	}
	if signerMode == SignerModeExternal {
		if err := validateHTTPSURL(cfg.Stellar.ExternalSignerURL); err != nil {
			return errors.New("external Stellar signer URL must use HTTPS")
		}
	}
	if cfg.Stellar.RequireSignerSeparation {
		if err := cfg.Stellar.validateSeparatedAccounts(cfg.Offramp.DepositAccount); err != nil {
			return err
		}
	}
	if strings.EqualFold(environment, "production") && deliveryAsset(cfg.Onramp.DeliveryAsset) == DeliveryAssetNativeXLM {
		if cfg.Stellar.MinimumReserveStroops <= 0 {
			return errors.New("production native XLM delivery requires a positive minimum reserve")
		}
	}
	if err := validateHTTPSURL(cfg.CoinMarketCap.BaseURL); err != nil {
		return errors.New("CoinMarketCap base URL must use HTTPS")
	}
	if strings.TrimSpace(cfg.CoinMarketCap.APIKey) == "" || cfg.CoinMarketCap.Timeout <= 0 {
		return errors.New("CoinMarketCap credentials and timeout are required")
	}
	if err := validateHTTPSURL(cfg.Xendit.BaseURL); err != nil {
		return errors.New("Xendit base URL must use HTTPS")
	}
	if !strings.Contains(strings.ToLower(cfg.Xendit.SecretKey), "development") {
		return errors.New("Xendit development key is required")
	}
	if len(cfg.Xendit.CallbackToken) < 32 || cfg.Xendit.APIVersion != "2024-11-11" ||
		cfg.Xendit.QRISChannel != "QRIS" || cfg.Xendit.VAChannel != "BRI_VIRTUAL_ACCOUNT" ||
		cfg.Xendit.Timeout <= 0 {
		return errors.New("Xendit sandbox configuration is invalid")
	}
	if err := validateHTTPSURL(cfg.Stellar.HorizonURL); err != nil {
		return errors.New("Stellar Horizon URL must use HTTPS")
	}
	if cfg.Stellar.NetworkPassphrase != StellarTestnetPassphrase {
		return errors.New("Stellar testnet passphrase is required")
	}
	if strings.TrimSpace(cfg.Stellar.TreasuryAccount) == "" ||
		cfg.Stellar.OperatingBufferStroops < 0 || cfg.Stellar.Timeout <= 0 {
		return errors.New("Stellar treasury configuration is invalid")
	}
	payoutMode := strings.TrimSpace(cfg.Offramp.PayoutMode)
	if payoutMode == "" {
		payoutMode = OfframpPayoutModeDisabled
	}
	if payoutMode != OfframpPayoutModeDisabled && payoutMode != OfframpPayoutModeSimulated {
		return errors.New("off-ramp payout mode is invalid")
	}
	if strings.TrimSpace(cfg.Offramp.DepositAccount) == "" || cfg.Offramp.DepositExpiry <= 0 {
		return errors.New("off-ramp deposit configuration is invalid")
	}
	if cfg.Worker.PollInterval <= 0 || cfg.Worker.LeaseDuration <= 0 ||
		cfg.Worker.RetryDelay <= 0 || cfg.Worker.SubmissionTimeout <= 0 || cfg.Worker.WebhookTimeout <= 0 || cfg.Worker.MaxAttempts <= 0 {
		return errors.New("worker configuration is invalid")
	}
	return nil
}

func validateHTTPSURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return errors.New("invalid HTTPS URL")
	}
	return nil
}

// deliveryAsset normalizes the configured delivery asset. An empty value keeps
// the documented default, native XLM automatic redemption.
func deliveryAsset(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case DeliveryAssetKXLM:
		return DeliveryAssetKXLM
	default:
		return DeliveryAssetNativeXLM
	}
}

// NativeDelivery reports whether buyers receive native XLM.
func (cfg OnrampConfig) NativeDelivery() bool {
	return deliveryAsset(cfg.DeliveryAsset) == DeliveryAssetNativeXLM
}

// DeliveryAssetCode returns the Stellar asset code advertised to wallets.
func (cfg OnrampConfig) DeliveryAssetCode() string {
	if cfg.NativeDelivery() {
		return "XLM"
	}
	return "KXLM"
}

// EffectiveReserveAccount defaults the reserve role to the treasury account.
func (cfg StellarConfig) EffectiveReserveAccount() string {
	if reserve := strings.TrimSpace(cfg.ReserveAccount); reserve != "" {
		return reserve
	}
	return strings.TrimSpace(cfg.TreasuryAccount)
}

// EffectiveFeeAccount defaults the fee role to the treasury account.
func (cfg StellarConfig) EffectiveFeeAccount() string {
	if fee := strings.TrimSpace(cfg.FeeAccount); fee != "" {
		return fee
	}
	return strings.TrimSpace(cfg.TreasuryAccount)
}

func (cfg StellarConfig) validateSeparatedAccounts(depositAccount string) error {
	roles := []struct {
		name    string
		account string
	}{
		{name: "issuer", account: cfg.TreasuryAccount},
		{name: "reserve", account: cfg.EffectiveReserveAccount()},
		{name: "deposit", account: depositAccount},
		{name: "fee", account: cfg.EffectiveFeeAccount()},
		{name: "redemption", account: cfg.RedemptionAccount},
	}
	seen := make(map[string]string, len(roles))
	for _, role := range roles {
		account := strings.TrimSpace(role.account)
		if account == "" {
			return errors.New("signer separation requires distinct issuer, reserve, deposit, fee, and redemption accounts")
		}
		if other, exists := seen[account]; exists {
			return errors.New("signer separation requires distinct accounts; " + role.name + " reuses " + other)
		}
		seen[account] = role.name
	}
	return nil
}
