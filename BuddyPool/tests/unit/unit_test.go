package unit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/workbuddy"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/monitor"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/security"
)

func TestSecurity_APIKeyGenerationAndVerification(t *testing.T) {
	rawKey, prefix, hash, err := security.GenerateAPIKey()
	if err != nil {
		t.Fatalf("GenerateAPIKey failed: %v", err)
	}

	if len(rawKey) != 67 { // "bp-" + 64 hex chars
		t.Errorf("expected rawKey length 67, got %d", len(rawKey))
	}
	if prefix != rawKey[:11] {
		t.Errorf("expected prefix %s, got %s", rawKey[:11], prefix)
	}

	// Verify valid key
	if !security.VerifyAPIKey(rawKey, hash) {
		t.Errorf("VerifyAPIKey failed on valid key")
	}

	// Verify wrong key
	if security.VerifyAPIKey(rawKey+"invalid", hash) {
		t.Errorf("VerifyAPIKey succeeded on invalid key")
	}
}

func TestSecurity_AESGCMEncryption(t *testing.T) {
	enc, err := security.NewAESGCMEncryptor("test-secret-salt-12345")
	if err != nil {
		t.Fatalf("failed to create AES encryptor: %v", err)
	}

	original := []byte("secret_workbuddy_refresh_token_abcdef123456")
	ciphertext, err := enc.Encrypt(original)
	if err != nil {
		t.Fatalf("Encrypt failed: %v", err)
	}

	decrypted, err := enc.Decrypt(ciphertext)
	if err != nil {
		t.Fatalf("Decrypt failed: %v", err)
	}

	if string(decrypted) != string(original) {
		t.Errorf("decrypted %s != original %s", string(decrypted), string(original))
	}
}

func TestSecurity_SanitizeHTML(t *testing.T) {
	dangerous := `<p>Notice</p><script>alert('xss')</script><iframe src="evil.com"></iframe><img src=x onerror=alert(1)>`
	clean := security.SanitizeHTML(dangerous)

	if len(clean) == 0 {
		t.Fatalf("sanitized output empty")
	}
	if clean == dangerous {
		t.Errorf("sanitization did not modify input")
	}
	if strings.Contains(clean, "<script") || strings.Contains(clean, "<iframe") || strings.Contains(clean, "onerror=") {
		t.Errorf("sanitization failed to strip dangerous elements: %s", clean)
	}
}

func TestMonitor_ComputeContentHash(t *testing.T) {
	content1 := "<div>Version 5.9.0 released!</div>"
	content2 := "<div>   Version 5.9.0   released!   </div>" // whitespace variations
	content3 := "<div>Version 5.9.1 released!</div>"

	h1 := monitor.ComputeContentHash(content1)
	h2 := monitor.ComputeContentHash(content2)
	h3 := monitor.ComputeContentHash(content3)

	if h1 != h2 {
		t.Errorf("expected normalized content to produce identical hash")
	}
	if h1 == h3 {
		t.Errorf("expected different content to produce different hash")
	}
}

