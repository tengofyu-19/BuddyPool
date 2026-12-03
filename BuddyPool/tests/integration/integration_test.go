package integration

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/mock"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/checkin"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/pool"
	"github.com/nicegui/buddypool/internal/router"
	"github.com/nicegui/buddypool/internal/security"
)

func setupTestEnvironment(t *testing.T) (*database.DB, *account.Manager, *pool.Manager, *apikey.Manager, *ledger.Ledger, *router.Router, *mock.MockAdapter, *checkin.Scheduler) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "buddypool_test.db")

	db, err := database.Open(dbPath)
	if err != nil {
		t.Fatalf("failed to open database: %v", err)
	}

	enc, _ := security.NewAESGCMEncryptor("test-aes-key-salt")
	mockAdp := mock.NewMockAdapter()
	adapters := map[string]adapter.Adapter{
		"mock":      mockAdp,
		"workbuddy": mockAdp,
	}

	accMgr := account.NewManager(db, enc, adapters)
	led := ledger.NewLedger(db)
	poolMgr := pool.NewManager(db, accMgr, led)
	keyMgr := apikey.NewManager(db, led)
	rtr := router.NewRouter(accMgr, poolMgr, keyMgr, led)
	sch := checkin.NewScheduler(db, accMgr, "Asia/Shanghai")

	return db, accMgr, poolMgr, keyMgr, led, rtr, mockAdp, sch
}

// 1. Minimum closed-loop test
// 接入账号 → 查询额度 → 查询模型 → 发起一次请求 → 获取响应和用量
func TestMinimumClosedLoop(t *testing.T) {
	db, accMgr, poolMgr, keyMgr, _, rtr, mockAdp, _ := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	// 1.1 接入账号
	accPayload := &account.ImportPayload{
		Name:         "ClosedLoop-Account",
		Type:         "personal",
		Region:       "cn",
		AccessToken:  "mock-token-1",
		RefreshToken: "mock-refresh-1",
		UpstreamUID:  "uid_closed_loop_001",
		AdapterName:  "mock",
	}
	acc, err := accMgr.ImportAccount(accPayload)
	if err != nil {
		t.Fatalf("ImportAccount failed: %v", err)
	}

	// 1.2 创建额度池并关联账号
	p, err := poolMgr.CreatePool("Pool-ClosedLoop", models.PoolStrategyPriority, nil)
	if err != nil {
		t.Fatalf("CreatePool failed: %v", err)
	}
	err = poolMgr.SetPoolAccounts(p.ID, []models.PoolAccount{
		{
			PoolID:              p.ID,
			AccountID:           acc.ID,
			Priority:            1,
			Weight:              10,
			MaxConcurrency:      5,
			MinBalanceThreshold: 0.0,
		},
	})
	if err != nil {
		t.Fatalf("SetPoolAccounts failed: %v", err)
	}

	// 1.3 查询额度
	bal, err := poolMgr.GetAccountBalance(ctx, acc)
	if err != nil {
		t.Fatalf("GetAccountBalance failed: %v", err)
	}
	if bal.RemainingCredits <= 0 {
		t.Fatalf("expected positive remaining credits, got %v", bal.RemainingCredits)
	}

	// 1.4 查询可用模型
	modelsList, err := mockAdp.ListModels(ctx, nil)
	if err != nil {
		t.Fatalf("ListModels failed: %v", err)
	}
	if len(modelsList) == 0 {
		t.Fatalf("expected non-empty model list")
	}

	// 1.5 创建 API Key
	keyRes, err := keyMgr.CreateKey(&apikey.CreateKeyParams{
		Name:    "Test-Gateway-Key",
		PoolIDs: []string{p.ID},
	})
	if err != nil {
		t.Fatalf("CreateKey failed: %v", err)
	}

	// 1.6 发起一次请求
	req := &adapter.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []adapter.ChatMessage{
			{Role: "user", Content: "Hello BuddyPool!"},
		},
		Stream: false,
	}
	chatResp, reqRecord, err := rtr.ForwardChat(ctx, &keyRes.APIKey, req)
	if err != nil {
		t.Fatalf("ForwardChat failed: %v", err)
	}

	// 1.7 获取响应和用量验证
	if len(chatResp.Choices) == 0 || chatResp.Choices[0].Message.Content == "" {
		t.Errorf("empty chat response received")
	}
	if chatResp.Usage == nil || chatResp.Usage.TotalTokens == nil {
		t.Errorf("missing token usage in response")
	}
	if reqRecord.Status != models.RequestStatusSuccess {
		t.Errorf("expected request status success, got %v", reqRecord.Status)
	}
	if reqRecord.UpstreamCreditsConsumed == nil || *reqRecord.UpstreamCreditsConsumed <= 0 {
		t.Errorf("expected non-zero settled credits")
	}
	if reqRecord.UsageSource != models.UsageSourceReported {
		t.Errorf("expected usage source reported, got %v", reqRecord.UsageSource)
	}
}

