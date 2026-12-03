package account

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

type AuthSessionStatus string

const (
	AuthSessionStatusPending   AuthSessionStatus = "pending"
	AuthSessionStatusConfirmed AuthSessionStatus = "confirmed"
	AuthSessionStatusExpired   AuthSessionStatus = "expired"
)

type QRCodeAuthSession struct {
	SessionID   string            `json:"session_id"`
	AuthURL     string            `json:"auth_url"`
	QRCodeData  string            `json:"qrcode_data"` // Target URL to encode into QR Code
	Status      AuthSessionStatus `json:"status"`
	UpstreamUID string            `json:"upstream_uid,omitempty"`
	AccountName string            `json:"account_name,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`

	// Fulfilled credentials
	AccessToken  string `json:"-"`
	RefreshToken string `json:"-"`
}

type AuthFlowManager struct {
	mu         sync.RWMutex
	qrSessions map[string]*QRCodeAuthSession
	accountMgr *Manager
	httpClient *http.Client
}

func NewAuthFlowManager(accMgr *Manager) *AuthFlowManager {
	return &AuthFlowManager{
		qrSessions: make(map[string]*QRCodeAuthSession),
		accountMgr: accMgr,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

// CreateQRCodeSession requests a genuine IDE OAuth state from WorkBuddy servers.
func (f *AuthFlowManager) CreateQRCodeSession(adapterName string) (*QRCodeAuthSession, error) {
	// Call Tencent WorkBuddy IDE auth state API
	url := "https://www.workbuddy.cn/v2/plugin/auth/state?platform=ide"
	req, err := http.NewRequest("POST", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 WorkBuddy/5.9.3")

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求官方授权通道失败: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取官方响应失败: %w", err)
	}

	var res struct {
		Code int `json:"code"`
		Data struct {
			State   string `json:"state"`
			AuthURL string `json:"authUrl"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return nil, fmt.Errorf("解析官方授权响应失败: %w", err)
	}

	if res.Data.State == "" || res.Data.AuthURL == "" {
		return nil, fmt.Errorf("官方接口未返回授权地址或状态: %s", string(bodyBytes))
	}

	now := time.Now()
	expiresAt := now.Add(15 * time.Minute)

	session := &QRCodeAuthSession{
		SessionID:  res.Data.State,
		AuthURL:    res.Data.AuthURL,
		QRCodeData: res.Data.AuthURL,
		Status:     AuthSessionStatusPending,
		CreatedAt:  now,
		ExpiresAt:  expiresAt,
	}

	f.mu.Lock()
	f.qrSessions[res.Data.State] = session
	f.mu.Unlock()

	return session, nil
}

// GetQRCodeStatus polls Tencent WorkBuddy server to check if user authorized via browser or QR code.
func (f *AuthFlowManager) GetQRCodeStatus(sessionID string) (*QRCodeAuthSession, error) {
	f.mu.RLock()
	session, exists := f.qrSessions[sessionID]
	f.mu.RUnlock()

	if !exists {
		return nil, errors.New("授权会话不存在或已过期")
	}

	if session.Status == AuthSessionStatusConfirmed {
		return session, nil
	}

	if time.Now().After(session.ExpiresAt) {
		session.Status = AuthSessionStatusExpired
		return session, nil
	}

	// Poll Tencent server
	tokenURL := fmt.Sprintf("https://www.workbuddy.cn/v2/plugin/auth/token?state=%s", sessionID)
	req, err := http.NewRequest("GET", tokenURL, nil)
	if err != nil {
		return session, nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 WorkBuddy/5.9.3")

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return session, nil
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNotFound {
		return session, nil
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return session, nil
	}

	var res struct {
		Code int `json:"code"`
		Data struct {
			AccessToken     string `json:"accessToken"`
			AccessTokenAlt  string `json:"access_token"`
			RefreshToken    string `json:"refreshToken"`
			RefreshTokenAlt string `json:"refresh_token"`
		} `json:"data"`
	}

	if err := json.Unmarshal(bodyBytes, &res); err != nil {
		return session, nil
	}

	// 11217 means "login ing..."
	if res.Code != 0 {
		return session, nil
	}

	accToken := res.Data.AccessToken
	if accToken == "" {
		accToken = res.Data.AccessTokenAlt
	}
	if accToken == "" {
		return session, nil
	}

	rfToken := res.Data.RefreshToken
	if rfToken == "" {
		rfToken = res.Data.RefreshTokenAlt
	}

	// User confirmed! Query account info (uid, nickname)
	accountURL := fmt.Sprintf("https://www.workbuddy.cn/v2/plugin/login/account?state=%s", sessionID)
	accReq, _ := http.NewRequest("GET", accountURL, nil)
	accReq.Header.Set("Accept", "application/json")
	accReq.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 WorkBuddy/5.9.3")

	uid := ""
	nickname := ""
	if accResp, err := f.httpClient.Do(accReq); err == nil {
		defer accResp.Body.Close()
		var accRes struct {
			Code int `json:"code"`
			Data struct {
				UID      string `json:"uid"`
				Nickname string `json:"nickname"`
			} `json:"data"`
		}
		if accBytes, err := io.ReadAll(accResp.Body); err == nil {
			_ = json.Unmarshal(accBytes, &accRes)
			uid = accRes.Data.UID
			nickname = accRes.Data.Nickname
		}
	}

	if uid == "" {
		uid = "wb_user_" + sessionID[:8]
	}
	if nickname == "" {
		nickname = "WorkBuddy用户-" + uid[:8]
	}

	// Save to DB via account manager
	acc, err := f.accountMgr.ImportAccount(&ImportPayload{
		Name:         nickname,
		Type:         "personal",
		Region:       "cn",
		Domain:       "www.workbuddy.cn",
		AccessToken:  accToken,
		RefreshToken: rfToken,
		UpstreamUID:  uid,
		Notes:        "通过腾讯 WorkBuddy 官方快捷授权通道接入",
		AdapterName:  "workbuddy",
	})
	if err != nil {
		return nil, fmt.Errorf("纳管授权账号失败: %w", err)
	}

	f.mu.Lock()
	session.Status = AuthSessionStatusConfirmed
	session.UpstreamUID = acc.UpstreamUID
	session.AccountName = acc.Name
	session.AccessToken = accToken
	session.RefreshToken = rfToken
	f.mu.Unlock()

	return session, nil
}
