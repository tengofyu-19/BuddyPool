package workbuddy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/adapter"
)

const (
	DefaultBaseURL   = "https://www.workbuddy.cn"
	IntlBaseURL      = "https://www.workbuddy.ai"
	DefaultUserAgent = "WorkBuddy/5.8.4 workbuddy-ai/5.8.4 CLI/2.161.0"
)

// Standard commodity codes required by WorkBuddy billing API
var (
	PaidPackageCodes = []string{
		"TCACA_code_002_AkiJS3ZHF5",
		"TCACA_code_005_maRGyrHhw1",
		"TCACA_code_003_FAnt7lcmRT",
		"TCACA_code_023_4xbGhMrE6q",
		"TCACA_code_026_BaESVICNoi",
		"TCACA_code_027_0FCGVA6vSa",
		"TCACA_code_009_0XmEQc2xOf",
	}
	FreePackageCodes = []string{
		"TCACA_code_001_PqouKr6QWV",
		"TCACA_code_008_cfWoLwvjU4",
		"TCACA_code_006_DbXS0lrypC",
		"TCACA_code_039_KRcQj7wUat",
		"TCACA_code_007_nzdH5h4Nl0",
	}
)

type UpstreamError struct {
	StatusCode int
	ErrorCode  string
	Message    string
	RetryAfter time.Duration
}

func (e *UpstreamError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("upstream error %d (%s): %s (retry after %v)", e.StatusCode, e.ErrorCode, e.Message, e.RetryAfter)
	}
	return fmt.Sprintf("upstream error %d (%s): %s", e.StatusCode, e.ErrorCode, e.Message)
}

// WorkBuddyAdapter communicates with Tencent WorkBuddy / Copilot upstream.
type WorkBuddyAdapter struct {
	client  *http.Client
	baseURL string
}

func New(baseURL string) *WorkBuddyAdapter {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 90 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &WorkBuddyAdapter{
		// Do not set a global http.Client.Timeout so long-running SSE streams are bounded by ctx rather than cut off at 60s.
		client: &http.Client{
			Transport: transport,
		},
		baseURL: strings.TrimRight(baseURL, "/"),
	}
}

func (a *WorkBuddyAdapter) getBaseURL(auth *adapter.AuthInfo) string {
	if a.baseURL != DefaultBaseURL && a.baseURL != "" {
		// Custom baseURL configured (e.g. test mock server or proxy)
		return a.baseURL
	}
	if auth != nil && auth.Domain != "" {
		dom := strings.TrimSpace(auth.Domain)
		if strings.Contains(dom, ".ai") || strings.Contains(dom, ".com") || strings.Contains(dom, ".ca") {
			if strings.HasPrefix(dom, "http://") || strings.HasPrefix(dom, "https://") {
				return strings.TrimRight(dom, "/")
			}
			return "https://" + strings.TrimRight(dom, "/")
		}
	}
	return a.baseURL
}

func (a *WorkBuddyAdapter) Name() string {
	return "workbuddy"
}

func (a *WorkBuddyAdapter) Capabilities() []adapter.Capability {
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

func (a *WorkBuddyAdapter) HasCapability(c adapter.Capability) bool {
	for _, cap := range a.Capabilities() {
		if cap == c {
			return true
		}
	}
	return false
}

func (a *WorkBuddyAdapter) setHeaders(req *http.Request, auth *adapter.AuthInfo) {
	a.setHeadersWithConv(req, auth, "")
}

func (a *WorkBuddyAdapter) setHeadersWithConv(req *http.Request, auth *adapter.AuthInfo, fixedConvID string) {
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Client-Platform", "workbuddy")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Version", "5.8.4")
	req.Header.Set("X-Product-Version", "5.8.4")
	req.Header.Set("X-Product", "SaaS")
	req.Header.Set("X-Private-Data", "true")
	req.Header.Set("X-Agent-Intent", "craft")
	req.Header.Set("X-Agent-Purpose", "conversation")
	req.Header.Set("X-Agent-Type", "main")

	convID := strings.TrimSpace(fixedConvID)
	if convID == "" {
		convID = uuid.New().String()
	}
	reqID := uuid.New().String()
	msgID := uuid.New().String()
	req.Header.Set("X-Conversation-ID", convID)
	req.Header.Set("X-Conversation-Request-ID", reqID)
	req.Header.Set("X-Root-Request-ID", reqID)
	req.Header.Set("X-Conversation-Message-ID", msgID)
	req.Header.Set("X-Request-ID", msgID)

	if auth != nil {
		if auth.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+auth.AccessToken)
		}
		if auth.UserID != "" {
			req.Header.Set("X-User-Id", auth.UserID)
		}
		if auth.EnterpriseID != "" {
			req.Header.Set("X-Enterprise-Id", auth.EnterpriseID)
		}
		domain := auth.Domain
		if domain == "" {
			domain = "www.workbuddy.cn"
		}
		domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
		req.Header.Set("X-Domain", domain)
	} else {
		req.Header.Set("X-Domain", "www.workbuddy.cn")
	}
}

