// Package app wires configuration, storage and HTTP handlers into a running
// Faultbox instance. Both the binary and the feature tests start it here.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"strings"
	"sync"

	"github.com/sylvesteragyiri/faultbox/internal/api"
	"github.com/sylvesteragyiri/faultbox/internal/auth"
	"github.com/sylvesteragyiri/faultbox/internal/config"
	"github.com/sylvesteragyiri/faultbox/internal/dashboard"
	"github.com/sylvesteragyiri/faultbox/internal/ingest"
	"github.com/sylvesteragyiri/faultbox/internal/notify"
	"github.com/sylvesteragyiri/faultbox/internal/pgmon"
	"github.com/sylvesteragyiri/faultbox/internal/redismon"
	"github.com/sylvesteragyiri/faultbox/internal/retention"
	"github.com/sylvesteragyiri/faultbox/internal/server"
	"github.com/sylvesteragyiri/faultbox/internal/store"
	"github.com/sylvesteragyiri/faultbox/internal/tsmon"
)

// App is a configured Faultbox instance.
type App struct {
	cfg         config.Config
	logger      *slog.Logger
	store       *store.Store
	queue       *ingest.Queue
	metrics     *ingest.Metrics
	processor   *ingest.Processor
	notifier    *notify.Notifier
	redis       *redismon.Collector
	redisCancel context.CancelFunc
	redisDone   chan struct{}

	postgres    *pgmon.Collector
	typesense   *tsmon.Collector
	stopServers func() // both collectors
	sweeper     *retention.Sweeper
	sweepCancel context.CancelFunc
	sweepDone   chan struct{}
	handler     http.Handler
	closed      bool
}

// New opens the database, applies migrations, creates the bootstrap admin
// if configured, and builds the HTTP handler.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger, version string) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	keys, err := auth.DeriveKeys(cfg.Secret)
	if err != nil {
		return nil, fmt.Errorf("derive keys: %w", err)
	}
	st, err := store.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return nil, err
	}
	if applied := st.Migrated(); len(applied) > 0 {
		logger.Info("database migrated", "applied", applied)
	} else {
		logger.Info("database schema up to date, nothing to migrate")
	}

	a := &App{cfg: cfg, logger: logger, store: st, metrics: &ingest.Metrics{}}
	a.sweeper = retention.New(st, logger, cfg.ShortRetentionHours, cfg.RetentionDays)
	a.queue = ingest.NewQueue(cfg.QueueSize, cfg.QueueMaxBytes)
	a.notifier = notify.New(notify.Options{
		Store: st, Logger: logger, Key: keys.Encryption, PublicURL: cfg.PublicURL, Version: version,
	})
	// The processor only hands stored results to the notifier, which never
	// blocks, so alerts can't slow down ingestion (PRD §4.7).
	a.processor = ingest.NewProcessor(a.queue, st, a.metrics, logger, ingest.ProcessorOptions{OnResults: a.notifier.Handle})
	if err := a.bootstrapAdmin(ctx); err != nil {
		_ = st.Close()
		return nil, err
	}

	dash, err := dashboard.New(dashboard.Options{
		Store:               st,
		Logger:              logger,
		CSRFKey:             keys.CSRF,
		SessionTTL:          cfg.SessionTTL,
		DeviceKey:           keys.Device,
		BcryptCost:          cfg.BcryptCost,
		TrustProxy:          cfg.TrustProxy,
		ClientIPHeader:      cfg.ClientIPHeader,
		Version:             version,
		RetentionDays:       cfg.RetentionDays,
		ShortRetentionHours: cfg.ShortRetentionHours,
		PublicURL:           cfg.PublicURL,
		TurnstileSiteKey:    cfg.TurnstileSiteKey,
		TurnstileSecretKey:  cfg.TurnstileSecretKey,
		Metrics:             func() ingest.Snapshot { return a.metrics.Snapshot(a.queue) },
		EncryptionKey:       keys.Encryption,
		Notifier:            a.notifier,
	})
	if err != nil {
		_ = st.Close()
		return nil, err
	}

	a.handler = server.New(server.Options{
		Logger: logger,
		API: api.New(st, logger, api.IngestOptions{
			Queue:            a.queue,
			Metrics:          a.metrics,
			Limiter:          ingest.NewRateLimiter(cfg.RateLimit, cfg.RateBurst),
			TelemetryLimiter: ingest.NewRateLimiter(cfg.RateLimit, cfg.RateBurst),
			MaxBody:          cfg.MaxEventBytes,
			OnResults:        a.notifier.Handle,
		}),
		Dashboard: dash,
		Ready: []server.ReadyCheck{
			{Name: "database", Check: st.Ping},
			{Name: "queue", Check: func(context.Context) error {
				if !a.queue.Accepting() {
					return errors.New("ingestion queue is full or closed")
				}
				return nil
			}},
		},
	})
	if err := a.notifier.Start(); err != nil {
		_ = st.Close()
		return nil, err
	}
	a.processor.Start()
	a.redis = redismon.New(st, keys.Encryption, logger)
	a.redis.SetAlertSender(a.notifier)
	redisCtx, redisCancel := context.WithCancel(context.Background())
	a.redisCancel, a.redisDone = redisCancel, make(chan struct{})
	go func() {
		defer close(a.redisDone)
		a.redis.Run(redisCtx)
	}()
	a.postgres = pgmon.New(st, keys.Encryption, a.notifier, logger)
	a.typesense = tsmon.New(st, keys.Encryption, a.notifier, logger)
	serversCtx, serversCancel := context.WithCancel(context.Background())
	var servers sync.WaitGroup
	servers.Go(func() { a.postgres.Run(serversCtx) })
	servers.Go(func() { a.typesense.Run(serversCtx) })
	a.stopServers = func() { serversCancel(); servers.Wait() }
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	a.sweepCancel, a.sweepDone = sweepCancel, make(chan struct{})
	go func() {
		defer close(a.sweepDone)
		a.sweeper.Run(sweepCtx)
	}()
	return a, nil
}