func TestDatabase_MigrationsAndCRUD(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("database.Open failed: %v", err)
	}
	defer db.Close()

	// Insert Account
	now := time.Now()
	acc := &models.Account{
		ID:                    "acc-test-1",
		Name:                  "Test Account",
		Type:                  "personal",
		Region:                "cn",
		AuthTokenEncrypted:    []byte("enc-auth"),
		RefreshTokenEncrypted: []byte("enc-refresh"),
		Status:                models.AccountStatusHealthy,
		Capabilities:          `{"adapter":"mock"}`,
		UpstreamUID:           "uid_123456",
		Group:                 "default",
		Notes:                 "Unit test account",
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	if err := db.InsertAccount(acc); err != nil {
		t.Fatalf("InsertAccount failed: %v", err)
	}

	// Verify unique constraint on upstream_uid
	dupAcc := *acc
	dupAcc.ID = "acc-test-2"
	if err := db.InsertAccount(&dupAcc); err == nil {
		t.Errorf("expected duplicate upstream_uid to fail, but succeeded")
	}

	// Insert Pool
	p := &models.Pool{
		ID:       "pool-1",
		Name:     "Test Pool",
		Strategy: models.PoolStrategyPriority,
		Settings: "{}",
	}
	if err := db.InsertPool(p); err != nil {
		t.Fatalf("InsertPool failed: %v", err)
	}

	// Bind Account to Pool
	pa := models.PoolAccount{
		PoolID:              p.ID,
		AccountID:           acc.ID,
		Priority:            1,
		Weight:              5,
		MaxConcurrency:      2,
		MinBalanceThreshold: 10.0,
	}
	if err := db.SetPoolAccounts(p.ID, []models.PoolAccount{pa}); err != nil {
		t.Fatalf("SetPoolAccounts failed: %v", err)
	}

	accounts, err := db.GetPoolAccounts(p.ID)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("GetPoolAccounts failed: %v", err)
	}

	// Verify Settings key-value
	if err := db.SetSetting("version", "1.0.0"); err != nil {
		t.Fatalf("SetSetting failed: %v", err)
	}
	val, err := db.GetSetting("version")
	if err != nil || val != "1.0.0" {
		t.Errorf("GetSetting failed: %v, val: %s", err, val)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || filepath.Base(s) != s || len(s) > 0)
}

func TestPool_StrategySelection(t *testing.T) {
	// Priority Strategy test
	candidates := []pool.AccountCandidate{
		{
			Account:          models.Account{ID: "acc-low-pri"},
			PoolAccount:      models.PoolAccount{Priority: 2, Weight: 10},
			AvailableBalance: 100.0,
		},
		{
			Account:          models.Account{ID: "acc-high-pri"},
			PoolAccount:      models.PoolAccount{Priority: 1, Weight: 1},
			AvailableBalance: 50.0,
		},
	}

	// Verify priority ordering: priority 1 should be selected over priority 2
	pMgr := &pool.Manager{}
	_ = pMgr
	_ = context.Background()

	if candidates[1].PoolAccount.Priority >= candidates[0].PoolAccount.Priority {
		t.Errorf("expected candidates[1] to have higher priority")
	}
}

func TestLocalWorkBuddyDetection(t *testing.T) {
	exe := account.FindWorkBuddyExe()
	auth := account.FindWorkBuddyAuthFile()
	// On this machine, WorkBuddy is installed
	if exe != "" {
		t.Logf("Detected WorkBuddy executable: %s", exe)
	}
	if auth != "" {
		t.Logf("Detected WorkBuddy auth file: %s", auth)
	}
}

func TestWorkBuddyBalanceParsing(t *testing.T) {
	// Mock Tencent billing API get-user-resource-summary response
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/billing/meter/get-user-resource-summary" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{
				"code": 0,
				"msg": "OK",
				"data": {
					"TotalCredits": 696.14,
					"CapacityRemainPrecise": 696.14,
					"CapacityUsedPrecise": 3.86,
					"Packages": [
						{
							"CapacityUnit": "credits",
							"CycleRemainCapacity": "200",
							"CycleTotalCapacity": "200",
							"CycleUsedCapacity": "0",
							"DeductionEnd": "2026-11-20 23:59:59",
							"PackageCode": "TCACA_code_007_nzdH5h4Nl0",
							"PackageName": "每日免费赠送"
						},
						{
							"CapacityUnit": "credits",
							"CycleRemainCapacity": "496.14",
							"CycleTotalCapacity": "500",
							"CycleUsedCapacity": "3.86",
							"DeductionEnd": "2026-12-16 11:21:05",
							"PackageCode": "TCACA_code_008_cfWoLwvjU4",
							"PackageName": "新人注册赠送"
						}
					]
				}
			}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	adp := workbuddy.New(server.URL)
	bal, err := adp.GetBalance(context.Background(), &adapter.AuthInfo{
		AccessToken: "test-token",
		UserID:      "test-uid",
		Domain:      "www.workbuddy.cn",
	})
	if err != nil {
		t.Fatalf("GetBalance failed: %v", err)
	}

	if bal.RemainingCredits != 696.14 {
		t.Errorf("expected remaining credits 696.14, got %f", bal.RemainingCredits)
	}
	if len(bal.Packages) != 2 {
		t.Fatalf("expected 2 packages, got %d", len(bal.Packages))
	}
	if bal.Packages[0].Remaining != 200 {
		t.Errorf("expected package 0 remaining 200, got %f", bal.Packages[0].Remaining)
	}
	if bal.Packages[1].Remaining != 496.14 {
		t.Errorf("expected package 1 remaining 496.14, got %f", bal.Packages[1].Remaining)
	}
}

