package unit

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/router"
	"github.com/nicegui/buddypool/internal/security"
	_ "modernc.org/sqlite"
)

func TestSessionAffinity_UUIDv5_Multimodal_SlidingTTL_And_Failover(t *testing.T) {
	mgr := router.NewSessionAffinityManager(200 * time.Millisecond)
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-5[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	// 1. Standard RFC 4122 UUIDv5 validation
	id1 := router.DeriveConversationUUID("hash:abc", "acc-1", 0)
	id2 := router.DeriveConversationUUID("hash:abc", "acc-1", 0)
	idFailover := router.DeriveConversationUUID("hash:abc", "acc-2", 1)
	if !uuidRe.MatchString(id1) {
		t.Fatalf("expected valid RFC4122 UUIDv5 format, got %q", id1)
	}
	if id1 != id2 {
		t.Errorf("expected deterministic UUIDv5, got %s vs %s", id1, id2)
	}
	if !uuidRe.MatchString(idFailover) || idFailover == id1 {
		t.Errorf("expected distinct valid UUIDv5 after failover, got %q", idFailover)
	}

	// 2. Multimodal array content fingerprint stability across map key order & subsequent turns
	reqTurn1 := &adapter.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []adapter.ChatMessage{
			{
				Role: "system",
				Content: []interface{}{
					map[string]interface{}{"type": "text", "text": "System instructions", "cache_control": map[string]interface{}{"type": "ephemeral"}},
				},
			},
			{
				Role: "user",
				Content: []interface{}{
					map[string]interface{}{"text": "First question", "type": "text"},
				},
			},
		},
	}
	reqTurn2 := &adapter.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []adapter.ChatMessage{
			{
				Role: "system",
				Content: []interface{}{
					map[string]interface{}{"cache_control": map[string]interface{}{"type": "ephemeral"}, "text": "System instructions", "type": "text"},
				},
			},
			{
				Role: "user",
				Content: []interface{}{
					map[string]interface{}{"type": "text", "text": "First question"},
				},
			},
			{Role: "assistant", Content: "Answer 1"},
			{Role: "user", Content: "Follow-up question"},
		},
	}

	fp1 := mgr.BuildSessionFingerprint("", reqTurn1)
	fp2 := mgr.BuildSessionFingerprint("", reqTurn2)
	if fp1 != fp2 {
		t.Fatalf("expected identical multimodal session fingerprint across turns, got %s vs %s", fp1, fp2)
	}

	// Priority: prompt_cache_key > explicit header > content hash
	reqExplicit := &adapter.ChatRequest{
		Model:          "deepseek-v4.1-flash",
		PromptCacheKey: "custom-cache-key-99",
		Messages:       reqTurn1.Messages,
	}
	if fp := mgr.BuildSessionFingerprint("sess-hdr", reqExplicit); fp != "pk:custom-cache-key-99" {
		t.Errorf("expected prompt_cache_key to take priority, got %s", fp)
	}
	if fp := mgr.BuildSessionFingerprint("sess-hdr", reqTurn1); fp != "hdr:sess-hdr" {
		t.Errorf("expected explicit header priority over content hash, got %s", fp)
	}

	// 3. Sliding TTL renewal and expiry
	convA := mgr.SetAffinity("key1", "deepseek-v4.1-flash", fp1, "sub1", "acc-A", 0)
	if !uuidRe.MatchString(convA) {
		t.Fatalf("invalid convA UUIDv5: %s", convA)
	}
	time.Sleep(120 * time.Millisecond)
	_, acc, gotConv, _, ok := mgr.GetAffinity("key1", "deepseek-v4.1-flash", fp1)
	if !ok || acc != "acc-A" || gotConv != convA {
		t.Fatalf("expected sticky hit extending sliding TTL, got ok=%v acc=%s conv=%s", ok, acc, gotConv)
	}
	time.Sleep(120 * time.Millisecond) // 240ms total (>200ms original TTL), but <200ms since sliding hit
	_, acc, _, _, ok = mgr.GetAffinity("key1", "deepseek-v4.1-flash", fp1)
	if !ok || acc != "acc-A" {
		t.Fatalf("expected sliding TTL to keep entry alive after hit, got ok=%v", ok)
	}
	time.Sleep(240 * time.Millisecond)
	if _, _, _, _, ok = mgr.GetAffinity("key1", "deepseek-v4.1-flash", fp1); ok {
		t.Errorf("expected affinity entry to expire after inactivity")
	}

	// 4. Negative cache for 11158 unsupported models
	mgr.MarkModelUnsupported("acc-intl", "kimi-k3.1-pro", 150*time.Millisecond)
	if !mgr.IsModelUnsupported("acc-intl", "kimi-k3.1-pro") {
		t.Errorf("expected acc-intl to be blocked for kimi-k3.1-pro")
	}
	if mgr.IsModelUnsupported("acc-cn", "kimi-k3.1-pro") {
		t.Errorf("expected acc-cn not to be blocked")
	}
	time.Sleep(180 * time.Millisecond)
	if mgr.IsModelUnsupported("acc-intl", "kimi-k3.1-pro") {
		t.Errorf("expected negative cache entry to expire")
	}
}

