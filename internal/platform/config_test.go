package platform

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validAuthConfig() AuthConfig {
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	return AuthConfig{
		EmailLinkBaseURL:         "https://app.example.com/",
		SuccessRedirectURL:       "https://app.example.com/",
		TransactionEncryptionKey: key,
		EmailEncryptionKey:       key,
		SessionHMACKey:           key,
		SessionAbsoluteLifetime:  8 * time.Hour,
		SessionIdleLifetime:      30 * time.Minute,
		TransactionLifetime:      10 * time.Minute,
		CookieName:               "__Host-kailopay_session",
		CookieSecure:             true,
		AvatarMaxBytes:           5 << 20,
	}
}

func validObjectStorageConfig() ObjectStorageConfig {
	return ObjectStorageConfig{
		Endpoint:  "minio.example.com:9000",
		AccessKey: "access-key",
		SecretKey: "secret-key",
		Bucket:    "kailopay-profile",
		Region:    "us-east-1",
		UseSSL:    true,
	}
}

func validPersonaConfig() PersonaConfig {
	return PersonaConfig{
		BaseURL:            "https://api.withpersona.com",
		HostedFlowURL:      "https://inquiry.withpersona.com/verify",
		APIKey:             "persona-api-key",
		TemplateID:         "itmpl_test",
		EnvironmentID:      "env_test",
		WebhookSecret:      strings.Repeat("s", 32),
		Timeout:            10 * time.Second,
		SignatureTolerance: 5 * time.Minute,
		MaxResponseBytes:   1 << 20,
	}
}

func setValidAuthEnv(t *testing.T) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("AUTH_SUCCESS_REDIRECT_URL", "https://app.example.com/")
	t.Setenv("AUTH_EMAIL_LINK_BASE_URL", "https://app.example.com/")
	t.Setenv("AUTH_COOKIE_DOMAIN", ".example.com")
	t.Setenv("AUTH_TRANSACTION_ENCRYPTION_KEY", key)
	t.Setenv("AUTH_EMAIL_ENCRYPTION_KEY", key)
	t.Setenv("AUTH_SESSION_HMAC_KEY", key)
	t.Setenv("ANCHOR_BASE_URL", "https://api.example.com")
	t.Setenv("AUTH_COOKIE_SECURE", "true")
	t.Setenv("HTTP_ALLOWED_ORIGINS", "https://app.example.com")
	t.Setenv("MINIO_ENDPOINT", "minio.example.com:9000")
	t.Setenv("MINIO_ACCESS_KEY", "access-key")
	t.Setenv("MINIO_SECRET_KEY", "secret-key")
	t.Setenv("MINIO_BUCKET", "kailopay-profile")
	t.Setenv("MINIO_USE_SSL", "true")
	setValidPersonaEnv(t)
	setValidWeek1Env(t)
}

func setValidPersonaEnv(t *testing.T) {
	t.Helper()
	t.Setenv("PERSONA_BASE_URL", "https://api.withpersona.com")
	t.Setenv("PERSONA_HOSTED_FLOW_URL", "https://inquiry.withpersona.com/verify")
	t.Setenv("PERSONA_API_KEY", "persona-api-key")
	t.Setenv("PERSONA_INQUIRY_TEMPLATE_ID", "itmpl_test")
	t.Setenv("PERSONA_ENVIRONMENT_ID", "env_test")
	t.Setenv("PERSONA_WEBHOOK_SECRET", strings.Repeat("s", 32))
	t.Setenv("PERSONA_TIMEOUT", "10s")
	t.Setenv("PERSONA_SIGNATURE_TOLERANCE", "5m")
	t.Setenv("PERSONA_MAX_RESPONSE_BYTES", "1048576")
}

