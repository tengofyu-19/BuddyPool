package pool

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
)

var (
	ErrPoolNotFound           = errors.New("pool not found")
	ErrNoEligibleAccount      = errors.New("no eligible account available in pool for this request")
	ErrConcurrencyLimitReached = errors.New("all eligible accounts reached concurrency limit")
	ErrBalanceExhausted       = errors.New("all eligible accounts have insufficient balance")
)

type AccountCandidate struct {
	Account         models.Account
	PoolAccount     models.PoolAccount
	AvailableBalance float64
	BalanceInfo     *adapter.BalanceInfo
	ActiveLeases    int
}

type BalanceCacheItem struct {
	Info      *adapter.BalanceInfo
	FetchedAt time.Time
}

// Manager manages Quota Pools and account routing.
type Manager struct {
	db             *database.DB
	accountMgr     *account.Manager
	ledger         *ledger.Ledger
	concurrencyMu  sync.Mutex
	activeLeases   map[string]int // account_id -> active count

	balanceCacheMu sync.RWMutex
	balanceCache   map[string]BalanceCacheItem // account_id -> cache
	cacheTTL       time.Duration
}

func NewManager(db *database.DB, accMgr *account.Manager, led *ledger.Ledger) *Manager {
	return &Manager{
		db:            db,
		accountMgr:    accMgr,
		ledger:        led,
		activeLeases:  make(map[string]int),
		balanceCache:  make(map[string]BalanceCacheItem),
		cacheTTL:      5 * time.Minute,
	}
}

// CreatePool creates a new quota pool.
func (m *Manager) CreatePool(name string, strategy models.PoolStrategy, settings map[string]interface{}) (*models.Pool, error) {
	settingsJSON, _ := json.Marshal(settings)
	p := &models.Pool{
		ID:       uuid.New().String(),
		Name:     name,
		Strategy: strategy,
		Settings: string(settingsJSON),
	}
	if err := m.db.InsertPool(p); err != nil {
		return nil, err
	}
	return p, nil
}

func (m *Manager) ListPools() ([]models.Pool, error) {
	return m.db.ListPools()
}

func (m *Manager) GetPool(id string) (*models.Pool, error) {
	return m.db.GetPoolByID(id)
}

func (m *Manager) UpdatePool(p *models.Pool) error {
	return m.db.UpdatePool(p)
}

func (m *Manager) DeletePool(id string) error {
	return m.db.DeletePool(id)
}

func (m *Manager) SetPoolAccounts(poolID string, accounts []models.PoolAccount) error {
	return m.db.SetPoolAccounts(poolID, accounts)
}

func (m *Manager) GetPoolAccounts(poolID string) ([]models.PoolAccount, error) {
	return m.db.GetPoolAccounts(poolID)
}

// GetCachedBalance retrieves cached balance or refreshes from upstream.
func (m *Manager) GetAccountBalance(ctx context.Context, acc *models.Account) (*adapter.BalanceInfo, error) {
	m.balanceCacheMu.RLock()
	item, ok := m.balanceCache[acc.ID]
	m.balanceCacheMu.RUnlock()

	if ok && time.Since(item.FetchedAt) < m.cacheTTL {
		return item.Info, nil
	}

	// Fetch from adapter
	auth, err := m.accountMgr.GetDecryptedAuth(acc)
	if err != nil {
		return nil, err
	}
	adp := m.accountMgr.GetAdapter(acc)
	info, err := adp.GetBalance(ctx, auth)
	if err != nil {
		// If balance failed (e.g. token expired), try refreshing token and retry once
		if refreshedAcc, refErr := m.accountMgr.RefreshTokenSerialized(ctx, acc.ID); refErr == nil && refreshedAcc != nil {
			if newAuth, aErr := m.accountMgr.GetDecryptedAuth(refreshedAcc); aErr == nil {
				if newInfo, bErr := adp.GetBalance(ctx, newAuth); bErr == nil {
					info = newInfo
					err = nil
				}
			}
		}
	}
	if err != nil {
		if ok {
			// Fallback to stale cached data if available
			return item.Info, nil
		}
		return nil, err
	}

	m.balanceCacheMu.Lock()
	m.balanceCache[acc.ID] = BalanceCacheItem{Info: info, FetchedAt: time.Now()}
	m.balanceCacheMu.Unlock()

	return info, nil
}

// InvalidateBalanceCache removes cached balance for an account so the next query fetches fresh data.
func (m *Manager) InvalidateBalanceCache(accountID string) {
	m.balanceCacheMu.Lock()
	delete(m.balanceCache, accountID)
	m.balanceCacheMu.Unlock()
}

