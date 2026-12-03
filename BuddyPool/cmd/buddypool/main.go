package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/mock"
	"github.com/nicegui/buddypool/internal/adapter/workbuddy"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/checkin"
	"github.com/nicegui/buddypool/internal/config"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/monitor"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/router"
	"github.com/nicegui/buddypool/internal/security"
	"github.com/nicegui/buddypool/internal/server"
)

var (
	flagConfig  = flag.String("config", "config.yaml", "Path to YAML configuration file")
	flagPort    = flag.Int("port", 0, "Override HTTP server port")
	flagHost    = flag.String("host", "", "Override HTTP server listen host")
	flagDataDir = flag.String("data-dir", "", "Override database and storage directory")
)

func main() {
	flag.Parse()

	log.Printf("=========================================================")
	log.Printf("🏊 BuddyPool - WorkBuddy Multi-Account Gateway %s", monitor.CurrentAppVersion)
	log.Printf("=========================================================")

	// 1. Load Configuration
	cfg, err := config.Load(*flagConfig)
	if err != nil {
		log.Fatalf("[FATAL] Failed to load configuration: %v", err)
	}

	if *flagPort > 0 {
		cfg.Server.Port = *flagPort
	}
	if *flagHost != "" {
		cfg.Server.Host = *flagHost
	}
	if *flagDataDir != "" {
		cfg.DataDir = *flagDataDir
	}

	// 2. Data directory and permission check
	if err := cfg.EnsureDataDir(); err != nil {
		log.Fatalf("[FATAL] Data directory permission check failed: %v", err)
	}

	// 3. Port conflict detection
	if err := cfg.CheckPort(); err != nil {
		log.Fatalf("[FATAL] Port conflict detected: %v", err)
	}

	// 4. Single-instance lock
	lock, err := config.AcquireLock(cfg.DataDir)
	if err != nil {
		log.Fatalf("[FATAL] Instance lock failed: %v", err)
	}
	defer lock.Release()

	// 5. Open SQLite database & run migrations
	dbPath := filepath.Join(cfg.DataDir, "buddypool.db")
	db, err := database.Open(dbPath)
	if err != nil {
		log.Fatalf("[FATAL] Failed to initialize database: %v", err)
	}
	defer db.Close()
	log.Printf("[INFO] Database initialized at %s", dbPath)

	// 6. Recover hanging/orphaned reservations from previous crashes
	led := ledger.NewLedger(db)
	orphanedCount, err := led.RecoverOrphaned()
	if err == nil && orphanedCount > 0 {
		log.Printf("[WARN] Recovered %d hanging in-flight reservations from previous shutdown", orphanedCount)
	}

	// 7. Security encryptor (DPAPI on Windows, AES-GCM fallback)
	encryptor := security.DefaultEncryptor()

	// 8. Upstream adapters
	wbAdapter := workbuddy.New(workbuddy.DefaultBaseURL)
	mockAdapter := mock.NewMockAdapter()
	adapters := map[string]adapter.Adapter{
		"workbuddy": wbAdapter,
		"mock":      mockAdapter,
	}

	// 9. Core domain managers
	accMgr := account.NewManager(db, encryptor, adapters)
	poolMgr := pool.NewManager(db, accMgr, led)
	keyMgr := apikey.NewManager(db, led)
	rtr := router.NewRouter(accMgr, poolMgr, keyMgr, led)
	scheduler := checkin.NewScheduler(db, accMgr, cfg.Timezone)
	scheduler.SetBalanceInvalidator(poolMgr.InvalidateBalanceCache)
	annMonitor := monitor.NewMonitor(db)

	// 10. Start background workers
	if cfg.Checkin.Enabled {
		scheduler.StartAutoCheckinLoop(24 * time.Hour)
		log.Printf("[INFO] Automated check-in scheduler enabled")
	}
	if cfg.Monitor.Enabled {
		interval := time.Duration(cfg.Monitor.IntervalSecs) * time.Second
		if interval <= 0 {
			interval = 5 * time.Minute
		}
		annMonitor.StartMonitorLoop(interval)
		log.Printf("[INFO] Announcements and updates monitor enabled (interval: %v)", interval)
	}
	defer scheduler.Stop()
	defer annMonitor.Stop()

	// 12. Create and start HTTP server
	srv := server.NewServer(cfg, db, accMgr, poolMgr, keyMgr, led, rtr, scheduler, annMonitor)
	httpServer := &http.Server{
		Addr:    cfg.Addr(),
		Handler: srv.Engine(),
	}

	go func() {
		log.Printf("[READY] BuddyPool listening on http://%s", cfg.Addr())
		log.Printf("[READY] Access Web Dashboard: http://%s", cfg.Addr())
		log.Printf("[READY] Gateway API endpoint: http://%s/v1/chat/completions", cfg.Addr())
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[FATAL] HTTP server terminated unexpectedly: %v", err)
		}
	}()

	// 13. Graceful shutdown on SIGINT / SIGTERM
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	<-quit

	log.Printf("[INFO] Shutting down BuddyPool...")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(ctx); err != nil {
		log.Printf("[ERROR] Server forced to shutdown: %v", err)
	}
	log.Printf("[INFO] BuddyPool stopped cleanly.")
}
