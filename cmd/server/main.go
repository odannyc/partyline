// Command server is the composition root (the onion architecture's outer shell)
// for the Party Line backend. This is the ONE place where every concrete
// dependency is constructed and injected inward: config is loaded here, the
// store is selected and built here, the LiveKit adapter is built here, the
// services are assembled over those, and the HTTP server is handed the
// services. No inner package constructs its own dependencies.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/odannyc/partyline/config"
	"github.com/odannyc/partyline/partyline/models"
	"github.com/odannyc/partyline/partyline/services"
	"github.com/odannyc/partyline/partyline/store"
	"github.com/odannyc/partyline/partyline/store/postgres"
	"github.com/odannyc/partyline/server"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("party-line: %v", err)
	}
}

func run() error {
	// 1. Load configuration from the environment (only place that reads env).
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log.Printf("party-line starting: store=%s addr=%s seed_demo=%v cookie_secure=%v ws_private_lan=%v ws_origins=%v web_dir=%q",
		cfg.Store, cfg.HTTPAddr, cfg.SeedDemo, cfg.CookieSecure, cfg.WSAllowPrivateLAN, cfg.AllowedWSOrigins, cfg.WebDir)
	// A configured web dir must hold a built frontend; fail fast on a
	// misconfiguration instead of serving 404s for every page.
	if cfg.WebDir != "" {
		if _, err := os.Stat(filepath.Join(cfg.WebDir, "index.html")); err != nil {
			return fmt.Errorf("PARTYLINE_WEB_DIR %q has no index.html: %w", cfg.WebDir, err)
		}
	}

	// 2. Bring the database schema to the latest version using the migrations
	//    embedded in the binary. Running this here — before the store is built
	//    and before serving — is what makes a single `docker compose up` on a
	//    fresh checkout boot a fully working system: no external `migrate` CLI
	//    step is required. It is idempotent (a no-op when already current), so
	//    the Makefile's post-compose migrate step and `make run` both stay
	//    harmless. Only the Postgres driver has a schema to migrate; the SQLite
	//    scaffold store carries no migrations yet.
	if cfg.Store == config.DriverPostgres {
		if err := applyMigrations(cfg.DatabaseURL); err != nil {
			return err
		}
	}

	// 3. Construct the persistence layer. The store boundary is an interface,
	//    so the driver is swappable via config. The Postgres driver uses the
	//    sqlc/pgx-backed store; the SQLite driver still uses the scaffold store
	//    until its backing lands in a later task.
	db, cleanup, err := buildStore(cfg)
	if err != nil {
		return err
	}
	defer cleanup()

	// 4. Seed the fixed demo homes so the full flow is demonstrable immediately
	//    after `docker compose up` (Req 16.6). Seeding is idempotent and gated
	//    behind cfg.SeedDemo (off by default; local compose turns it on); it
	//    uses the concrete Postgres pool via a bootstrap-only seeder that
	//    bypasses the store interfaces to pin deterministic demo home numbers.
	if cfg.SeedDemo {
		if pg, ok := db.(*postgres.Store); ok {
			seedCtx, cancelSeed := context.WithTimeout(context.Background(), 15*time.Second)
			if err := seedDemoHomes(seedCtx, &pgSeeder{pool: pg.Pool()}); err != nil {
				cancelSeed()
				return err
			}
			cancelSeed()
		}
	}

	// 5. Construct infrastructure adapters (LiveKit, storage volume). The
	//    LiveKit adapter is the room/token controller; storage is the disk
	//    under PARTYLINE_STORAGE_DIR holding greeting and message audio.
	livekit := newLiveKitAdapter(cfg.LiveKitURL, cfg.LiveKitAPIKey, cfg.LiveKitAPISecret)
	storage := newDiskStorage(cfg.StorageDir)

	// 6. Assemble the services over the injected store + adapters.
	home := services.NewHomeService(db, db, db)
	// AuthService owns the authenticated Home Session that survives a browser
	// reload: on a successful login the server asks it to issue an opaque
	// session token (persisting only the hash) and resolves/revokes it on later
	// requests. It is constructed here and injected into the HTTP layer; the
	// login cookie, middleware, and whoami/logout endpoints that call it land
	// in tasks 9.2/9.3.
	auth := services.NewAuthService(db)
	// PresenceService needs its broadcaster wired after the hub exists; the hub
	// is constructed inside server.New, which binds itself back as the
	// broadcaster. The disconnect-is-a-hangup hook is late-bound below, once
	// the call service (which depends on presence) exists.
	presence := newPresenceService(db, cfg)
	// The answering machine: on ring-out it mints a voicemail token, and the
	// caller's browser records the message and uploads it with that token
	// (PR-F6). Greetings and messages live on the storage volume
	// (PARTYLINE_STORAGE_DIR). Its message-waiting broadcaster is the
	// WebSocket hub, wired back in by server.New once the hub exists.
	machine := services.NewMachineService(db, db, storage)
	// The call service rings the present members of a dialed home, so it needs
	// the presence lookup; its RING / CALL_STATE / ON_THE_LINE broadcaster is
	// the WebSocket hub, wired back in by server.New once the hub exists. It
	// routes an unanswered ring to the answering machine after the configured
	// ring timeout.
	call := services.NewCallService(db, db, livekit,
		services.WithPresenceLookup(presence),
		services.WithMachineRouter(machine),
		services.WithRingTimeout(cfg.RingTimeout),
	)

	// Wire disconnect-is-a-hangup (PR-E6), then start the presence reaper.
	// When a member's session ends (socket closed, or reaped after missing
	// heartbeats), the call service hangs that member up if they were on the
	// line. The hook is set before the reaper starts and before any connection
	// is served. The teardown runs on a context detached from the caller's
	// cancellation so a shutdown-cancelled reaper context cannot cut a hangup
	// short halfway through. The reaper periodically drops timed-out sessions
	// and rebroadcasts "who's home" for the affected homes; it runs for the
	// life of the process and stops when the root context is cancelled.
	reaperCtx, stopReaper := context.WithCancel(context.Background())
	defer stopReaper()
	if runner, ok := presence.(services.PresenceRunner); ok {
		runner.SetHangupHook(func(ctx context.Context, home models.HomeNumber, member models.MemberID) {
			if err := call.MemberDisconnected(context.WithoutCancel(ctx), home, member); err != nil {
				log.Printf("presence: disconnect hangup (home %d, member %s): %v", home, member, err)
			}
		})
		go runner.Run(reaperCtx)
	}
	// Call liveness sweep (PR-E7): on the same lifetime as the reaper, every
	// DefaultCallSweepInterval (the reaper interval) end any call whose
	// participants no longer have a live presence session (a laptop that died,
	// or lines left non-Idle by a backend restart).
	if sweeper, ok := call.(services.CallSweeper); ok {
		go sweeper.RunSweeper(reaperCtx, services.DefaultCallSweepInterval, func(err error) {
			log.Printf("call: liveness sweep: %v", err)
		})
	}

	// 7. Hand the services to the HTTP layer and serve.
	srv := server.New(server.Deps{
		Home:              home,
		Presence:          presence,
		Call:              call,
		Machine:           machine,
		Auth:              auth,
		AllowedWSOrigins:  cfg.AllowedWSOrigins,
		WSAllowPrivateLAN: cfg.WSAllowPrivateLAN,
		CookieSecure:      cfg.CookieSecure,
		LiveKitPublicURL:  cfg.LiveKitPublicURL,
		WebDir:            cfg.WebDir,
		ClientIPHeader:    cfg.ClientIPHeader,
	})

	httpServer := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	return serveWithGracefulShutdown(httpServer)
}

