package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/security"
)

var (
	ErrAccountNotFound     = errors.New("account not found")
	ErrDuplicateAccount    = errors.New("account with this upstream UID already exists")
	ErrInvalidCredentials  = errors.New("invalid or empty credentials provided")
)

type Manager struct {
	db        *database.DB
	encryptor security.Encryptor
	adapters  map[string]adapter.Adapter

	// Serialized token refresh per account
	refreshMu   sync.Mutex
	accountLocks map[string]*sync.Mutex

	// Account in-memory state: cooldowns
	cooldownsMu sync.RWMutex
	cooldowns   map[string]time.Time // account_id -> cooldown_until
}

func NewManager(db *database.DB, enc security.Encryptor, adapters map[string]adapter.Adapter) *Manager {
	return &Manager{
		db:           db,
		encryptor:    enc,
		adapters:     adapters,
		accountLocks: make(map[string]*sync.Mutex),
		cooldowns:    make(map[string]time.Time),
	}
}

func (m *Manager) getAccountLock(accountID string) *sync.Mutex {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	lock, ok := m.accountLocks[accountID]
	if !ok {
		lock = &sync.Mutex{}
		m.accountLocks[accountID] = lock
	}
	return lock
}

// ImportPayload holds user-imported account credentials.
type ImportPayload struct {
	Name         string `json:"name"`
	Type         string `json:"type"`          // "personal", "enterprise"
	Region       string `json:"region"`        // "cn", "intl"
	Domain       string `json:"domain"`        // "www.workbuddy.cn", "www.workbuddy.ai"
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	UpstreamUID  string `json:"upstream_uid"`
	Group        string `json:"group"`
	Notes        string `json:"notes"`
	AdapterName  string `json:"adapter_name"`  // "workbuddy" or "mock"
}

// ImportAccount imports a user-provided account. If the upstream UID already exists,
// it updates the credentials and metadata to avoid duplicate balance calculations.
func (m *Manager) ImportAccount(payload *ImportPayload) (*models.Account, error) {
	if payload.AccessToken == "" && payload.RefreshToken == "" {
		return nil, ErrInvalidCredentials
	}
	if payload.UpstreamUID == "" {
		payload.UpstreamUID = "uid_" + uuid.New().String()[:8]
	}
	if payload.Name == "" {
		payload.Name = "Account-" + payload.UpstreamUID
	}
	if payload.Type == "" {
		payload.Type = "personal"
	}
	if payload.Region == "" {
		payload.Region = "cn"
	}
	if payload.AdapterName == "" {
		payload.AdapterName = "workbuddy"
	}

	domain := payload.Domain
	if domain == "" {
		if payload.Region == "intl" || payload.Region == "global" {
			domain = "www.workbuddy.ai"
		} else {
			domain = "www.workbuddy.cn"
		}
	} else {
		if strings.Contains(domain, ".ai") || strings.Contains(domain, ".com") || strings.Contains(domain, ".ca") {
			payload.Region = "intl"
		}
	}

	// Encrypt credentials at rest
	encAuth, err := m.encryptor.Encrypt([]byte(payload.AccessToken))
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt access token: %w", err)
	}

	var encRefresh []byte
	if payload.RefreshToken != "" {
		encRefresh, err = m.encryptor.Encrypt([]byte(payload.RefreshToken))
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt refresh token: %w", err)
		}
	}

	caps, _ := json.Marshal(map[string]interface{}{
		"adapter": payload.AdapterName,
		"domain":  domain,
	})

	// Check if already exists
	existing, err := m.db.GetAccountByUpstreamUID(payload.UpstreamUID)
	if err == nil && existing != nil {
		// Update existing
		existing.Name = payload.Name
		existing.Type = payload.Type
		existing.Region = payload.Region
		existing.AuthTokenEncrypted = encAuth
		existing.RefreshTokenEncrypted = encRefresh
		existing.Status = models.AccountStatusHealthy
		existing.Group = payload.Group
		existing.Notes = payload.Notes
		existing.Capabilities = string(caps)
		if err := m.db.UpdateAccount(existing); err != nil {
			return nil, err
		}
		return existing, nil
	}

	// Create new
	now := time.Now()
	acc := &models.Account{
		ID:                    uuid.New().String(),
		Name:                  payload.Name,
		Type:                  payload.Type,
		Region:                payload.Region,
		AuthTokenEncrypted:    encAuth,
		RefreshTokenEncrypted: encRefresh,
		Status:                models.AccountStatusHealthy,
		Capabilities:          string(caps),
		UpstreamUID:           payload.UpstreamUID,
		Group:                 payload.Group,
		Notes:                 payload.Notes,
		CreatedAt:             now,
		UpdatedAt:             now,
	}

	if err := m.db.InsertAccount(acc); err != nil {
		return nil, err
	}
	return acc, nil
}

