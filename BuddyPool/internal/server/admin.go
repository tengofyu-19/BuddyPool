package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/checkin"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/monitor"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/security"
)

type AdminHandler struct {
	db         *database.DB
	accountMgr *account.Manager
	poolMgr    *pool.Manager
	keyMgr     *apikey.Manager
	ledger     *ledger.Ledger
	scheduler  *checkin.Scheduler
	monitor    *monitor.Monitor
	csrfMgr    *security.CSRFManager
	authFlow   *account.AuthFlowManager
}

func NewAdminHandler(
	db *database.DB,
	accMgr *account.Manager,
	pMgr *pool.Manager,
	kMgr *apikey.Manager,
	led *ledger.Ledger,
	sch *checkin.Scheduler,
	mon *monitor.Monitor,
	csrf *security.CSRFManager,
	authFlow *account.AuthFlowManager,
) *AdminHandler {
	return &AdminHandler{
		db:         db,
		accountMgr: accMgr,
		poolMgr:    pMgr,
		keyMgr:     kMgr,
		ledger:     led,
		scheduler:  sch,
		monitor:    mon,
		csrfMgr:    csrf,
		authFlow:   authFlow,
	}
}

// GetOverview returns dashboard summary metrics.
func (h *AdminHandler) GetOverview(c *gin.Context) {
	accounts, _ := h.accountMgr.ListAccounts()
	pools, _ := h.poolMgr.ListPools()
	keys, _ := h.keyMgr.ListKeys()

	var activeAccounts int
	var totalAvailableCredits float64
	for _, a := range accounts {
		if a.Status == models.AccountStatusHealthy {
			activeAccounts++
		}
		bal, err := h.poolMgr.GetAccountBalance(c.Request.Context(), &a)
		if err == nil && bal != nil {
			totalAvailableCredits += bal.RemainingCredits
		}
	}

	var activeKeys int
	for _, k := range keys {
		if k.Status == models.APIKeyStatusActive {
			activeKeys++
		}
	}

	// Compute today and week start time strings
	now := time.Now()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	weekday := int(now.Weekday())
	offset := (weekday + 6) % 7 // Monday = 0, Sunday = 6
	weekStart := todayStart.AddDate(0, 0, -offset)

	todayStr := todayStart.Format("2006-01-02 15:04:05")
	weekStartStr := weekStart.Format("2006-01-02 15:04:05")

	usageMetrics, err := h.db.GetSystemUsageMetrics(todayStr, weekStartStr)
	var totalTokens, todayTokens, weekTokens, totalCacheTokens, todayCacheTokens, totalRequests, successRequests int64
	var totalCredits, cacheHitRate float64
	if err == nil && usageMetrics != nil {
		totalTokens = usageMetrics.TotalTokens
		totalCredits = usageMetrics.TotalCredits
		todayTokens = usageMetrics.TodayTokens
		weekTokens = usageMetrics.WeekTokens
		totalCacheTokens = usageMetrics.TotalCacheTokens
		todayCacheTokens = usageMetrics.TodayCacheTokens
		cacheHitRate = usageMetrics.CacheHitRate
		totalRequests = usageMetrics.TotalRequests
		successRequests = usageMetrics.SuccessRequests
	}

	successRate := 100.0
	if totalRequests > 0 {
		successRate = float64(successRequests) / float64(totalRequests) * 100.0
	}

	c.JSON(http.StatusOK, gin.H{
		"system": gin.H{
			"status":      "running",
			"version":     monitor.CurrentAppVersion,
			"os":          runtime.GOOS,
			"arch":        runtime.GOARCH,
			"server_time": time.Now(),
		},
		"metrics": gin.H{
			"total_accounts":          len(accounts),
			"active_accounts":         activeAccounts,
			"total_pools":             len(pools),
			"total_keys":              len(keys),
			"active_keys":             activeKeys,
			"recent_requests":         totalRequests,
			"success_rate":            successRate,
			"total_tokens":            totalTokens,
			"today_tokens":            todayTokens,
			"week_tokens":             weekTokens,
			"total_cache_tokens":      totalCacheTokens,
			"today_cache_tokens":      todayCacheTokens,
			"cache_hit_rate":          cacheHitRate,
			"total_credits":           totalCredits,
			"total_available_credits": totalAvailableCredits,
		},
	})
}