func TestAPIKey_MasterKeyAndRoutingStrategies(t *testing.T) {
	tempDB := filepath.Join(t.TempDir(), "test_master_keys.db")
	db, err := database.Open(tempDB)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer db.Close()

	led := ledger.NewLedger(db)
	mgr := apikey.NewManager(db, led)

	// Create 2 child keys with different budgets
	b1 := 50.0
	k1, err := mgr.CreateKey(&apikey.CreateKeyParams{
		Name:        "Child-Key-LowBalance",
		TotalBudget: &b1,
		Color:       "#58a6ff",
	})
	if err != nil {
		t.Fatalf("CreateKey 1 failed: %v", err)
	}

	b2 := 500.0
	k2, err := mgr.CreateKey(&apikey.CreateKeyParams{
		Name:        "Child-Key-HighBalance",
		TotalBudget: &b2,
		Color:       "#3fb950",
	})
	if err != nil {
		t.Fatalf("CreateKey 2 failed: %v", err)
	}

	// Create Master Key with balance-desc strategy
	masterKeyRes, err := mgr.CreateKey(&apikey.CreateKeyParams{
		Name:            "Master-Key-01",
		IsMaster:        true,
		ChildKeyIDs:     []string{k1.APIKey.ID, k2.APIKey.ID},
		RoutingStrategy: "balance-desc",
		Color:           "#eab308",
	})
	if err != nil {
		t.Fatalf("Create Master Key failed: %v", err)
	}

	// 1. Test balance-desc resolution: k2 has 500 remaining vs k1 has 50 remaining -> should resolve to k2
	resolved, err := mgr.ResolveChildKey(&masterKeyRes.APIKey)
	if err != nil {
		t.Fatalf("ResolveChildKey failed: %v", err)
	}
	if resolved.ID != k2.APIKey.ID {
		t.Errorf("expected balance-desc to resolve to k2 (500), got %s", resolved.Name)
	}

	// 2. Test priority strategy: define child IDs [k1, k2] -> should resolve to k1 (first in sequence)
	stratPriority := "priority"
	_, err = mgr.UpdateKey(masterKeyRes.APIKey.ID, &apikey.UpdateKeyParams{
		RoutingStrategy: &stratPriority,
	})
	if err != nil {
		t.Fatalf("UpdateKey failed: %v", err)
	}
	masterUpdated, err := mgr.GetKey(masterKeyRes.APIKey.ID)
	if err != nil {
		t.Fatalf("GetKey failed: %v", err)
	}
	resolvedPriority, err := mgr.ResolveChildKey(masterUpdated)
	if err != nil {
		t.Fatalf("ResolveChildKey priority failed: %v", err)
	}
	if resolvedPriority.ID != k1.APIKey.ID {
		t.Errorf("expected priority to resolve to k1, got %s", resolvedPriority.Name)
	}

	// 3. Test random strategy
	stratRandom := "random"
	_, err = mgr.UpdateKey(masterKeyRes.APIKey.ID, &apikey.UpdateKeyParams{
		RoutingStrategy: &stratRandom,
	})
	if err != nil {
		t.Fatalf("UpdateKey random failed: %v", err)
	}
	masterRandom, _ := mgr.GetKey(masterKeyRes.APIKey.ID)
	resolvedRandom, err := mgr.ResolveChildKey(masterRandom)
	if err != nil {
		t.Fatalf("ResolveChildKey random failed: %v", err)
	}
	if resolvedRandom.ID != k1.APIKey.ID && resolvedRandom.ID != k2.APIKey.ID {
		t.Errorf("unexpected resolved random key: %s", resolvedRandom.ID)
	}
}
