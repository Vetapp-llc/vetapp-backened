package config

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/joho/godotenv"
)

// Config holds all configuration for the application.
// Values are loaded from environment variables (or .env file in development).
type Config struct {
	Port string

	// Database
	DBHost    string
	DBPort    string
	DBUser    string
	DBPass    string
	DBName    string
	DBSSLMode string

	AttachmentScannerAddr string

	// JWT
	JWTSecret        string
	JWTRefreshSecret string
	RequireAdminMFA  bool
	AdminTOTPSecrets map[uint]string

	// AES encryption salt (legacy password compat)
	AESSalt string

	// SMS (smsoffice.ge)
	SMSApiKey string
	SMSSender string
	SMSURL    string

	// Email (Resend). Empty ResendAPIKey disables email sending —
	// SendEmailVerification falls back to its no-op stub so the
	// integration is opt-in via env.
	ResendAPIKey string
	// Sender address. Format accepted by Resend: "Name <email@domain>"
	// or just "email@domain". Until your domain is verified in Resend,
	// only `onboarding@resend.dev` works (and Resend only delivers to
	// the API-key owner's email).
	ResendFrom string
	// Public base URL the email-verification link points back to. The
	// link is `<EmailVerifyBaseURL>/api/auth/email/verify/confirm?token=...`.
	// Falls back to BaseURL when unset.
	EmailVerifyBaseURL string

	// iPay.ge — Bank of Georgia's LEGACY gateway. BOG's own docs mark
	// it deprecated ("Ipay integration is no longer available"), so it
	// is kept only to settle in-flight orders and as a fallback for
	// deployments that have no BOG credentials yet.
	IPayClientID  string
	IPaySecretKey string
	IPayURL       string

	// Bank of Georgia Payments API (api.bog.ge) — the current
	// generation of the same bank's gateway. Obtain client_id /
	// client_secret from https://businessmanager.bog.ge.
	//
	// BOGPublicKey is BOG's RSA public key in PEM form, used to verify
	// the `Callback-Signature` webhook header. Optional: when unset,
	// callbacks are treated as unverified hints and the authoritative
	// status is re-fetched from the API instead (see BOGService).
	BOGClientID  string
	BOGSecretKey string
	BOGAPIURL    string
	BOGAuthURL   string
	BOGPublicKey string

	// PaymentProvider selects the card gateway used for NEW checkouts:
	// "bog" (current) or "ipay" (legacy). Defaults to "bog" whenever
	// BOG credentials are present so a configured deployment doesn't
	// silently keep using the deprecated gateway.
	PaymentProvider string

	// Supabase Storage — holds procedure attachments (lab results,
	// scans). The bucket is private; the service-role key never leaves
	// the server and downloads are served via short-lived signed URLs.
	//
	// SupabaseURL is the project URL (https://<ref>.supabase.co).
	// SupabaseServiceKey is the service_role key from
	// Project Settings → API. It bypasses row-level security, so it
	// must never be shipped to a client.
	SupabaseURL        string
	SupabaseServiceKey string
	SupabaseBucket     string

	// Public base URL (for payment callbacks etc.)
	BaseURL string
}

