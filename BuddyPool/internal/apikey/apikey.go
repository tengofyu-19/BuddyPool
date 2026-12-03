package apikey

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/security"
)

var (
	ErrInvalidKey       = errors.New("invalid or non-existent API key")
	ErrKeyRevoked       = errors.New("API key has been revoked")
	ErrKeyExpired       = errors.New("API key has expired")
	ErrBudgetExceeded   = errors.New("API key budget exceeded")
	ErrRateLimitRPM     = errors.New("rate limit exceeded: requests per minute")
	ErrRateLimitTPM     = errors.New("rate limit exceeded: tokens per minute")
	ErrModelNotAllowed  = errors.New("model not permitted by this API key")
)

type RateTracker struct {
	mu           sync.Mutex
	requestTimes []time.Time
	tokenTimes   []tokenEntry
}

type tokenEntry struct {
	time   time.Time
	tokens int64
}

// Manager handles API key generation, validation, rate limits, and budget tracking.
type Manager struct {
	db     *database.DB
	ledger *ledger.Ledger

	rateTrackersMu sync.RWMutex
	rateTrackers   map[string]*RateTracker // key_id -> tracker
}

func NewManager(db *database.DB, led *ledger.Ledger) *Manager {
	return &Manager{
		db:           db,
		ledger:       led,
		rateTrackers: make(map[string]*RateTracker),
	}
}

func (m *Manager) getRateTracker(keyID string) *RateTracker {
	m.rateTrackersMu.Lock()
	defer m.rateTrackersMu.Unlock()
	rt, ok := m.rateTrackers[keyID]
	if !ok {
		rt = &RateTracker{}
		m.rateTrackers[keyID] = rt
	}
	return rt
}

type CreateKeyParams struct {
	Name             string     `json:"name"`
	PoolIDs          []string   `json:"pool_ids"`
	ModelWhitelist   []string   `json:"model_whitelist"`
	TotalBudget      *float64   `json:"total_budget"`
	PeriodBudget     *float64   `json:"period_budget"`
	RPMLimit         *int64     `json:"rpm_limit"`
	TPMLimit         *int64     `json:"tpm_limit"`
	ConcurrencyLimit *int64     `json:"concurrency_limit"`
	ExpiresAt        *time.Time `json:"expires_at"`
	IsMaster         bool       `json:"is_master"`
	ChildKeyIDs      []string   `json:"child_key_ids"`
	RoutingStrategy  string     `json:"routing_strategy"` // "balance-desc", "priority", "random"
	Color            string     `json:"color"`
}

type CreatedKeyResult struct {
	APIKey   models.APIKey `json:"api_key"`
	PlainKey string        `json:"plain_key"` // Shown only once
}

// CreateKey provisions a new API key. Plaintext key is returned only once.
func (m *Manager) CreateKey(p *CreateKeyParams) (*CreatedKeyResult, error) {
	rawKey, prefix, hash, err := security.GenerateAPIKey()
	if err != nil {
		return nil, fmt.Errorf("failed to generate key: %w", err)
	}

	poolIDsJSON, _ := json.Marshal(p.PoolIDs)
	whitelistJSON, _ := json.Marshal(p.ModelWhitelist)

	childKeys := p.ChildKeyIDs
	if childKeys == nil {
		childKeys = []string{}
	}
	childKeysJSON, _ := json.Marshal(childKeys)

	routingStrategy := p.RoutingStrategy
	if routingStrategy == "" {
		routingStrategy = "balance-desc"
	}

	now := time.Now()
	key := models.APIKey{
		ID:               uuid.New().String(),
		Name:             p.Name,
		KeyHash:          hash,
		KeyPrefix:        prefix,
		PoolIDs:          string(poolIDsJSON),
		ModelWhitelist:   string(whitelistJSON),
		TotalBudget:      p.TotalBudget,
		PeriodBudget:     p.PeriodBudget,
		RPMLimit:         p.RPMLimit,
		TPMLimit:         p.TPMLimit,
		ConcurrencyLimit: p.ConcurrencyLimit,
		Status:           models.APIKeyStatusActive,
		ExpiresAt:        p.ExpiresAt,
		CreatedAt:        now,
		FullKey:          rawKey,
		IsMaster:         p.IsMaster,
		ChildKeyIDs:      string(childKeysJSON),
		RoutingStrategy:  routingStrategy,
		Color:            p.Color,
	}

	if err := m.db.InsertAPIKey(&key); err != nil {
		return nil, err
	}

	return &CreatedKeyResult{
		APIKey:   key,
		PlainKey: rawKey,
	}, nil
}

