package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/security"
)

// CurrentAppVersion identifies this release of BuddyPool
const CurrentAppVersion = "v1.6.1"

type SourceConfig struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Type     models.AnnouncementType `json:"type"`
	Enabled  bool   `json:"enabled"`
}

type Monitor struct {
	db     *database.DB
	client *http.Client

	mu          sync.Mutex
	sources     []SourceConfig
	lastErrors  map[string]string // source_id -> error string
	lastCheckAt time.Time
	running     bool
	stopCh      chan struct{}
}

func NewMonitor(db *database.DB) *Monitor {
	defaultSources := []SourceConfig{
		{
			ID:      "workbuddy-notices",
			Name:    "WorkBuddy 官方公告",
			URL:     "https://www.workbuddy.cn/changelog",
			Type:    models.AnnouncementTypeNotice,
			Enabled: true,
		},
		{
			ID:      "workbuddy-activities",
			Name:    "WorkBuddy 活动中心",
			URL:     "https://www.workbuddy.cn/activities",
			Type:    models.AnnouncementTypeActivity,
			Enabled: true,
		},
		{
			ID:      "buddypool-releases",
			Name:    "BuddyPool 自身更新",
			URL:     "https://api.github.com/repos/nicegui/buddypool/releases/latest",
			Type:    models.AnnouncementTypeVersion,
			Enabled: false, // Optional
		},
	}

	return &Monitor{
		db: db,
		client: &http.Client{
			Timeout: 15 * time.Second,
		},
		sources:    defaultSources,
		lastErrors: make(map[string]string),
		stopCh:     make(chan struct{}),
	}
}

// ComputeContentHash normalizes content by stripping timestamps and whitespaces, then computes SHA-256.
func ComputeContentHash(content string) string {
	// Strip HTML tags
	re := regexp.MustCompile(`<[^>]*>`)
	text := re.ReplaceAllString(content, "")

	// Normalize spaces
	text = strings.Join(strings.Fields(text), " ")

	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

// CheckAllSources triggers a check across all enabled sources.
func (m *Monitor) CheckAllSources(ctx context.Context) ([]models.Announcement, map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var newItems []models.Announcement
	errorsMap := make(map[string]string)

	for _, src := range m.sources {
		if !src.Enabled {
			continue
		}

		items, err := m.checkSource(ctx, src)
		if err != nil {
			m.lastErrors[src.ID] = err.Error()
			errorsMap[src.Name] = err.Error()
		} else {
			delete(m.lastErrors, src.ID)
			newItems = append(newItems, items...)
		}
	}

	m.lastCheckAt = time.Now()
	return newItems, errorsMap
}

func (m *Monitor) checkSource(ctx context.Context, src SourceConfig) ([]models.Announcement, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", src.URL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) BuddyPool-Monitor/1.0")

	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch error: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024)) // 1MB limit
	if err != nil {
		return nil, fmt.Errorf("read error: %w", err)
	}

	bodyStr := string(bodyBytes)
	sanitized := security.SanitizeHTML(bodyStr)
	hash := ComputeContentHash(sanitized)

	// Extract title from HTML <title>
	title := src.Name
	titleMatch := regexp.MustCompile(`(?i)<title>(.*?)</title>`).FindStringSubmatch(sanitized)
	if len(titleMatch) > 1 && strings.TrimSpace(titleMatch[1]) != "" {
		title = strings.TrimSpace(titleMatch[1])
	}

	// Make snippet
	snippet := sanitized
	if len(snippet) > 500 {
		snippet = snippet[:500] + "..."
	}

	now := time.Now()
	ann := models.Announcement{
		ID:           uuid.New().String(),
		Source:       src.Name,
		Title:        title,
		URL:          src.URL,
		PublishedAt:  &now,
		DiscoveredAt: now,
		ContentHash:  hash,
		Summary:      "通过官网监控自动捕获的最新发布内容。",
		BodySnippet:  snippet,
		IsRead:       false,
		AnnType:      src.Type,
	}

	if err := m.db.InsertAnnouncement(&ann); err != nil {
		// If duplicate content_hash, InsertAnnouncement ignores it
		return nil, nil
	}

	return []models.Announcement{ann}, nil
}

// IngestManualAnnouncement allows injecting official notices (e.g. from Mock or external feeds).
func (m *Monitor) IngestManualAnnouncement(item *models.Announcement) error {
	if item.ID == "" {
		item.ID = uuid.New().String()
	}
	if item.DiscoveredAt.IsZero() {
		item.DiscoveredAt = time.Now()
	}
	if item.ContentHash == "" {
		item.ContentHash = ComputeContentHash(item.Title + item.BodySnippet)
	}
	item.BodySnippet = security.SanitizeHTML(item.BodySnippet)
	item.Summary = security.SanitizeHTML(item.Summary)
	return m.db.InsertAnnouncement(item)
}

func (m *Monitor) ListAnnouncements(limit int) ([]models.Announcement, error) {
	return m.db.ListAnnouncements(limit)
}

func (m *Monitor) MarkRead(id string) error {
	return m.db.MarkAnnouncementRead(id)
}

func (m *Monitor) GetStatus() map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()

	return map[string]interface{}{
		"running":       m.running,
		"last_check_at": m.lastCheckAt,
		"sources":       m.sources,
		"last_errors":   m.lastErrors,
		"app_version":   CurrentAppVersion,
	}
}

func (m *Monitor) StartMonitorLoop(interval time.Duration) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return
	}
	m.running = true
	m.mu.Unlock()

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				m.CheckAllSources(ctx)
				cancel()
			}
		}
	}()
}

func (m *Monitor) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.running {
		close(m.stopCh)
		m.running = false
	}
}
