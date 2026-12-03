package adapter

import "time"

// Capability represents a feature supported by an upstream adapter.
type Capability string

const (
	CapLogin         Capability = "login"
	CapRefreshToken  Capability = "refresh_token"
	CapCheckin       Capability = "checkin"
	CapCheckinStatus Capability = "checkin_status"
	CapBalance       Capability = "balance"
	CapModels        Capability = "models"
	CapChat          Capability = "chat"
	CapChatStream    Capability = "chat_stream"
	CapToolCall      Capability = "tool_call"
	CapAnnouncements Capability = "announcements"
)

// AuthInfo carries the credentials needed for an upstream request.
type AuthInfo struct {
	AccessToken string
	UserID      string
	Domain      string // e.g. "workbuddy.cn"
	EnterpriseID string // optional, for enterprise accounts
}

// TokenPair is returned after a successful token refresh.
type TokenPair struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// BalanceInfo represents the upstream account's balance/quota.
type BalanceInfo struct {
	TotalCredits     float64        `json:"total_credits"`
	UsedCredits      float64        `json:"used_credits"`
	RemainingCredits float64        `json:"remaining_credits"`
	Packages         []BalancePackage `json:"packages,omitempty"`
	FetchedAt        time.Time      `json:"fetched_at"`
}

// BalancePackage represents a single quota package within the balance.
type BalancePackage struct {
	Name      string     `json:"name"`
	Total     float64    `json:"total"`
	Used      float64    `json:"used"`
	Remaining float64    `json:"remaining"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// ModelInfo describes an upstream model.
type ModelInfo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Provider    string   `json:"provider,omitempty"`
	MaxTokens   int      `json:"max_tokens,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
}

// ChatMessage is a single message in a chat request/response.
type ChatMessage struct {
	Role             string      `json:"role"`
	Content          interface{} `json:"content"` // string or structured content
	Name             string      `json:"name,omitempty"`
	ToolCalls        []ToolCall  `json:"tool_calls,omitempty"`
	ToolCallID       string      `json:"tool_call_id,omitempty"`
	ReasoningContent string      `json:"reasoning_content,omitempty"`
}

// ToolCall represents a tool/function call in a chat message or streaming delta chunk.
type ToolCall struct {
	Index    *int         `json:"index,omitempty"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function"`
}

// FunctionCall describes a function invocation within a tool call.
type FunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// Tool describes a tool available for the model to call.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction describes the function spec for a tool.
type ToolFunction struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Parameters  interface{} `json:"parameters,omitempty"`
}

// ChatRequest is the request payload for chat completions.
type ChatRequest struct {
	Model                  string        `json:"model"`
	Messages               []ChatMessage `json:"messages"`
	Temperature            *float64      `json:"temperature,omitempty"`
	TopP                   *float64      `json:"top_p,omitempty"`
	MaxTokens              *int          `json:"max_tokens,omitempty"`
	Stream                 bool          `json:"stream"`
	Stop                   []string      `json:"stop,omitempty"`
	Tools                  []Tool        `json:"tools,omitempty"`
	ToolChoice             interface{}   `json:"tool_choice,omitempty"`
	FrequencyPenalty       *float64      `json:"frequency_penalty,omitempty"`
	PresencePenalty        *float64      `json:"presence_penalty,omitempty"`
	User                   string        `json:"user,omitempty"`
	PromptCacheKey         string        `json:"prompt_cache_key,omitempty"`
	StreamOptions          interface{}   `json:"stream_options,omitempty"`
	UpstreamConversationID string        `json:"-"` // internal deterministic conversation ID for upstream affinity
	SessionFingerprint     string        `json:"-"` // internal session affinity key
}

// PromptTokensDetails breaks down prompt token categories including cache hits (OpenAI standard).
type PromptTokensDetails struct {
	CachedTokens             int64 `json:"cached_tokens"`
	ReasoningTokens          int64 `json:"reasoning_tokens,omitempty"`
	AudioTokens              int64 `json:"audio_tokens,omitempty"`
	AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens int64 `json:"rejected_prediction_tokens,omitempty"`
}