// 2. Account Deduplication & Serialized Token Refresh
func TestAccountDeduplicationAndSerializedRefresh(t *testing.T) {
	db, accMgr, _, _, _, _, _, _ := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	// Import first time
	p1 := &account.ImportPayload{
		Name:         "Account-A",
		AccessToken:  "token-v1",
		RefreshToken: "refresh-v1",
		UpstreamUID:  "uid_duplicate_test",
		AdapterName:  "mock",
	}
	acc1, err := accMgr.ImportAccount(p1)
	if err != nil {
		t.Fatalf("first import failed: %v", err)
	}

	// Import second time with same UpstreamUID (updates rather than creates duplicate row)
	p2 := &account.ImportPayload{
		Name:         "Account-A-Renamed",
		AccessToken:  "token-v2",
		RefreshToken: "refresh-v2",
		UpstreamUID:  "uid_duplicate_test",
		AdapterName:  "mock",
	}
	acc2, err := accMgr.ImportAccount(p2)
	if err != nil {
		t.Fatalf("second import failed: %v", err)
	}

	if acc1.ID != acc2.ID {
		t.Errorf("expected duplicate UID to update same account ID, got %s and %s", acc1.ID, acc2.ID)
	}

	// Verify all accounts list count is 1
	all, _ := accMgr.ListAccounts()
	if len(all) != 1 {
		t.Errorf("expected 1 account after deduplication, got %d", len(all))
	}

	// Test Serialized Token Refresh
	refreshed, err := accMgr.RefreshTokenSerialized(ctx, acc1.ID)
	if err != nil {
		t.Fatalf("RefreshTokenSerialized failed: %v", err)
	}
	if refreshed.Status != models.AccountStatusHealthy {
		t.Errorf("expected healthy account status after refresh, got %v", refreshed.Status)
	}
}

// 3. Check-in Idempotency and Anti-duplicate Execution
func TestCheckinIdempotency(t *testing.T) {
	db, accMgr, _, _, _, _, mockAdp, sch := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	acc, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name:         "Checkin-Test-Account",
		AccessToken:  "tk",
		RefreshToken: "rt",
		UpstreamUID:  "uid_checkin_001",
		AdapterName:  "mock",
	})

	// Execution 1: First check-in of the day
	out1, err := sch.ExecuteCheckin(ctx, acc.ID)
	if err != nil {
		t.Fatalf("first checkin failed: %v", err)
	}
	if out1.Status != checkin.StatusSuccess {
		t.Fatalf("expected StatusSuccess, got %v", out1.Status)
	}

	// Execution 2: Repeated check-in attempt on same date
	out2, err := sch.ExecuteCheckin(ctx, acc.ID)
	if err != nil {
		t.Fatalf("second checkin failed: %v", err)
	}
	if out2.Status != checkin.StatusAlreadyDone {
		t.Errorf("expected StatusAlreadyDone on repeated check-in, got %v", out2.Status)
	}
	if mockAdp.CheckinCalls > 1 {
		t.Errorf("expected upstream DoCheckin to be called only once, but called %d times", mockAdp.CheckinCalls)
	}
}

