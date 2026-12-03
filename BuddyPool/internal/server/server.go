package server

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/checkin"
	"github.com/nicegui/buddypool/internal/config"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/monitor"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/router"
	"github.com/nicegui/buddypool/internal/security"
)

//go:embed static/*
var embeddedStatic embed.FS

type Server struct {
	cfg     *config.Config
	engine  *gin.Engine
	gateway *GatewayHandler
	admin   *AdminHandler
	csrfMgr *security.CSRFManager
}

func NewServer(
	cfg *config.Config,
	db *database.DB,
	accMgr *account.Manager,
	pMgr *pool.Manager,
	kMgr *apikey.Manager,
	led *ledger.Ledger,
	rtr *router.Router,
	sch *checkin.Scheduler,
	mon *monitor.Monitor,
) *Server {
	if cfg.LogLevel != "debug" {
		gin.SetMode(gin.ReleaseMode)
	}

	engine := gin.New()
	engine.Use(gin.Recovery())

	csrfMgr := security.NewCSRFManager()
	authFlow := account.NewAuthFlowManager(accMgr)

	gateway := NewGatewayHandler(rtr, kMgr, db)
	admin := NewAdminHandler(db, accMgr, pMgr, kMgr, led, sch, mon, csrfMgr, authFlow)

	s := &Server{
		cfg:     cfg,
		engine:  engine,
		gateway: gateway,
		admin:   admin,
		csrfMgr: csrfMgr,
	}

	s.setupRoutes()
	return s
}