func setValidWeek1Env(t *testing.T) {
	t.Helper()
	t.Setenv("API_KEY_PEPPER", "01234567890123456789012345678901")
	t.Setenv("COINMARKETCAP_API_KEY", "test-market-data-key")
	t.Setenv("XENDIT_SECRET_KEY", "xnd_development_test")
	t.Setenv("XENDIT_CALLBACK_TOKEN", "01234567890123456789012345678901")
	t.Setenv("STELLAR_TREASURY_ACCOUNT", "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF")
	t.Setenv("STELLAR_REDEMPTION_ACCOUNT", "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA2")
	t.Setenv("STELLAR_MINIMUM_RESERVE_STROOPS", "10000000")
	t.Setenv("OPS_API_TOKEN", "01234567890123456789012345678901")
	t.Setenv("OFFRAMP_DEPOSIT_ACCOUNT", "GAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAWHF")
}

func TestLoadUsesHardCodedOfframpSimulationAndReadsSEPWalletSettings(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("SEP10_SIGNING_SECRET", "SXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXXX")
	t.Setenv("SEP24_TEST_AUTO_APPROVE_KYC", "true")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Week1.Offramp.PayoutMode != "simulated" {
		t.Fatalf("payout mode = %q, want simulated", cfg.Week1.Offramp.PayoutMode)
	}
	if cfg.Anchor.SEP10.SigningSecret == "" {
		t.Fatal("SEP-10 signing secret was not loaded")
	}
	if !cfg.Anchor.TestAutoApproveKYC {
		t.Fatal("test KYC auto-approval flag = false, want true")
	}
}

func TestLoadRejectsTestOnlyKYCApprovalOutsideTestnetTestEnvironment(t *testing.T) {
	tests := []struct {
		name        string
		environment string
		passphrase  string
	}{
		{name: "local environment", environment: "local", passphrase: StellarTestnetPassphrase},
		{name: "production environment", environment: "production", passphrase: StellarTestnetPassphrase},
		{name: "non-testnet network", environment: "test", passphrase: "Public Global Stellar Network ; September 2015"},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			setValidAuthEnv(t)
			t.Setenv("APP_ENV", testCase.environment)
			t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
			t.Setenv("SEP24_TEST_AUTO_APPROVE_KYC", "true")
			t.Setenv("STELLAR_NETWORK_PASSPHRASE", testCase.passphrase)

			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil")
			}
		})
	}
}

func TestLoadKeepsPersonaApprovalFlagDisabledByDefault(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("SEP24_TEST_AUTO_APPROVE_KYC", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Anchor.TestAutoApproveKYC {
		t.Fatal("test KYC auto-approval flag = true, want false")
	}
}

func TestLoadReadsOfframpPayoutModeEnvironmentOverride(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("OFFRAMP_PAYOUT_MODE", "disabled")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Week1.Offramp.PayoutMode != OfframpPayoutModeDisabled {
		t.Fatalf("payout mode = %q, want %q", cfg.Week1.Offramp.PayoutMode, OfframpPayoutModeDisabled)
	}
}

func TestLoadRejectsSimulatedOfframpPayoutOnNonTestnet(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("STELLAR_NETWORK_PASSPHRASE", "Public Global Stellar Network ; September 2015")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil")
	}
}

func TestLoadUsesEnvironmentOverrides(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("HTTP_ADDRESS", ":9090")
	t.Setenv("HTTP_ALLOWED_ORIGINS", "https://app.example.com")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("LOG_LEVEL", "debug")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.App.Environment != "test" {
		t.Fatalf("environment = %q, want %q", cfg.App.Environment, "test")
	}
	if cfg.HTTP.Address != ":9090" {
		t.Fatalf("address = %q, want %q", cfg.HTTP.Address, ":9090")
	}
	if cfg.Database.DSN == "" {
		t.Fatal("database DSN should be set")
	}
	if cfg.Logging.Level != "debug" {
		t.Fatalf("log level = %q, want %q", cfg.Logging.Level, "debug")
	}
	if cfg.Auth.CookieDomain != ".example.com" {
		t.Fatalf("cookie domain = %q, want %q", cfg.Auth.CookieDomain, ".example.com")
	}
}