// newPresenceService builds the presence service with its configured timeout
// (PARTYLINE_PRESENCE_TIMEOUT): how long after its last heartbeat a session
// still counts as present.
func newPresenceService(sessions services.PresenceStore, cfg config.Config) services.PresenceService {
	return services.NewPresenceService(sessions, services.WithPresenceTimeout(cfg.PresenceTimeout))
}

// buildStore selects and constructs the persistence implementation based on the
// configured driver. The Postgres driver returns the sqlc/pgx-backed store; the
// SQLite driver returns the scaffold store until its real backing lands in a
// later task. It also returns a cleanup func (pool close / no-op) the caller
// defers.
func buildStore(cfg config.Config) (store.Store, func(), error) {
	switch cfg.Store {
	case config.DriverPostgres:
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		pg, err := postgres.New(ctx, cfg.DatabaseURL)
		if err != nil {
			return nil, func() {}, err
		}
		return pg, pg.Close, nil
	case config.DriverSQLite:
		return newScaffoldStore(), func() {}, nil
	default:
		return nil, func() {}, errors.New("main: unsupported store driver")
	}
}

func serveWithGracefulShutdown(httpServer *http.Server) error {
	errCh := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", httpServer.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case <-stop:
		log.Print("shutdown signal received")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(ctx)
	}
}