// ---------------------------------------------------------------------
// Accounts
// ---------------------------------------------------------------------

func (h *AdminHandler) ListAccounts(c *gin.Context) {
	accounts, err := h.accountMgr.ListAccounts()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var res []gin.H
	for _, a := range accounts {
		domain := "www.workbuddy.cn"
		var caps map[string]interface{}
		if a.Capabilities != "" {
			_ = json.Unmarshal([]byte(a.Capabilities), &caps)
			if d, ok := caps["domain"].(string); ok && d != "" {
				domain = d
			}
		}
		versionLabel := "国内版"
		if a.Region == "intl" || a.Region == "global" || strings.Contains(domain, ".ai") || strings.Contains(domain, ".com") || strings.Contains(domain, ".ca") || strings.Contains(a.Name, "@") {
			versionLabel = "国际版"
			if a.Region != "intl" {
				a.Region = "intl"
				if caps == nil {
					caps = make(map[string]interface{})
				}
				caps["domain"] = "www.workbuddy.ai"
				capBytes, _ := json.Marshal(caps)
				a.Capabilities = string(capBytes)
				_ = h.db.UpdateAccount(&a)
			}
		}

		bal, _ := h.poolMgr.GetAccountBalance(c.Request.Context(), &a)
		activeLeases := h.poolMgr.GetAccountActiveLeases(a.ID)
		reserved, _ := h.ledger.GetAccountReservedAmount(a.ID)
		inCooldown := h.accountMgr.IsInCooldown(a.ID)

		res = append(res, gin.H{
			"id":             a.ID,
			"name":           a.Name,
			"type":           a.Type,
			"region":         a.Region,
			"domain":         domain,
			"version_label":  versionLabel,
			"status":         a.Status,
			"upstream_uid":   a.UpstreamUID,
			"group":          a.Group,
			"notes":          a.Notes,
			"active_leases":  activeLeases,
			"reserved_quota": reserved,
			"in_cooldown":    inCooldown,
			"balance":        bal,
			"created_at":     a.CreatedAt,
			"updated_at":     a.UpdatedAt,
		})
	}

	c.JSON(http.StatusOK, res)
}

func (h *AdminHandler) ImportAccount(c *gin.Context) {
	var payload account.ImportPayload
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	acc, err := h.accountMgr.ImportAccount(&payload)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, acc)
}

func (h *AdminHandler) DeleteAccount(c *gin.Context) {
	id := c.Param("id")
	if err := h.accountMgr.DeleteAccount(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Account deleted successfully"})
}

func (h *AdminHandler) ToggleAccount(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Disable bool `json:"disable"`
	}
	_ = c.ShouldBindJSON(&req)

	if err := h.accountMgr.ToggleAccountStatus(id, req.Disable); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Account status updated"})
}

func (h *AdminHandler) RefreshAccountToken(c *gin.Context) {
	id := c.Param("id")
	acc, err := h.accountMgr.RefreshTokenSerialized(c.Request.Context(), id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, acc)
}

func (h *AdminHandler) UpdateAccountNotes(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Notes string `json:"notes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.accountMgr.UpdateAccountNotes(id, req.Notes); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "Account notes updated successfully",
		"notes":   req.Notes,
	})
}

// ---------------------------------------------------------------------
// Pools
// ---------------------------------------------------------------------

func (h *AdminHandler) ListPools(c *gin.Context) {
	pools, err := h.poolMgr.ListPools()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var res []gin.H
	for _, p := range pools {
		overview, _ := h.poolMgr.GetPoolOverview(c.Request.Context(), p.ID)
		poolAccs, _ := h.poolMgr.GetPoolAccounts(p.ID)
		res = append(res, gin.H{
			"pool":     p,
			"overview": overview,
			"accounts": poolAccs,
		})
	}

	c.JSON(http.StatusOK, res)
}

func (h *AdminHandler) CreatePool(c *gin.Context) {
	var req struct {
		Name     string              `json:"name"`
		Strategy models.PoolStrategy `json:"strategy"`
		Settings map[string]interface{} `json:"settings"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	p, err := h.poolMgr.CreatePool(req.Name, req.Strategy, req.Settings)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h *AdminHandler) UpdatePool(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Name     string                 `json:"name"`
		Strategy models.PoolStrategy    `json:"strategy"`
		Settings map[string]interface{} `json:"settings"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	p, err := h.poolMgr.GetPool(id)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Pool not found"})
		return
	}

	if req.Name != "" {
		p.Name = req.Name
	}
	if req.Strategy != "" {
		p.Strategy = req.Strategy
	}
	if req.Settings != nil {
		b, _ := json.Marshal(req.Settings)
		p.Settings = string(b)
	}

	if err := h.poolMgr.UpdatePool(p); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, p)
}

func (h *AdminHandler) SetPoolAccounts(c *gin.Context) {
	poolID := c.Param("id")
	var req struct {
		Accounts []models.PoolAccount `json:"accounts"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.poolMgr.SetPoolAccounts(poolID, req.Accounts); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Pool accounts updated"})
}

