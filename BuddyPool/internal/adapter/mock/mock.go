package mock

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/workbuddy"
)

// MockAdapter simulates the WorkBuddy upstream for tests and sandbox mode.
type MockAdapter struct {
	mu sync.Mutex

	// Controllable behavior
	ShouldFailAuth      bool
	ShouldRateLimit     bool
	ShouldRateLimitChat bool
	RateLimitDuration   time.Duration
	ShouldTimeout       bool
	BalanceCredits    float64
	RemainingCredits  float64
	HasCheckedInToday bool
	ConsecutiveDays   int
	CustomModels      []adapter.ModelInfo

	// Call counters
	CheckinCalls int
	ChatCalls    int
	StreamCalls  int
}

func NewMockAdapter() *MockAdapter {
	return &MockAdapter{
		BalanceCredits:    5000.0,
		RemainingCredits:  4250.0,
		RateLimitDuration: 30 * time.Second,
		ConsecutiveDays:   3,
		CustomModels: []adapter.ModelInfo{
			{ID: "deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", Provider: "DeepSeek", MaxTokens: 128000},
			{ID: "deepseek-v4-pro", Name: "DeepSeek V4 Pro", Provider: "DeepSeek", MaxTokens: 128000},
			{ID: "hy4flash", Name: "Hunyuan 4 Flash", Provider: "Tencent", MaxTokens: 128000},
			{ID: "hy4std", Name: "Hunyuan 4 Standard", Provider: "Tencent", MaxTokens: 64000},
			{ID: "glm-5.3-flash", Name: "GLM-5.3 Flash", Provider: "Zhipu", MaxTokens: 128000},
			{ID: "minimax-m3.1-flash", Name: "MiniMax M3.1 Flash", Provider: "MiniMax", MaxTokens: 128000},
			{ID: "space-bunny", Name: "Space Bunny", Provider: "Tencent", MaxTokens: 128000},
		},
	}
}

func (m *MockAdapter) Name() string {
	return "mock"
}

func (m *MockAdapter) Capabilities() []adapter.Capability {
	return []adapter.Capability{
		adapter.CapRefreshToken,
		adapter.CapBalance,
		adapter.CapModels,
		adapter.CapChat,
		adapter.CapChatStream,
		adapter.CapCheckin,
		adapter.CapCheckinStatus,
		adapter.CapAnnouncements,
	}
}

func (m *MockAdapter) HasCapability(c adapter.Capability) bool {
	return true
}

func (m *MockAdapter) RefreshToken(ctx context.Context, refreshToken string) (*adapter.TokenPair, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.ShouldFailAuth {
		return nil, &workbuddy.UpstreamError{
			StatusCode: 401,
			ErrorCode:  "12153",
			Message:    "refresh token expired or revoked",
		}
	}
	return &adapter.TokenPair{
		AccessToken:  "mock-access-token-" + time.Now().Format("150405"),
		RefreshToken: "mock-refresh-token-" + time.Now().Format("150405"),
		ExpiresAt:    time.Now().Add(2 * time.Hour),
	}, nil
}

func (m *MockAdapter) GetBalance(ctx context.Context, auth *adapter.AuthInfo) (*adapter.BalanceInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.ShouldFailAuth {
		return nil, &workbuddy.UpstreamError{StatusCode: 401, ErrorCode: "40100", Message: "unauthorized"}
	}
	if m.ShouldRateLimit {
		return nil, &workbuddy.UpstreamError{
			StatusCode: 429,
			ErrorCode:  "rate_limited",
			Message:    "too many requests",
			RetryAfter: m.RateLimitDuration,
		}
	}

	exp := time.Now().Add(30 * 24 * time.Hour)
	return &adapter.BalanceInfo{
		TotalCredits:     m.BalanceCredits,
		UsedCredits:      m.BalanceCredits - m.RemainingCredits,
		RemainingCredits: m.RemainingCredits,
		Packages: []adapter.BalancePackage{
			{Name: "Monthly Base Package", Total: 3000, Used: 500, Remaining: 2500, ExpiresAt: &exp},
			{Name: "Check-in Bonus Package", Total: 2000, Used: 250, Remaining: 1750, ExpiresAt: &exp},
		},
		FetchedAt: time.Now(),
	}, nil
}