func TestLoadAcceptsOptionalGoogleAndReadsOverrides(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() without google error = %v", err)
	}
	if cfg.Auth.Google.ClientID != "" {
		t.Fatalf("google client id = %q, want empty when unset", cfg.Auth.Google.ClientID)
	}

	t.Setenv("GOOGLE_CLIENT_ID", "google-client-id")
	t.Setenv("GOOGLE_CLIENT_SECRET", "google-client-secret")
	t.Setenv("GOOGLE_REDIRECT_URL", "https://api.example.com/auth/google/callback")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() with google error = %v", err)
	}
	if cfg.Auth.Google.ClientID != "google-client-id" || cfg.Auth.Google.RedirectURL != "https://api.example.com/auth/google/callback" {
		t.Fatalf("google config = %+v", cfg.Auth.Google)
	}

	// Half-configured google credentials must fail startup.
	t.Setenv("GOOGLE_CLIENT_SECRET", "")
	if _, err := Load(); err == nil {
		t.Fatal("Load() with google client id only error = nil, want both-or-neither validation")
	}
}

func TestLoadRejectsMissingDatabaseDSN(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "")

	if _, err := Load(); err == nil {
		t.Fatal("Load() error = nil, want missing database DSN error")
	}
}

func TestLoadWorkerTreasurySecretRequiresSecret(t *testing.T) {
	if _, err := LoadWorkerTreasurySecret(); err == nil {
		t.Fatal("LoadWorkerTreasurySecret() error = nil, want required-secret error")
	}
	t.Setenv("STELLAR_TREASURY_SECRET", "SCZANGBA5YHTNYVVV4C3U5HISTYVZKUCJ5CZ2YMYFX4F7TRISPVZZ5AL")
	secret, err := LoadWorkerTreasurySecret()
	if err != nil {
		t.Fatalf("LoadWorkerTreasurySecret() error = %v", err)
	}
	if secret != "SCZANGBA5YHTNYVVV4C3U5HISTYVZKUCJ5CZ2YMYFX4F7TRISPVZZ5AL" {
		t.Fatalf("secret = %q", secret)
	}
}

func TestLoadReadsDotenvConfigFile(t *testing.T) {
	setValidAuthEnv(t)
	path := filepath.Join(t.TempDir(), ".env")
	contents := "APP_ENV=test\nDATABASE_DSN=host=file-db user=tester password=secret dbname=test port=5432\nLOG_FORMAT=text\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing config file: %v", err)
	}
	t.Setenv("CONFIG_FILE", path)

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.App.Environment != "test" {
		t.Fatalf("environment = %q, want test", cfg.App.Environment)
	}
	if cfg.Database.DSN == "" {
		t.Fatal("database DSN should be loaded from config file")
	}
}