// GetDecryptedAuth extracts valid AuthInfo for an account.
func (m *Manager) GetDecryptedAuth(acc *models.Account) (*adapter.AuthInfo, error) {
	tokenBytes, err := m.encryptor.Decrypt(acc.AuthTokenEncrypted)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt auth token: %w", err)
	}

	auth := &adapter.AuthInfo{
		AccessToken: string(tokenBytes),
		UserID:      acc.UpstreamUID,
	}

	var capMap map[string]interface{}
	if acc.Capabilities != "" {
		_ = json.Unmarshal([]byte(acc.Capabilities), &capMap)
	}
	if dom, ok := capMap["domain"].(string); ok && dom != "" {
		auth.Domain = dom
	} else if acc.Region == "intl" || acc.Region == "global" {
		auth.Domain = "www.workbuddy.ai"
	} else {
		auth.Domain = "www.workbuddy.cn"
	}
	return auth, nil
}

// RefreshTokenSerialized performs a thread-safe, serialised token refresh for an account.
// Merges concurrent callers into a single upstream refresh execution.
func (m *Manager) RefreshTokenSerialized(ctx context.Context, accountID string) (*models.Account, error) {
	lock := m.getAccountLock(accountID)
	lock.Lock()
	defer lock.Unlock()

	acc, err := m.db.GetAccountByID(accountID)
	if err != nil {
		return nil, err
	}

	if len(acc.RefreshTokenEncrypted) == 0 {
		m.db.UpdateAccountStatus(accountID, models.AccountStatusExpired)
		return nil, errors.New("no refresh token available for account; re-login required")
	}

	rfBytes, err := m.encryptor.Decrypt(acc.RefreshTokenEncrypted)
	if err != nil {
		return nil, fmt.Errorf("failed to decrypt refresh token: %w", err)
	}

	// Choose adapter
	adp := m.getAdapterForAccount(acc)
	if adp == nil {
		return nil, errors.New("adapter not found")
	}

	tokens, err := adp.RefreshToken(ctx, string(rfBytes))
	if err != nil {
		// Mark account as expired
		m.db.UpdateAccountStatus(accountID, models.AccountStatusExpired)
		return nil, fmt.Errorf("upstream token refresh failed: %w", err)
	}

	// Re-encrypt and save new token pair
	newAuthEnc, err := m.encryptor.Encrypt([]byte(tokens.AccessToken))
	if err != nil {
		return nil, err
	}

	acc.AuthTokenEncrypted = newAuthEnc
	if tokens.RefreshToken != "" {
		newRfEnc, err := m.encryptor.Encrypt([]byte(tokens.RefreshToken))
		if err == nil {
			acc.RefreshTokenEncrypted = newRfEnc
		}
	}
	acc.Status = models.AccountStatusHealthy
	if err := m.db.UpdateAccount(acc); err != nil {
		return nil, err
	}

	return acc, nil
}

func (m *Manager) SetAccountCooldown(accountID string, duration time.Duration) {
	m.cooldownsMu.Lock()
	defer m.cooldownsMu.Unlock()
	m.cooldowns[accountID] = time.Now().Add(duration)
}

func (m *Manager) IsInCooldown(accountID string) bool {
	m.cooldownsMu.RLock()
	defer m.cooldownsMu.RUnlock()
	until, ok := m.cooldowns[accountID]
	if !ok {
		return false
	}
	return time.Now().Before(until)
}

func (m *Manager) getAdapterForAccount(acc *models.Account) adapter.Adapter {
	var caps map[string]interface{}
	if err := json.Unmarshal([]byte(acc.Capabilities), &caps); err == nil {
		if adpName, ok := caps["adapter"].(string); ok {
			if a, exists := m.adapters[adpName]; exists {
				return a
			}
		}
	}
	return m.adapters["workbuddy"]
}

func (m *Manager) GetAdapter(acc *models.Account) adapter.Adapter {
	return m.getAdapterForAccount(acc)
}

func (m *Manager) ListAccounts() ([]models.Account, error) {
	return m.db.ListAccounts()
}

func (m *Manager) GetAccount(id string) (*models.Account, error) {
	return m.db.GetAccountByID(id)
}

func (m *Manager) DeleteAccount(id string) error {
	return m.db.DeleteAccount(id)
}

func (m *Manager) ToggleAccountStatus(id string, disable bool) error {
	status := models.AccountStatusHealthy
	if disable {
		status = models.AccountStatusDisabled
	}
	return m.db.UpdateAccountStatus(id, status)
}

func (m *Manager) UpdateAccountNotes(id string, notes string) error {
	return m.db.UpdateAccountNotes(id, notes)
}