func (m *MockAdapter) ListModels(ctx context.Context, auth *adapter.AuthInfo) ([]adapter.ModelInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.ShouldFailAuth {
		return nil, &workbuddy.UpstreamError{StatusCode: 401, ErrorCode: "40100", Message: "unauthorized"}
	}
	return m.CustomModels, nil
}

func (m *MockAdapter) ChatCompletion(ctx context.Context, auth *adapter.AuthInfo, req *adapter.ChatRequest) (*adapter.ChatResponse, error) {
	m.mu.Lock()
	m.ChatCalls++
	shouldFailAuth := m.ShouldFailAuth
	shouldRateLimit := m.ShouldRateLimit || m.ShouldRateLimitChat
	rateLimitDur := m.RateLimitDuration
	remaining := m.RemainingCredits
	m.mu.Unlock()

	if shouldFailAuth {
		return nil, &workbuddy.UpstreamError{StatusCode: 401, ErrorCode: "40100", Message: "unauthorized"}
	}
	if shouldRateLimit {
		return nil, &workbuddy.UpstreamError{
			StatusCode: 429,
			ErrorCode:  "rate_limited",
			Message:    "account rate limited",
			RetryAfter: rateLimitDur,
		}
	}
	if remaining < 1.0 {
		return nil, &workbuddy.UpstreamError{StatusCode: 402, ErrorCode: "balance_exhausted", Message: "insufficient credits"}
	}

	// Calculate realistic mock tokens
	promptTokens := int64(35)
	compTokens := int64(50)
	totalTokens := promptTokens + compTokens
	creditsConsumed := 0.25

	m.mu.Lock()
	m.RemainingCredits -= creditsConsumed
	m.mu.Unlock()

	finishReason := "stop"
	return &adapter.ChatResponse{
		ID:      fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano()),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   req.Model,
		Choices: []adapter.ChatChoice{
			{
				Index: 0,
				Message: adapter.ChatMessage{
					Role:    "assistant",
					Content: fmt.Sprintf("Hello! This is a mock response from BuddyPool for model '%s'. Your request completed successfully.", req.Model),
				},
				FinishReason: &finishReason,
			},
		},
		Usage: &adapter.UsageInfo{
			PromptTokens:     &promptTokens,
			CompletionTokens: &compTokens,
			TotalTokens:      &totalTokens,
			CreditsConsumed:  &creditsConsumed,
			Source:           "reported",
		},
	}, nil
}

func (m *MockAdapter) ChatCompletionStream(ctx context.Context, auth *adapter.AuthInfo, req *adapter.ChatRequest) (<-chan adapter.StreamEvent, error) {
	m.mu.Lock()
	m.StreamCalls++
	shouldFailAuth := m.ShouldFailAuth
	shouldRateLimit := m.ShouldRateLimit || m.ShouldRateLimitChat
	rateLimitDur := m.RateLimitDuration
	m.mu.Unlock()

	if shouldFailAuth {
		return nil, &workbuddy.UpstreamError{StatusCode: 401, ErrorCode: "40100", Message: "unauthorized"}
	}
	if shouldRateLimit {
		return nil, &workbuddy.UpstreamError{
			StatusCode: 429,
			ErrorCode:  "rate_limited",
			Message:    "account rate limited",
			RetryAfter: rateLimitDur,
		}
	}

	ch := make(chan adapter.StreamEvent, 10)
	go func() {
		defer close(ch)

		tokens := []string{"Hello", "! ", "This ", "is ", "a ", "streaming ", "mock ", "response ", "from ", "BuddyPool."}
		for i, tok := range tokens {
			select {
			case <-ctx.Done():
				ch <- adapter.StreamEvent{Type: adapter.StreamEventError, Err: ctx.Err()}
				return
			case <-time.After(15 * time.Millisecond):
			}

			ch <- adapter.StreamEvent{
				Type: adapter.StreamEventData,
				Chunk: &adapter.StreamChunk{
					ID:      fmt.Sprintf("chatcmpl-stream-%d", time.Now().UnixNano()),
					Object:  "chat.completion.chunk",
					Created: time.Now().Unix(),
					Model:   req.Model,
					Choices: []adapter.StreamChoice{
						{
							Index: 0,
							Delta: adapter.StreamDelta{
								Role:    "assistant",
								Content: tok,
							},
						},
					},
				},
			}

			if i == len(tokens)-1 {
				finishReason := "stop"
				pTokens := int64(20)
				cTokens := int64(len(tokens))
				tTokens := pTokens + cTokens
				ch <- adapter.StreamEvent{
					Type: adapter.StreamEventData,
					Chunk: &adapter.StreamChunk{
						ID:      fmt.Sprintf("chatcmpl-stream-%d", time.Now().UnixNano()),
						Object:  "chat.completion.chunk",
						Created: time.Now().Unix(),
						Model:   req.Model,
						Choices: []adapter.StreamChoice{
							{
								Index:        0,
								FinishReason: &finishReason,
							},
						},
						Usage: &adapter.UsageInfo{
							PromptTokens:     &pTokens,
							CompletionTokens: &cTokens,
							TotalTokens:      &tTokens,
							Source:           "reported",
						},
					},
				}
			}
		}
		ch <- adapter.StreamEvent{Type: adapter.StreamEventDone}
	}()

	return ch, nil
}