// 4. Failover routing: Account A out of quota -> routes to Account B
func TestFailoverWhenAccountQuotaExhausted(t *testing.T) {
	db, accMgr, poolMgr, keyMgr, _, rtr, _, _ := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	// Account A: Remaining quota 0
	accA, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name:        "Account-Zero-Balance",
		AccessToken: "tkA",
		UpstreamUID: "uid_A",
		AdapterName: "mock",
	})

	// Account B: Healthy balance
	accB, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name:        "Account-Good-Balance",
		AccessToken: "tkB",
		UpstreamUID: "uid_B",
		AdapterName: "mock",
	})

	// Put both in same pool; Account A has priority 1, Account B has priority 2
	p, _ := poolMgr.CreatePool("Failover-Pool", models.PoolStrategyPriority, nil)
	_ = poolMgr.SetPoolAccounts(p.ID, []models.PoolAccount{
		{PoolID: p.ID, AccountID: accA.ID, Priority: 1, MaxConcurrency: 5, MinBalanceThreshold: 5000.0}, // Exceeds mock balance
		{PoolID: p.ID, AccountID: accB.ID, Priority: 2, MaxConcurrency: 5, MinBalanceThreshold: 0.0},
	})

	keyRes, _ := keyMgr.CreateKey(&apikey.CreateKeyParams{
		Name:    "Failover-Key",
		PoolIDs: []string{p.ID},
	})

	req := &adapter.ChatRequest{
		Model: "deepseek-v4.1-flash",
		Messages: []adapter.ChatMessage{
			{Role: "user", Content: "Test Failover"},
		},
	}

	resp, _, err := rtr.ForwardChat(ctx, &keyRes.APIKey, req)
	if err != nil {
		t.Fatalf("ForwardChat failed: %v", err)
	}
	if resp == nil {
		t.Fatalf("expected non-nil response from failover account B")
	}
}

// 5. Shared Account across multiple Keys & Pools with Atomic Reservation
func TestSharedAccountAtomicReservation(t *testing.T) {
	db, accMgr, poolMgr, keyMgr, led, rtr, _, _ := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	// Single upstream account
	acc, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name:        "Shared-Master-Account",
		AccessToken: "tk-master",
		UpstreamUID: "uid_shared_master",
		AdapterName: "mock",
	})

	// Pool 1 and Pool 2 both share this account
	p1, _ := poolMgr.CreatePool("Pool-Alpha", models.PoolStrategyPriority, nil)
	p2, _ := poolMgr.CreatePool("Pool-Beta", models.PoolStrategyPriority, nil)

	_ = poolMgr.SetPoolAccounts(p1.ID, []models.PoolAccount{{PoolID: p1.ID, AccountID: acc.ID, Priority: 1, MaxConcurrency: 10}})
	_ = poolMgr.SetPoolAccounts(p2.ID, []models.PoolAccount{{PoolID: p2.ID, AccountID: acc.ID, Priority: 1, MaxConcurrency: 10}})

	// Key 1 bound to Pool 1, Key 2 bound to Pool 2
	k1, _ := keyMgr.CreateKey(&apikey.CreateKeyParams{Name: "Key-Alpha", PoolIDs: []string{p1.ID}})
	k2, _ := keyMgr.CreateKey(&apikey.CreateKeyParams{Name: "Key-Beta", PoolIDs: []string{p2.ID}})

	// Run concurrent requests from Key 1 and Key 2
	var wg sync.WaitGroup
	var errCount int
	var errMu sync.Mutex

	for i := 0; i < 5; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req := &adapter.ChatRequest{Model: "deepseek-v4.1-flash", Messages: []adapter.ChatMessage{{Role: "user", Content: "Hi from Key 1"}}}
			_, _, err := rtr.ForwardChat(ctx, &k1.APIKey, req)
			if err != nil {
				errMu.Lock()
				errCount++
				errMu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			req := &adapter.ChatRequest{Model: "deepseek-v4.1-flash", Messages: []adapter.ChatMessage{{Role: "user", Content: "Hi from Key 2"}}}
			_, _, err := rtr.ForwardChat(ctx, &k2.APIKey, req)
			if err != nil {
				errMu.Lock()
				errCount++
				errMu.Unlock()
			}
		}()
	}

	wg.Wait()

	if errCount > 0 {
		t.Errorf("encountered %d errors during concurrent shared-pool requests", errCount)
	}

	// Verify ledger: both keys recorded distinct requests, but account in-flight reserved is 0 now
	res, _ := led.GetAccountReservedAmount(acc.ID)
	if res != 0 {
		t.Errorf("expected 0 active reservations after all requests settled, got %v", res)
	}
}