type UpdateKeyParams struct {
	Name             *string    `json:"name"`
	PoolIDs          *[]string  `json:"pool_ids"`
	ModelWhitelist   *[]string  `json:"model_whitelist"`
	TotalBudget      *float64   `json:"total_budget"`
	PeriodBudget     *float64   `json:"period_budget"`
	RPMLimit         *int64     `json:"rpm_limit"`
	TPMLimit         *int64     `json:"tpm_limit"`
	ConcurrencyLimit *int64     `json:"concurrency_limit"`
	ExpiresAt        *time.Time `json:"expires_at"`
	IsMaster         *bool      `json:"is_master"`
	ChildKeyIDs      *[]string  `json:"child_key_ids"`
	RoutingStrategy  *string    `json:"routing_strategy"`
	Color            *string    `json:"color"`
}

// UpdateKey updates properties of an existing API key.
func (m *Manager) UpdateKey(keyID string, p *UpdateKeyParams) (*models.APIKey, error) {
	key, err := m.db.GetAPIKeyByID(keyID)
	if err != nil {
		return nil, err
	}

	if p.Name != nil {
		key.Name = *p.Name
	}
	if p.PoolIDs != nil {
		bytes, _ := json.Marshal(*p.PoolIDs)
		key.PoolIDs = string(bytes)
	}
	if p.ModelWhitelist != nil {
		bytes, _ := json.Marshal(*p.ModelWhitelist)
		key.ModelWhitelist = string(bytes)
	}
	if p.TotalBudget != nil {
		key.TotalBudget = p.TotalBudget
	}
	if p.PeriodBudget != nil {
		key.PeriodBudget = p.PeriodBudget
	}
	if p.RPMLimit != nil {
		key.RPMLimit = p.RPMLimit
	}
	if p.TPMLimit != nil {
		key.TPMLimit = p.TPMLimit
	}
	if p.ConcurrencyLimit != nil {
		key.ConcurrencyLimit = p.ConcurrencyLimit
	}
	if p.ExpiresAt != nil {
		key.ExpiresAt = p.ExpiresAt
	}
	if p.IsMaster != nil {
		key.IsMaster = *p.IsMaster
	}
	if p.ChildKeyIDs != nil {
		bytes, _ := json.Marshal(*p.ChildKeyIDs)
		key.ChildKeyIDs = string(bytes)
	}
	if p.RoutingStrategy != nil {
		key.RoutingStrategy = *p.RoutingStrategy
	}
	if p.Color != nil {
		key.Color = *p.Color
	}

	if err := m.db.UpdateAPIKey(key); err != nil {
		return nil, err
	}
	return key, nil
}

// ResolveChildKey dispatches a master key to one of its child keys based on strategy.
func (m *Manager) ResolveChildKey(masterKey *models.APIKey) (*models.APIKey, error) {
	return m.ResolveChildKeyWithPreference(masterKey, "", nil)
}

// ResolveChildKeyWithPreference prioritizes preferredChildID for session affinity if it remains active,
// non-excluded, and within budget, otherwise falling back to the master key's configured strategy:
// - "balance-desc": assigns request to child key with the highest remaining budget
// - "priority": assigns request in the defined priority sequence of child keys
// - "random": randomly selects among available active child keys
func (m *Manager) ResolveChildKeyWithPreference(masterKey *models.APIKey, preferredChildID string, excludeChildIDs map[string]bool) (*models.APIKey, error) {
	if !masterKey.IsMaster {
		return masterKey, nil
	}

	var childIDs []string
	if err := json.Unmarshal([]byte(masterKey.ChildKeyIDs), &childIDs); err != nil || len(childIDs) == 0 {
		return nil, fmt.Errorf("master API key '%s' has no child keys configured", masterKey.Name)
	}

	now := time.Now()
	type candidate struct {
		key       models.APIKey
		remaining float64
	}

	var candidates []candidate
	for _, id := range childIDs {
		if excludeChildIDs != nil && excludeChildIDs[id] {
			continue
		}
		child, err := m.db.GetAPIKeyByID(id)
		if err != nil || child == nil {
			continue
		}
		if child.IsMaster {
			continue // Prevent recursion
		}
		if child.Status != models.APIKeyStatusActive {
			continue
		}
		if child.ExpiresAt != nil && now.After(*child.ExpiresAt) {
			continue
		}
		consumed, _ := m.ledger.GetKeyConsumedBudget(child.ID)
		if child.TotalBudget != nil && consumed >= *child.TotalBudget {
			continue // Budget exhausted
		}

		rem := 1e12
		if child.TotalBudget != nil {
			rem = *child.TotalBudget - consumed
			if rem < 0 {
				rem = 0
			}
		}
		candidates = append(candidates, candidate{key: *child, remaining: rem})
	}

	if len(candidates) == 0 {
		return nil, fmt.Errorf("all child keys under master API key '%s' are unavailable or budget-exhausted", masterKey.Name)
	}

	if preferredChildID != "" {
		for i := range candidates {
			if candidates[i].key.ID == preferredChildID {
				return &candidates[i].key, nil
			}
		}
	}

	strategy := masterKey.RoutingStrategy
	if strategy == "" {
		strategy = "balance-desc"
	}

	switch strategy {
	case "random":
		idx := rand.Intn(len(candidates))
		return &candidates[idx].key, nil
	case "priority":
		return &candidates[0].key, nil
	case "balance-desc":
		fallthrough
	default:
		sort.SliceStable(candidates, func(i, j int) bool {
			return candidates[i].remaining > candidates[j].remaining
		})
		return &candidates[0].key, nil
	}
}

