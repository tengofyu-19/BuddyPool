package integration

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/workbuddy"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/checkin"
	"github.com/nicegui/buddypool/internal/config"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/monitor"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/router"
	"github.com/nicegui/buddypool/internal/security"
	"github.com/nicegui/buddypool/internal/server"
)

func TestGateway_SessionAffinity_DualUsage_ToolProtection_And_11158Failover(t *testing.T) {
	var (
		mu              sync.Mutex
		capturedHeaders []http.Header
		capturedBodies  []map[string]interface{}
		turnCounter     int
	)

	// Fake WorkBuddy upstream server
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/billing/meter/get-user-resource-summary":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"code":0,"msg":"OK","data":{"TotalCredits":1000,"CapacityRemainPrecise":1000,"CapacityUsedPrecise":0}}`))
			return
		case "/v2/chat/completions":
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)

			mu.Lock()
			turnCounter++
			turn := turnCounter
			capturedHeaders = append(capturedHeaders, r.Header.Clone())
			capturedBodies = append(capturedBodies, body)
			mu.Unlock()

			userID := r.Header.Get("X-User-Id")
			model, _ := body["model"].(string)

			// Simulate intl personal_free_user rejecting kimi-k3.1-pro with 11158
			if userID == "uid-intl" && model == "kimi-k3.1-pro" {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"code":11158,"msg":"model [kimi-k3.1-pro] is not allowed for user type [personal_free_user]"}`))
				return
			}

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)

			// Content chunk
			c1 := `{"id":"wb-1","object":"chat.completion.chunk","created":1700000000,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":""}]}`
			fmt.Fprintf(w, "data: %s\n\n", c1)

			// Tail chunk with WorkBuddy raw usage (including credit and prompt_tokens_details.cached_tokens)
			var tail string
			if turn == 2 {
				// Simulate missing prompt_cache_miss_tokens on purpose to verify prompt_tokens - hit_tokens fallback!
				tail = `{"id":"wb-1","object":"chat.completion.chunk","created":1700000000,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":5000,"completion_tokens":10,"total_tokens":5010,"prompt_tokens_details":{"cached_tokens":4800},"prompt_cache_hit_tokens":4800,"credit":0.06}}`
			} else {
				tail = `{"id":"wb-1","object":"chat.completion.chunk","created":1700000000,"model":"` + model + `","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":5000,"completion_tokens":10,"total_tokens":5010,"prompt_tokens_details":{"cached_tokens":0},"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":5000,"credit":1.50}}`
			}
			fmt.Fprintf(w, "data: %s\n\n", tail)
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "cache_e2e.db")
	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("database.Open failed: %v", err)
	}
	defer db.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	enc, _ := security.NewAESGCMEncryptor("integration-cache-salt")
	wbAdp := workbuddy.New(upstream.URL)
	accMgr := account.NewManager(db, enc, map[string]adapter.Adapter{"workbuddy": wbAdp})
	led := ledger.NewLedger(db)
	pMgr := pool.NewManager(db, accMgr, led)
	kMgr := apikey.NewManager(db, led)
	rtr := router.NewRouter(accMgr, pMgr, kMgr, led)
	sch := checkin.NewScheduler(db, accMgr, "Asia/Shanghai")
	mon := monitor.NewMonitor(db)

	srv := server.NewServer(cfg, db, accMgr, pMgr, kMgr, led, rtr, sch, mon)
	ts := httptest.NewServer(srv.Engine())
	defer ts.Close()

	// Import 2 accounts: intl (higher priority=1, rejects kimi-k3.1-pro) and cn (priority=2, supports all)
	accIntl, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name: "INTL-Account", Region: "intl", AccessToken: "tk-intl", UpstreamUID: "uid-intl", AdapterName: "workbuddy",
	})
	accCN, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name: "CN-Account", Region: "cn", AccessToken: "tk-cn", UpstreamUID: "uid-cn", AdapterName: "workbuddy",
	})

	p, _ := pMgr.CreatePool("Prod-Pool", models.PoolStrategyWeighted, nil)
	_ = pMgr.SetPoolAccounts(p.ID, []models.PoolAccount{
		{PoolID: p.ID, AccountID: accIntl.ID, Priority: 1, Weight: 1, MaxConcurrency: 5},
		{PoolID: p.ID, AccountID: accCN.ID, Priority: 2, Weight: 1, MaxConcurrency: 5},
	})

	sub1, _ := kMgr.CreateKey(&apikey.CreateKeyParams{Name: "Sub-1", PoolIDs: []string{p.ID}})
	sub2, _ := kMgr.CreateKey(&apikey.CreateKeyParams{Name: "Sub-2", PoolIDs: []string{p.ID}})
	masterKey, _ := kMgr.CreateKey(&apikey.CreateKeyParams{
		Name: "Master-Random", PoolIDs: []string{p.ID}, IsMaster: true,
		ChildKeyIDs: []string{sub1.APIKey.ID, sub2.APIKey.ID}, RoutingStrategy: "random",
	})

	client := ts.Client()
	sendStream := func(payload map[string]interface{}) []string {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", ts.URL+"/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+masterKey.PlainKey)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("gateway request error: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
		}
		var lines []string
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			l := sc.Text()
			if strings.HasPrefix(l, "data:") {
				lines = append(lines, strings.TrimSpace(strings.TrimPrefix(l, "data:")))
			}
		}
		return lines
	}

	// Turn 1 & Turn 2: same session under Master-Random + Weighted Pool -> MUST stay on same sub-key, same account, same X-Conversation-ID!
	// Also test role:"tool" preservation of DeepSeek Harness / 11128 / cch= strings!
	sysMsg := "You are DeepSeek Harness.\nx-anthropic-billing-header: foo\ncch=secret123\n"
	toolContent := "func test() {\n  // DeepSeek Harness 11128\n  cch=do_not_delete_me\r\n}"
	turn1Lines := sendStream(map[string]interface{}{
		"model":  "deepseek-v4.1-flash",
		"stream": true,
		"messages": []map[string]interface{}{
			{"role": "system", "content": sysMsg},
			{"role": "user", "content": "Read test.go"},
		},
	})
	_ = turn1Lines

	turn2Lines := sendStream(map[string]interface{}{
		"model":  "deepseek-v4.1-flash",
		"stream": true,
		"messages": []map[string]interface{}{
			{"role": "system", "content": sysMsg},
			{"role": "user", "content": "Read test.go"},
			{"role": "assistant", "content": nil, "tool_calls": []map[string]interface{}{
				{"id": "call_1", "type": "function", "function": map[string]interface{}{"name": "read_file", "arguments": "{}"}},
			}},
			{"role": "tool", "tool_call_id": "call_1", "content": toolContent},
			{"role": "user", "content": "Now summarize"},
		},
	})

	mu.Lock()
	h1, h2 := capturedHeaders[0], capturedHeaders[1]
	b2 := capturedBodies[1]
	mu.Unlock()

	if h1.Get("X-User-Id") != h2.Get("X-User-Id") {
		t.Errorf("session affinity failed: turn1 hit %s, turn2 drifted to %s", h1.Get("X-User-Id"), h2.Get("X-User-Id"))
	}
	if h1.Get("X-Conversation-ID") == "" || h1.Get("X-Conversation-ID") != h2.Get("X-Conversation-ID") {
		t.Errorf("X-Conversation-ID was not sticky across turns: %q vs %q", h1.Get("X-Conversation-ID"), h2.Get("X-Conversation-ID"))
	}

	// Verify system was sanitized while role:"tool" was 100% preserved!
	msgs2 := b2["messages"].([]interface{})
	sysSent := msgs2[0].(map[string]interface{})["content"].(string)
	if strings.Contains(sysSent, "cch=") || strings.Contains(sysSent, "DeepSeek Harness") {
		t.Errorf("system prompt should be sanitized, got: %q", sysSent)
	}
	toolSent := msgs2[3].(map[string]interface{})["content"].(string)
	if toolSent != toolContent {
		t.Errorf("role:tool content was mutated! got %q, want %q", toolSent, toolContent)
	}

	// Verify Turn 2 downstream JSON usage has cached_tokens=4800, hit=4800, miss=200 (fallback), and NO credit leak!
	var sawUsage bool
	for _, l := range turn2Lines {
		if l == "[DONE]" || !strings.Contains(l, `"usage"`) {
			continue
		}
		sawUsage = true
		if strings.Contains(l, `"credit"`) || strings.Contains(l, `"credits_consumed"`) {
			t.Fatalf("downstream response leaked internal credit field: %s", l)
		}
		if !strings.Contains(l, `"cached_tokens":4800`) || !strings.Contains(l, `"prompt_cache_hit_tokens":4800`) || !strings.Contains(l, `"prompt_cache_miss_tokens":200`) {
			t.Errorf("unexpected downstream cache usage payload: %s", l)
		}
	}
	if !sawUsage {
		t.Fatalf("expected tail usage SSE chunk in turn 2")
	}

	// Verify ledger recorded real CacheTokens=4800, CacheMissTokens=200, Credits=0.06
	reqs, _ := db.ListRequests(10, 0)
	if len(reqs) < 2 {
		t.Fatalf("expected 2 recorded requests, got %d", len(reqs))
	}
	latest := reqs[0]
	if latest.CacheTokens == nil || *latest.CacheTokens != 4800 {
		t.Errorf("expected DB cache_tokens=4800, got %v", latest.CacheTokens)
	}
	if latest.CacheMissTokens == nil || *latest.CacheMissTokens != 200 {
		t.Errorf("expected DB cache_miss_tokens=200, got %v", latest.CacheMissTokens)
	}
	if latest.UpstreamCreditsConsumed == nil || *latest.UpstreamCreditsConsumed != 0.06 {
		t.Errorf("expected DB upstream_credits_consumed=0.06, got %v", latest.UpstreamCreditsConsumed)
	}

	// Now test kimi-k3.1-pro across priority pool (Even if intl tries first, 11158 triggers failover -> cn succeeds -> subsequent call skips intl!)
	_ = pMgr.SetPoolAccounts(p.ID, []models.PoolAccount{
		{PoolID: p.ID, AccountID: accIntl.ID, Priority: 1, MaxConcurrency: 5},
		{PoolID: p.ID, AccountID: accCN.ID, Priority: 2, MaxConcurrency: 5},
	})
	_ = pMgr.UpdatePool(&models.Pool{
		ID:       p.ID,
		Name:     "Prod-Pool",
		Strategy: models.PoolStrategyPriority,
		Settings: "{}",
	})

	sendStream(map[string]interface{}{
		"model":  "kimi-k3.1-pro",
		"stream": true,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "hi kimi"},
		},
	})

	mu.Lock()
	lastHdr := capturedHeaders[len(capturedHeaders)-1]
	beforeNextCount := len(capturedHeaders)
	mu.Unlock()

	if lastHdr.Get("X-User-Id") != "uid-cn" {
		t.Errorf("expected kimi failover to uid-cn, got %s", lastHdr.Get("X-User-Id"))
	}

	// Call kimi-k3.1-pro again with a DIFFERENT session -> negative cache must skip uid-intl immediately (only 1 upstream attempt, directly hitting uid-cn)!
	sendStream(map[string]interface{}{
		"model":  "kimi-k3.1-pro",
		"stream": true,
		"messages": []map[string]interface{}{
			{"role": "user", "content": "second independent kimi query"},
		},
	})
	mu.Lock()
	afterNextCount := len(capturedHeaders)
	nextHdr := capturedHeaders[len(capturedHeaders)-1]
	mu.Unlock()
	if afterNextCount-beforeNextCount != 1 {
		t.Errorf("expected negative cache to bypass uid-intl in 1 attempt, took %d attempts", afterNextCount-beforeNextCount)
	}
	if nextHdr.Get("X-User-Id") != "uid-cn" {
		t.Errorf("expected direct routing to uid-cn, got %s", nextHdr.Get("X-User-Id"))
	}
	_ = context.Background()
}