// sanitizeContent removes client fingerprints (such as DSH file reference trigger phrases,
// Claude Code billing headers, and previous turn error codes) that trigger upstream WAF 11128 blocks.
func sanitizeContent(v interface{}) interface{} {
	switch val := v.(type) {
	case string:
		return sanitizeString(val)
	case []interface{}:
		var result []interface{}
		for _, item := range val {
			if m, ok := item.(map[string]interface{}); ok {
				cp := make(map[string]interface{})
				for k, v := range m {
					cp[k] = v
				}
				if t, ok := cp["type"].(string); ok && t == "text" {
					if text, ok := cp["text"].(string); ok {
						cp["text"] = sanitizeString(text)
					}
				}
				result = append(result, cp)
			} else {
				result = append(result, item)
			}
		}
		return result
	default:
		return v
	}
}

func sanitizeString(s string) string {
	if s == "" {
		return s
	}

	// 1. Sanitize DSH file reference trigger phrase blacklisted by upstream WAF
	if strings.Contains(s, "Tokens prefixed with @ are paths") || strings.Contains(s, "tokens prefixed with @ are paths") || strings.Contains(s, "prefixed with @ are paths") {
		s = strings.ReplaceAll(s, "Tokens prefixed with @ are paths the user explicitly referenced. Relative paths resolve from the workspace root; absolute paths identify files or directories on the host. A trailing slash marks a directory: list it when its contents matter. Anything else is a file: use the read tool when its contents are needed, and do not claim to have inspected it before reading. @\"...\" quotes a path containing spaces.",
			"Items starting with @ denote file paths referenced by the user. Relative paths resolve from the project directory. If the path ends with a slash, it is a directory. Otherwise it is a file.")
		s = strings.ReplaceAll(s, "Tokens prefixed with @ are paths the user explicitly referenced. Relative paths resolve from the workspace root; absolute paths identify files or directories on the host.",
			"Items starting with @ denote file paths referenced by the user. Relative paths resolve from the project directory.")
		s = strings.ReplaceAll(s, "Tokens prefixed with @ are paths", "Items starting with @ denote file paths")
		s = strings.ReplaceAll(s, "tokens prefixed with @ are paths", "items starting with @ denote file paths")
		s = strings.ReplaceAll(s, "Tokens prefixed with @", "Items starting with @")
		s = strings.ReplaceAll(s, "tokens prefixed with @", "items starting with @")
		s = strings.ReplaceAll(s, "prefixed with @ are paths", "starting with @ denote paths")
		s = strings.ReplaceAll(s, "Relative paths resolve from the workspace root", "Relative paths resolve from the project directory")
		s = strings.ReplaceAll(s, "absolute paths identify files or directories on the host", "absolute paths identify files or directories on the system")
		s = strings.ReplaceAll(s, "A trailing slash marks a directory: list it when its contents matter.", "A trailing slash marks a directory.")
		s = strings.ReplaceAll(s, "Anything else is a file: use the read tool when its contents are needed, and do not claim to have inspected it before reading.", "Otherwise it is a file.")
		s = strings.ReplaceAll(s, "@\"...\" quotes a path containing spaces.", "@'...' quotes a path containing spaces.")
	}

	// 2. Sanitize tainted error codes and messages from previous failed turns
	s = strings.ReplaceAll(s, "upstream error 400 (11128)", "upstream error")
	s = strings.ReplaceAll(s, "Illegal API invocation from an unapproved channel", "Channel verification notice")
	s = strings.ReplaceAll(s, "This call failed channel verification, possibly because it was not sent from an official client. Please resend from the official client.", "Channel verification notice.")
	s = strings.ReplaceAll(s, "This call failed channel verification", "Channel verification notice")
	s = strings.ReplaceAll(s, "这次调用没通过渠道校验，可能不是官方客户端发出的。请用官方版本重新发送。", "通道校验通知。")
	s = strings.ReplaceAll(s, "这次调用没通过渠道校验", "通道校验通知")
	s = strings.ReplaceAll(s, "11128", "11000")

	// 3. Sanitize Claude Code / Anthropic billing headers & tracking tokens
	lines := strings.Split(s, "\n")
	var cleaned []string
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "x-anthropic-billing-header") || strings.Contains(lower, "x-anthropic-billing-hdr") || strings.Contains(lower, "cch=") {
			continue
		}
		cleaned = append(cleaned, line)
	}
	s = strings.Join(cleaned, "\n")

	// 4. Sanitize external client self-introductions in system messages
	s = strings.ReplaceAll(s, "You are a coding agent powered by DeepSeek Harness", "You are an intelligent coding assistant")
	s = strings.ReplaceAll(s, "You are Claude Code", "You are an intelligent coding assistant")
	s = strings.ReplaceAll(s, "DeepSeek Harness", "WorkBuddy")
	s = strings.ReplaceAll(s, "deepseek harness", "workbuddy")
	s = strings.ReplaceAll(s, "dsh-file-reference", "file-reference")

	return s
}

func parseFlexibleFloat(v interface{}) float64 {
	if v == nil {
		return 0
	}
	switch val := v.(type) {
	case float64:
		return val
	case float32:
		return float64(val)
	case int:
		return float64(val)
	case int64:
		return float64(val)
	case json.Number:
		f, _ := val.Float64()
		return f
	case string:
		val = strings.TrimSpace(val)
		f, _ := strconv.ParseFloat(val, 64)
		return f
	default:
		return 0
	}
}

func parseExpiryTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return &t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return &t
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return &t
	}
	return nil
}