func (s *Server) setupRoutes() {
	// Base security middleware
	s.engine.Use(SecurityMiddleware(s.cfg.Server.Host))

	// Health check
	s.engine.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"status":  "healthy",
			"app":     "buddypool",
			"version": monitor.CurrentAppVersion,
		})
	})

	// 1. OpenAI-Compatible & Self API Gateway routes
	v1 := s.engine.Group("/v1")
	v1.Use(GatewayAuthMiddleware(s.admin.keyMgr))
	{
		v1.GET("/models", s.gateway.ListModels)
		v1.POST("/chat/completions", s.gateway.ChatCompletions)
	}

	self := s.engine.Group("/api/self")
	self.Use(GatewayAuthMiddleware(s.admin.keyMgr))
	{
		self.GET("/quota", s.gateway.GetSelfQuota)
		self.GET("/usage", s.gateway.GetSelfUsage)
	}

	// 2. Admin Management routes
	admin := s.engine.Group("/api/admin")
	admin.Use(AdminAuthMiddleware(s.cfg.AdminPasswordHash, s.csrfMgr))
	{
		admin.GET("/overview", s.admin.GetOverview)
		admin.GET("/csrf", s.admin.GetCSRFToken)

		// Accounts
		admin.GET("/accounts", s.admin.ListAccounts)
		admin.POST("/accounts/import", s.admin.ImportAccount)
		admin.DELETE("/accounts/:id", s.admin.DeleteAccount)
		admin.POST("/accounts/:id/toggle", s.admin.ToggleAccount)
		admin.POST("/accounts/:id/refresh", s.admin.RefreshAccountToken)
		admin.POST("/accounts/:id/notes", s.admin.UpdateAccountNotes)

		// Pools
		admin.GET("/pools", s.admin.ListPools)
		admin.POST("/pools", s.admin.CreatePool)
		admin.PUT("/pools/:id", s.admin.UpdatePool)
		admin.POST("/pools/:id", s.admin.UpdatePool)
		admin.PUT("/pools/:id/accounts", s.admin.SetPoolAccounts)
		admin.POST("/pools/:id/accounts", s.admin.SetPoolAccounts)
		admin.DELETE("/pools/:id", s.admin.DeletePool)

		// Keys
		admin.GET("/keys", s.admin.ListKeys)
		admin.POST("/keys", s.admin.CreateKey)
		admin.PUT("/keys/:id", s.admin.UpdateKey)
		admin.POST("/keys/:id/update", s.admin.UpdateKey)
		admin.GET("/keys/:id/usage", s.admin.GetKeyUsage)
		admin.POST("/keys/:id/quota", s.admin.AdjustKeyQuota)
		admin.DELETE("/keys/:id", s.admin.DeleteKey)
		admin.POST("/keys/:id/delete", s.admin.DeleteKey)
		admin.POST("/keys/:id/revoke", s.admin.RevokeKey)
		admin.POST("/keys/:id/rotate", s.admin.RotateKey)

		// Requests & Ledger
		admin.GET("/requests", s.admin.ListRequests)
		admin.GET("/requests/:id/attempts", s.admin.GetRequestAttempts)

		// Checkin & Schedule
		admin.GET("/checkin/history", s.admin.ListCheckinHistory)
		admin.GET("/checkin/accounts", s.admin.GetCheckinAccountsStatus)
		admin.GET("/checkin/auto-config", s.admin.GetAutoCheckinConfig)
		admin.POST("/checkin/auto-config", s.admin.SetAutoCheckinConfig)
		admin.POST("/checkin/:id/run", s.admin.TriggerCheckin)
		admin.POST("/checkin/batch", s.admin.TriggerBatchCheckin)

		// Announcements
		admin.GET("/announcements", s.admin.ListAnnouncements)
		admin.POST("/announcements/:id/read", s.admin.MarkAnnouncementRead)
		admin.POST("/announcements/check", s.admin.TriggerMonitorCheck)

		// Backup & Diagnostics
		admin.GET("/backup", s.admin.ExportBackup)
		admin.GET("/diagnostics", s.admin.ExportDiagnostics)

		// Automated Auth Flows (Local Client & Official OAuth)
		admin.POST("/auth/local-client", s.admin.ImportLocalClientAccount)
		admin.POST("/auth/qrcode/create", s.admin.CreateQRCodeAuth)
		admin.GET("/auth/qrcode/status", s.admin.GetQRCodeAuthStatus)
	}

	// Static Assets (Logo & Favicon)
	s.engine.GET("/logo.jpg", func(c *gin.Context) {
		data, err := embeddedStatic.ReadFile("static/logo.jpg")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/jpeg", data)
	})
	s.engine.GET("/favicon.ico", func(c *gin.Context) {
		data, err := embeddedStatic.ReadFile("static/logo.jpg")
		if err != nil {
			c.Status(http.StatusNotFound)
			return
		}
		c.Data(http.StatusOK, "image/jpeg", data)
	})

	// OAuth Public Callback
	s.engine.GET("/api/admin/auth/callback", s.admin.OAuthCallback)

	// 3. Embedded Web UI SPA
	subFS, err := fs.Sub(embeddedStatic, "static")
	if err == nil {
		s.engine.NoRoute(func(c *gin.Context) {
			path := c.Request.URL.Path
			if strings.HasPrefix(path, "/api") || strings.HasPrefix(path, "/v1") {
				c.JSON(http.StatusNotFound, gin.H{"error": "Endpoint not found"})
				return
			}

			// Try serving exact file
			cleanPath := strings.TrimPrefix(path, "/")
			if cleanPath != "" {
				if f, err := subFS.Open(cleanPath); err == nil {
					f.Close()
					http.FileServer(http.FS(subFS)).ServeHTTP(c.Writer, c.Request)
					return
				}
			}

			// Serve index.html
			data, err := embeddedStatic.ReadFile("static/index.html")
			if err == nil {
				c.Data(http.StatusOK, "text/html; charset=utf-8", data)
				return
			}
			c.String(http.StatusOK, "BuddyPool Dashboard")
		})
	}
}

func (s *Server) Engine() *gin.Engine {
	return s.engine
}

func (s *Server) Start() error {
	return s.engine.Run(s.cfg.Addr())
}
