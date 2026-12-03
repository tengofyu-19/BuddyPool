package router

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/adapter"
)

const (
	DefaultSessionAffinityTTL     = 15 * time.Minute
	DefaultModelUnsupportedNegTTL = 6 * time.Hour
)

// Fixed namespace UUIDv5 seed for deriving standard RFC 4122 UUIDs deterministically.
var buddyPoolConvNamespace = uuid.MustParse("7c9e6679-7425-40de-944b-e07fc1f90ae7")

type sessionAffinityEntry struct {
	SubKeyID               string
	AccountID              string
	UpstreamConversationID string
	Epoch                  int
	ExpiresAt              time.Time
}

type unsupportedModelKey struct {
	AccountID string
	Model     string
}

// SessionAffinityManager maintains sliding-TTL session bindings and model capability negative cache.
type SessionAffinityManager struct {
	mu              sync.Mutex
	affinityTTL     time.Duration
	entries         map[string]*sessionAffinityEntry
	unsupported     map[unsupportedModelKey]time.Time
	lastCleanupTime time.Time
}

// NewSessionAffinityManager creates a SessionAffinityManager with default 15m sliding TTL.
func NewSessionAffinityManager(ttl time.Duration) *SessionAffinityManager {
	if ttl <= 0 {
		ttl = DefaultSessionAffinityTTL
	}
	return &SessionAffinityManager{
		affinityTTL:     ttl,
		entries:         make(map[string]*sessionAffinityEntry),
		unsupported:     make(map[unsupportedModelKey]time.Time),
		lastCleanupTime: time.Now(),
	}
}

// SetTTL overrides the sliding TTL (useful for deterministic unit testing).
func (m *SessionAffinityManager) SetTTL(ttl time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ttl > 0 {
		m.affinityTTL = ttl
	}
}

// DeriveConversationUUID generates a standard RFC 4122 UUIDv5 (8-4-4-4-12) deterministically
// from session fingerprint, account ID, and failover epoch.
func DeriveConversationUUID(fingerprint, accountID string, epoch int) string {
	seed := fmt.Sprintf("%s|%s|%d", fingerprint, accountID, epoch)
	return uuid.NewSHA1(buddyPoolConvNamespace, []byte(seed)).String()
}

// deterministicContentString produces a byte-stable representation of string or multimodal []interface{} content.
func deterministicContentString(v interface{}) string {
	if v == nil {
		return ""
	}
	switch val := v.(type) {
	case string:
		return val
	default:
		// Go's encoding/json sorts map keys lexicographically, guaranteeing deterministic serialization
		// for nested multimodal content blocks (e.g. [{"type":"text","text":"..."}, ...]).
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprintf("%v", val)
		}
		return string(b)
	}
}

// BuildSessionFingerprint extracts a stable session identifier across multi-turn requests:
// Priority 1: req.PromptCacheKey
// Priority 2: explicitSessionHeader (X-Session-ID / X-Conversation-ID)
// Priority 3: SHA-256 of system/developer prompt(s) + first user message (multimodal-safe)
func (m *SessionAffinityManager) BuildSessionFingerprint(explicitSessionHeader string, req *adapter.ChatRequest) string {
	if req != nil && strings.TrimSpace(req.PromptCacheKey) != "" {
		return "pk:" + strings.TrimSpace(req.PromptCacheKey)
	}
	if strings.TrimSpace(explicitSessionHeader) != "" {
		return "hdr:" + strings.TrimSpace(explicitSessionHeader)
	}

	var sb strings.Builder
	firstUserCaptured := false
	if req != nil {
		for _, msg := range req.Messages {
			role := strings.ToLower(strings.TrimSpace(msg.Role))
			if role == "system" || role == "developer" {
				sb.WriteString("sys:")
				sb.WriteString(deterministicContentString(msg.Content))
				sb.WriteByte('\n')
			} else if role == "user" && !firstUserCaptured {
				sb.WriteString("u0:")
				sb.WriteString(deterministicContentString(msg.Content))
				sb.WriteByte('\n')
				firstUserCaptured = true
			}
			if firstUserCaptured && role != "system" && role != "developer" {
				// System/developer prompts normally precede user turns; stop once user0 is captured unless non-adjacent system exists.
				continue
			}
		}
	}

	sum := sha256.Sum256([]byte(sb.String()))
	return "hash:" + hex.EncodeToString(sum[:])
}

func affinityMapKey(keyID, model, fingerprint string) string {
	return keyID + "|" + model + "|" + fingerprint
}

func (m *SessionAffinityManager) cleanupLocked(now time.Time) {
	if now.Sub(m.lastCleanupTime) < time.Minute {
		return
	}
	m.lastCleanupTime = now
	for k, e := range m.entries {
		if now.After(e.ExpiresAt) {
			delete(m.entries, k)
		}
	}
	for k, exp := range m.unsupported {
		if now.After(exp) {
			delete(m.unsupported, k)
		}
	}
}

// GetAffinity returns an active sticky binding (extending sliding TTL on hit).
func (m *SessionAffinityManager) GetAffinity(keyID, model, fingerprint string) (subKeyID, accountID, convID string, epoch int, ok bool) {
	if fingerprint == "" {
		return "", "", "", 0, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	m.cleanupLocked(now)

	k := affinityMapKey(keyID, model, fingerprint)
	entry, exists := m.entries[k]
	if !exists || now.After(entry.ExpiresAt) {
		if exists {
			delete(m.entries, k)
		}
		return "", "", "", 0, false
	}

	// Sliding TTL extension
	entry.ExpiresAt = now.Add(m.affinityTTL)
	return entry.SubKeyID, entry.AccountID, entry.UpstreamConversationID, entry.Epoch, true
}

// SetAffinity creates or updates the sticky binding and returns the deterministic UUIDv5 UpstreamConversationID.
func (m *SessionAffinityManager) SetAffinity(keyID, model, fingerprint, subKeyID, accountID string, epoch int) string {
	if fingerprint == "" {
		return uuid.New().String()
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	m.cleanupLocked(now)

	k := affinityMapKey(keyID, model, fingerprint)
	existing, exists := m.entries[k]
	if subKeyID == "" && exists {
		subKeyID = existing.SubKeyID
	}

	convID := ""
	if accountID != "" {
		convID = DeriveConversationUUID(fingerprint, accountID, epoch)
	}

	m.entries[k] = &sessionAffinityEntry{
		SubKeyID:               subKeyID,
		AccountID:              accountID,
		UpstreamConversationID: convID,
		Epoch:                  epoch,
		ExpiresAt:              now.Add(m.affinityTTL),
	}
	return convID
}

// MarkModelUnsupported records a temporary negative cache entry when an account rejects a model (e.g. code 11158).
func (m *SessionAffinityManager) MarkModelUnsupported(accountID, model string, ttl time.Duration) {
	if accountID == "" || model == "" {
		return
	}
	if ttl <= 0 {
		ttl = DefaultModelUnsupportedNegTTL
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	m.cleanupLocked(now)
	m.unsupported[unsupportedModelKey{AccountID: accountID, Model: model}] = now.Add(ttl)
}

// IsModelUnsupported returns true if (accountID, model) is currently in the negative cache.
func (m *SessionAffinityManager) IsModelUnsupported(accountID, model string) bool {
	if accountID == "" || model == "" {
		return false
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	k := unsupportedModelKey{AccountID: accountID, Model: model}
	exp, exists := m.unsupported[k]
	if !exists {
		return false
	}
	if time.Now().After(exp) {
		delete(m.unsupported, k)
		return false
	}
	return true
}