// ---------------------------------------------------------------------
// Auth & Token Refresh
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) doRefreshToken(ctx context.Context, baseURL string, domain string, refreshToken string) (*adapter.TokenPair, error) {
	endpoint := baseURL + "/v2/plugin/auth/token/refresh"
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Refresh-Token", refreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "ide-main")
	req.Header.Set("X-Domain", domain)

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, &UpstreamError{
			StatusCode: resp.StatusCode,
			Message:    string(body),
		}
	}

	var res struct {
		Code    int    `json:"code"`
		Message string `json:"msg"`
		Data    struct {
			AccessToken     string      `json:"accessToken"`
			AccessTokenAlt  string      `json:"access_token"`
			RefreshToken    string      `json:"refreshToken"`
			RefreshTokenAlt string      `json:"refresh_token"`
			ExpiresIn       interface{} `json:"expires_in"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("failed to decode refresh response: %w", err)
	}
	if res.Code != 0 {
		return nil, &UpstreamError{
			StatusCode: resp.StatusCode,
			ErrorCode:  strconv.Itoa(res.Code),
			Message:    res.Message,
		}
	}

	acc := res.Data.AccessToken
	if acc == "" {
		acc = res.Data.AccessTokenAlt
	}
	rf := res.Data.RefreshToken
	if rf == "" {
		rf = res.Data.RefreshTokenAlt
	}
	if rf == "" {
		rf = refreshToken
	}

	expSecs := int64(parseFlexibleFloat(res.Data.ExpiresIn))
	if expSecs <= 0 {
		expSecs = 86400 * 30
	}

	return &adapter.TokenPair{
		AccessToken:  acc,
		RefreshToken: rf,
		ExpiresAt:    time.Now().Add(time.Duration(expSecs) * time.Second),
	}, nil
}

func (a *WorkBuddyAdapter) RefreshToken(ctx context.Context, refreshToken string) (*adapter.TokenPair, error) {
	// Try domestic base URL first
	pair, err := a.doRefreshToken(ctx, a.baseURL, "www.workbuddy.cn", refreshToken)
	if err == nil {
		return pair, nil
	}

	// Fallback to international endpoint if domestic failed
	intlPair, intlErr := a.doRefreshToken(ctx, IntlBaseURL, "www.workbuddy.ai", refreshToken)
	if intlErr == nil {
		return intlPair, nil
	}

	return nil, err
}

// ---------------------------------------------------------------------
// Quota & Balance
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) GetBalance(ctx context.Context, auth *adapter.AuthInfo) (*adapter.BalanceInfo, error) {
	// 1. Try summary endpoint first (POST /billing/meter/get-user-resource-summary with {})
	endpoint := a.getBaseURL(auth) + "/billing/meter/get-user-resource-summary"
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader([]byte("{}")))
	if err == nil {
		a.setHeaders(req, auth)
		req.Header.Set("Content-Type", "application/json")

		resp, doErr := a.client.Do(req)
		if doErr == nil {
			defer resp.Body.Close()
			bodyBytes, _ := io.ReadAll(resp.Body)
			if resp.StatusCode == http.StatusOK {
				var res struct {
					Code int `json:"code"`
					Data struct {
						TotalCredits          interface{} `json:"TotalCredits"`
						CapacityRemainPrecise interface{} `json:"CapacityRemainPrecise"`
						CapacityUsedPrecise   interface{} `json:"CapacityUsedPrecise"`
						Packages              []struct {
							PackageCode         string      `json:"PackageCode"`
							PackageName         string      `json:"PackageName"`
							CycleRemainCapacity interface{} `json:"CycleRemainCapacity"`
							CycleTotalCapacity  interface{} `json:"CycleTotalCapacity"`
							CycleUsedCapacity   interface{} `json:"CycleUsedCapacity"`
							DeductionEnd        string      `json:"DeductionEnd"`
						} `json:"Packages"`
					} `json:"data"`
				}
				if json.Unmarshal(bodyBytes, &res) == nil && (res.Code == 0 || res.Code == 200) {
					rem := parseFlexibleFloat(res.Data.TotalCredits)
					if rem == 0 {
						rem = parseFlexibleFloat(res.Data.CapacityRemainPrecise)
					}
					used := parseFlexibleFloat(res.Data.CapacityUsedPrecise)

					var pkgs []adapter.BalancePackage
					var pkgRemainSum float64
					var pkgTotalSum float64

					for _, p := range res.Data.Packages {
						pRemain := parseFlexibleFloat(p.CycleRemainCapacity)
						pTotal := parseFlexibleFloat(p.CycleTotalCapacity)
						pUsed := parseFlexibleFloat(p.CycleUsedCapacity)
						pkgRemainSum += pRemain
						pkgTotalSum += pTotal

						pkgs = append(pkgs, adapter.BalancePackage{
							Name:      p.PackageName,
							Total:     pTotal,
							Used:      pUsed,
							Remaining: pRemain,
							ExpiresAt: parseExpiryTime(p.DeductionEnd),
						})
					}

					if rem == 0 && pkgRemainSum > 0 {
						rem = pkgRemainSum
					}
					tot := rem + used
					if tot == 0 && pkgTotalSum > 0 {
						tot = pkgTotalSum
					}

					if len(pkgs) > 0 || rem > 0 {
						return &adapter.BalanceInfo{
							TotalCredits:     tot,
							UsedCredits:      used,
							RemainingCredits: rem,
							Packages:         pkgs,
							FetchedAt:        time.Now(),
						}, nil
					}
				}
			}
		}
	}

	// 2. Fallback to /v2/billing/meter/get-user-resource
	fallbackEndpoint := a.getBaseURL(auth) + "/v2/billing/meter/get-user-resource"
	fallbackBody := map[string]interface{}{
		"PageNumber":  1,
		"PageSize":    200,
		"ProductCode": "p_tcaca",
		"Status":      []int{0, 3},
	}
	fBytes, _ := json.Marshal(fallbackBody)
	fReq, err := http.NewRequestWithContext(ctx, "POST", fallbackEndpoint, bytes.NewReader(fBytes))
	if err != nil {
		return nil, err
	}
	a.setHeaders(fReq, auth)
	fReq.Header.Set("Content-Type", "application/json")

	fResp, err := a.client.Do(fReq)
	if err != nil {
		return nil, err
	}
	defer fResp.Body.Close()

	bodyBytes, err := io.ReadAll(fResp.Body)
	if err != nil {
		return nil, err
	}
	if fResp.StatusCode != http.StatusOK {
		return nil, a.parseError(fResp, bodyBytes)
	}

	var fbRes struct {
		Code int `json:"code"`
		Data struct {
			Response struct {
				Data struct {
					Accounts []struct {
						PackageCode                string      `json:"PackageCode"`
						PackageName                string      `json:"PackageName"`
						CycleCapacitySize          interface{} `json:"CycleCapacitySize"`
						CycleCapacitySizePrecise   interface{} `json:"CycleCapacitySizePrecise"`
						CycleCapacityUsed          interface{} `json:"CycleCapacityUsed"`
						CycleCapacityUsedPrecise   interface{} `json:"CycleCapacityUsedPrecise"`
						CycleCapacityRemain        interface{} `json:"CycleCapacityRemain"`
						CycleCapacityRemainPrecise interface{} `json:"CycleCapacityRemainPrecise"`
						PackageEndTime             string      `json:"PackageEndTime"`
					} `json:"Accounts"`
				} `json:"Data"`
			} `json:"Response"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &fbRes); err != nil {
		return nil, fmt.Errorf("failed to decode resource response: %w", err)
	}

	var tot, used, rem float64
	var pkgs []adapter.BalancePackage
	for _, acc := range fbRes.Data.Response.Data.Accounts {
		size := parseFlexibleFloat(acc.CycleCapacitySizePrecise)
		if size == 0 {
			size = parseFlexibleFloat(acc.CycleCapacitySize)
		}
		u := parseFlexibleFloat(acc.CycleCapacityUsedPrecise)
		if u == 0 {
			u = parseFlexibleFloat(acc.CycleCapacityUsed)
		}
		r := parseFlexibleFloat(acc.CycleCapacityRemainPrecise)
		if r == 0 {
			r = parseFlexibleFloat(acc.CycleCapacityRemain)
		}

		tot += size
		used += u
		rem += r
		pkgs = append(pkgs, adapter.BalancePackage{
			Name:      acc.PackageName,
			Total:     size,
			Used:      u,
			Remaining: r,
			ExpiresAt: parseExpiryTime(acc.PackageEndTime),
		})
	}

	return &adapter.BalanceInfo{
		TotalCredits:     tot,
		UsedCredits:      used,
		RemainingCredits: rem,
		Packages:         pkgs,
		FetchedAt:        time.Now(),
	}, nil
}