func (h *AdminHandler) DeletePool(c *gin.Context) {
	id := c.Param("id")
	if err := h.poolMgr.DeletePool(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Pool deleted"})
}

// ---------------------------------------------------------------------
// Keys
// ---------------------------------------------------------------------

func (h *AdminHandler) ListKeys(c *gin.Context) {
	keys, err := h.keyMgr.ListKeys()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, keys)
}

func (h *AdminHandler) CreateKey(c *gin.Context) {
	var p apikey.CreateKeyParams
	if err := c.ShouldBindJSON(&p); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	res, err := h.keyMgr.CreateKey(&p)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, res)
}

func (h *AdminHandler) RevokeKey(c *gin.Context) {
	id := c.Param("id")
	if err := h.keyMgr.RevokeKey(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Key revoked"})
}

func (h *AdminHandler) DeleteKey(c *gin.Context) {
	id := c.Param("id")
	if err := h.keyMgr.DeleteKey(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "API key permanently deleted"})
}

func (h *AdminHandler) UpdateKey(c *gin.Context) {
	id := c.Param("id")
	var p apikey.UpdateKeyParams
	if err := c.ShouldBindJSON(&p); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updated, err := h.keyMgr.UpdateKey(id, &p)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, updated)
}

func (h *AdminHandler) RotateKey(c *gin.Context) {
	id := c.Param("id")
	newRawKey, err := h.keyMgr.RotateKey(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"new_key": newRawKey})
}

func (h *AdminHandler) GetKeyUsage(c *gin.Context) {
	id := c.Param("id")
	details, err := h.keyMgr.GetKeyUsageDetails(id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, details)
}

func (h *AdminHandler) AdjustKeyQuota(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Action string  `json:"action"` // "add" or "refresh" / "reset"
		Amount float64 `json:"amount"` // amount to add or target remaining
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var updated *models.APIKey
	var err error
	switch req.Action {
	case "add":
		updated, err = h.keyMgr.AddKeyBudget(id, req.Amount)
	case "refresh", "reset":
		updated, err = h.keyMgr.ResetKeyBudget(id, req.Amount)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid action. Use 'add' or 'refresh'"})
		return
	}

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	details, _ := h.keyMgr.GetKeyUsageDetails(id)
	c.JSON(http.StatusOK, gin.H{
		"message": "Key quota updated successfully",
		"key":     updated,
		"details": details,
	})
}

// ---------------------------------------------------------------------
// Ledger & Requests
// ---------------------------------------------------------------------

func (h *AdminHandler) ListRequests(c *gin.Context) {
	requests, err := h.ledger.ListRequests(100, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, requests)
}

func (h *AdminHandler) GetRequestAttempts(c *gin.Context) {
	reqID := c.Param("id")
	attempts, err := h.ledger.GetRequestAttempts(reqID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, attempts)
}

// ---------------------------------------------------------------------
// Checkin & Schedule
// ---------------------------------------------------------------------

func (h *AdminHandler) ListCheckinHistory(c *gin.Context) {
	records, err := h.scheduler.ListCheckinHistory(100)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, records)
}