// Handler returns the root HTTP handler.
func (a *App) Handler() http.Handler { return a.handler }

// Store exposes the database, for the CLI and tests.
func (a *App) Store() *store.Store { return a.store }

// Metrics returns the current ingestion counters.
func (a *App) Metrics() ingest.Snapshot { return a.metrics.Snapshot(a.queue) }

// Flush waits until every event accepted so far has been written. Tests use it.
func (a *App) Flush(ctx context.Context) error { return a.processor.Flush(ctx) }

// FlushNotifications waits until alerts for every stored event have been
// raised and every due delivery attempted. Tests use it.
func (a *App) FlushNotifications(ctx context.Context) error {
	if err := a.processor.Flush(ctx); err != nil {
		return err
	}
	return a.notifier.Flush(ctx)
}

// Sweep runs the retention sweep now. Tests use it.
func (a *App) Sweep(ctx context.Context) (map[string]int64, error) { return a.sweeper.Sweep(ctx) }

// WaitServerChecks waits until the checks of Redis, PostgreSQL and Typesense
// servers made at startup are done. Tests use it, so those can't overwrite the results they
// record.
func (a *App) WaitServerChecks(ctx context.Context) error {
	return errors.Join(a.redis.WaitFirstPoll(ctx), a.postgres.WaitFirstPoll(ctx), a.typesense.WaitFirstPoll(ctx))
}

// CheckPostgres checks the PostgreSQL servers now. Tests use it.
func (a *App) CheckPostgres(ctx context.Context) error { return a.postgres.Poll(ctx) }

// CheckTypesense checks the Typesense servers now. Tests use it.
func (a *App) CheckTypesense(ctx context.Context) error { return a.typesense.Poll(ctx) }

// NotifyStats returns the notifier's counters.
func (a *App) NotifyStats() notify.Snapshot { return a.notifier.Stats() }

// Shutdown stops accepting events, drains the queue within ctx's deadline
// and closes the database. Call it after the HTTP server has stopped.
func (a *App) Shutdown(ctx context.Context) error {
	if a.closed {
		return nil
	}
	a.closed = true
	drainErr := a.processor.Shutdown(ctx)
	var redisErr error
	if a.redisCancel != nil {
		a.redisCancel()
		select {
		case <-a.redisDone:
		case <-ctx.Done():
			// Cancellation closes any active Redis socket. Wait for the collector
			// to leave its database operation before closing the store.
			<-a.redisDone
			redisErr = ctx.Err()
		}
	}
	if a.stopServers != nil {
		// Ends their checks within moments and waits for them to leave the
		// database.
		a.stopServers()
	}
	if a.sweepCancel != nil {
		// A sweep stops between batches; wait for it to leave the database.
		a.sweepCancel()
		<-a.sweepDone
	}
	// After the processor: alerts for the last stored events are recorded
	// first. Anything not yet delivered stays pending for the next start.
	notifyErr := a.notifier.Shutdown(ctx)
	return errors.Join(drainErr, redisErr, notifyErr, a.store.Close())
}

// Close is Shutdown with the configured drain timeout.
func (a *App) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), a.cfg.ShutdownTimeout)
	defer cancel()
	return a.Shutdown(ctx)
}

// bootstrapAdmin creates the first dashboard user from FAULTBOX_ADMIN_EMAIL
// and FAULTBOX_ADMIN_PASSWORD, but only while no users exist (D9). Later
// changes to those variables are ignored, so they can't reset a password.
func (a *App) bootstrapAdmin(ctx context.Context) error {
	n, err := a.store.CountUsers(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if a.cfg.AdminEmail == "" {
		a.logger.Warn("no dashboard users exist; set FAULTBOX_ADMIN_EMAIL and FAULTBOX_ADMIN_PASSWORD or run 'faultbox user create'")
		return nil
	}
	if _, err := CreateUser(ctx, a.store, a.cfg.AdminEmail, a.cfg.AdminPassword, store.RoleAdmin, a.cfg.BcryptCost); err != nil {
		return fmt.Errorf("create bootstrap admin: %w", err)
	}
	a.logger.Info("created bootstrap admin user", "email", a.cfg.AdminEmail)
	return nil
}

// ErrUserExists is returned when the email is already registered.
var ErrUserExists = errors.New("a user with that email already exists")

// CreateUser validates and adds a dashboard user.
func CreateUser(ctx context.Context, st *store.Store, email, password, role string, cost int) (store.User, error) {
	email = strings.TrimSpace(email)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return store.User{}, fmt.Errorf("%q is not a valid email address", email)
	}
	hash, err := auth.HashNewPassword(password, cost)
	if err != nil {
		return store.User{}, err
	}
	u, err := st.CreateUser(ctx, email, hash, role)
	if errors.Is(err, store.ErrConflict) {
		return store.User{}, ErrUserExists
	}
	return u, err
}