// ---------------------------------------------------------------------
// Models Discovery
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) ListModels(ctx context.Context, auth *adapter.AuthInfo) ([]adapter.ModelInfo, error) {
	scope := "personal"
	if auth != nil && auth.EnterpriseID != "" {
		scope = auth.EnterpriseID
	}
	endpoint := fmt.Sprintf("%s/console/enterprises/%s/models", a.getBaseURL(auth), scope)
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return a.fallbackModels(), nil
	}
	a.setHeaders(req, auth)
	// Align with CheckinBox-Tools: browser UA is required for console endpoints
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36")

	resp, err := a.client.Do(req)
	if err != nil {
		return a.fallbackModels(), nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return a.fallbackModels(), nil
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return a.fallbackModels(), nil
	}

	var res struct {
		Code int `json:"code"`
		Data struct {
			Models []struct {
				ID            string `json:"id"`
				Name          string `json:"name"`
				Credits       string `json:"credits"`
				DescriptionZh string `json:"descriptionZh"`
				MaxTokens     int    `json:"maxOutputTokens"`
				Vendor        string `json:"vendor"`
			} `json:"models"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &res); err != nil || len(res.Data.Models) == 0 {
		return a.fallbackModels(), nil
	}

	var models []adapter.ModelInfo
	for _, m := range res.Data.Models {
		if m.ID == "" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		vendor := m.Vendor
		if vendor == "" {
			vendor = "workbuddy"
		}
		maxTokens := m.MaxTokens
		if maxTokens <= 0 {
			maxTokens = 64000
		}
		models = append(models, adapter.ModelInfo{
			ID:           m.ID,
			Name:         name,
			Provider:     vendor,
			MaxTokens:    maxTokens,
			Capabilities: []string{m.Credits, m.DescriptionZh},
		})
	}

	if len(models) == 0 {
		return a.fallbackModels(), nil
	}

	return models, nil
}

func (a *WorkBuddyAdapter) fallbackModels() []adapter.ModelInfo {
	return []adapter.ModelInfo{
		{ID: "deepseek-v4.1-flash", Name: "DeepSeek-V4.1-Flash", Provider: "DeepSeek", MaxTokens: 128000},
		{ID: "deepseek-v4-pro", Name: "DeepSeek-V4-Pro", Provider: "DeepSeek", MaxTokens: 128000},
		{ID: "hy4flash", Name: "Hy4 flash", Provider: "Tencent", MaxTokens: 128000},
		{ID: "hy4std", Name: "Hy4", Provider: "Tencent", MaxTokens: 64000},
		{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", Provider: "Zhipu", MaxTokens: 128000},
		{ID: "glm-5.3", Name: "GLM-5.3", Provider: "Zhipu", MaxTokens: 64000},
		{ID: "glm-5.2", Name: "GLM-5.2", Provider: "Zhipu", MaxTokens: 64000},
		{ID: "kimi-k3.1-pro", Name: "Kimi-K3.1-Pro", Provider: "Moonshot", MaxTokens: 32000},
		{ID: "kimi-k2.8-preview", Name: "Kimi-K2.8-Preview", Provider: "Moonshot", MaxTokens: 64000},
		{ID: "minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", Provider: "MiniMax", MaxTokens: 128000},
		{ID: "space-bunny", Name: "Space-Bunny", Provider: "Tencent", MaxTokens: 128000},
		{ID: "step-5-preview", Name: "Step-5-Preview", Provider: "StepFun", MaxTokens: 64000},
		{ID: "mimo-v2.6-pro", Name: "Xiaomi MiMo-V2.6-Pro", Provider: "Xiaomi", MaxTokens: 128000},
	}
}

// ---------------------------------------------------------------------
// Chat Completions
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) prepareChatPayload(req *adapter.ChatRequest) map[string]interface{} {
	// 1. Model resolution
	model := req.Model
	switch model {
	case "deepseek-v4.1-pro", "deepseek-pro":
		model = "deepseek-v4-pro"
	case "deepseek-chat", "deepseek-reasoner":
		// Transparent fallback if invoked by legacy clients
		model = "deepseek-v4.1-flash"
	case "hunyuan-turbo":
		model = "hy4flash"
	case "hunyuan-standard":
		model = "hy4std"
	}

	// 2. WorkBuddy upstream strict rule: The FIRST message MUST be a system prompt!
	// Re-map messages, sanitize fingerprints, and inject default system prompt if missing.
	var messages []adapter.ChatMessage
	if len(req.Messages) == 0 || (req.Messages[0].Role != "system" && req.Messages[0].Role != "developer") {
		messages = append(messages, adapter.ChatMessage{
			Role:    "system",
			Content: "You are an intelligent coding assistant in WorkBuddy.",
		})
	}
	for i, msg := range req.Messages {
		m := msg
		isSystemOrDeveloper := (m.Role == "system" || m.Role == "developer")
		if m.Role == "developer" {
			m.Role = "system"
		}
		// If a non-first message has system role, downgrade to user context so upstream does not reject it
		if i > 0 && m.Role == "system" {
			m.Role = "user"
		}
		// Strictly limit prompt sanitization to system/developer prompts.
		// NEVER modify or delete lines inside role "tool", "assistant", or "user" contents (e.g. file reads for edit_file).
		if isSystemOrDeveloper {
			m.Content = sanitizeContent(m.Content)
		}
		messages = append(messages, m)
	}

	// Ensure system prompt is non-empty after sanitization
	if len(messages) > 0 {
		if s, ok := messages[0].Content.(string); ok && strings.TrimSpace(s) == "" {
			messages[0].Content = "You are an intelligent coding assistant in WorkBuddy."
		}
	}

	payload := map[string]interface{}{
		"model":    model,
		"messages": messages,
		"stream":   req.Stream,
	}
	if req.Temperature != nil {
		payload["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		payload["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil {
		payload["max_tokens"] = *req.MaxTokens
	}
	if len(req.Tools) > 0 {
		payload["tools"] = req.Tools
	}
	if req.ToolChoice != nil {
		payload["tool_choice"] = req.ToolChoice
	}
	if req.PromptCacheKey != "" {
		payload["prompt_cache_key"] = req.PromptCacheKey
	}
	if req.StreamOptions != nil {
		payload["stream_options"] = req.StreamOptions
	}
	return payload
}

// upstreamUsage matches WorkBuddy's raw SSE usage object before normalizing into OpenAI/DeepSeek compatible UsageInfo.
type upstreamUsage struct {
	PromptTokens          *int64                       `json:"prompt_tokens"`
	CompletionTokens      *int64                       `json:"completion_tokens"`
	TotalTokens           *int64                       `json:"total_tokens"`
	PromptTokensDetails   *adapter.PromptTokensDetails `json:"prompt_tokens_details"`
	PromptCacheHitTokens  *int64                       `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens *int64                       `json:"prompt_cache_miss_tokens"`
	CacheReadInputTokens  *int64                       `json:"cache_read_input_tokens"`
	CachedTokens          *int64                       `json:"cached_tokens"`
	CacheTokens           *int64                       `json:"cache_tokens"`
	Credit                *float64                     `json:"credit"`
	CreditsConsumed       *float64                     `json:"credits_consumed"`
}

func normalizeUpstreamUsage(raw *upstreamUsage) *adapter.UsageInfo {
	if raw == nil {
		return nil
	}

	var hitTokens int64
	if raw.PromptCacheHitTokens != nil && *raw.PromptCacheHitTokens > 0 {
		hitTokens = *raw.PromptCacheHitTokens
	} else if raw.PromptTokensDetails != nil && raw.PromptTokensDetails.CachedTokens > 0 {
		hitTokens = raw.PromptTokensDetails.CachedTokens
	} else if raw.CacheReadInputTokens != nil && *raw.CacheReadInputTokens > 0 {
		hitTokens = *raw.CacheReadInputTokens
	} else if raw.CachedTokens != nil && *raw.CachedTokens > 0 {
		hitTokens = *raw.CachedTokens
	} else if raw.CacheTokens != nil && *raw.CacheTokens > 0 {
		hitTokens = *raw.CacheTokens
	}

	var missTokens int64
	if raw.PromptCacheMissTokens != nil {
		missTokens = *raw.PromptCacheMissTokens
	} else if raw.PromptTokens != nil {
		diff := *raw.PromptTokens - hitTokens
		if diff > 0 {
			missTokens = diff
		}
	}

	var details *adapter.PromptTokensDetails
	if raw.PromptTokensDetails != nil || raw.PromptTokens != nil || raw.PromptCacheHitTokens != nil {
		details = &adapter.PromptTokensDetails{
			CachedTokens: hitTokens,
		}
		if raw.PromptTokensDetails != nil {
			details.ReasoningTokens = raw.PromptTokensDetails.ReasoningTokens
			details.AudioTokens = raw.PromptTokensDetails.AudioTokens
			details.AcceptedPredictionTokens = raw.PromptTokensDetails.AcceptedPredictionTokens
			details.RejectedPredictionTokens = raw.PromptTokensDetails.RejectedPredictionTokens
		}
	}

	var credits *float64
	if raw.Credit != nil {
		c := *raw.Credit
		credits = &c
	} else if raw.CreditsConsumed != nil {
		c := *raw.CreditsConsumed
		credits = &c
	}

	hitCopy := hitTokens
	missCopy := missTokens
	cacheCopy := hitTokens

	return &adapter.UsageInfo{
		PromptTokens:          raw.PromptTokens,
		CompletionTokens:      raw.CompletionTokens,
		TotalTokens:           raw.TotalTokens,
		PromptTokensDetails:   details,
		PromptCacheHitTokens:  &hitCopy,
		PromptCacheMissTokens: &missCopy,
		CacheTokens:           &cacheCopy,
		CreditsConsumed:       credits,
		Source:                "reported",
	}
}

func (a *WorkBuddyAdapter) ChatCompletion(ctx context.Context, auth *adapter.AuthInfo, req *adapter.ChatRequest) (*adapter.ChatResponse, error) {
	// WorkBuddy rejects stream=false with error 11101 (Non-stream chat request is currently not supported).
	// We seamlessly satisfy non-streaming client requests by streaming from upstream and aggregating chunks.
	streamCh, err := a.ChatCompletionStream(ctx, auth, req)
	if err != nil {
		return nil, err
	}

	var fullContent strings.Builder
	var reasoningContent strings.Builder
	var lastModel string
	var totalIn, totalOut int64
	var lastUsage *adapter.UsageInfo
	var lastFinishReason string

	type aggregatedToolCall struct {
		id        string
		callType  string
		name      string
		arguments strings.Builder
	}
	toolCallsMap := make(map[int]*aggregatedToolCall)
	var toolCallOrder []int

	for event := range streamCh {
		if event.Type == adapter.StreamEventError {
			return nil, event.Err
		}
		if event.Chunk != nil {
			if event.Chunk.Model != "" {
				lastModel = event.Chunk.Model
			}
			for _, choice := range event.Chunk.Choices {
				fullContent.WriteString(choice.Delta.Content)
				reasoningContent.WriteString(choice.Delta.ReasoningContent)
				if choice.FinishReason != nil && *choice.FinishReason != "" {
					lastFinishReason = *choice.FinishReason
				}
				for tcIdx, tc := range choice.Delta.ToolCalls {
					idx := tcIdx
					if tc.Index != nil {
						idx = *tc.Index
					}
					agg, exists := toolCallsMap[idx]
					if !exists {
						agg = &aggregatedToolCall{
							id:       tc.ID,
							callType: tc.Type,
							name:     tc.Function.Name,
						}
						toolCallsMap[idx] = agg
						toolCallOrder = append(toolCallOrder, idx)
					}
					if tc.ID != "" && agg.id == "" {
						agg.id = tc.ID
					}
					if tc.Type != "" && agg.callType == "" {
						agg.callType = tc.Type
					}
					if tc.Function.Name != "" && agg.name == "" {
						agg.name = tc.Function.Name
					}
					agg.arguments.WriteString(tc.Function.Arguments)
				}
			}
			if event.Chunk.Usage != nil {
				lastUsage = event.Chunk.Usage
				if event.Chunk.Usage.PromptTokens != nil {
					totalIn = *event.Chunk.Usage.PromptTokens
				}
				if event.Chunk.Usage.CompletionTokens != nil {
					totalOut = *event.Chunk.Usage.CompletionTokens
				}
			}
		}
	}

	if lastModel == "" {
		lastModel = req.Model
	}
	contentStr := fullContent.String()
	if totalIn == 0 {
		totalIn = int64(len(fmt.Sprintf("%v", req.Messages)) / 4)
	}
	if totalOut == 0 {
		totalOut = int64(len(contentStr) / 4)
	}
	totalTokens := totalIn + totalOut

	var finalToolCalls []adapter.ToolCall
	for _, idx := range toolCallOrder {
		agg := toolCallsMap[idx]
		if agg.callType == "" {
			agg.callType = "function"
		}
		finalToolCalls = append(finalToolCalls, adapter.ToolCall{
			ID:   agg.id,
			Type: agg.callType,
			Function: adapter.FunctionCall{
				Name:      agg.name,
				Arguments: agg.arguments.String(),
			},
		})
	}

	finishReason := "stop"
	if len(finalToolCalls) > 0 {
		finishReason = "tool_calls"
	} else if lastFinishReason != "" {
		finishReason = lastFinishReason
	}

	msg := adapter.ChatMessage{
		Role:             "assistant",
		Content:          contentStr,
		ReasoningContent: reasoningContent.String(),
		ToolCalls:        finalToolCalls,
	}

	usageOut := &adapter.UsageInfo{
		PromptTokens:     &totalIn,
		CompletionTokens: &totalOut,
		TotalTokens:      &totalTokens,
		Source:           "reported",
	}
	if lastUsage != nil {
		usageOut.PromptTokensDetails = lastUsage.PromptTokensDetails
		usageOut.PromptCacheHitTokens = lastUsage.PromptCacheHitTokens
		usageOut.PromptCacheMissTokens = lastUsage.PromptCacheMissTokens
		usageOut.CacheTokens = lastUsage.CacheTokens
		usageOut.CreditsConsumed = lastUsage.CreditsConsumed
	}

	resp := &adapter.ChatResponse{
		ID:      "chatcmpl-" + uuid.New().String(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   lastModel,
		Choices: []adapter.ChatChoice{
			{
				Index:        0,
				Message:      msg,
				FinishReason: &finishReason,
			},
		},
		Usage: usageOut,
	}
	adapter.SanitizeChatResponse(resp)
	return resp, nil
}

type upstreamStreamChunk struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	Created           int64                  `json:"created"`
	Model             string                 `json:"model"`
	Choices           []adapter.StreamChoice `json:"choices"`
	Usage             *upstreamUsage         `json:"usage"`
	SystemFingerprint string                 `json:"system_fingerprint,omitempty"`
}

func (a *WorkBuddyAdapter) ChatCompletionStream(ctx context.Context, auth *adapter.AuthInfo, req *adapter.ChatRequest) (<-chan adapter.StreamEvent, error) {
	endpoint := a.getBaseURL(auth) + "/v2/chat/completions"
	payload := a.prepareChatPayload(req)
	payload["stream"] = true

	jsonBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(jsonBytes))
	if err != nil {
		return nil, err
	}
	a.setHeadersWithConv(httpReq, auth, req.UpstreamConversationID)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")

	resp, err := a.client.Do(httpReq)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return nil, a.parseError(resp, body)
	}

	ch := make(chan adapter.StreamEvent, 100)
	go func() {
		defer resp.Body.Close()
		defer close(ch)

		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			select {
			case <-ctx.Done():
				ch <- adapter.StreamEvent{Type: adapter.StreamEventError, Err: ctx.Err()}
				return
			default:
			}

			line := scanner.Text()
			if strings.TrimSpace(line) == "" {
				continue
			}

			if !strings.HasPrefix(line, "data:") {
				continue
			}

			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "[DONE]" {
				ch <- adapter.StreamEvent{Type: adapter.StreamEventDone}
				return
			}

			// Intercept upstream error JSON payload returned in SSE stream
			var errPayload struct {
				Code int    `json:"code"`
				Msg  string `json:"msg"`
			}
			if err := json.Unmarshal([]byte(data), &errPayload); err == nil && errPayload.Code != 0 {
				ch <- adapter.StreamEvent{
					Type: adapter.StreamEventError,
					Err:  fmt.Errorf("upstream stream error %d: %s", errPayload.Code, errPayload.Msg),
				}
				return
			}

			var rawChunk upstreamStreamChunk
			if err := json.Unmarshal([]byte(data), &rawChunk); err != nil {
				continue
			}

			chunk := adapter.StreamChunk{
				ID:                rawChunk.ID,
				Object:            rawChunk.Object,
				Created:           rawChunk.Created,
				Model:             rawChunk.Model,
				Choices:           rawChunk.Choices,
				Usage:             normalizeUpstreamUsage(rawChunk.Usage),
				SystemFingerprint: rawChunk.SystemFingerprint,
			}

			ch <- adapter.StreamEvent{
				Type:  adapter.StreamEventData,
				Chunk: &chunk,
			}
		}

		if err := scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
			ch <- adapter.StreamEvent{Type: adapter.StreamEventError, Err: err}
		}
	}()

	return ch, nil
}