// Load reads configuration from environment variables.
// In development, it first loads .env file if present.
func Load() (*Config, error) {
	// Load .env file if it exists (ignored in production)
	godotenv.Load()

	cfg := &Config{
		Port:             getEnv("PORT", "8080"),
		DBHost:           getEnv("DB_HOST", ""),
		DBPort:           getEnv("DB_PORT", "5432"),
		DBUser:           getEnv("DB_USER", ""),
		DBPass:           getEnv("DB_PASS", ""),
		DBName:           getEnv("DB_NAME", "postgres"),
		DBSSLMode:        getEnv("DB_SSLMODE", "require"),
		JWTSecret:        getEnv("JWT_SECRET", ""),
		JWTRefreshSecret: getEnv("JWT_REFRESH_SECRET", ""),
		AESSalt:          getEnv("AES_SALT", ""),
		SMSApiKey:        getEnv("SMS_API_KEY", ""),
		SMSSender:        getEnv("SMS_SENDER", "V E T A P P"),
		SMSURL:           getEnv("SMS_URL", "https://smsoffice.ge/api/v2/send"),
		// Resend defaults to the sandbox sender so an unconfigured
		// install still gets coherent error messages from Resend rather
		// than 422 "missing from".
		ResendAPIKey:       getEnv("RESEND_API_KEY", ""),
		ResendFrom:         getEnv("RESEND_FROM", "VetApp <onboarding@resend.dev>"),
		EmailVerifyBaseURL: getEnv("EMAIL_VERIFY_BASE_URL", ""),
		IPayClientID:       getEnv("IPAY_CLIENT_ID", ""),
		IPaySecretKey:      getEnv("IPAY_SECRET_KEY", ""),
		IPayURL:            ipayURL(),
		BOGClientID:        getEnv("BOG_CLIENT_ID", ""),
		BOGSecretKey:       getEnv("BOG_SECRET_KEY", ""),
		BOGAPIURL:          getEnv("BOG_API_URL", "https://api.bog.ge"),
		BOGAuthURL:         getEnv("BOG_AUTH_URL", "https://oauth2.bog.ge"),
		BOGPublicKey:       getEnv("BOG_PUBLIC_KEY", ""),
		SupabaseURL:        getEnv("SUPABASE_URL", ""),
		SupabaseServiceKey: getEnv("SUPABASE_SERVICE_KEY", ""),
		SupabaseBucket:     getEnv("SUPABASE_BUCKET", "procedure-files"),
		BaseURL:            getEnv("BASE_URL", defaultBaseURL()),
	}

	// Resolve the active card gateway. Explicit PAYMENT_PROVIDER wins;
	// otherwise prefer BOG when its credentials exist, and only fall
	// back to the deprecated iPay gateway when they don't.
	cfg.PaymentProvider = strings.ToLower(strings.TrimSpace(getEnv("PAYMENT_PROVIDER", "")))
	if cfg.PaymentProvider == "" {
		if cfg.BOGClientID != "" && cfg.BOGSecretKey != "" {
			cfg.PaymentProvider = "bog"
		} else {
			cfg.PaymentProvider = "ipay"
		}
	}

	cfg.AttachmentScannerAddr = strings.TrimSpace(os.Getenv("CLAMAV_ADDRESS"))
	if cfg.AttachmentScannerAddr == "" && os.Getenv("REQUIRE_ATTACHMENT_SCAN") == "true" {
		return nil, fmt.Errorf("CLAMAV_ADDRESS is required when attachment scanning is enforced")
	}
	cfg.RequireAdminMFA = os.Getenv("REQUIRE_ADMIN_MFA") == "true"
	if values := os.Getenv("ADMIN_TOTP_SECRETS"); values != "" {
		if err := json.Unmarshal([]byte(values), &cfg.AdminTOTPSecrets); err != nil {
			return nil, fmt.Errorf("ADMIN_TOTP_SECRETS must be a JSON object keyed by admin user ID")
		}
		for id, value := range cfg.AdminTOTPSecrets {
			key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(strings.ToUpper(value), "="))
			if id == 0 || err != nil || len(key) < 20 {
				return nil, fmt.Errorf("ADMIN_TOTP_SECRETS contains an invalid admin ID or key")
			}
		}
	}

	// Validate required fields
	if os.Getenv("DATABASE_URL") == "" && (cfg.DBHost == "" || cfg.DBUser == "" || cfg.DBPass == "") {
		return nil, fmt.Errorf("DATABASE_URL or DB_HOST/DB_USER/DB_PASS are required")
	}
	if len(strings.TrimSpace(cfg.JWTSecret)) < 32 || len(strings.TrimSpace(cfg.JWTRefreshSecret)) < 32 {
		return nil, fmt.Errorf("JWT_SECRET and JWT_REFRESH_SECRET must each contain at least 32 bytes")
	}
	if strings.TrimSpace(cfg.JWTSecret) == strings.TrimSpace(cfg.JWTRefreshSecret) {
		return nil, fmt.Errorf("JWT_SECRET and JWT_REFRESH_SECRET must be different")
	}
	if cfg.AESSalt == "" {
		return nil, fmt.Errorf("AES_SALT is required")
	}

	return cfg, nil
}

// DSN returns the PostgreSQL connection string for GORM.
func (c *Config) DSN() string {
	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {
		return dbURL
	}
	return fmt.Sprintf(
		"host=%s port=%s user=%s password=%s dbname=%s sslmode=%s",
		c.DBHost, c.DBPort, c.DBUser, c.DBPass, c.DBName, c.DBSSLMode,
	)
}

// ipayURL returns the iPay base URL.
// In dev/testflight (non-production) it defaults to the test gateway;
// in production it defaults to the real gateway.
// Can always be overridden by setting IPAY_URL explicitly.
func ipayURL() string {
	if v := os.Getenv("IPAY_URL"); v != "" {
		return v
	}
	env := os.Getenv("RAILWAY_ENVIRONMENT")
	if env == "production" || os.Getenv("ENV") == "production" {
		return "https://ipay.ge"
	}
	return "https://dev.ipay.ge"
}

// getEnv reads an env var or returns a default value.
func getEnv(key, fallback string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return fallback
}

// defaultBaseURL is the service's own public URL when BASE_URL is unset:
// Railway's public domain in production, localhost in development.
// Production ran without BASE_URL, so payment and email links pointed
// at http://localhost:8080.
func defaultBaseURL() string {
	if d := strings.TrimSpace(os.Getenv("RAILWAY_PUBLIC_DOMAIN")); d != "" {
		return "https://" + d
	}
	return "http://localhost:8080"
}