// InvalidateAllBalanceCaches clears all cached account balances.
func (m *Manager) InvalidateAllBalanceCaches() {
	m.balanceCacheMu.Lock()
	m.balanceCache = make(map[string]BalanceCacheItem)
	m.balanceCacheMu.Unlock()
}

// RefreshAccountBalance invalidates cache and fetches fresh balance from upstream.
func (m *Manager) RefreshAccountBalance(ctx context.Context, acc *models.Account) (*adapter.BalanceInfo, error) {
	m.InvalidateBalanceCache(acc.ID)
	return m.GetAccountBalance(ctx, acc)
}

// AcquireConcurrencyLease increments in-flight lease for an account.
func (m *Manager) AcquireConcurrencyLease(accountID string, maxConcurrency int) bool {
	m.concurrencyMu.Lock()
	defer m.concurrencyMu.Unlock()

	current := m.activeLeases[accountID]
	if maxConcurrency > 0 && current >= maxConcurrency {
		return false
	}
	m.activeLeases[accountID] = current + 1
	return true
}

// ReleaseConcurrencyLease decrements in-flight lease for an account.
func (m *Manager) ReleaseConcurrencyLease(accountID string) {
	m.concurrencyMu.Lock()
	defer m.concurrencyMu.Unlock()

	if m.activeLeases[accountID] > 0 {
		m.activeLeases[accountID]--
	}
}

// GetAccountActiveLeases returns active lease count.
func (m *Manager) GetAccountActiveLeases(accountID string) int {
	m.concurrencyMu.Lock()
	defer m.concurrencyMu.Unlock()
	return m.activeLeases[accountID]
}

// AccountSelectOptions customizes account selection for session affinity and failover exclusions.
type AccountSelectOptions struct {
	PreferredAccountID string
	ExcludeAccountIDs  map[string]bool
	IsModelBlocked     func(accountID, model string) bool
}

// SelectAccount finds the optimal eligible account from the pool for the requested model.
func (m *Manager) SelectAccount(ctx context.Context, poolID string, requestedModel string) (*AccountCandidate, error) {
	return m.SelectAccountWithOptions(ctx, poolID, requestedModel, nil)
}

// SelectAccountWithOptions finds an eligible account honoring preferred affinity, exclusions, and model capability filters.
func (m *Manager) SelectAccountWithOptions(ctx context.Context, poolID string, requestedModel string, opts *AccountSelectOptions) (*AccountCandidate, error) {
	pool, err := m.db.GetPoolByID(poolID)
	if err != nil {
		return nil, ErrPoolNotFound
	}

	poolAccounts, err := m.db.GetPoolAccounts(poolID)
	if err != nil {
		return nil, err
	}
	if len(poolAccounts) == 0 {
		return nil, ErrNoEligibleAccount
	}

	var candidates []AccountCandidate
	var concurrencyFailures int
	var balanceFailures int

	for _, pa := range poolAccounts {
		if opts != nil {
			if opts.ExcludeAccountIDs != nil && opts.ExcludeAccountIDs[pa.AccountID] {
				continue
			}
			if opts.IsModelBlocked != nil && opts.IsModelBlocked(pa.AccountID, requestedModel) {
				continue
			}
		}

		acc, err := m.db.GetAccountByID(pa.AccountID)
		if err != nil {
			continue
		}

		// Filter 1: Enabled & Valid status
		if acc.Status == models.AccountStatusDisabled || acc.Status == models.AccountStatusExpired {
			continue
		}

		// Filter 2: Cooldown check (from 429 Retry-After)
		if m.accountMgr.IsInCooldown(acc.ID) {
			continue
		}

		// Filter 3: Concurrency check
		activeLeases := m.GetAccountActiveLeases(acc.ID)
		if pa.MaxConcurrency > 0 && activeLeases >= pa.MaxConcurrency {
			concurrencyFailures++
			continue
		}

		// Filter 4: Balance & Threshold check
		bal, err := m.GetAccountBalance(ctx, acc)
		if err != nil {
			// If balance unknown, don't assume infinite
			continue
		}

		reserved, _ := m.ledger.GetAccountReservedAmount(acc.ID)
		available := bal.RemainingCredits - reserved
		if available <= pa.MinBalanceThreshold {
			balanceFailures++
			continue
		}

		candidates = append(candidates, AccountCandidate{
			Account:          *acc,
			PoolAccount:      pa,
			AvailableBalance: available,
			BalanceInfo:      bal,
			ActiveLeases:     activeLeases,
		})
	}

	if len(candidates) == 0 {
		if concurrencyFailures > 0 {
			return nil, ErrConcurrencyLimitReached
		}
		if balanceFailures > 0 {
			return nil, ErrBalanceExhausted
		}
		return nil, ErrNoEligibleAccount
	}

	// Session affinity: if preferred account is healthy & eligible, keep it pinned to preserve upstream Prompt Cache
	if opts != nil && opts.PreferredAccountID != "" {
		for i := range candidates {
			if candidates[i].Account.ID == opts.PreferredAccountID {
				return &candidates[i], nil
			}
		}
	}

	// Apply selection strategy
	switch pool.Strategy {
	case models.PoolStrategyWeighted:
		return m.selectWeighted(candidates), nil
	case models.PoolStrategyExpiryFirst:
		return m.selectExpiryFirst(candidates), nil
	case models.PoolStrategyPriority:
		fallthrough
	default:
		return m.selectPriority(candidates), nil
	}
}