// 6. 429 Rate Limit Cooldown Enforcement
func TestRateLimitCooldownEnforcement(t *testing.T) {
	db, accMgr, poolMgr, keyMgr, _, rtr, mockAdp, _ := setupTestEnvironment(t)
	defer db.Close()

	ctx := context.Background()

	acc, _ := accMgr.ImportAccount(&account.ImportPayload{
		Name:        "Account-RateLimited",
		AccessToken: "tk",
		UpstreamUID: "uid_429",
		AdapterName: "mock",
	})
	p, _ := poolMgr.CreatePool("Pool-429", models.PoolStrategyPriority, nil)
	_ = poolMgr.SetPoolAccounts(p.ID, []models.PoolAccount{{PoolID: p.ID, AccountID: acc.ID, Priority: 1}})
	keyRes, _ := keyMgr.CreateKey(&apikey.CreateKeyParams{Name: "Key-429", PoolIDs: []string{p.ID}})

	// Tell mock adapter to return 429 on ChatCompletion
	mockAdp.ShouldRateLimitChat = true
	mockAdp.RateLimitDuration = 10 * time.Second

	req := &adapter.ChatRequest{Model: "deepseek-v4.1-flash", Messages: []adapter.ChatMessage{{Role: "user", Content: "429 Test"}}}
	_, _, err := rtr.ForwardChat(ctx, &keyRes.APIKey, req)
	if err == nil {
		t.Fatalf("expected ForwardChat to fail on 429")
	}

	// Verify account was marked in cooldown
	if !accMgr.IsInCooldown(acc.ID) {
		t.Errorf("expected account to be in cooldown after 429")
	}
}

// 7. Crash Recovery: Orphaned In-flight Reservations
func TestOrphanedReservationRecovery(t *testing.T) {
	db, _, _, _, led, _, _, _ := setupTestEnvironment(t)
	defer db.Close()

	// Simulate an un-settled reservation left behind by an abrupt crash
	_ = db.InsertReservation(&models.Reservation{
		ID:        "hanging-res-123",
		RequestID: "req-hanging-1",
		KeyID:     "key-1",
		AccountID: "acc-1",
		Amount:    1.5,
		Unit:      "credits",
		Status:    models.ReservationStatusReserved, // Still marked reserved
		CreatedAt: time.Now().Add(-10 * time.Minute),
	})

	recovered, err := led.RecoverOrphaned()
	if err != nil {
		t.Fatalf("RecoverOrphaned failed: %v", err)
	}
	if recovered < 1 {
		t.Errorf("expected at least 1 recovered reservation, got %d", recovered)
	}

	// Verify that account active reserved sum excludes orphaned
	activeReserved, _ := led.GetAccountReservedAmount("acc-1")
	if activeReserved != 0.0 {
		t.Errorf("expected active reserved sum 0 after orphan recovery, got %v", activeReserved)
	}
}

// 8. Key Revocation immediately blocks new requests
func TestKeyRevocationImmediatelyBlocks(t *testing.T) {
	db, _, _, keyMgr, _, _, _, _ := setupTestEnvironment(t)
	defer db.Close()

	keyRes, _ := keyMgr.CreateKey(&apikey.CreateKeyParams{Name: "To-Be-Revoked-Key"})
	plainKey := keyRes.PlainKey

	// Verify authenticates while active
	k, err := keyMgr.AuthenticateKey(plainKey)
	if err != nil || k == nil {
		t.Fatalf("expected active key to authenticate: %v", err)
	}

	// Revoke key
	_ = keyMgr.RevokeKey(keyRes.APIKey.ID)

	// Verify authentication now fails immediately
	_, err = keyMgr.AuthenticateKey(plainKey)
	if err != apikey.ErrKeyRevoked {
		t.Errorf("expected ErrKeyRevoked, got %v", err)
	}
}