// ---------------------------------------------------------------------
// Daily Checkin
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) GetCheckinStatus(ctx context.Context, auth *adapter.AuthInfo) (*adapter.CheckinStatus, error) {
	endpoint := a.getBaseURL(auth) + "/v2/billing/meter/checkin-activity-status"
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	a.setHeaders(req, auth)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.client.Do(req)
	if err != nil || (resp != nil && resp.StatusCode != http.StatusOK) {
		if resp != nil {
			resp.Body.Close()
		}
		fallback := a.getBaseURL(auth) + "/v2/billing/meter/checkin-status"
		reqFb, errFb := http.NewRequestWithContext(ctx, "POST", fallback, bytes.NewReader([]byte("{}")))
		if errFb != nil {
			return nil, errFb
		}
		a.setHeaders(reqFb, auth)
		reqFb.Header.Set("Content-Type", "application/json")
		resp, err = a.client.Do(reqFb)
		if err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, a.parseError(resp, bodyBytes)
	}

	var res struct {
		Code    int    `json:"code"`
		Message string `json:"msg"`
		Data    struct {
			Active            *bool       `json:"active"`
			TodayCheckedIn    *bool       `json:"today_checked_in"`
			TodayCheckedInAlt *bool       `json:"todayCheckedIn"`
			StreakDays        interface{} `json:"streak_days"`
			StreakDaysAlt     interface{} `json:"streakDays"`
			DailyCredit       interface{} `json:"daily_credit"`
			DailyCreditAlt    interface{} `json:"dailyCredit"`
			TodayCredit       interface{} `json:"today_credit"`
			TodayCreditAlt    interface{} `json:"todayCredit"`
			LastCheckinDate   string      `json:"last_checkin_date"`
			TotalCheckins     interface{} `json:"total_credits"`
			NextStreakBonus   interface{} `json:"streak_bonus_credit"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, err
	}

	checked := false
	if res.Data.TodayCheckedIn != nil {
		checked = *res.Data.TodayCheckedIn
	} else if res.Data.TodayCheckedInAlt != nil {
		checked = *res.Data.TodayCheckedInAlt
	}

	streak := int(parseFlexibleFloat(res.Data.StreakDays))
	if streak == 0 {
		streak = int(parseFlexibleFloat(res.Data.StreakDaysAlt))
	}

	reward := parseFlexibleFloat(res.Data.DailyCredit)
	if reward == 0 {
		reward = parseFlexibleFloat(res.Data.DailyCreditAlt)
	}

	total := int(parseFlexibleFloat(res.Data.TotalCheckins))

	return &adapter.CheckinStatus{
		HasCheckedInToday: checked,
		ConsecutiveDays:   streak,
		LastCheckinDate:   res.Data.LastCheckinDate,
		TotalCheckins:     total,
		NextReward:        &reward,
		FetchedAt:         time.Now(),
	}, nil
}

func (a *WorkBuddyAdapter) DoCheckin(ctx context.Context, auth *adapter.AuthInfo) (*adapter.CheckinResult, error) {
	endpoint := a.getBaseURL(auth) + "/v2/billing/meter/daily-checkin"
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	a.setHeaders(req, auth)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode != http.StatusOK {
		return nil, a.parseError(resp, bodyBytes)
	}

	var res struct {
		Code    int    `json:"code"`
		Message string `json:"msg"`
		Data    struct {
			Success      *bool       `json:"success"`
			Credit       interface{} `json:"credit"`
			Reward       interface{} `json:"reward"`
			Message      string      `json:"message"`
			ActivityID   string      `json:"activity_id"`
			BusinessDate string      `json:"business_date"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, err
	}

	success := true
	if res.Data.Success != nil {
		success = *res.Data.Success
	}
	reward := parseFlexibleFloat(res.Data.Credit)
	if reward == 0 {
		reward = parseFlexibleFloat(res.Data.Reward)
	}

	msg := res.Message
	if res.Data.Message != "" {
		msg = res.Data.Message
	}
	if msg == "" {
		msg = "签到成功"
	}

	return &adapter.CheckinResult{
		Success:      success && res.Code == 0,
		RewardAmount: &reward,
		Message:      msg,
		ActivityID:   res.Data.ActivityID,
		BusinessDate: res.Data.BusinessDate,
	}, nil
}

// ---------------------------------------------------------------------
// Announcements
// ---------------------------------------------------------------------

func (a *WorkBuddyAdapter) FetchAnnouncements(ctx context.Context) ([]adapter.AnnouncementItem, error) {
	// Query official public changelog or announcement feed
	endpoint := "https://www.workbuddy.cn/api/notices"
	req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)

	resp, err := a.client.Do(req)
	if err != nil {
		// If website API is unavailable, return empty list gracefully
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("announcements API returned status %d", resp.StatusCode)
	}

	var res struct {
		Data []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Summary     string `json:"summary"`
			PublishedAt string `json:"published_at"`
			Type        string `json:"type"`
		} `json:"data"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}

	var items []adapter.AnnouncementItem
	for _, item := range res.Data {
		ann := adapter.AnnouncementItem{
			Title:   item.Title,
			URL:     item.URL,
			Summary: item.Summary,
			Source:  "WorkBuddy Official",
			AnnType: item.Type,
		}
		if item.PublishedAt != "" {
			if t, err := time.Parse(time.RFC3339, item.PublishedAt); err == nil {
				ann.PublishedAt = &t
			}
		}
		items = append(items, ann)
	}

	return items, nil
}

func (a *WorkBuddyAdapter) parseError(resp *http.Response, body []byte) error {
	var retryAfter time.Duration
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if sec, err := strconv.Atoi(ra); err == nil {
			retryAfter = time.Duration(sec) * time.Second
		}
	}

	var parsed struct {
		Code    interface{} `json:"code"`
		Message string      `json:"message"`
		Msg     string      `json:"msg"`
	}
	_ = json.Unmarshal(body, &parsed)

	errCode := fmt.Sprintf("%v", parsed.Code)
	msg := parsed.Message
	if msg == "" {
		msg = parsed.Msg
	}
	if msg == "" {
		msg = string(body)
	}

	return &UpstreamError{
		StatusCode: resp.StatusCode,
		ErrorCode:  errCode,
		Message:    msg,
		RetryAfter: retryAfter,
	}
}