// UsageInfo reports token consumption for a request.
type UsageInfo struct {
	PromptTokens          *int64               `json:"prompt_tokens"`
	CompletionTokens      *int64               `json:"completion_tokens"`
	TotalTokens           *int64               `json:"total_tokens"`
	PromptTokensDetails   *PromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	PromptCacheHitTokens  *int64               `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens *int64               `json:"prompt_cache_miss_tokens,omitempty"`
	CacheTokens           *int64               `json:"-"` // internal extracted cache hit tokens
	CreditsConsumed       *float64             `json:"-"` // internal credit consumption (never exposed to downstream)
	Source                string               `json:"-"` // internal metric tag: omitted from client JSON
}

// ChatChoice is a single choice in a chat completion response.
type ChatChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason *string     `json:"finish_reason"`
}

// ChatResponse is the full response from a non-streaming chat completion.
type ChatResponse struct {
	ID                string       `json:"id"`
	Object            string       `json:"object"`
	Created           int64        `json:"created"`
	Model             string       `json:"model"` // upstream-reported model
	Choices           []ChatChoice `json:"choices"`
	Usage             *UsageInfo   `json:"usage,omitempty"`
	SystemFingerprint string       `json:"system_fingerprint,omitempty"`
}

// StreamEventType classifies a streaming event.
type StreamEventType string

const (
	StreamEventData  StreamEventType = "data"
	StreamEventError StreamEventType = "error"
	StreamEventDone  StreamEventType = "done"
)

// StreamDelta is the incremental content in a streaming chunk.
type StreamDelta struct {
	Role             string     `json:"role,omitempty"`
	Content          string     `json:"content,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
}

// StreamChoice is a single choice within a streaming chunk.
type StreamChoice struct {
	Index        int         `json:"index"`
	Delta        StreamDelta `json:"delta"`
	FinishReason *string     `json:"finish_reason"`
}

// StreamChunk is one SSE data payload during streaming.
type StreamChunk struct {
	ID                string         `json:"id"`
	Object            string         `json:"object"`
	Created           int64          `json:"created"`
	Model             string         `json:"model"`
	Choices           []StreamChoice `json:"choices"`
	Usage             *UsageInfo     `json:"usage,omitempty"`
	SystemFingerprint string         `json:"system_fingerprint,omitempty"`
}

// StreamEvent wraps a streaming event sent over the channel.
type StreamEvent struct {
	Type  StreamEventType
	Chunk *StreamChunk // non-nil when Type == StreamEventData
	Err   error        // non-nil when Type == StreamEventError
}

// CheckinStatus describes the current check-in state for an account.
type CheckinStatus struct {
	HasCheckedInToday bool      `json:"has_checked_in_today"`
	ConsecutiveDays   int       `json:"consecutive_days"`
	LastCheckinDate   string    `json:"last_checkin_date,omitempty"` // YYYY-MM-DD
	TotalCheckins     int       `json:"total_checkins"`
	NextReward        *float64  `json:"next_reward,omitempty"`
	FetchedAt         time.Time `json:"fetched_at"`
}

// CheckinResult is returned after performing a daily check-in.
type CheckinResult struct {
	Success      bool     `json:"success"`
	RewardAmount *float64 `json:"reward_amount,omitempty"`
	Message      string   `json:"message,omitempty"`
	ActivityID   string   `json:"activity_id,omitempty"`
	BusinessDate string   `json:"business_date,omitempty"` // YYYY-MM-DD
}

// AnnouncementItem is a single upstream announcement.
type AnnouncementItem struct {
	Title       string     `json:"title"`
	URL         string     `json:"url,omitempty"`
	Summary     string     `json:"summary,omitempty"`
	BodySnippet string     `json:"body_snippet,omitempty"`
	PublishedAt *time.Time `json:"published_at,omitempty"`
	Source      string     `json:"source"`
	AnnType     string     `json:"ann_type"` // notice, activity, model, version
	ContentHash string     `json:"content_hash,omitempty"`
}