func (m *Manager) selectPriority(candidates []AccountCandidate) *AccountCandidate {
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].PoolAccount.Priority != candidates[j].PoolAccount.Priority {
			return candidates[i].PoolAccount.Priority < candidates[j].PoolAccount.Priority
		}
		// Tie-break: lowest active leases, then highest available balance
		if candidates[i].ActiveLeases != candidates[j].ActiveLeases {
			return candidates[i].ActiveLeases < candidates[j].ActiveLeases
		}
		return candidates[i].AvailableBalance > candidates[j].AvailableBalance
	})
	return &candidates[0]
}

func (m *Manager) selectWeighted(candidates []AccountCandidate) *AccountCandidate {
	totalWeight := 0
	for _, c := range candidates {
		w := c.PoolAccount.Weight
		if w <= 0 {
			w = 1
		}
		totalWeight += w
	}

	if totalWeight <= 0 {
		return &candidates[0]
	}

	r := rand.Intn(totalWeight)
	accum := 0
	for i := range candidates {
		w := candidates[i].PoolAccount.Weight
		if w <= 0 {
			w = 1
		}
		accum += w
		if r < accum {
			return &candidates[i]
		}
	}
	return &candidates[0]
}

func (m *Manager) selectExpiryFirst(candidates []AccountCandidate) *AccountCandidate {
	sort.Slice(candidates, func(i, j int) bool {
		expI := m.earliestExpiry(candidates[i].BalanceInfo)
		expJ := m.earliestExpiry(candidates[j].BalanceInfo)
		if expI == nil && expJ == nil {
			return candidates[i].AvailableBalance > candidates[j].AvailableBalance
		}
		if expI == nil {
			return false
		}
		if expJ == nil {
			return true
		}
		return expI.Before(*expJ)
	})
	return &candidates[0]
}

func (m *Manager) earliestExpiry(b *adapter.BalanceInfo) *time.Time {
	if b == nil || len(b.Packages) == 0 {
		return nil
	}
	var earliest *time.Time
	for _, p := range b.Packages {
		if p.ExpiresAt != nil && p.Remaining > 0 {
			if earliest == nil || p.ExpiresAt.Before(*earliest) {
				earliest = p.ExpiresAt
			}
		}
	}
	return earliest
}

// GetPoolOverview aggregates balance metrics across accounts in a pool (deduplicated).
func (m *Manager) GetPoolOverview(ctx context.Context, poolID string) (map[string]interface{}, error) {
	accounts, err := m.db.GetPoolAccounts(poolID)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var totalCredits, usedCredits, remainingCredits, reservedCredits float64

	for _, pa := range accounts {
		if seen[pa.AccountID] {
			continue
		}
		seen[pa.AccountID] = true

		acc, err := m.db.GetAccountByID(pa.AccountID)
		if err != nil {
			continue
		}

		bal, err := m.GetAccountBalance(ctx, acc)
		if err == nil && bal != nil {
			totalCredits += bal.TotalCredits
			usedCredits += bal.UsedCredits
			remainingCredits += bal.RemainingCredits
		}

		res, err := m.ledger.GetAccountReservedAmount(acc.ID)
		if err == nil {
			reservedCredits += res
		}
	}

	routableCredits := remainingCredits - reservedCredits
	if routableCredits < 0 {
		routableCredits = 0
	}

	return map[string]interface{}{
		"pool_id":          poolID,
		"account_count":    len(seen),
		"total_credits":    totalCredits,
		"used_credits":     usedCredits,
		"remaining_credits": remainingCredits,
		"reserved_credits": reservedCredits,
		"routable_credits": routableCredits,
		"refreshed_at":     time.Now(),
	}, nil
}