func (h *AdminHandler) TriggerCheckin(c *gin.Context) {
	accountID := c.Param("id")
	outcome, err := h.scheduler.ExecuteCheckin(c.Request.Context(), accountID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.poolMgr.InvalidateBalanceCache(accountID)
	if acc, err := h.accountMgr.GetAccount(accountID); err == nil && acc != nil {
		go func() {
			_, _ = h.poolMgr.GetAccountBalance(context.Background(), acc)
		}()
	}
	c.JSON(http.StatusOK, outcome)
}

func (h *AdminHandler) TriggerBatchCheckin(c *gin.Context) {
	accounts, err := h.accountMgr.ListAccounts()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var ids []string
	for _, a := range accounts {
		if a.Status == models.AccountStatusHealthy {
			ids = append(ids, a.ID)
		}
	}

	outcomes, err := h.scheduler.ExecuteBatchCheckin(c.Request.Context(), ids)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	h.poolMgr.InvalidateAllBalanceCaches()
	go func() {
		for _, a := range accounts {
			if a.Status == models.AccountStatusHealthy {
				_, _ = h.poolMgr.GetAccountBalance(context.Background(), &a)
			}
		}
	}()
	c.JSON(http.StatusOK, outcomes)
}

func (h *AdminHandler) GetAutoCheckinConfig(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"enabled": h.scheduler.IsAutoCheckinEnabled(),
	})
}

func (h *AdminHandler) SetAutoCheckinConfig(c *gin.Context) {
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := h.scheduler.SetAutoCheckinEnabled(req.Enabled); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message": "Auto check-in configuration updated",
		"enabled": req.Enabled,
	})
}

func (h *AdminHandler) GetCheckinAccountsStatus(c *gin.Context) {
	accounts, err := h.accountMgr.ListAccounts()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	today := h.scheduler.TodayBusinessDate()
	var list []gin.H
	for _, a := range accounts {
		domain := "www.workbuddy.cn"
		var caps map[string]interface{}
		if a.Capabilities != "" {
			_ = json.Unmarshal([]byte(a.Capabilities), &caps)
			if d, ok := caps["domain"].(string); ok && d != "" {
				domain = d
			}
		}
		versionLabel := "国内版"
		if a.Region == "intl" || a.Region == "global" || strings.Contains(domain, ".ai") || strings.Contains(domain, ".com") || strings.Contains(domain, ".ca") || strings.Contains(a.Name, "@") {
			versionLabel = "国际版"
		}

		todayRec, _ := h.db.GetCheckinRecord(a.ID, checkin.DefaultActivityID, today)
		bal, _ := h.poolMgr.GetAccountBalance(c.Request.Context(), &a)

		list = append(list, gin.H{
			"id":            a.ID,
			"name":          a.Name,
			"notes":         a.Notes,
			"region":        a.Region,
			"domain":        domain,
			"version_label": versionLabel,
			"status":        a.Status,
			"upstream_uid":  a.UpstreamUID,
			"business_date": today,
			"today_record":  todayRec,
			"balance":       bal,
			"updated_at":    a.UpdatedAt,
		})
	}

	c.JSON(http.StatusOK, list)
}

// ---------------------------------------------------------------------
// Announcements & Monitoring
// ---------------------------------------------------------------------

func (h *AdminHandler) ListAnnouncements(c *gin.Context) {
	announcements, err := h.monitor.ListAnnouncements(50)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	status := h.monitor.GetStatus()
	c.JSON(http.StatusOK, gin.H{
		"announcements": announcements,
		"monitor_status": status,
	})
}

func (h *AdminHandler) MarkAnnouncementRead(c *gin.Context) {
	id := c.Param("id")
	if err := h.monitor.MarkRead(id); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Marked as read"})
}

func (h *AdminHandler) TriggerMonitorCheck(c *gin.Context) {
	newItems, errs := h.monitor.CheckAllSources(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{
		"new_items_found": len(newItems),
		"errors":          errs,
	})
}

func (h *AdminHandler) GetCSRFToken(c *gin.Context) {
	token := h.csrfMgr.GenerateToken()
	c.JSON(http.StatusOK, gin.H{"csrf_token": token})
}

// ---------------------------------------------------------------------
// Backup, Diagnostics & Settings
// ---------------------------------------------------------------------

