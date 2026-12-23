// Package config loads Faultbox settings from FAULTBOX_* environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MinSecretLength is the minimum length of FAULTBOX_SECRET in bytes (D17).
const MinSecretLength = 32

// MinPasswordLength applies to dashboard user passwords.
const MinPasswordLength = 12

var headerNameRe = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// Config is the fully validated runtime configuration.
type Config struct {
	Port         string
	DatabasePath string
	Secret       []byte
	LogLevel     slog.Level

	// TrustProxy makes the server honour X-Forwarded-For and
	// X-Forwarded-Proto. Enable it only behind a reverse proxy you control.
	TrustProxy bool

	// ClientIPHeader names the header holding the client's address, such as
	// CF-Connecting-IP, for installs behind more than one proxy. Empty uses
	// the last X-Forwarded-For address. It needs TrustProxy.
	ClientIPHeader string

	// RetentionDays is how long issues' events and history are kept, and
	// ShortRetentionHours how long short-lived detail such as successful
	// job runs is kept. Both are starting values: the Settings page can
	// override them (store.Retention).
	RetentionDays       int
	ShortRetentionHours int
	SessionTTL          time.Duration

	// AdminEmail and AdminPassword create the first dashboard user on
	// startup when no users exist yet (D9).
	AdminEmail    string
	AdminPassword string

	// PublicURL is the external base URL (e.g. https://errors.example.com),
	// shown to users as the DSN for their Laravel apps. Optional.
	PublicURL string

	// Turnstile protects dashboard login when both keys are configured.
	TurnstileSiteKey   string
	TurnstileSecretKey string

	// Ingestion limits (D14).
	QueueSize     int   // events
	QueueMaxBytes int64 // estimated bytes across queued events
	RateLimit     int   // events per second per project
	RateBurst     int
	MaxEventBytes int64 // request body after decompression

	// BcryptCost is not read from the environment. Tests lower it.
	BcryptCost int

	ShutdownTimeout time.Duration
}

// Load reads configuration using getenv (normally os.Getenv).
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Port:                or(getenv("FAULTBOX_PORT"), "8080"),
		DatabasePath:        or(getenv("FAULTBOX_DATABASE_PATH"), "faultbox.db"),
		Secret:              []byte(getenv("FAULTBOX_SECRET")),
		AdminEmail:          strings.TrimSpace(getenv("FAULTBOX_ADMIN_EMAIL")),
		AdminPassword:       getenv("FAULTBOX_ADMIN_PASSWORD"),
		PublicURL:           strings.TrimSuffix(strings.TrimSpace(getenv("FAULTBOX_PUBLIC_URL")), "/"),
		ClientIPHeader:      strings.TrimSpace(getenv("FAULTBOX_CLIENT_IP_HEADER")),
		TurnstileSiteKey:    strings.TrimSpace(getenv("FAULTBOX_TURNSTILE_SITE_KEY")),
		TurnstileSecretKey:  strings.TrimSpace(getenv("FAULTBOX_TURNSTILE_SECRET_KEY")),
		RetentionDays:       30,
		ShortRetentionHours: 48,
		SessionTTL:          7 * 24 * time.Hour,
		BcryptCost:          12,
		ShutdownTimeout:     10 * time.Second,
		QueueSize:           1000,
		QueueMaxBytes:       32 << 20,
		RateLimit:           50,
		RateBurst:           200,
		MaxEventBytes:       256 << 10,
	}

	var errs []error

	if v := getenv("FAULTBOX_LOG_LEVEL"); v != "" {
		if err := cfg.LogLevel.UnmarshalText([]byte(v)); err != nil {
			errs = append(errs, fmt.Errorf("FAULTBOX_LOG_LEVEL: %w", err))
		}
	}
	if v := getenv("FAULTBOX_TRUST_PROXY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("FAULTBOX_TRUST_PROXY: %q is not a boolean", v))
		}
		cfg.TrustProxy = b
	}
	if v := getenv("FAULTBOX_RETENTION_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("FAULTBOX_RETENTION_DAYS: %q must be a whole number of days, at least 1", v))
		}
		cfg.RetentionDays = n
	}
	intVar := func(name string, minimum, maximum int, dst *int) {
		v := getenv(name)
		if v == "" {
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < minimum || n > maximum {
			errs = append(errs, fmt.Errorf("%s: %q must be a whole number from %d to %d", name, v, minimum, maximum))
			return
		}
		*dst = n
	}
	intVar("FAULTBOX_SHORT_RETENTION_HOURS", 1, 168, &cfg.ShortRetentionHours)
	intVar("FAULTBOX_QUEUE_SIZE", 1, 1_000_000, &cfg.QueueSize)
	intVar("FAULTBOX_RATE_LIMIT", 1, 1_000_000, &cfg.RateLimit)
	intVar("FAULTBOX_RATE_BURST", 1, 1_000_000, &cfg.RateBurst)
	queueMB, eventKB := int(cfg.QueueMaxBytes>>20), int(cfg.MaxEventBytes>>10)
	intVar("FAULTBOX_QUEUE_MAX_MB", 1, 4096, &queueMB)
	intVar("FAULTBOX_MAX_EVENT_KB", 16, 10240, &eventKB)
	cfg.QueueMaxBytes, cfg.MaxEventBytes = int64(queueMB)<<20, int64(eventKB)<<10

	if v := getenv("FAULTBOX_SHUTDOWN_TIMEOUT"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			errs = append(errs, fmt.Errorf("FAULTBOX_SHUTDOWN_TIMEOUT: %q must be a positive duration such as 10s", v))
		}
		cfg.ShutdownTimeout = d
	}

	if err := cfg.Validate(); err != nil {
		errs = append(errs, err)
	}
	return cfg, errors.Join(errs...)
}