func TestUsageInfo_DualProtocolOutputAndNoCreditLeak(t *testing.T) {
	pt := int64(5395)
	ct := int64(10)
	tt := int64(5405)
	hit := int64(5376)
	miss := int64(19)
	cred := 0.06

	u := &adapter.UsageInfo{
		PromptTokens:          &pt,
		CompletionTokens:      &ct,
		TotalTokens:           &tt,
		PromptTokensDetails:   &adapter.PromptTokensDetails{CachedTokens: hit},
		PromptCacheHitTokens:  &hit,
		PromptCacheMissTokens: &miss,
		CacheTokens:           &hit,
		CreditsConsumed:       &cred,
		Source:                "reported",
	}

	b, err := json.Marshal(u)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	s := string(b)

	if strings.Contains(s, `"credit"`) || strings.Contains(s, `"credits_consumed"`) || strings.Contains(s, `"source"`) || strings.Contains(s, `"cache_tokens"`) {
		t.Fatalf("internal fields must not leak into downstream usage JSON: %s", s)
	}
	if !strings.Contains(s, `"cached_tokens":5376`) {
		t.Errorf("expected prompt_tokens_details.cached_tokens=5376, got %s", s)
	}
	if !strings.Contains(s, `"prompt_cache_hit_tokens":5376`) {
		t.Errorf("expected prompt_cache_hit_tokens=5376, got %s", s)
	}
	if !strings.Contains(s, `"prompt_cache_miss_tokens":19`) {
		t.Errorf("expected prompt_cache_miss_tokens=19, got %s", s)
	}
}