// AuthenticateKey validates an incoming raw API key against stored hashes and enforces budget and limits.
func (m *Manager) AuthenticateKey(rawKey string) (*models.APIKey, error) {
	if len(rawKey) < 12 {
		return nil, ErrInvalidKey
	}

	prefix := rawKey[:11]
	candidates, err := m.db.GetAPIKeyByPrefix(prefix)
	if err != nil || len(candidates) == 0 {
		return nil, ErrInvalidKey
	}

	var matched *models.APIKey
	for _, c := range candidates {
		if security.VerifyAPIKey(rawKey, c.KeyHash) {
			matched = &c
			break
		}
	}

	if matched == nil {
		return nil, ErrInvalidKey
	}

	// Check status
	if matched.Status == models.APIKeyStatusRevoked {
		return nil, ErrKeyRevoked
	}
	if matched.Status == models.APIKeyStatusExpired || (matched.ExpiresAt != nil && time.Now().After(*matched.ExpiresAt)) {
		m.db.UpdateAPIKeyStatus(matched.ID, models.APIKeyStatusExpired)
		return nil, ErrKeyExpired
	}

	// Check Budget limit
	if matched.TotalBudget != nil {
		consumed, err := m.ledger.GetKeyConsumedBudget(matched.ID)
		if err == nil && consumed >= *matched.TotalBudget {
			return nil, ErrBudgetExceeded
		}
	}

	// Check Rate limit (RPM)
	if matched.RPMLimit != nil && *matched.RPMLimit > 0 {
		tracker := m.getRateTracker(matched.ID)
		tracker.mu.Lock()
		now := time.Now()
		cutoff := now.Add(-1 * time.Minute)

		var recent []time.Time
		for _, t := range tracker.requestTimes {
			if t.After(cutoff) {
				recent = append(recent, t)
			}
		}
		if int64(len(recent)) >= *matched.RPMLimit {
			tracker.mu.Unlock()
			return nil, ErrRateLimitRPM
		}
		tracker.requestTimes = append(recent, now)
		tracker.mu.Unlock()
	}

	return matched, nil
}

// RecordTokenUsage records token consumption for TPM tracking.
func (m *Manager) RecordTokenUsage(keyID string, tokens int64) {
	tracker := m.getRateTracker(keyID)
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)

	var recent []tokenEntry
	for _, entry := range tracker.tokenTimes {
		if entry.time.After(cutoff) {
			recent = append(recent, entry)
		}
	}
	recent = append(recent, tokenEntry{time: now, tokens: tokens})
	tracker.tokenTimes = recent
}

// CheckModelAllowed verifies whether a model is within the key's allowed whitelist.
func (m *Manager) CheckModelAllowed(key *models.APIKey, model string) bool {
	var whitelist []string
	if err := json.Unmarshal([]byte(key.ModelWhitelist), &whitelist); err != nil || len(whitelist) == 0 {
		return true // Empty whitelist = all models allowed
	}
	for _, allowed := range whitelist {
		if allowed == "*" || allowed == model {
			return true
		}
	}
	return false
}

// RotateKey invalidates the existing secret and generates a new secret for the key.
func (m *Manager) RotateKey(keyID string) (string, error) {
	key, err := m.db.GetAPIKeyByID(keyID)
	if err != nil {
		return "", err
	}

	rawKey, prefix, hash, err := security.GenerateAPIKey()
	if err != nil {
		return "", err
	}

	key.KeyHash = hash
	key.KeyPrefix = prefix
	// Delete old and re-insert or update
	if err := m.db.DeleteAPIKey(keyID); err != nil {
		return "", err
	}
	if err := m.db.InsertAPIKey(key); err != nil {
		return "", err
	}

	return rawKey, nil
}

func (m *Manager) RevokeKey(keyID string) error {
	return m.db.UpdateAPIKeyStatus(keyID, models.APIKeyStatusRevoked)
}

func (m *Manager) DeleteKey(keyID string) error {
	m.rateTrackersMu.Lock()
	delete(m.rateTrackers, keyID)
	m.rateTrackersMu.Unlock()
	return m.db.DeleteAPIKey(keyID)
}

