package models

import "time"

// AccountStatus represents the health status of an upstream account.
type AccountStatus string

const (
	AccountStatusHealthy  AccountStatus = "healthy"
	AccountStatusExpired  AccountStatus = "expired"
	AccountStatusExhausted AccountStatus = "exhausted"
	AccountStatusCooldown AccountStatus = "cooldown"
	AccountStatusDisabled AccountStatus = "disabled"
)

// Account represents an upstream WorkBuddy account.
type Account struct {
	ID                    string        `json:"id"`
	Name                  string        `json:"name"`
	Type                  string        `json:"type"`
	Region                string        `json:"region"`
	AuthTokenEncrypted    []byte        `json:"-"`
	RefreshTokenEncrypted []byte        `json:"-"`
	Status                AccountStatus `json:"status"`
	Capabilities          string        `json:"capabilities"`    // JSON string
	UpstreamUID           string        `json:"upstream_uid"`
	Group                 string        `json:"group"`
	Notes                 string        `json:"notes"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
}

// PoolStrategy defines the selection strategy for a pool.
type PoolStrategy string

const (
	PoolStrategyPriority    PoolStrategy = "priority"
	PoolStrategyWeighted    PoolStrategy = "weighted"
	PoolStrategyExpiryFirst PoolStrategy = "expiry-first"
)

// Pool represents a named group of accounts with a selection strategy.
type Pool struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Strategy PoolStrategy `json:"strategy"`
	Settings string       `json:"settings"` // JSON string
}

// PoolAccount links an account to a pool with routing parameters.
type PoolAccount struct {
	PoolID              string   `json:"pool_id"`
	AccountID           string   `json:"account_id"`
	Priority            int      `json:"priority"`
	Weight              int      `json:"weight"`
	MaxConcurrency      int      `json:"max_concurrency"`
	MinBalanceThreshold float64  `json:"min_balance_threshold"`
}

// APIKeyStatus represents the status of an API key.
type APIKeyStatus string

const (
	APIKeyStatusActive   APIKeyStatus = "active"
	APIKeyStatusRevoked  APIKeyStatus = "revoked"
	APIKeyStatusExpired  APIKeyStatus = "expired"
)

// APIKey represents a downstream-facing API key.
type APIKey struct {
	ID               string       `json:"id"`
	Name             string       `json:"name"`
	KeyHash          string       `json:"-"`
	KeyPrefix        string       `json:"key_prefix"` // first 8 chars
	PoolIDs          string       `json:"pool_ids"`    // JSON array
	ModelWhitelist   string       `json:"model_whitelist"` // JSON array
	TotalBudget      *float64     `json:"total_budget"`
	PeriodBudget     *float64     `json:"period_budget"`
	RPMLimit         *int64       `json:"rpm_limit"`
	TPMLimit         *int64       `json:"tpm_limit"`
	ConcurrencyLimit *int64       `json:"concurrency_limit"`
	Status           APIKeyStatus `json:"status"`
	ExpiresAt        *time.Time   `json:"expires_at"`
	CreatedAt        time.Time    `json:"created_at"`
	FullKey          string       `json:"full_key,omitempty"`
	IsMaster         bool         `json:"is_master"`
	ChildKeyIDs      string       `json:"child_key_ids"`     // JSON array of child key IDs
	RoutingStrategy  string       `json:"routing_strategy"`  // "balance-desc", "priority", "random"
	Color            string       `json:"color"`             // custom name color hex, e.g. "#58a6ff"
}

// RequestStatus represents the status of a proxied request.
type RequestStatus string

const (
	RequestStatusPending   RequestStatus = "pending"
	RequestStatusSuccess   RequestStatus = "success"
	RequestStatusFailed    RequestStatus = "failed"
	RequestStatusRetrying  RequestStatus = "retrying"
)

// UsageSource indicates how token usage was determined.
type UsageSource string

const (
	UsageSourceReported  UsageSource = "reported"
	UsageSourceEstimated UsageSource = "estimated"
	UsageSourceUnknown   UsageSource = "unknown"
)

// Request represents a single proxied API request.
type Request struct {
	RequestID              string        `json:"request_id"`
	KeyID                  string        `json:"key_id"`
	PoolID                 string        `json:"pool_id"`
	RequestedModel         string        `json:"requested_model"`
	MappedModel            string        `json:"mapped_model"`
	UpstreamModel          string        `json:"upstream_model"`
	Status                 RequestStatus `json:"status"`
	StartTime              time.Time     `json:"start_time"`
	EndTime                *time.Time    `json:"end_time"`
	FirstTokenTime         *time.Time    `json:"first_token_time"`
	InputTokens            *int64        `json:"input_tokens"`
	OutputTokens           *int64        `json:"output_tokens"`
	CacheTokens            *int64        `json:"cache_tokens"`
	CacheMissTokens        *int64        `json:"cache_miss_tokens"`
	UpstreamCreditsConsumed *float64     `json:"upstream_credits_consumed"`
	UsageSource            UsageSource   `json:"usage_source"`
	RetryCount             int           `json:"retry_count"`
	IsStream               bool          `json:"is_stream"`
}

// AttemptStatus represents the status of a single attempt within a request.
type AttemptStatus string

const (
	AttemptStatusSuccess AttemptStatus = "success"
	AttemptStatusFailed  AttemptStatus = "failed"
)

// RequestAttempt records a single attempt to fulfil a request via one account.
type RequestAttempt struct {
	AttemptID        string        `json:"attempt_id"`
	RequestID        string        `json:"request_id"`
	AccountID        string        `json:"account_id"`
	Status           AttemptStatus `json:"status"`
	ErrorCode        string        `json:"error_code"`
	ErrorMessage     string        `json:"error_message"`
	StartTime        time.Time     `json:"start_time"`
	EndTime          *time.Time    `json:"end_time"`
	TokensIn         *int64        `json:"tokens_in"`
	TokensOut        *int64        `json:"tokens_out"`
	CreditsConsumed  *float64      `json:"credits_consumed"`
	UsageSource      UsageSource   `json:"usage_source"`
}

// ReservationStatus represents the lifecycle state of a reservation.
type ReservationStatus string

const (
	ReservationStatusReserved ReservationStatus = "reserved"
	ReservationStatusSettled  ReservationStatus = "settled"
	ReservationStatusReleased ReservationStatus = "released"
	ReservationStatusOrphaned ReservationStatus = "orphaned"
)

// Reservation represents a pre-allocated budget or resource hold.
type Reservation struct {
	ID        string            `json:"id"`
	RequestID string            `json:"request_id"`
	KeyID     string            `json:"key_id"`
	AccountID string            `json:"account_id"`
	Amount    float64           `json:"amount"`
	Unit      string            `json:"unit"`
	Status    ReservationStatus `json:"status"`
	CreatedAt time.Time         `json:"created_at"`
	SettledAt *time.Time        `json:"settled_at"`
}

// CheckinStatus represents the result of a check-in attempt.
type CheckinStatus string

const (
	CheckinStatusSuccess CheckinStatus = "success"
	CheckinStatusFailed  CheckinStatus = "failed"
	CheckinStatusSkipped CheckinStatus = "skipped"
)

// CheckinRecord records an automated check-in event for an account.
type CheckinRecord struct {
	ID            string        `json:"id"`
	AccountID     string        `json:"account_id"`
	AccountName   string        `json:"account_name,omitempty"`
	AccountNotes  string        `json:"account_notes,omitempty"`
	AccountRegion string        `json:"account_region,omitempty"`
	ActivityID    string        `json:"activity_id"`
	BusinessDate  string        `json:"business_date"` // YYYY-MM-DD
	Status        CheckinStatus `json:"status"`
	RewardAmount  *float64      `json:"reward_amount"`
	ErrorMessage  string        `json:"error_message"`
	ExecutedAt    time.Time     `json:"executed_at"`
}

// AnnouncementType categorises an announcement.
type AnnouncementType string

const (
	AnnouncementTypeNotice   AnnouncementType = "notice"
	AnnouncementTypeActivity AnnouncementType = "activity"
	AnnouncementTypeModel    AnnouncementType = "model"
	AnnouncementTypeVersion  AnnouncementType = "version"
)

// Announcement represents a scraped upstream announcement.
type Announcement struct {
	ID           string           `json:"id"`
	Source       string           `json:"source"`
	Title        string           `json:"title"`
	URL          string           `json:"url"`
	PublishedAt  *time.Time       `json:"published_at"`
	DiscoveredAt time.Time        `json:"discovered_at"`
	ContentHash  string           `json:"content_hash"`
	Summary      string           `json:"summary"`
	BodySnippet  string           `json:"body_snippet"`
	IsRead       bool             `json:"is_read"`
	AnnType      AnnouncementType `json:"ann_type"`
}

// Setting is a generic key-value setting stored in the database.
type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}