func (h *AdminHandler) ExportBackup(c *gin.Context) {
	accounts, _ := h.accountMgr.ListAccounts()
	pools, _ := h.poolMgr.ListPools()
	keys, _ := h.keyMgr.ListKeys()

	backupData := gin.H{
		"version":      "1.0.0",
		"exported_at":  time.Now(),
		"accounts":     accounts,
		"pools":        pools,
		"api_keys":     keys,
		"architecture": runtime.GOARCH,
	}

	c.Header("Content-Disposition", "attachment; filename=buddypool-backup.json")
	c.JSON(http.StatusOK, backupData)
}

func (h *AdminHandler) ExportDiagnostics(c *gin.Context) {
	host, _ := os.Hostname()
	mem := runtime.MemStats{}
	runtime.ReadMemStats(&mem)

	c.JSON(http.StatusOK, gin.H{
		"environment": gin.H{
			"os":           runtime.GOOS,
			"arch":         runtime.GOARCH,
			"go_version":   runtime.Version(),
			"num_cpu":      runtime.NumCPU(),
			"goroutines":   runtime.NumGoroutine(),
			"hostname":     host,
			"app_version":  monitor.CurrentAppVersion,
			"alloc_bytes":  mem.Alloc,
			"sys_bytes":    mem.Sys,
		},
		"monitor": h.monitor.GetStatus(),
		"notice":  "Credentials, tokens and confidential hashes are automatically redacted from diagnostics.",
	})
}

// ---------------------------------------------------------------------
// ---------------------------------------------------------------------
// Local Client & Official OAuth Login Flows
// ---------------------------------------------------------------------

func (h *AdminHandler) ImportLocalClientAccount(c *gin.Context) {
	accs, err := account.DetectAndImportAllLocalWorkBuddy(c.Request.Context(), h.accountMgr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	names := make([]string, 0, len(accs))
	for _, a := range accs {
		names = append(names, a.Name)
	}

	res := gin.H{
		"success":  true,
		"message":  fmt.Sprintf("成功从本机扫描并导入 %d 个账号: %s", len(accs), strings.Join(names, ", ")),
		"accounts": accs,
		"count":    len(accs),
	}
	if len(accs) > 0 {
		res["account"] = accs[0]
		bal, _ := h.poolMgr.GetAccountBalance(c.Request.Context(), accs[0])
		res["balance"] = bal
	}

	c.JSON(http.StatusOK, res)
}

func (h *AdminHandler) CreateQRCodeAuth(c *gin.Context) {
	var req struct {
		AdapterName string `json:"adapter_name"`
	}
	_ = c.ShouldBindJSON(&req)

	session, err := h.authFlow.CreateQRCodeSession(req.AdapterName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, session)
}

func (h *AdminHandler) GetQRCodeAuthStatus(c *gin.Context) {
	sessionID := c.Query("session_id")
	session, err := h.authFlow.GetQRCodeStatus(sessionID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, session)
}

func (h *AdminHandler) OAuthCallback(c *gin.Context) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <title>官方登录授权成功 - BuddyPool</title>
  <link rel="icon" type="image/jpeg" href="/logo.jpg">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
</head>
<body style="font-family:-apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; text-align:center; padding:60px 20px; background:#0d1117; color:#f0f6fc; margin:0;">
  <div style="max-width:440px; margin:0 auto; background:#161b22; border:1px solid #30363d; border-radius:4px; padding:32px;">
    <img src="/logo.jpg" alt="BuddyPool" style="width:48px; height:48px; object-fit:cover; border-radius:4px; border:1px solid #30363d; margin-bottom:16px;">
    <h2 style="color:#2ea043; margin-bottom:12px; font-size:1.25rem;">✅ 腾讯 WorkBuddy 官方授权成功</h2>
    <p style="color:#8b949e; font-size:0.875rem; margin-bottom:20px; line-height:1.6;">
      账号凭据已安全同步至 BuddyPool 网关，您可安全关闭此窗口。
    </p>
    <button onclick="window.close()" style="background:#238636; color:#fff; border:1px solid #2ea043; padding:8px 24px; border-radius:3px; cursor:pointer; font-weight:500; font-size:0.875rem;">
      关闭窗口
    </button>
  </div>
  <script>
    if (window.opener) {
      try { window.opener.location.reload(); } catch(e){}
    }
    setTimeout(function(){ window.close(); }, 2500);
  </script>
</body>
</html>`)
}
