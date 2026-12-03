package adapter

import (
	"context"
)

// Adapter is the abstraction for all upstream provider interactions.
type Adapter interface {
	Name() string
	Capabilities() []Capability
	HasCapability(c Capability) bool

	// Auth
	RefreshToken(ctx context.Context, refreshToken string) (*TokenPair, error)

	// Balance & Quota
	GetBalance(ctx context.Context, auth *AuthInfo) (*BalanceInfo, error)

	// Models discovery
	ListModels(ctx context.Context, auth *AuthInfo) ([]ModelInfo, error)

	// Chat Completions
	ChatCompletion(ctx context.Context, auth *AuthInfo, req *ChatRequest) (*ChatResponse, error)
	ChatCompletionStream(ctx context.Context, auth *AuthInfo, req *ChatRequest) (<-chan StreamEvent, error)

	// Daily Check-in
	GetCheckinStatus(ctx context.Context, auth *AuthInfo) (*CheckinStatus, error)
	DoCheckin(ctx context.Context, auth *AuthInfo) (*CheckinResult, error)

	// Announcements
	FetchAnnouncements(ctx context.Context) ([]AnnouncementItem, error)
}