func TestAuthConfigValidateAcceptsProductionSettings(t *testing.T) {
	cfg := Config{App: AppConfig{Environment: "production"}, Auth: validAuthConfig()}

	if err := cfg.Auth.Validate(cfg.App.Environment); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestAnchorConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		config AnchorConfig
		env    string
		valid  bool
	}{
		{name: "production HTTPS", config: AnchorConfig{BaseURL: "https://api.example.com"}, env: "production", valid: true},
		{name: "local HTTP", config: AnchorConfig{BaseURL: "http://localhost:8080"}, env: "local", valid: true},
		{name: "missing URL", config: AnchorConfig{}, env: "production"},
		{name: "production HTTP", config: AnchorConfig{BaseURL: "http://api.example.com"}, env: "production"},
		{name: "query not allowed", config: AnchorConfig{BaseURL: "https://api.example.com?x=1"}, env: "production"},
		{name: "path prefix not allowed", config: AnchorConfig{BaseURL: "https://api.example.com/backend"}, env: "production"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate(tt.env)
			if tt.valid && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if !tt.valid && err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestObjectStorageConfigValidateRejectsUnsafeSettings(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*ObjectStorageConfig)
	}{
		{name: "missing endpoint", mutate: func(cfg *ObjectStorageConfig) { cfg.Endpoint = "" }},
		{name: "endpoint includes scheme", mutate: func(cfg *ObjectStorageConfig) { cfg.Endpoint = "https://minio.example.com" }},
		{name: "missing credentials", mutate: func(cfg *ObjectStorageConfig) { cfg.SecretKey = "" }},
		{name: "invalid bucket", mutate: func(cfg *ObjectStorageConfig) { cfg.Bucket = "Invalid_Bucket" }},
		{name: "insecure outside local", mutate: func(cfg *ObjectStorageConfig) { cfg.UseSSL = false }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validObjectStorageConfig()
			tt.mutate(&cfg)
			if err := cfg.Validate("production"); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestPersonaConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*PersonaConfig)
		valid  bool
		env    string
	}{
		{name: "valid production", valid: true, env: "production"},
		{name: "missing API key", mutate: func(cfg *PersonaConfig) { cfg.APIKey = "" }, env: "production"},
		{name: "missing template", mutate: func(cfg *PersonaConfig) { cfg.TemplateID = "" }, env: "production"},
		{name: "inquiry used as template", mutate: func(cfg *PersonaConfig) { cfg.TemplateID = "inq_existing" }, env: "production"},
		{name: "missing environment", mutate: func(cfg *PersonaConfig) { cfg.EnvironmentID = "" }, env: "production"},
		{name: "invalid environment id", mutate: func(cfg *PersonaConfig) { cfg.EnvironmentID = "sandbox" }, env: "production"},
		{name: "short webhook secret", mutate: func(cfg *PersonaConfig) { cfg.WebhookSecret = "short" }, env: "production"},
		{name: "insecure production URL", mutate: func(cfg *PersonaConfig) { cfg.BaseURL = "http://persona.example.com" }, env: "production"},
		{name: "non-positive timeout", mutate: func(cfg *PersonaConfig) { cfg.Timeout = 0 }, env: "production"},
		{name: "response limit too large", mutate: func(cfg *PersonaConfig) { cfg.MaxResponseBytes = 17 << 20 }, env: "production"},
		{name: "local HTTP URL", mutate: func(cfg *PersonaConfig) { cfg.BaseURL = "http://localhost:8081" }, valid: true, env: "local"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validPersonaConfig()
			if tt.mutate != nil {
				tt.mutate(&cfg)
			}
			err := cfg.Validate(tt.env)
			if tt.valid && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if !tt.valid && err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestLoadReadsPersonaEnvironmentOverrides(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("PERSONA_BASE_URL", "https://persona.example.com")
	t.Setenv("PERSONA_API_KEY", "persona-test-key")
	t.Setenv("PERSONA_INQUIRY_TEMPLATE_ID", "itmpl_override")
	t.Setenv("PERSONA_ENVIRONMENT_ID", "env_override")
	t.Setenv("PERSONA_WEBHOOK_SECRET", strings.Repeat("w", 40))
	t.Setenv("PERSONA_TIMEOUT", "7s")
	t.Setenv("PERSONA_SIGNATURE_TOLERANCE", "2m")
	t.Setenv("PERSONA_MAX_RESPONSE_BYTES", "2048")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Persona.BaseURL != "https://persona.example.com" || cfg.Persona.APIKey != "persona-test-key" ||
		cfg.Persona.TemplateID != "itmpl_override" || cfg.Persona.EnvironmentID != "env_override" ||
		cfg.Persona.WebhookSecret != strings.Repeat("w", 40) || cfg.Persona.Timeout != 7*time.Second ||
		cfg.Persona.SignatureTolerance != 2*time.Minute || cfg.Persona.MaxResponseBytes != 2048 {
		t.Fatalf("persona config = %+v", cfg.Persona)
	}
}

func TestLoadReadsMinIOEnvironmentOverrides(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "local")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("MINIO_ENDPOINT", "localhost:9000")
	t.Setenv("MINIO_USE_SSL", "false")
	t.Setenv("PROFILE_AVATAR_MAX_BYTES", "1048576")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ObjectStorage.Endpoint != "localhost:9000" || cfg.ObjectStorage.UseSSL {
		t.Fatalf("object storage endpoint/SSL = %q/%t", cfg.ObjectStorage.Endpoint, cfg.ObjectStorage.UseSSL)
	}
	if cfg.Auth.AvatarMaxBytes != 1048576 {
		t.Fatalf("avatar maximum bytes = %d", cfg.Auth.AvatarMaxBytes)
	}
}

func TestAuthConfigValidateRejectsInvalidSettings(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*AuthConfig)
	}{
		{name: "missing email link base URL", mutate: func(cfg *AuthConfig) { cfg.EmailLinkBaseURL = "" }},
		{name: "insecure email link base URL", mutate: func(cfg *AuthConfig) { cfg.EmailLinkBaseURL = "http://app.example.com" }},
		{name: "google client id without secret", mutate: func(cfg *AuthConfig) {
			cfg.Google = GoogleConfig{ClientID: "client-id", ClientSecret: "", RedirectURL: "https://api.example.com/callback"}
		}},
		{name: "google missing redirect URL", mutate: func(cfg *AuthConfig) { cfg.Google = GoogleConfig{ClientID: "client-id", ClientSecret: "client-secret"} }},
		{name: "invalid encryption key", mutate: func(cfg *AuthConfig) { cfg.TransactionEncryptionKey = "a" }},
		{name: "invalid hmac key", mutate: func(cfg *AuthConfig) { cfg.SessionHMACKey = "a" }},
		{name: "non-positive lifetime", mutate: func(cfg *AuthConfig) { cfg.SessionIdleLifetime = 0 }},
		{name: "insecure production cookie", mutate: func(cfg *AuthConfig) { cfg.CookieSecure = false }},
		{name: "domain on __Host cookie", mutate: func(cfg *AuthConfig) { cfg.CookieDomain = ".example.com" }},
		{name: "invalid cookie domain", mutate: func(cfg *AuthConfig) { cfg.CookieDomain = "https://example.com/path" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := validAuthConfig()
			tt.mutate(&cfg)
			if err := cfg.Validate("production"); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestEmailConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		config EmailConfig
		valid  bool
	}{
		{name: "console provider", config: EmailConfig{Provider: "console"}, valid: true},
		{name: "gmail provider", config: EmailConfig{Provider: "gmail", Gmail: GmailConfig{
			Username: "sender@gmail.com", AppPassword: "abcdefghijklmnop", Timeout: time.Second,
		}}, valid: true},
		{name: "unsupported provider", config: EmailConfig{Provider: "smtp"}},
		{name: "gmail missing username", config: EmailConfig{Provider: "gmail", Gmail: GmailConfig{
			AppPassword: "abcdefghijklmnop", Timeout: time.Second,
		}}},
		{name: "gmail missing app password", config: EmailConfig{Provider: "gmail", Gmail: GmailConfig{
			Username: "sender@gmail.com", Timeout: time.Second,
		}}},
		{name: "gmail missing timeout", config: EmailConfig{Provider: "gmail", Gmail: GmailConfig{
			Username: "sender@gmail.com", AppPassword: "abcdefghijklmnop",
		}}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if tt.valid && err != nil {
				t.Fatalf("Validate() error = %v", err)
			}
			if !tt.valid && err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestLoadReadsEmailEnvironmentOverrides(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("EMAIL_PROVIDER", "gmail")
	t.Setenv("GMAIL_USERNAME", "sender@gmail.com")
	t.Setenv("GMAIL_APP_PASSWORD", "abcdefghijklmnop")
	t.Setenv("GMAIL_FROM_NAME", "KailoPay")
	t.Setenv("GMAIL_SMTP_TIMEOUT", "7s")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Email.Provider != "gmail" || cfg.Email.Gmail.Username != "sender@gmail.com" ||
		cfg.Email.Gmail.FromName != "KailoPay" || cfg.Email.Gmail.Timeout != 7*time.Second {
		t.Fatalf("email config = %+v", cfg.Email)
	}
}

func TestLoadReadsAuthEnvironmentOverrides(t *testing.T) {
	setValidPersonaEnv(t)
	setValidWeek1Env(t)
	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	t.Setenv("APP_ENV", "local")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("AUTH_SUCCESS_REDIRECT_URL", "http://localhost:3000/")
	t.Setenv("AUTH_TRANSACTION_ENCRYPTION_KEY", key)
	t.Setenv("AUTH_EMAIL_ENCRYPTION_KEY", key)
	t.Setenv("AUTH_SESSION_HMAC_KEY", key)
	t.Setenv("AUTH_COOKIE_SECURE", "false")
	t.Setenv("MINIO_ENDPOINT", "localhost:9000")
	t.Setenv("MINIO_ACCESS_KEY", "access-key")
	t.Setenv("MINIO_SECRET_KEY", "secret-key")
	t.Setenv("MINIO_BUCKET", "kailopay-profile")
	t.Setenv("MINIO_USE_SSL", "false")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Auth.EmailLinkBaseURL != "http://localhost:3001" {
		t.Fatalf("email link base URL = %q, want default", cfg.Auth.EmailLinkBaseURL)
	}
	if cfg.Auth.SessionAbsoluteLifetime != 8*time.Hour {
		t.Fatalf("absolute lifetime = %v", cfg.Auth.SessionAbsoluteLifetime)
	}
	if cfg.Auth.CookieSecure {
		t.Fatal("cookie secure = true, want false for local")
	}
}

func TestLoadNormalizesAllowedOrigins(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "test")
	t.Setenv("DATABASE_DSN", "host=test-db user=tester password=secret dbname=test port=5432")
	t.Setenv("HTTP_ALLOWED_ORIGINS", " https://App.Example.com/ , https://app.example.com,https://admin.example.com ")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []string{"https://app.example.com", "https://admin.example.com"}
	if len(cfg.HTTP.AllowedOrigins) != len(want) {
		t.Fatalf("allowed origins = %#v, want %#v", cfg.HTTP.AllowedOrigins, want)
	}
	for index := range want {
		if cfg.HTTP.AllowedOrigins[index] != want[index] {
			t.Fatalf("allowed origins = %#v, want %#v", cfg.HTTP.AllowedOrigins, want)
		}
	}
}

func TestHTTPConfigValidateRejectsUnsafeAllowedOrigins(t *testing.T) {
	tests := []struct {
		name        string
		environment string
		origins     []string
	}{
		{name: "missing origin", environment: "production"},
		{name: "insecure production origin", environment: "production", origins: []string{"http://app.example.com"}},
		{name: "origin has path", environment: "production", origins: []string{"https://app.example.com/checkout"}},
		{name: "origin has query", environment: "production", origins: []string{"https://app.example.com?state=1"}},
		{name: "unsupported scheme", environment: "production", origins: []string{"ftp://app.example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := (HTTPConfig{AllowedOrigins: tt.origins}).Validate(tt.environment); err == nil {
				t.Fatal("Validate() error = nil")
			}
		})
	}
}

func TestHTTPConfigValidateAcceptsLocalHTTPOrigin(t *testing.T) {
	if err := (HTTPConfig{AllowedOrigins: []string{"http://localhost:3000"}}).Validate("local"); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestHTTPConfigValidateTrustedProxies(t *testing.T) {
	if err := (HTTPConfig{AllowedOrigins: []string{"http://localhost:3000"}, TrustedProxies: []string{"192.0.2.10", "10.0.0.0/8"}}).Validate("local"); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if err := (HTTPConfig{AllowedOrigins: []string{"http://localhost:3000"}, TrustedProxies: []string{"not-an-ip"}}).Validate("local"); err == nil {
		t.Fatal("Validate() accepted an invalid trusted proxy")
	}
}

func TestProductionRejectsUnsafeTransportAndProviders(t *testing.T) {
	for _, tt := range []struct {
		name string
		dsn  string
		want bool
	}{
		{name: "verify-full URL", dsn: "postgres://u:p@db:5432/k?sslmode=verify-full", want: true},
		{name: "verify-full keyword", dsn: "host=db user=u password=p dbname=k sslmode=verify-full", want: true},
		{name: "require is not enough", dsn: "postgres://u:p@db:5432/k?sslmode=require"},
		{name: "plaintext", dsn: "postgres://u:p@db:5432/k?sslmode=disable"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDatabaseDSN(tt.dsn, "production")
			if tt.want && err != nil {
				t.Fatalf("validateDatabaseDSN() error = %v", err)
			}
			if !tt.want && err == nil {
				t.Fatal("validateDatabaseDSN() accepted an unsafe DSN")
			}
		})
	}
	if err := validateDatabaseDSN("postgres://u:p@db:5432/k?sslmode=disable", "local"); err != nil {
		t.Fatalf("local DSN rejected: %v", err)
	}

	auth := validAuthConfig()
	auth.CookieName = "kailopay_session"
	auth.CookieDomain = ""
	auth.CookieSecure = true
	if err := auth.Validate("production"); err == nil {
		t.Fatal("production accepted a host-only cookie without __Host- prefix")
	}
	auth.CookieName = "__Host-kailopay_session"
	if err := auth.Validate("production"); err != nil {
		t.Fatalf("production rejected a __Host- cookie: %v", err)
	}
}

func TestLoadMigrationNeedsOnlyDatabaseSettings(t *testing.T) {
	t.Setenv("APP_ENV", "local")
	t.Setenv("DATABASE_DSN", "postgres://postgres:postgres@localhost:5432/kailopay?sslmode=disable&TimeZone=UTC")
	cfg, err := LoadMigration()
	if err != nil {
		t.Fatalf("LoadMigration() error = %v, want success without provider secrets", err)
	}
	if cfg.Database.DSN == "" || cfg.Database.MaxOpenConns <= 0 {
		t.Fatalf("migration database config = %+v", cfg.Database)
	}
}

func TestLoadRejectsUnsafeProductionEmailAndPayout(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_DSN", "postgres://postgres:postgres@db:5432/kailopay?sslmode=verify-full&TimeZone=UTC")
	t.Setenv("EMAIL_PROVIDER", "console")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "console email") {
		t.Fatalf("Load(console email) error = %v, want console rejection", err)
	}

	t.Setenv("EMAIL_PROVIDER", "gmail")
	t.Setenv("GMAIL_USERNAME", "ops@example.com")
	t.Setenv("GMAIL_APP_PASSWORD", "app-password")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "simulated payout") {
		t.Fatalf("Load(simulated payout) error = %v, want payout rejection", err)
	}
}

func TestProductionClawbackRequiresMultisig(t *testing.T) {
	setValidAuthEnv(t)
	t.Setenv("APP_ENV", "production")
	t.Setenv("DATABASE_DSN", "postgres://postgres:postgres@db:5432/kailopay?sslmode=verify-full&TimeZone=UTC")
	t.Setenv("EMAIL_PROVIDER", "gmail")
	t.Setenv("GMAIL_USERNAME", "ops@example.com")
	t.Setenv("GMAIL_APP_PASSWORD", "app-password")
	t.Setenv("OFFRAMP_PAYOUT_MODE", "disabled")
	t.Setenv("STELLAR_ALLOW_CLAWBACK", "true")
	t.Setenv("STELLAR_REQUIRE_MULTISIG", "false")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "multi-signature") {
		t.Fatalf("Load() error = %v, want multisig requirement", err)
	}
	t.Setenv("STELLAR_REQUIRE_MULTISIG", "true")
	if _, err := Load(); err != nil {
		t.Fatalf("Load(multisig enabled) error = %v", err)
	}
}