func (m *Manager) ListKeys() ([]models.APIKey, error) {
	return m.db.ListAPIKeys()
}

func (m *Manager) GetKey(id string) (*models.APIKey, error) {
	return m.db.GetAPIKeyByID(id)
}

// GetKeyQuotaInfo provides self-query data for an API key.
// Explicitly distinguishes key budget from pool shared balance.
func (m *Manager) GetKeyQuotaInfo(key *models.APIKey) (map[string]interface{}, error) {
	consumed, _ := m.ledger.GetKeyConsumedBudget(key.ID)

	var remainingBudget *float64
	if key.TotalBudget != nil {
		rem := *key.TotalBudget - consumed
		if rem < 0 {
			rem = 0
		}
		remainingBudget = &rem
	}

	var pools []string
	_ = json.Unmarshal([]byte(key.PoolIDs), &pools)

	var modelsList []string
	_ = json.Unmarshal([]byte(key.ModelWhitelist), &modelsList)

	var childIDs []string
	if key.IsMaster && key.ChildKeyIDs != "" {
		_ = json.Unmarshal([]byte(key.ChildKeyIDs), &childIDs)
	}

	return map[string]interface{}{
		"key_id":            key.ID,
		"key_name":          key.Name,
		"status":            key.Status,
		"total_budget":      key.TotalBudget,
		"consumed_budget":   consumed,
		"remaining_budget":  remainingBudget,
		"budget_unit":       "credits",
		"bound_pools":       pools,
		"model_whitelist":   modelsList,
		"rpm_limit":         key.RPMLimit,
		"tpm_limit":         key.TPMLimit,
		"concurrency_limit": key.ConcurrencyLimit,
		"expires_at":        key.ExpiresAt,
		"is_master":         key.IsMaster,
		"child_key_ids":     childIDs,
		"routing_strategy":  key.RoutingStrategy,
		"color":             key.Color,
		"notice":            "Remaining budget is your personal allocation. Shared pools may have separate balance constraints.",
	}, nil
}

// AddKeyBudget increases the total budget of the specified API key.
func (m *Manager) AddKeyBudget(keyID string, addAmount float64) (*models.APIKey, error) {
	key, err := m.db.GetAPIKeyByID(keyID)
	if err != nil {
		return nil, err
	}

	consumed, _ := m.ledger.GetKeyConsumedBudget(keyID)
	if key.TotalBudget == nil {
		newBudget := consumed + addAmount
		key.TotalBudget = &newBudget
	} else {
		newBudget := *key.TotalBudget + addAmount
		key.TotalBudget = &newBudget
	}

	if err := m.db.UpdateAPIKeyBudget(key.ID, key.TotalBudget); err != nil {
		return nil, err
	}
	return key, nil
}

// ResetKeyBudget sets or refreshes the remaining budget for the specified API key.
// If targetRemaining > 0, sets total_budget = consumed + targetRemaining.
// If targetRemaining == 0, restores remaining budget equal to previous budget or 100 default.
// If targetRemaining < 0, clears budget limit (unlimited).
func (m *Manager) ResetKeyBudget(keyID string, targetRemaining float64) (*models.APIKey, error) {
	key, err := m.db.GetAPIKeyByID(keyID)
	if err != nil {
		return nil, err
	}

	consumed, _ := m.ledger.GetKeyConsumedBudget(keyID)
	if targetRemaining < 0 {
		key.TotalBudget = nil
	} else if targetRemaining > 0 {
		newBudget := consumed + targetRemaining
		key.TotalBudget = &newBudget
	} else {
		baseBudget := 100.0
		if key.TotalBudget != nil && *key.TotalBudget > 0 {
			baseBudget = *key.TotalBudget
		}
		newBudget := consumed + baseBudget
		key.TotalBudget = &newBudget
	}

	if err := m.db.UpdateAPIKeyBudget(key.ID, key.TotalBudget); err != nil {
		return nil, err
	}
	return key, nil
}

// GetKeyUsageDetails retrieves comprehensive usage statistics and recent requests for the key.
func (m *Manager) GetKeyUsageDetails(keyID string) (map[string]interface{}, error) {
	key, err := m.db.GetAPIKeyByID(keyID)
	if err != nil {
		return nil, err
	}

	quotaInfo, _ := m.GetKeyQuotaInfo(key)
	stats, _ := m.db.GetKeyUsageStats(keyID)
	recentReqs, _ := m.db.ListRequestsByKey(keyID, 15)

	return map[string]interface{}{
		"key":             key,
		"quota":           quotaInfo,
		"stats":           stats,
		"recent_requests": recentReqs,
	}, nil
}
