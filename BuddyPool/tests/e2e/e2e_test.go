package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/mock"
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

func TestFullHTTPGatewayAndAdminE2E(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "buddypool_e2e.db")

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("database.Open failed: %v", err)
	}
	defer db.Close()

	enc, _ := security.NewAESGCMEncryptor("e2e-salt-12345")
	mockAdp := mock.NewMockAdapter()
	adapters := map[string]adapter.Adapter{
		"mock":      mockAdp,
		"workbuddy": mockAdp,
	}

	accMgr := account.NewManager(db, enc, adapters)
	led := ledger.NewLedger(db)
	pMgr := pool.NewManager(db, accMgr, led)
	kMgr := apikey.NewManager(db, led)
	rtr := router.NewRouter(accMgr, pMgr, kMgr, led)
	sch := checkin.NewScheduler(db, accMgr, "Asia/Shanghai")
	mon := monitor.NewMonitor(db)

	srv := server.NewServer(cfg, db, accMgr, pMgr, kMgr, led, rtr, sch, mon)
	ts := httptest.NewServer(srv.Engine())
	defer ts.Close()

	client := ts.Client()

	// 1. Health check
	resp, err := client.Get(ts.URL + "/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("health check failed: %v, status: %d", err, resp.StatusCode)
	}
	var healthBody map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&healthBody)
	resp.Body.Close()
	if healthBody["status"] != "healthy" {
		t.Errorf("expected healthy, got %v", healthBody["status"])
	}

	// 2. Embedded Dashboard check
	resp, err = client.Get(ts.URL + "/")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("dashboard root failed: %v", err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(bodyBytes), "BuddyPool") {
		t.Errorf("dashboard HTML missing brand title")
	}

	// 3. Initialize Account and Pool via Admin API
	importPayload, _ := json.Marshal(map[string]interface{}{
		"name":          "E2E-Test-Account",
		"type":          "personal",
		"region":        "cn",
		"access_token":  "mock-sandbox-token",
		"refresh_token": "mock-sandbox-refresh",
		"upstream_uid":  "mock_uid_1001",
		"group":         "default",
		"notes":         "E2E Test Account",
		"adapter_name":  "mock",
	})
	resp, err = client.Post(ts.URL+"/api/admin/accounts/import", "application/json", bytes.NewReader(importPayload))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("account import failed: %v", err)
	}
	var accResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&accResp)
	resp.Body.Close()
	accID := accResp["id"].(string)

	poolPayload, _ := json.Marshal(map[string]interface{}{
		"name":     "Default-Pool",
		"strategy": "priority",
	})
	resp, err = client.Post(ts.URL+"/api/admin/pools", "application/json", bytes.NewReader(poolPayload))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("create pool failed: %v", err)
	}
	var poolResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&poolResp)
	resp.Body.Close()
	poolID := poolResp["id"].(string)

	setAccPayload, _ := json.Marshal(map[string]interface{}{
		"accounts": []map[string]interface{}{
			{
				"pool_id":               poolID,
				"account_id":            accID,
				"priority":              1,
				"weight":                10,
				"max_concurrency":       5,
				"min_balance_threshold": 0.0,
			},
		},
	})
	putReq, _ := http.NewRequest("PUT", ts.URL+"/api/admin/pools/"+poolID+"/accounts", bytes.NewReader(setAccPayload))
	putReq.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(putReq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("set pool accounts failed: %v", err)
	}
	resp.Body.Close()

	// 4. Query Admin Overview
	resp, err = client.Get(ts.URL + "/api/admin/overview")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("overview failed: %v", err)
	}
	var overview map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&overview)
	resp.Body.Close()
	metrics := overview["metrics"].(map[string]interface{})
	if metrics["total_accounts"].(float64) < 1 {
		t.Errorf("expected at least 1 account after sandbox init")
	}

	// 5. Generate API Key via Admin API
	keyPayload, _ := json.Marshal(map[string]interface{}{
		"name":         "E2E-Test-Key",
		"total_budget": 500.0,
		"rpm_limit":    120,
		"pools":        []string{poolID},
	})
	resp, err = client.Post(ts.URL+"/api/admin/keys", "application/json", bytes.NewReader(keyPayload))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("create key failed: %v", err)
	}
	var keyResult map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&keyResult)
	resp.Body.Close()

	plainKey := keyResult["plain_key"].(string)
	if !strings.HasPrefix(plainKey, "bp-") {
		t.Fatalf("invalid plain_key format: %s", plainKey)
	}

	// 6. Test GET /v1/models using API Key
	req, _ := http.NewRequest("GET", ts.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer "+plainKey)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/models failed: %v, status %d", err, resp.StatusCode)
	}
	var modelsResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&modelsResp)
	resp.Body.Close()
	modelsData := modelsResp["data"].([]interface{})
	if len(modelsData) == 0 {
		t.Errorf("expected non-empty models list")
	}

	// 7. Test POST /v1/chat/completions (Non-streaming)
	chatPayload, _ := json.Marshal(map[string]interface{}{
		"model": "deepseek-v4.1-flash",
		"messages": []map[string]string{
			{"role": "user", "content": "Hello from E2E client!"},
		},
		"stream": false,
	})
	req, _ = http.NewRequest("POST", ts.URL+"/v1/chat/completions", bytes.NewReader(chatPayload))
	req.Header.Set("Authorization", "Bearer "+plainKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("chat completion failed: status %d, body: %s", resp.StatusCode, string(body))
	}
	var chatResult map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&chatResult)
	resp.Body.Close()

	choices := chatResult["choices"].([]interface{})
	if len(choices) == 0 {
		t.Fatalf("no choices returned in chat completion")
	}
	usage := chatResult["usage"].(map[string]interface{})
	if usage["total_tokens"].(float64) <= 0 {
		t.Errorf("expected positive total_tokens in usage")
	}

	// 8. Test POST /v1/chat/completions with SSE Streaming (stream: true)
	streamPayload, _ := json.Marshal(map[string]interface{}{
		"model": "deepseek-v4.1-flash",
		"messages": []map[string]string{
			{"role": "user", "content": "Stream me a message!"},
		},
		"stream": true,
	})
	req, _ = http.NewRequest("POST", ts.URL+"/v1/chat/completions", bytes.NewReader(streamPayload))
	req.Header.Set("Authorization", "Bearer "+plainKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("streaming chat completion failed: status %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	var receivedChunks int
	var receivedDone bool
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				receivedDone = true
			} else {
				receivedChunks++
			}
		}
	}
	resp.Body.Close()

	if receivedChunks == 0 {
		t.Errorf("expected to receive stream data chunks")
	}
	if !receivedDone {
		t.Errorf("expected [DONE] marker at stream conclusion")
	}

	// 9. Test GET /api/self/quota
	req, _ = http.NewRequest("GET", ts.URL+"/api/self/quota", nil)
	req.Header.Set("Authorization", "Bearer "+plainKey)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("self quota failed: status %d", resp.StatusCode)
	}
	var quotaResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&quotaResp)
	resp.Body.Close()
	if quotaResp["key_name"] != "E2E-Test-Key" {
		t.Errorf("unexpected key_name in self quota: %v", quotaResp["key_name"])
	}

	// 10. Test GET /api/self/usage
	req, _ = http.NewRequest("GET", ts.URL+"/api/self/usage", nil)
	req.Header.Set("Authorization", "Bearer "+plainKey)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("self usage failed: status %d", resp.StatusCode)
	}
	var usageResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&usageResp)
	resp.Body.Close()
	if usageResp["total_requests"].(float64) < 2 { // We ran 1 non-stream + 1 stream
		t.Errorf("expected at least 2 logged requests, got %v", usageResp["total_requests"])
	}

	// 11. Test Batch Check-in
	resp, err = client.Post(ts.URL+"/api/admin/checkin/batch", "application/json", nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("batch checkin failed: status %d", resp.StatusCode)
	}
	resp.Body.Close()

	// 12. Test Announcements
	resp, err = client.Post(ts.URL+"/api/admin/announcements/check", "application/json", nil)
	if err == nil {
		resp.Body.Close()
	}
	resp, err = client.Get(ts.URL + "/api/admin/announcements")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("get announcements failed: status %d", resp.StatusCode)
	}
	var annResp map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&annResp)
	resp.Body.Close()
	if annResp["monitor_status"] == nil {
		t.Errorf("expected monitor_status present")
	}

	// 13. Test Diagnostics Export (Ensure no passwords or raw credentials leak)
	resp, err = client.Get(ts.URL + "/api/admin/diagnostics")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("diagnostics failed: status %d", resp.StatusCode)
	}
	diagBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	diagStr := string(diagBytes)
	if strings.Contains(diagStr, "mock-sandbox-token") || strings.Contains(diagStr, "plain_key") {
		t.Errorf("diagnostics leaked confidential secret tokens!")
	}
}
