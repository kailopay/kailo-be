package platform

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	stdmail "net/mail"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/viper"
)

type Config struct {
	App           AppConfig
	HTTP          HTTPConfig
	Health        HealthConfig
	Database      DatabaseConfig
	Logging       LoggingConfig
	Auth          AuthConfig
	Anchor        AnchorConfig
	Persona       PersonaConfig
	Email         EmailConfig
	ObjectStorage ObjectStorageConfig
	Week1         Week1Config
	Ops           OpsConfig
}

// OpsConfig protects operator-only surfaces such as reserve reconciliation.
// An empty token disables those routes outside local development.
type OpsConfig struct {
	Token string
}

type AppConfig struct {
	Environment string
	Version     string
}

type HTTPConfig struct {
	Address           string
	AllowedOrigins    []string
	TrustedProxies    []string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	ShutdownTimeout   time.Duration
}

type HealthConfig struct {
	CheckTimeout time.Duration
}

type DatabaseConfig struct {
	DSN             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
	PingTimeout     time.Duration
}

type LoggingConfig struct {
	Level  string
	Format string
}

type ObjectStorageConfig struct {
	Endpoint  string
	AccessKey string
	SecretKey string
	Bucket    string
	Region    string
	UseSSL    bool
}

type AuthConfig struct {
	Google                   GoogleConfig
	EmailLinkBaseURL         string
	SuccessRedirectURL       string
	TransactionEncryptionKey string
	PreviousTransactionKey   string
	EmailEncryptionKey       string
	PreviousEmailKey         string
	SessionHMACKey           string
	SessionAbsoluteLifetime  time.Duration
	SessionIdleLifetime      time.Duration
	TransactionLifetime      time.Duration
	CookieName               string
	CookieDomain             string
	CookieSecure             bool
	AvatarMaxBytes           int64
}

// AnchorConfig contains the public API origin advertised by stellar.toml.
// It is separate from AuthConfig because the authentication email links point
// to the frontend, while SEP-24 and federation must point to this API.
type AnchorConfig struct {
	BaseURL            string
	SEP10              SEP10Config
	TestAutoApproveKYC bool
}

type SEP10Config struct {
	SigningSecret       string
	TokenSecret         string
	ClientDomainTimeout time.Duration
}

type PersonaConfig struct {
	BaseURL            string
	HostedFlowURL      string
	APIKey             string
	TemplateID         string
	EnvironmentID      string
	WebhookSecret      string
	Timeout            time.Duration
	SignatureTolerance time.Duration
	MaxResponseBytes   int64
}