// Validate checks invariants that hold however the Config was built.
func (c Config) Validate() error {
	var errs []error
	if len(c.Secret) < MinSecretLength {
		errs = append(errs, fmt.Errorf("FAULTBOX_SECRET must be set and at least %d bytes (generate one with: openssl rand -base64 48)", MinSecretLength))
	}
	if p, err := strconv.Atoi(c.Port); err != nil || p < 1 || p > 65535 {
		errs = append(errs, fmt.Errorf("FAULTBOX_PORT: %q is not a valid port", c.Port))
	}
	if c.QueueSize < 1 || c.QueueMaxBytes < 1 || c.RateLimit < 1 || c.RateBurst < 1 || c.MaxEventBytes < 1 {
		errs = append(errs, errors.New("queue size, queue bytes, rate limit, rate burst and max event size must all be positive"))
	}
	if c.RetentionDays > 0 && c.ShortRetentionHours > c.RetentionDays*24 {
		errs = append(errs, fmt.Errorf("FAULTBOX_SHORT_RETENTION_HOURS (%d) must not be longer than FAULTBOX_RETENTION_DAYS (%d days)", c.ShortRetentionHours, c.RetentionDays))
	}
	if c.DatabasePath == "" {
		errs = append(errs, errors.New("FAULTBOX_DATABASE_PATH must not be empty"))
	}
	if c.PublicURL != "" {
		if u, err := url.Parse(c.PublicURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("FAULTBOX_PUBLIC_URL: %q must be an absolute http(s) URL", c.PublicURL))
		}
	}
	if c.ClientIPHeader != "" {
		if !headerNameRe.MatchString(c.ClientIPHeader) {
			errs = append(errs, fmt.Errorf("FAULTBOX_CLIENT_IP_HEADER: %q is not a valid header name", c.ClientIPHeader))
		}
		if !c.TrustProxy {
			errs = append(errs, errors.New("FAULTBOX_CLIENT_IP_HEADER needs FAULTBOX_TRUST_PROXY=true"))
		}
	}
	if (c.TurnstileSiteKey == "") != (c.TurnstileSecretKey == "") {
		errs = append(errs, errors.New("set both FAULTBOX_TURNSTILE_SITE_KEY and FAULTBOX_TURNSTILE_SECRET_KEY, or neither"))
	}
	if (c.AdminEmail == "") != (c.AdminPassword == "") {
		errs = append(errs, errors.New("set both FAULTBOX_ADMIN_EMAIL and FAULTBOX_ADMIN_PASSWORD, or neither"))
	}
	if c.AdminEmail != "" {
		if _, err := mail.ParseAddress(c.AdminEmail); err != nil {
			errs = append(errs, fmt.Errorf("FAULTBOX_ADMIN_EMAIL: %q is not a valid email address", c.AdminEmail))
		}
		if len(c.AdminPassword) < MinPasswordLength {
			errs = append(errs, fmt.Errorf("FAULTBOX_ADMIN_PASSWORD must be at least %d characters", MinPasswordLength))
		}
	}
	return errors.Join(errs...)
}

func or(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