func TestDatabase_IncrementalMigrationZeroDataLoss(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "legacy_v161.db")

	// 1. Construct a legacy v1.6.1 SQLite DB WITHOUT cache_miss_tokens column and populate realistic data
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite failed: %v", err)
	}

	legacyDDLs := []string{
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at DATETIME NOT NULL);`,
		`CREATE TABLE accounts (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, type TEXT NOT NULL, region TEXT NOT NULL,
			auth_token_encrypted BLOB, refresh_token_encrypted BLOB, status TEXT NOT NULL,
			capabilities TEXT NOT NULL DEFAULT '{}', upstream_uid TEXT NOT NULL UNIQUE,
			account_group TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL
		);`,
		`CREATE TABLE pools (id TEXT PRIMARY KEY, name TEXT NOT NULL, strategy TEXT NOT NULL, settings TEXT NOT NULL DEFAULT '{}');`,
		`CREATE TABLE pool_accounts (pool_id TEXT NOT NULL, account_id TEXT NOT NULL, priority INTEGER NOT NULL DEFAULT 0, weight INTEGER NOT NULL DEFAULT 1, max_concurrency INTEGER NOT NULL DEFAULT 5, min_balance_threshold REAL NOT NULL DEFAULT 0.0, PRIMARY KEY (pool_id, account_id));`,
		`CREATE TABLE api_keys (
			id TEXT PRIMARY KEY, name TEXT NOT NULL, key_hash TEXT NOT NULL, key_prefix TEXT NOT NULL,
			pool_ids TEXT NOT NULL DEFAULT '[]', model_whitelist TEXT NOT NULL DEFAULT '[]',
			total_budget REAL, period_budget REAL, rpm_limit INTEGER, tpm_limit INTEGER, concurrency_limit INTEGER,
			status TEXT NOT NULL, expires_at DATETIME, created_at DATETIME NOT NULL,
			full_key TEXT NOT NULL DEFAULT '', is_master INTEGER NOT NULL DEFAULT 0,
			child_key_ids TEXT NOT NULL DEFAULT '[]', routing_strategy TEXT NOT NULL DEFAULT 'balance-desc', color TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE requests (
			request_id TEXT PRIMARY KEY, key_id TEXT NOT NULL, pool_id TEXT NOT NULL,
			requested_model TEXT NOT NULL, mapped_model TEXT NOT NULL, upstream_model TEXT NOT NULL,
			status TEXT NOT NULL, start_time DATETIME NOT NULL, end_time DATETIME, first_token_time DATETIME,
			input_tokens INTEGER, output_tokens INTEGER, cache_tokens INTEGER,
			upstream_credits_consumed REAL, usage_source TEXT NOT NULL, retry_count INTEGER NOT NULL DEFAULT 0, is_stream INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE request_attempts (attempt_id TEXT PRIMARY KEY, request_id TEXT NOT NULL, account_id TEXT NOT NULL, status TEXT NOT NULL, error_code TEXT NOT NULL DEFAULT '', error_message TEXT NOT NULL DEFAULT '', start_time DATETIME NOT NULL, end_time DATETIME, tokens_in INTEGER, tokens_out INTEGER, credits_consumed REAL, usage_source TEXT NOT NULL);`,
		`CREATE TABLE reservations (id TEXT PRIMARY KEY, request_id TEXT NOT NULL, key_id TEXT NOT NULL, account_id TEXT NOT NULL, amount REAL NOT NULL, unit TEXT NOT NULL, status TEXT NOT NULL, created_at DATETIME NOT NULL, settled_at DATETIME);`,
		`CREATE TABLE checkin_records (id TEXT PRIMARY KEY, account_id TEXT NOT NULL, activity_id TEXT NOT NULL, business_date TEXT NOT NULL, status TEXT NOT NULL, reward_amount REAL, error_message TEXT NOT NULL DEFAULT '', executed_at DATETIME NOT NULL, UNIQUE (account_id, activity_id, business_date));`,
		`CREATE TABLE announcements (id TEXT PRIMARY KEY, source TEXT NOT NULL, title TEXT NOT NULL, url TEXT NOT NULL, published_at DATETIME, discovered_at DATETIME NOT NULL, content_hash TEXT NOT NULL UNIQUE, summary TEXT NOT NULL DEFAULT '', body_snippet TEXT NOT NULL DEFAULT '', is_read INTEGER NOT NULL DEFAULT 0, ann_type TEXT NOT NULL DEFAULT 'notice');`,
		`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);`,
	}
	for _, ddl := range legacyDDLs {
		if _, err := rawDB.Exec(ddl); err != nil {
			t.Fatalf("legacy ddl failed: %v", err)
		}
	}

	enc, _ := security.NewAESGCMEncryptor("test-legacy-migration-salt")
	tokEnc, _ := enc.Encrypt([]byte("legacy-access-token"))
	rtEnc, _ := enc.Encrypt([]byte("legacy-refresh-token"))
	now := time.Now()

	_, _ = rawDB.Exec(`INSERT INTO accounts VALUES ('acc-1', 'Legacy CN', 'personal', 'cn', ?, ?, 'healthy', '{}', 'uid-1', '', 'notes', ?, ?)`, tokEnc, rtEnc, now, now)
	_, _ = rawDB.Exec(`INSERT INTO api_keys (id, name, key_hash, key_prefix, pool_ids, status, created_at) VALUES ('key-1', 'DSH', 'hash1', 'bp-123456', '["pool-1"]', 'active', ?)`, now)
	// Insert 3 historical requests: NULL credit, 0.5 credit, and valid 0.0 (free model) credit
	_, _ = rawDB.Exec(`INSERT INTO requests VALUES ('req-null', 'key-1', 'pool-1', 'deepseek-v4.1-flash', 'deepseek-v4.1-flash', 'deepseek-v4.1-flash', 'success', ?, ?, ?, 1000, 100, NULL, NULL, 'reported', 0, 1)`, now, now, now)
	_, _ = rawDB.Exec(`INSERT INTO requests VALUES ('req-05', 'key-1', 'pool-1', 'deepseek-v4-pro', 'deepseek-v4-pro', 'deepseek-v4-pro', 'success', ?, ?, ?, 2000, 200, NULL, 0.5, 'reported', 0, 0)`, now, now, now)
	_, _ = rawDB.Exec(`INSERT INTO requests VALUES ('req-free', 'key-1', 'pool-1', 'hy4flash-free', 'hy4flash-free', 'hy4flash-free', 'success', ?, ?, ?, 500, 50, NULL, 0.0, 'reported', 0, 1)`, now, now, now)
	rawDB.Close()

	// 2. Open with new database.Open (triggers strictly additive migration)
	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("upgraded database.Open failed: %v", err)
	}
	defer db.Close()

	// Verify accounts and encrypted blobs untouched
	accs, err := db.ListAccounts()
	if err != nil || len(accs) != 1 {
		t.Fatalf("expected 1 preserved account, got %d (err=%v)", len(accs), err)
	}
	decTok, err := enc.Decrypt(accs[0].AuthTokenEncrypted)
	if err != nil || string(decTok) != "legacy-access-token" {
		t.Fatalf("encrypted credential corrupted during migration: %v", err)
	}

	// Verify API keys preserved
	keys, err := db.ListAPIKeys()
	if err != nil || len(keys) != 1 {
		t.Fatalf("expected 1 preserved API key, got %d", len(keys))
	}

	// Verify all 3 requests preserved and free 0.0 credit was NOT clobbered to 0.5!
	reqs, err := db.ListRequests(10, 0)
	if err != nil || len(reqs) != 3 {
		t.Fatalf("expected 3 preserved requests, got %d (err=%v)", len(reqs), err)
	}
	byID := make(map[string]models.Request)
	for _, r := range reqs {
		byID[r.RequestID] = r
	}
	if byID["req-null"].UpstreamCreditsConsumed == nil || *byID["req-null"].UpstreamCreditsConsumed != 0.5 {
		t.Errorf("expected legacy NULL credit to be repaired to 0.5, got %v", byID["req-null"].UpstreamCreditsConsumed)
	}
	if byID["req-free"].UpstreamCreditsConsumed == nil || *byID["req-free"].UpstreamCreditsConsumed != 0.0 {
		t.Errorf("expected free 0.0 credit NOT to be overwritten, got %v", byID["req-free"].UpstreamCreditsConsumed)
	}
}