// GoogleConfig holds the optional Google OIDC application. Empty credentials
// disable Google sign-in.
type GoogleConfig struct {
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

// EmailConfig selects the authentication email delivery provider.
type EmailConfig struct {
	Provider string
	Gmail    GmailConfig
}

// GmailConfig contains the credentials for Gmail SMTP delivery.
type GmailConfig struct {
	Username    string
	AppPassword string
	FromName    string
	Timeout     time.Duration
}

// MigrationConfig is the minimal configuration a migration job needs. It is
// deliberately separate from Load so the job never receives signing, payment,
// KYC, or object-storage credentials.
type MigrationConfig struct {
	App      AppConfig
	Database DatabaseConfig
	Logging  LoggingConfig
}

func LoadMigration() (MigrationConfig, error) {
	v, err := loadSettings()
	if err != nil {
		return MigrationConfig{}, err
	}
	cfg := MigrationConfig{
		App: AppConfig{
			Environment: strings.ToLower(strings.TrimSpace(v.GetString("app.environment"))),
			Version:     strings.TrimSpace(v.GetString("app.version")),
		},
		Database: DatabaseConfig{
			DSN:             strings.TrimSpace(v.GetString("database.dsn")),
			MaxOpenConns:    v.GetInt("database.max_open_conns"),
			MaxIdleConns:    v.GetInt("database.max_idle_conns"),
			ConnMaxLifetime: v.GetDuration("database.conn_max_lifetime"),
			ConnMaxIdleTime: v.GetDuration("database.conn_max_idle_time"),
			PingTimeout:     v.GetDuration("database.ping_timeout"),
		},
		Logging: LoggingConfig{
			Level:  strings.TrimSpace(v.GetString("logging.level")),
			Format: strings.TrimSpace(v.GetString("logging.format")),
		},
	}
	if cfg.App.Environment == "" || cfg.Database.DSN == "" {
		return MigrationConfig{}, errors.New("app environment and database DSN are required")
	}
	if err := validateDatabaseDSN(cfg.Database.DSN, cfg.App.Environment); err != nil {
		return MigrationConfig{}, err
	}
	if cfg.Database.MaxOpenConns <= 0 || cfg.Database.PingTimeout <= 0 {
		return MigrationConfig{}, errors.New("database pool configuration is invalid")
	}
	if !validLogLevel(cfg.Logging.Level) {
		return MigrationConfig{}, fmt.Errorf("unsupported log level %q", cfg.Logging.Level)
	}
	return cfg, nil
}

func Load() (Config, error) {
	v, err := loadSettings()
	if err != nil {
		return Config{}, err
	}

	cfg := Config{
		App: AppConfig{
			Environment: strings.ToLower(strings.TrimSpace(v.GetString("app.environment"))),
			Version:     strings.TrimSpace(v.GetString("app.version")),
		},
		HTTP: HTTPConfig{
			Address:           v.GetString("http.address"),
			AllowedOrigins:    splitAllowedOrigins(v.GetString("http.allowed_origins")),
			TrustedProxies:    splitAllowedOrigins(v.GetString("http.trusted_proxies")),
			ReadHeaderTimeout: v.GetDuration("http.read_header_timeout"),
			ReadTimeout:       v.GetDuration("http.read_timeout"),
			WriteTimeout:      v.GetDuration("http.write_timeout"),
			IdleTimeout:       v.GetDuration("http.idle_timeout"),
			ShutdownTimeout:   v.GetDuration("http.shutdown_timeout"),
		},
		Health: HealthConfig{
			CheckTimeout: v.GetDuration("health.check_timeout"),
		},
		Database: DatabaseConfig{
			DSN:             v.GetString("database.dsn"),
			MaxOpenConns:    v.GetInt("database.max_open_conns"),
			MaxIdleConns:    v.GetInt("database.max_idle_conns"),
			ConnMaxLifetime: v.GetDuration("database.conn_max_lifetime"),
			ConnMaxIdleTime: v.GetDuration("database.conn_max_idle_time"),
			PingTimeout:     v.GetDuration("database.ping_timeout"),
		},
		Logging: LoggingConfig{
			Level:  strings.ToLower(strings.TrimSpace(v.GetString("logging.level"))),
			Format: strings.ToLower(strings.TrimSpace(v.GetString("logging.format"))),
		},
		Auth: AuthConfig{
			Google: GoogleConfig{
				ClientID:     strings.TrimSpace(v.GetString("google.client_id")),
				ClientSecret: strings.TrimSpace(v.GetString("google.client_secret")),
				RedirectURL:  strings.TrimSpace(v.GetString("google.redirect_url")),
			},
			EmailLinkBaseURL:         strings.TrimSpace(v.GetString("auth.email_link_base_url")),
			SuccessRedirectURL:       strings.TrimSpace(v.GetString("auth.success_redirect_url")),
			TransactionEncryptionKey: strings.TrimSpace(v.GetString("auth.transaction_encryption_key")),
			PreviousTransactionKey:   strings.TrimSpace(v.GetString("auth.transaction_encryption_previous_key")),
			EmailEncryptionKey:       strings.TrimSpace(v.GetString("auth.email_encryption_key")),
			PreviousEmailKey:         strings.TrimSpace(v.GetString("auth.email_encryption_previous_key")),
			SessionHMACKey:           strings.TrimSpace(v.GetString("auth.session_hmac_key")),
			SessionAbsoluteLifetime:  v.GetDuration("auth.session_absolute_lifetime"),
			SessionIdleLifetime:      v.GetDuration("auth.session_idle_lifetime"),
			TransactionLifetime:      v.GetDuration("auth.transaction_lifetime"),
			CookieName:               strings.TrimSpace(v.GetString("auth.cookie_name")),
			CookieDomain:             strings.TrimSpace(v.GetString("auth.cookie_domain")),
			CookieSecure:             v.GetBool("auth.cookie_secure"),
			AvatarMaxBytes:           v.GetInt64("auth.avatar_max_bytes"),
		},
		Anchor: AnchorConfig{
			BaseURL: strings.TrimRight(strings.TrimSpace(v.GetString("anchor.base_url")), "/"),
			SEP10: SEP10Config{
				SigningSecret:       strings.TrimSpace(v.GetString("anchor.sep10.signing_secret")),
				TokenSecret:         strings.TrimSpace(v.GetString("anchor.sep10.token_secret")),
				ClientDomainTimeout: v.GetDuration("anchor.sep10.client_domain_timeout"),
			},
			TestAutoApproveKYC: v.GetBool("anchor.test_auto_approve_kyc"),
		},
		Persona: PersonaConfig{
			BaseURL:            strings.TrimRight(strings.TrimSpace(v.GetString("persona.base_url")), "/"),
			HostedFlowURL:      strings.TrimRight(strings.TrimSpace(v.GetString("persona.hosted_flow_url")), "/"),
			APIKey:             strings.TrimSpace(v.GetString("persona.api_key")),
			TemplateID:         strings.TrimSpace(v.GetString("persona.inquiry_template_id")),
			EnvironmentID:      strings.TrimSpace(v.GetString("persona.environment_id")),
			WebhookSecret:      strings.TrimSpace(v.GetString("persona.webhook_secret")),
			Timeout:            v.GetDuration("persona.timeout"),
			SignatureTolerance: v.GetDuration("persona.signature_tolerance"),
			MaxResponseBytes:   v.GetInt64("persona.max_response_bytes"),
		},
		Email: EmailConfig{
			Provider: strings.ToLower(strings.TrimSpace(v.GetString("email.provider"))),
			Gmail: GmailConfig{
				Username:    strings.TrimSpace(v.GetString("email.gmail.username")),
				AppPassword: strings.TrimSpace(v.GetString("email.gmail.app_password")),
				FromName:    strings.TrimSpace(v.GetString("email.gmail.from_name")),
				Timeout:     v.GetDuration("email.gmail.timeout"),
			},
		},
		ObjectStorage: ObjectStorageConfig{
			Endpoint:  strings.TrimSpace(v.GetString("minio.endpoint")),
			AccessKey: strings.TrimSpace(v.GetString("minio.access_key")),
			SecretKey: strings.TrimSpace(v.GetString("minio.secret_key")),
			Bucket:    strings.TrimSpace(v.GetString("minio.bucket")),
			Region:    strings.TrimSpace(v.GetString("minio.region")),
			UseSSL:    v.GetBool("minio.use_ssl"),
		},
		Week1: Week1Config{
			APIKeyPepper: v.GetString("api_key.pepper"),
			Offramp: OfframpConfig{
				DepositAccount: strings.TrimSpace(v.GetString("offramp.deposit_account")),
				DepositExpiry:  v.GetDuration("offramp.deposit_expiry"),
				PayoutMode:     strings.ToLower(strings.TrimSpace(v.GetString("offramp.payout_mode"))),
			},
			Onramp: OnrampConfig{
				QuoteTTL:       v.GetDuration("onramp.quote_ttl"),
				QuoteMaxAge:    v.GetDuration("onramp.quote_max_age"),
				QuoteSpreadBPS: v.GetInt("onramp.quote_spread_bps"),
				MinIDR:         v.GetInt64("onramp.min_idr"),
				MaxIDR:         v.GetInt64("onramp.max_idr"),
			},
			CoinMarketCap: CoinMarketCapConfig{
				BaseURL: strings.TrimRight(v.GetString("coinmarketcap.base_url"), "/"),
				APIKey:  v.GetString("coinmarketcap.api_key"),
				Timeout: v.GetDuration("coinmarketcap.timeout"),
			},
			Xendit: XenditConfig{
				BaseURL:       strings.TrimRight(v.GetString("xendit.base_url"), "/"),
				SecretKey:     v.GetString("xendit.secret_key"),
				CallbackToken: v.GetString("xendit.callback_token"),
				APIVersion:    v.GetString("xendit.api_version"),
				QRISChannel:   v.GetString("xendit.qris_channel"),
				VAChannel:     v.GetString("xendit.va_channel"),
				Timeout:       v.GetDuration("xendit.timeout"),
			},
			Stellar: StellarConfig{
				HorizonURL:              strings.TrimRight(v.GetString("stellar.horizon_url"), "/"),
				NetworkPassphrase:       v.GetString("stellar.network_passphrase"),
				TreasuryAccount:         v.GetString("stellar.treasury_account"),
				ReserveAccount:          strings.TrimSpace(v.GetString("stellar.reserve_account")),
				FeeAccount:              strings.TrimSpace(v.GetString("stellar.fee_account")),
				RedemptionAccount:       strings.TrimSpace(v.GetString("stellar.redemption_account")),
				MinimumReserveStroops:   v.GetInt64("stellar.minimum_reserve_stroops"),
				OperatingBufferStroops:  v.GetInt64("stellar.operating_buffer_stroops"),
				MaxBaseFee:              v.GetInt64("stellar.max_base_fee"),
				AllowClawback:           v.GetBool("stellar.allow_clawback"),
				RequireMultisig:         v.GetBool("stellar.require_multisig"),
				RequireSignerSeparation: v.GetBool("stellar.require_signer_separation"),
				SignerMode:              strings.ToLower(strings.TrimSpace(v.GetString("stellar.signer_mode"))),
				ExternalSignerURL:       strings.TrimRight(strings.TrimSpace(v.GetString("stellar.external_signer_url")), "/"),
				AssetAuthRequired:       v.GetBool("stellar.asset_auth_required"),
				AssetAuthRevocable:      v.GetBool("stellar.asset_auth_revocable"),
				AssetClawbackEnabled:    v.GetBool("stellar.asset_clawback_enabled"),
				Timeout:                 v.GetDuration("stellar.timeout"),
			},
			Worker: WorkerConfig{
				PollInterval:      v.GetDuration("worker.poll_interval"),
				LeaseDuration:     v.GetDuration("worker.lease_duration"),
				RetryDelay:        v.GetDuration("worker.retry_delay"),
				SubmissionTimeout: v.GetDuration("worker.submission_timeout"),
				WebhookTimeout:    v.GetDuration("worker.webhook_timeout"),
				MaxAttempts:       v.GetInt("worker.max_attempts"),
			},
		},
		Ops: OpsConfig{Token: strings.TrimSpace(v.GetString("ops.token"))},
	}
	if cfg.Week1.Stellar.ReserveAccount == "" {
		cfg.Week1.Stellar.ReserveAccount = cfg.Week1.Stellar.TreasuryAccount
	}
	if cfg.Week1.Stellar.FeeAccount == "" {
		cfg.Week1.Stellar.FeeAccount = cfg.Week1.Stellar.TreasuryAccount
	}
	if cfg.Week1.Stellar.SignerMode == "" {
		cfg.Week1.Stellar.SignerMode = SignerModeLocal
	}
	normalizedOrigins, err := normalizeAllowedOrigins(cfg.HTTP.AllowedOrigins, cfg.App.Environment)
	if err != nil {
		return Config{}, err
	}
	cfg.HTTP.AllowedOrigins = normalizedOrigins

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func loadSettings() (*viper.Viper, error) {
	v := viper.New()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	setDefaults(v)
	if err := readConfigFile(v); err != nil {
		return nil, err
	}
	bindEnvironment(v)
	return v, nil
}

// LoadWorkerDepositSecret reads the worker-only off-ramp deposit account
// signing key used for retirement-sink submissions.
func LoadWorkerDepositSecret() (string, error) {
	v, err := loadSettings()
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(v.GetString("offramp.deposit_secret"))
	if secret == "" {
		return "", errors.New("OFFRAMP_DEPOSIT_SECRET is required for the settlement worker")
	}
	return secret, nil
}

// LoadWorkerTreasurySecondarySecret returns the optional second treasury signer
// used when the account has a multi-signature threshold.
func LoadWorkerTreasurySecondarySecret() (string, error) {
	return workerSecret("stellar.treasury_secondary_secret")
}

// LoadWorkerReserveSecret returns the signing key for a reserve account that is
// separated from the issuer. Callers must require it only when the configured
// reserve differs from the issuer.
func LoadWorkerReserveSecret() (string, error) {
	return workerSecret("stellar.reserve_secret")
}

// LoadWorkerReserveSecondarySecret returns the optional second reserve signer.
func LoadWorkerReserveSecondarySecret() (string, error) {
	return workerSecret("stellar.reserve_secondary_secret")
}

// LoadWorkerRedemptionSecret returns the signing key for the anchor-owned
// redemption account. It is used only by the bootstrap command to create and
// authorize that account's KXLM trustline, never by the settlement worker.
func LoadWorkerRedemptionSecret() (string, error) {
	return workerSecret("stellar.redemption_secret")
}

// LoadWorkerExternalSignerToken returns the bearer token used to call an
// external signer. The token is worker-only and never enters shared config.
func LoadWorkerExternalSignerToken() (string, error) {
	return workerSecret("stellar.external_signer_token")
}

// LoadWorkerDepositSecondarySecret returns the optional second deposit signer.
func LoadWorkerDepositSecondarySecret() (string, error) {
	return workerSecret("offramp.deposit_secondary_secret")
}

func workerSecret(key string) (string, error) {
	v, err := loadSettings()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(v.GetString(key)), nil
}

// LoadWorkerTreasurySecret reads the worker-only Stellar treasury signing key.
// The secret is intentionally excluded from the shared configuration so the
// API process never loads it into memory.
func LoadWorkerTreasurySecret() (string, error) {
	v, err := loadSettings()
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(v.GetString("stellar.treasury_secret"))
	if secret == "" {
		return "", errors.New("STELLAR_TREASURY_SECRET is required for the settlement worker")
	}
	return secret, nil
}

func (c Config) Validate() error {
	if c.App.Environment == "" {
		return errors.New("app environment is required")
	}
	if c.App.Version == "" {
		return errors.New("app version is required")
	}
	if c.HTTP.Address == "" {
		return errors.New("http address is required")
	}
	if c.HTTP.ReadHeaderTimeout <= 0 || c.HTTP.ReadTimeout <= 0 ||
		c.HTTP.WriteTimeout <= 0 || c.HTTP.IdleTimeout <= 0 ||
		c.HTTP.ShutdownTimeout <= 0 {
		return errors.New("http timeouts must be positive")
	}
	if err := c.HTTP.Validate(c.App.Environment); err != nil {
		return err
	}
	if c.Health.CheckTimeout <= 0 {
		return errors.New("health check timeout must be positive")
	}
	if strings.TrimSpace(c.Database.DSN) == "" {
		return errors.New("database DSN is required")
	}
	if err := validateDatabaseDSN(c.Database.DSN, c.App.Environment); err != nil {
		return err
	}
	if c.Database.MaxOpenConns <= 0 || c.Database.MaxIdleConns < 0 ||
		c.Database.MaxIdleConns > c.Database.MaxOpenConns {
		return errors.New("database connection pool limits are invalid")
	}
	if c.Database.ConnMaxLifetime <= 0 || c.Database.ConnMaxIdleTime <= 0 ||
		c.Database.PingTimeout <= 0 {
		return errors.New("database durations must be positive")
	}
	if !validLogLevel(c.Logging.Level) {
		return fmt.Errorf("unsupported log level %q", c.Logging.Level)
	}
	if c.Logging.Format != "json" && c.Logging.Format != "text" {
		return fmt.Errorf("unsupported log format %q", c.Logging.Format)
	}
	if err := c.Auth.Validate(c.App.Environment); err != nil {
		return err
	}
	if strings.EqualFold(c.App.Environment, "production") {
		if provider := strings.ToLower(strings.TrimSpace(c.Email.Provider)); provider == "" || provider == "console" {
			return errors.New("console email provider is not allowed outside local")
		}
		if mode := strings.TrimSpace(c.Week1.Offramp.PayoutMode); mode != "" && mode != OfframpPayoutModeDisabled {
			return errors.New("simulated payout mode is not allowed outside local")
		}
		if c.Week1.Stellar.AllowClawback && !c.Week1.Stellar.RequireMultisig {
			return errors.New("production clawback requires multi-signature accounts")
		}
	}
	if err := c.Anchor.Validate(c.App.Environment); err != nil {
		return err
	}
	if err := c.Persona.Validate(c.App.Environment); err != nil {
		return err
	}
	if err := c.Email.Validate(); err != nil {
		return err
	}
	if err := c.ObjectStorage.Validate(c.App.Environment); err != nil {
		return err
	}
	if err := c.Week1.Validate(c.App.Environment); err != nil {
		return err
	}
	if token := strings.TrimSpace(c.Ops.Token); token != "" && len(token) < 32 {
		return errors.New("ops API token must be at least 32 bytes")
	}
	if strings.EqualFold(c.App.Environment, "production") && strings.TrimSpace(c.Ops.Token) == "" {
		return errors.New("ops API token is required in production")
	}
	if c.Anchor.TestAutoApproveKYC &&
		(c.App.Environment != "test" || c.Week1.Stellar.NetworkPassphrase != StellarTestnetPassphrase) {
		return errors.New("test KYC auto-approval requires APP_ENV=test and Stellar testnet")
	}
	return nil
}

func (c AnchorConfig) Validate(environment string) error {
	rawURL := strings.TrimSpace(c.BaseURL)
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed == nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("anchor base URL is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	localHTTP := strings.EqualFold(environment, "local") && scheme == "http" &&
		(parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1")
	if scheme != "https" && !localHTTP {
		return errors.New("anchor base URL must use HTTPS outside local")
	}
	return nil
}

func (c PersonaConfig) Validate(environment string) error {
	baseURL := strings.TrimSpace(c.BaseURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed == nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil ||
		parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return errors.New("persona base URL is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	localHTTP := strings.EqualFold(environment, "local") && scheme == "http" &&
		(parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1")
	if scheme != "https" && !localHTTP {
		return errors.New("persona base URL must use HTTPS outside local")
	}
	hostedFlowURL, err := url.Parse(strings.TrimSpace(c.HostedFlowURL))
	if err != nil || hostedFlowURL == nil || hostedFlowURL.Scheme != "https" || hostedFlowURL.Host == "" || hostedFlowURL.User != nil || hostedFlowURL.RawQuery != "" || hostedFlowURL.Fragment != "" {
		return errors.New("persona hosted flow URL must be an HTTPS URL without query or fragment")
	}
	if strings.TrimSpace(c.APIKey) == "" || strings.TrimSpace(c.TemplateID) == "" ||
		strings.TrimSpace(c.EnvironmentID) == "" {
		return errors.New("persona credentials and environment are required")
	}
	if !strings.HasPrefix(strings.TrimSpace(c.TemplateID), "itmpl_") {
		return errors.New("persona inquiry template ID must start with itmpl_")
	}
	if !strings.HasPrefix(strings.TrimSpace(c.EnvironmentID), "env_") {
		return errors.New("persona environment ID must start with env_")
	}
	if len(strings.TrimSpace(c.WebhookSecret)) < 32 {
		return errors.New("persona webhook secret must be at least 32 bytes")
	}
	if c.Timeout <= 0 || c.SignatureTolerance <= 0 {
		return errors.New("persona durations must be positive")
	}
	if c.MaxResponseBytes <= 0 || c.MaxResponseBytes > 16<<20 {
		return errors.New("persona response size limit is invalid")
	}
	return nil
}

func (c HTTPConfig) Validate(environment string) error {
	if _, err := normalizeAllowedOrigins(c.AllowedOrigins, environment); err != nil {
		return err
	}
	return validateTrustedProxies(c.TrustedProxies)
}

func validateTrustedProxies(proxies []string) error {
	for _, proxy := range proxies {
		proxy = strings.TrimSpace(proxy)
		if proxy == "" {
			continue
		}
		if net.ParseIP(proxy) != nil {
			continue
		}
		if _, _, err := net.ParseCIDR(proxy); err != nil {
			return fmt.Errorf("http.trusted_proxies entry %q is not an IP or CIDR", proxy)
		}
	}
	return nil
}

func (c EmailConfig) Validate() error {
	provider := strings.ToLower(strings.TrimSpace(c.Provider))
	switch provider {
	case "", "console":
		return nil
	case "gmail":
		return c.Gmail.Validate()
	default:
		return fmt.Errorf("unsupported email provider %q", provider)
	}
}

func (c GmailConfig) Validate() error {
	if !validEmailAddress(c.Username) {
		return errors.New("gmail username must be a valid email address")
	}
	if strings.TrimSpace(c.AppPassword) == "" {
		return errors.New("gmail app password is required")
	}
	if strings.ContainsAny(c.FromName, "\r\n") {
		return errors.New("gmail from name contains invalid characters")
	}
	if c.Timeout <= 0 {
		return errors.New("gmail smtp timeout must be positive")
	}
	return nil
}

func validEmailAddress(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\r\n") {
		return false
	}
	parsed, err := stdmail.ParseAddress(raw)
	return err == nil && strings.EqualFold(parsed.Address, raw)
}

func (c ObjectStorageConfig) Validate(environment string) error {
	endpoint := strings.TrimSpace(c.Endpoint)
	if endpoint == "" || strings.Contains(endpoint, "://") {
		return errors.New("MinIO endpoint must be host:port without a URL scheme")
	}
	parsed, err := url.Parse("http://" + endpoint)
	if err != nil || parsed.Host != endpoint || parsed.Path != "" {
		return errors.New("MinIO endpoint is invalid")
	}
	if strings.TrimSpace(c.AccessKey) == "" || strings.TrimSpace(c.SecretKey) == "" {
		return errors.New("MinIO credentials are required")
	}
	if !validBucketName(c.Bucket) {
		return errors.New("MinIO bucket name is invalid")
	}
	if strings.TrimSpace(c.Region) == "" {
		return errors.New("MinIO region is required")
	}
	if !strings.EqualFold(environment, "local") && !c.UseSSL {
		return errors.New("MinIO TLS must be enabled outside local")
	}
	return nil
}

func (c AuthConfig) Validate(environment string) error {
	if err := validateAuthURL("auth email link base URL", c.EmailLinkBaseURL, environment); err != nil {
		return err
	}
	if err := validateAuthURL("auth success redirect URL", c.SuccessRedirectURL, environment); err != nil {
		return err
	}
	google := c.Google
	if google.ClientID == "" && google.ClientSecret == "" {
		// Google sign-in is optional; empty means disabled.
	} else if google.ClientID == "" || google.ClientSecret == "" {
		return errors.New("google client id and secret must be configured together")
	} else if err := validateAuthURL("google redirect URL", google.RedirectURL, environment); err != nil {
		return err
	}
	if err := validateKey("auth transaction encryption key", c.TransactionEncryptionKey); err != nil {
		return err
	}
	if c.PreviousTransactionKey != "" {
		if err := validateKey("auth previous transaction encryption key", c.PreviousTransactionKey); err != nil {
			return err
		}
	}
	if err := validateKey("auth email encryption key", c.EmailEncryptionKey); err != nil {
		return err
	}
	if c.PreviousEmailKey != "" {
		if err := validateKey("auth previous email encryption key", c.PreviousEmailKey); err != nil {
			return err
		}
	}
	if err := validateKey("auth session HMAC key", c.SessionHMACKey); err != nil {
		return err
	}
	if c.SessionAbsoluteLifetime <= 0 || c.SessionIdleLifetime <= 0 || c.TransactionLifetime <= 0 {
		return errors.New("auth durations must be positive")
	}
	if c.SessionIdleLifetime > c.SessionAbsoluteLifetime {
		return errors.New("auth session idle lifetime cannot exceed absolute lifetime")
	}
	if strings.TrimSpace(c.CookieName) == "" {
		return errors.New("auth cookie name is required")
	}
	if err := validateCookieDomain(c.CookieDomain); err != nil {
		return err
	}
	if c.CookieDomain != "" && strings.HasPrefix(strings.ToLower(c.CookieName), "__host-") {
		return errors.New("auth __Host- cookie cannot define a domain")
	}
	if c.AvatarMaxBytes <= 0 {
		return errors.New("auth avatar maximum bytes must be positive")
	}
	if !strings.EqualFold(environment, "local") && !c.CookieSecure {
		return errors.New("auth cookie must be secure outside local")
	}
	if !strings.EqualFold(environment, "local") && c.CookieDomain == "" &&
		!strings.HasPrefix(strings.ToLower(c.CookieName), "__host-") {
		return errors.New("host-only auth cookies must use the __Host- prefix outside local")
	}
	return nil
}

// validateDatabaseDSN enforces verified TLS outside local development so a
// production deployment cannot silently talk to PostgreSQL in plaintext.
func validateDatabaseDSN(dsn, environment string) error {
	if !strings.EqualFold(environment, "production") {
		return nil
	}
	if parsed, err := url.Parse(dsn); err == nil && (parsed.Scheme == "postgres" || parsed.Scheme == "postgresql") {
		if parsed.Query().Get("sslmode") == "verify-full" {
			return nil
		}
		return errors.New("database DSN must use sslmode=verify-full in production")
	}
	for _, field := range strings.Fields(dsn) {
		if field == "sslmode=verify-full" {
			return nil
		}
	}
	return errors.New("database DSN must use sslmode=verify-full in production")
}

func validateCookieDomain(raw string) error {
	domain := strings.TrimSpace(raw)
	if domain == "" {
		return nil
	}
	parsed, err := url.Parse("https://" + domain)
	if err != nil || parsed.Host != domain || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return fmt.Errorf("auth cookie domain %q is invalid", raw)
	}
	if strings.TrimPrefix(domain, ".") == "" {
		return fmt.Errorf("auth cookie domain %q is invalid", raw)
	}
	return nil
}

func validateAuthURL(name, rawURL, environment string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.IsAbs() == false || parsed.Host == "" ||
		(parsed.Scheme != "https" && !(strings.EqualFold(environment, "local") && parsed.Scheme == "http")) {
		return fmt.Errorf("%s must be an absolute URL using HTTPS outside local", name)
	}
	return nil
}

func splitAllowedOrigins(raw string) []string {
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		if origin := strings.TrimSpace(part); origin != "" {
			origins = append(origins, origin)
		}
	}
	return origins
}

func normalizeAllowedOrigins(origins []string, environment string) ([]string, error) {
	if len(origins) == 0 {
		return nil, errors.New("http allowed origins are required")
	}
	normalized := make([]string, 0, len(origins))
	seen := make(map[string]struct{}, len(origins))
	for _, raw := range origins {
		parsed, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil ||
			parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
			return nil, fmt.Errorf("http allowed origin %q is invalid", raw)
		}
		scheme := strings.ToLower(parsed.Scheme)
		if scheme != "https" && !(strings.EqualFold(environment, "local") && scheme == "http") {
			return nil, fmt.Errorf("http allowed origin %q must use HTTPS outside local", raw)
		}
		origin := scheme + "://" + strings.ToLower(parsed.Host)
		if _, exists := seen[origin]; exists {
			continue
		}
		seen[origin] = struct{}{}
		normalized = append(normalized, origin)
	}
	return normalized, nil
}

func validateKey(name, encoded string) error {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(decoded) != 32 {
		return fmt.Errorf("%s must be base64-encoded 32 bytes", name)
	}
	return nil
}

func setDefaults(v *viper.Viper) {
	v.SetDefault("app.environment", "local")
	v.SetDefault("app.version", "dev")
	v.SetDefault("http.address", ":8080")
	v.SetDefault("http.read_header_timeout", 5*time.Second)
	v.SetDefault("http.read_timeout", 15*time.Second)
	v.SetDefault("http.write_timeout", 15*time.Second)
	v.SetDefault("http.idle_timeout", 60*time.Second)
	v.SetDefault("http.shutdown_timeout", 10*time.Second)
	v.SetDefault("http.allowed_origins", "http://localhost:3000,http://localhost:3001")
	v.SetDefault("http.trusted_proxies", "")
	v.SetDefault("health.check_timeout", 2*time.Second)
	v.SetDefault("database.max_open_conns", 10)
	v.SetDefault("database.max_idle_conns", 5)
	v.SetDefault("database.conn_max_lifetime", 30*time.Minute)
	v.SetDefault("database.conn_max_idle_time", 5*time.Minute)
	v.SetDefault("database.ping_timeout", 3*time.Second)
	v.SetDefault("logging.level", "info")
	v.SetDefault("logging.format", "json")
	v.SetDefault("auth.session_absolute_lifetime", 8*time.Hour)
	v.SetDefault("auth.session_idle_lifetime", 30*time.Minute)
	v.SetDefault("auth.transaction_lifetime", 10*time.Minute)
	v.SetDefault("auth.cookie_name", "kailopay_session")
	v.SetDefault("auth.cookie_secure", false)
	v.SetDefault("auth.avatar_max_bytes", int64(5<<20))
	v.SetDefault("auth.email_link_base_url", "http://localhost:3001")
	v.SetDefault("anchor.base_url", "http://localhost:8080")
	v.SetDefault("anchor.sep10.signing_secret", "")
	v.SetDefault("anchor.sep10.client_domain_timeout", 5*time.Second)
	v.SetDefault("anchor.test_auto_approve_kyc", false)
	v.SetDefault("persona.base_url", "https://api.withpersona.com")
	v.SetDefault("persona.hosted_flow_url", "https://inquiry.withpersona.com/verify")
	v.SetDefault("persona.timeout", 10*time.Second)
	v.SetDefault("persona.signature_tolerance", 5*time.Minute)
	v.SetDefault("persona.max_response_bytes", int64(1<<20))
	v.SetDefault("email.provider", "console")
	v.SetDefault("email.gmail.from_name", "KailoPay")
	v.SetDefault("email.gmail.timeout", 10*time.Second)
	v.SetDefault("minio.bucket", "kailopay-profile")
	v.SetDefault("minio.region", "us-east-1")
	v.SetDefault("minio.use_ssl", false)
	v.SetDefault("offramp.deposit_expiry", 24*time.Hour)
	v.SetDefault("offramp.payout_mode", OfframpPayoutModeSimulated)
	v.SetDefault("onramp.quote_ttl", 5*time.Minute)
	v.SetDefault("onramp.quote_max_age", 2*time.Minute)
	v.SetDefault("onramp.quote_spread_bps", 0)
	v.SetDefault("onramp.min_idr", int64(10_000))
	v.SetDefault("onramp.max_idr", int64(10_000_000))
	v.SetDefault("onramp.delivery_asset", "native_xlm")
	v.SetDefault("coinmarketcap.base_url", "https://pro-api.coinmarketcap.com")
	v.SetDefault("coinmarketcap.timeout", 5*time.Second)
	v.SetDefault("xendit.base_url", "https://api.xendit.co")
	v.SetDefault("xendit.api_version", "2024-11-11")
	v.SetDefault("xendit.qris_channel", "QRIS")
	v.SetDefault("xendit.va_channel", "BRI_VIRTUAL_ACCOUNT")
	v.SetDefault("xendit.timeout", 10*time.Second)
	v.SetDefault("stellar.horizon_url", "https://horizon-testnet.stellar.org")
	v.SetDefault("stellar.network_passphrase", StellarTestnetPassphrase)
	v.SetDefault("stellar.operating_buffer_stroops", int64(10_000_000))
	v.SetDefault("stellar.minimum_reserve_stroops", int64(0))
	v.SetDefault("stellar.max_base_fee", int64(1_000))
	v.SetDefault("stellar.allow_clawback", true)
	v.SetDefault("stellar.require_multisig", false)
	v.SetDefault("stellar.require_signer_separation", false)
	v.SetDefault("stellar.signer_mode", SignerModeLocal)
	v.SetDefault("stellar.asset_auth_required", true)
	v.SetDefault("stellar.asset_auth_revocable", true)
	v.SetDefault("stellar.asset_clawback_enabled", true)
	v.SetDefault("stellar.timeout", 10*time.Second)
	v.SetDefault("ops.token", "")
	v.SetDefault("worker.poll_interval", time.Second)
	v.SetDefault("worker.lease_duration", 30*time.Second)
	v.SetDefault("worker.retry_delay", 5*time.Second)
	v.SetDefault("worker.submission_timeout", time.Minute)
	v.SetDefault("worker.webhook_timeout", 10*time.Second)
	v.SetDefault("worker.max_attempts", 5)
}

func bindEnvironment(v *viper.Viper) {
	for key, env := range environmentBindings() {
		if _, ok := os.LookupEnv(env); ok {
			_ = v.BindEnv(key, env)
		}
	}
}

func environmentBindings() map[string]string {
	return map[string]string{
		"app.environment":                          "APP_ENV",
		"app.version":                              "APP_VERSION",
		"http.address":                             "HTTP_ADDRESS",
		"http.read_header_timeout":                 "HTTP_READ_HEADER_TIMEOUT",
		"http.read_timeout":                        "HTTP_READ_TIMEOUT",
		"http.write_timeout":                       "HTTP_WRITE_TIMEOUT",
		"http.idle_timeout":                        "HTTP_IDLE_TIMEOUT",
		"http.shutdown_timeout":                    "HTTP_SHUTDOWN_TIMEOUT",
		"http.allowed_origins":                     "HTTP_ALLOWED_ORIGINS",
		"http.trusted_proxies":                     "HTTP_TRUSTED_PROXIES",
		"health.check_timeout":                     "HEALTH_CHECK_TIMEOUT",
		"database.dsn":                             "DATABASE_DSN",
		"database.max_open_conns":                  "DATABASE_MAX_OPEN_CONNS",
		"database.max_idle_conns":                  "DATABASE_MAX_IDLE_CONNS",
		"database.conn_max_lifetime":               "DATABASE_CONN_MAX_LIFETIME",
		"database.conn_max_idle_time":              "DATABASE_CONN_MAX_IDLE_TIME",
		"database.ping_timeout":                    "DATABASE_PING_TIMEOUT",
		"logging.level":                            "LOG_LEVEL",
		"logging.format":                           "LOG_FORMAT",
		"auth.success_redirect_url":                "AUTH_SUCCESS_REDIRECT_URL",
		"auth.email_link_base_url":                 "AUTH_EMAIL_LINK_BASE_URL",
		"auth.transaction_encryption_key":          "AUTH_TRANSACTION_ENCRYPTION_KEY",
		"auth.transaction_encryption_previous_key": "AUTH_TRANSACTION_ENCRYPTION_PREVIOUS_KEY",
		"auth.email_encryption_key":                "AUTH_EMAIL_ENCRYPTION_KEY",
		"auth.email_encryption_previous_key":       "AUTH_EMAIL_ENCRYPTION_PREVIOUS_KEY",
		"auth.session_hmac_key":                    "AUTH_SESSION_HMAC_KEY",
		"auth.session_absolute_lifetime":           "AUTH_SESSION_ABSOLUTE_LIFETIME",
		"auth.session_idle_lifetime":               "AUTH_SESSION_IDLE_LIFETIME",
		"auth.transaction_lifetime":                "AUTH_TRANSACTION_LIFETIME",
		"auth.cookie_name":                         "AUTH_COOKIE_NAME",
		"auth.cookie_domain":                       "AUTH_COOKIE_DOMAIN",
		"auth.cookie_secure":                       "AUTH_COOKIE_SECURE",
		"auth.avatar_max_bytes":                    "PROFILE_AVATAR_MAX_BYTES",
		"anchor.base_url":                          "ANCHOR_BASE_URL",
		"anchor.sep10.signing_secret":              "SEP10_SIGNING_SECRET",
		"anchor.sep10.token_secret":                "SEP10_TOKEN_SECRET",
		"anchor.sep10.client_domain_timeout":       "SEP10_CLIENT_DOMAIN_TIMEOUT",
		"anchor.test_auto_approve_kyc":             "SEP24_TEST_AUTO_APPROVE_KYC",
		"google.client_id":                         "GOOGLE_CLIENT_ID",
		"google.client_secret":                     "GOOGLE_CLIENT_SECRET",
		"google.redirect_url":                      "GOOGLE_REDIRECT_URL",
		"persona.base_url":                         "PERSONA_BASE_URL",
		"persona.hosted_flow_url":                  "PERSONA_HOSTED_FLOW_URL",
		"persona.api_key":                          "PERSONA_API_KEY",
		"persona.inquiry_template_id":              "PERSONA_INQUIRY_TEMPLATE_ID",
		"persona.environment_id":                   "PERSONA_ENVIRONMENT_ID",
		"persona.webhook_secret":                   "PERSONA_WEBHOOK_SECRET",
		"persona.timeout":                          "PERSONA_TIMEOUT",
		"persona.signature_tolerance":              "PERSONA_SIGNATURE_TOLERANCE",
		"persona.max_response_bytes":               "PERSONA_MAX_RESPONSE_BYTES",
		"email.provider":                           "EMAIL_PROVIDER",
		"email.gmail.username":                     "GMAIL_USERNAME",
		"email.gmail.app_password":                 "GMAIL_APP_PASSWORD",
		"email.gmail.from_name":                    "GMAIL_FROM_NAME",
		"email.gmail.timeout":                      "GMAIL_SMTP_TIMEOUT",
		"minio.endpoint":                           "MINIO_ENDPOINT",
		"minio.access_key":                         "MINIO_ACCESS_KEY",
		"minio.secret_key":                         "MINIO_SECRET_KEY",
		"minio.bucket":                             "MINIO_BUCKET",
		"minio.region":                             "MINIO_REGION",
		"minio.use_ssl":                            "MINIO_USE_SSL",
		"api_key.pepper":                           "API_KEY_PEPPER",
		"offramp.deposit_account":                  "OFFRAMP_DEPOSIT_ACCOUNT",
		"offramp.deposit_expiry":                   "OFFRAMP_DEPOSIT_EXPIRY",
		"offramp.payout_mode":                      "OFFRAMP_PAYOUT_MODE",
		"offramp.deposit_secret":                   "OFFRAMP_DEPOSIT_SECRET",
		"offramp.deposit_secondary_secret":         "OFFRAMP_DEPOSIT_SECONDARY_SECRET",
		"onramp.quote_ttl":                         "QUOTE_TTL",
		"onramp.quote_max_age":                     "QUOTE_MAX_AGE",
		"onramp.quote_spread_bps":                  "QUOTE_SPREAD_BPS",
		"onramp.delivery_asset":                    "ONRAMP_DELIVERY_ASSET",
		"onramp.min_idr":                           "ORDER_MIN_IDR",
		"onramp.max_idr":                           "ORDER_MAX_IDR",
		"coinmarketcap.base_url":                   "COINMARKETCAP_BASE_URL",
		"coinmarketcap.api_key":                    "COINMARKETCAP_API_KEY",
		"coinmarketcap.timeout":                    "COINMARKETCAP_TIMEOUT",
		"xendit.base_url":                          "XENDIT_BASE_URL",
		"xendit.secret_key":                        "XENDIT_SECRET_KEY",
		"xendit.callback_token":                    "XENDIT_CALLBACK_TOKEN",
		"xendit.api_version":                       "XENDIT_API_VERSION",
		"xendit.qris_channel":                      "XENDIT_QRIS_CHANNEL",
		"xendit.va_channel":                        "XENDIT_VA_CHANNEL",
		"xendit.timeout":                           "XENDIT_TIMEOUT",
		"stellar.horizon_url":                      "STELLAR_HORIZON_URL",
		"stellar.network_passphrase":               "STELLAR_NETWORK_PASSPHRASE",
		"stellar.treasury_account":                 "STELLAR_TREASURY_ACCOUNT",
		"stellar.treasury_secret":                  "STELLAR_TREASURY_SECRET",
		"stellar.treasury_secondary_secret":        "STELLAR_TREASURY_SECONDARY_SECRET",
		"stellar.reserve_account":                  "STELLAR_RESERVE_ACCOUNT",
		"stellar.reserve_secret":                   "STELLAR_RESERVE_SECRET",
		"stellar.reserve_secondary_secret":         "STELLAR_RESERVE_SECONDARY_SECRET",
		"stellar.fee_account":                      "STELLAR_FEE_ACCOUNT",
		"stellar.redemption_account":               "STELLAR_REDEMPTION_ACCOUNT",
		"stellar.redemption_secret":                "STELLAR_REDEMPTION_SECRET",
		"stellar.minimum_reserve_stroops":          "STELLAR_MINIMUM_RESERVE_STROOPS",
		"stellar.operating_buffer_stroops":         "STELLAR_OPERATING_BUFFER_STROOPS",
		"stellar.max_base_fee":                     "STELLAR_MAX_BASE_FEE",
		"stellar.allow_clawback":                   "STELLAR_ALLOW_CLAWBACK",
		"stellar.require_multisig":                 "STELLAR_REQUIRE_MULTISIG",
		"stellar.require_signer_separation":        "STELLAR_REQUIRE_SIGNER_SEPARATION",
		"stellar.signer_mode":                      "STELLAR_SIGNER_MODE",
		"stellar.external_signer_url":              "STELLAR_EXTERNAL_SIGNER_URL",
		"stellar.external_signer_token":            "STELLAR_EXTERNAL_SIGNER_TOKEN",
		"stellar.asset_auth_required":              "ASSET_AUTH_REQUIRED",
		"stellar.asset_auth_revocable":             "ASSET_AUTH_REVOCABLE",
		"stellar.asset_clawback_enabled":           "ASSET_CLAWBACK_ENABLED",
		"stellar.timeout":                          "STELLAR_TIMEOUT",
		"ops.token":                                "OPS_API_TOKEN",
		"worker.poll_interval":                     "WORKER_POLL_INTERVAL",
		"worker.lease_duration":                    "WORKER_LEASE_DURATION",
		"worker.retry_delay":                       "WORKER_RETRY_DELAY",
		"worker.submission_timeout":                "WORKER_SUBMISSION_TIMEOUT",
		"worker.webhook_timeout":                   "WORKER_WEBHOOK_TIMEOUT",
		"worker.max_attempts":                      "WORKER_MAX_ATTEMPTS",
	}
}

func validBucketName(name string) bool {
	if len(name) < 3 || len(name) > 63 || name != strings.ToLower(name) ||
		strings.Contains(name, "..") || strings.Contains(name, ".-") || strings.Contains(name, "-.") {
		return false
	}
	for index, char := range name {
		isAlphaNumeric := char >= 'a' && char <= 'z' || char >= '0' && char <= '9'
		if !isAlphaNumeric && char != '-' && char != '.' {
			return false
		}
		if (index == 0 || index == len(name)-1) && !isAlphaNumeric {
			return false
		}
	}
	return true
}

func readConfigFile(v *viper.Viper) error {
	path := os.Getenv("CONFIG_FILE")
	if path == "" {
		if _, err := os.Stat(".env"); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("checking .env: %w", err)
		}
		path = ".env"
	}

	v.SetConfigFile(path)
	if strings.EqualFold(path, ".env") || strings.HasSuffix(strings.ToLower(path), ".env") {
		v.SetConfigType("env")
	}
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if errors.As(err, &notFound) && os.Getenv("CONFIG_FILE") == "" {
			return nil
		}
		return fmt.Errorf("reading config file %q: %w", path, err)
	}

	// Dotenv keys are uppercase while application settings use canonical dotted
	// keys. Copy only known settings into the canonical namespace.
	for key, env := range environmentBindings() {
		if value := v.Get(env); value != nil {
			if text, ok := value.(string); ok && text == "" {
				continue
			}
			v.Set(key, value)
		}
	}
	return nil
}

func validLogLevel(level string) bool {
	switch level {
	case "debug", "info", "warn", "error":
		return true
	default:
		return false
	}
}