func (m *MockAdapter) GetCheckinStatus(ctx context.Context, auth *adapter.AuthInfo) (*adapter.CheckinStatus, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	reward := 100.0
	return &adapter.CheckinStatus{
		HasCheckedInToday: m.HasCheckedInToday,
		ConsecutiveDays:   m.ConsecutiveDays,
		LastCheckinDate:   time.Now().Format("2006-01-02"),
		TotalCheckins:     m.ConsecutiveDays,
		NextReward:        &reward,
		FetchedAt:         time.Now(),
	}, nil
}

func (m *MockAdapter) DoCheckin(ctx context.Context, auth *adapter.AuthInfo) (*adapter.CheckinResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.CheckinCalls++

	if m.HasCheckedInToday {
		return &adapter.CheckinResult{
			Success:      false,
			Message:      "already checked in today",
			ActivityID:   "act_daily_checkin",
			BusinessDate: time.Now().Format("2006-01-02"),
		}, nil
	}

	m.HasCheckedInToday = true
	m.ConsecutiveDays++
	reward := 100.0
	m.RemainingCredits += reward
	m.BalanceCredits += reward

	return &adapter.CheckinResult{
		Success:      true,
		RewardAmount: &reward,
		Message:      "check-in successful",
		ActivityID:   "act_daily_checkin",
		BusinessDate: time.Now().Format("2006-01-02"),
	}, nil
}

func (m *MockAdapter) FetchAnnouncements(ctx context.Context) ([]adapter.AnnouncementItem, error) {
	now := time.Now()
	yesterday := now.Add(-24 * time.Hour)
	return []adapter.AnnouncementItem{
		{
			Title:       "WorkBuddy 桌面端 v5.9.0 发布公告",
			URL:         "https://www.workbuddy.cn/changelog/v5-9-0",
			Summary:     "新增对 DeepSeek R1 深度思考推理模型支持，优化代码生成效率。",
			BodySnippet: "本次更新重点强化了模型接入通道，升级了本地助理的响应速度。",
			PublishedAt: &now,
			Source:      "WorkBuddy Official",
			AnnType:     "version",
			ContentHash: "hash-v5-9-0",
		},
		{
			Title:       "新春连续签到积分加倍活动",
			URL:         "https://www.workbuddy.cn/activities/spring-2026",
			Summary:     "连续签到 7 天可额外获得 500 积分奖励盲盒，限时开启。",
			BodySnippet: "活动期间，所有个人版用户每日签到基础积分提升为 150 积分。",
			PublishedAt: &yesterday,
			Source:      "WorkBuddy Activity",
			AnnType:     "activity",
			ContentHash: "hash-act-spring-2026",
		},
	}, nil
}
