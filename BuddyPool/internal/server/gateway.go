package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/router"
)

type GatewayHandler struct {
	router *router.Router
	keyMgr *apikey.Manager
	db     *database.DB
}

func NewGatewayHandler(r *router.Router, kMgr *apikey.Manager, db *database.DB) *GatewayHandler {
	return &GatewayHandler{
		router: r,
		keyMgr: kMgr,
		db:     db,
	}
}

// ListModels implements GET /v1/models.
func (h *GatewayHandler) ListModels(c *gin.Context) {
	key := GetContextAPIKey(c)
	if key == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	if key.IsMaster {
		if resolved, err := h.keyMgr.ResolveChildKey(key); err == nil && resolved != nil {
			key = resolved
		}
	}

	var whitelist []string
	_ = json.Unmarshal([]byte(key.ModelWhitelist), &whitelist)

	// Genuine WorkBuddy models available
	modelsList := []gin.H{
		{"id": "deepseek-v4.1-flash", "object": "model", "created": time.Now().Unix(), "owned_by": "deepseek"},
		{"id": "deepseek-v4-pro", "object": "model", "created": time.Now().Unix(), "owned_by": "deepseek"},
		{"id": "hy4flash", "object": "model", "created": time.Now().Unix(), "owned_by": "tencent"},
		{"id": "hy4std", "object": "model", "created": time.Now().Unix(), "owned_by": "tencent"},
		{"id": "glm-5.3-flash", "object": "model", "created": time.Now().Unix(), "owned_by": "zhipu"},
		{"id": "glm-5.3", "object": "model", "created": time.Now().Unix(), "owned_by": "zhipu"},
		{"id": "glm-5.2", "object": "model", "created": time.Now().Unix(), "owned_by": "zhipu"},
		{"id": "kimi-k3.1-pro", "object": "model", "created": time.Now().Unix(), "owned_by": "moonshot"},
		{"id": "kimi-k2.8-preview", "object": "model", "created": time.Now().Unix(), "owned_by": "moonshot"},
		{"id": "minimax-m3.1-flash", "object": "model", "created": time.Now().Unix(), "owned_by": "minimax"},
		{"id": "space-bunny", "object": "model", "created": time.Now().Unix(), "owned_by": "tencent"},
		{"id": "step-5-preview", "object": "model", "created": time.Now().Unix(), "owned_by": "stepfun"},
		{"id": "mimo-v2.6-pro", "object": "model", "created": time.Now().Unix(), "owned_by": "xiaomi"},
	}

	// Filter by whitelist if configured
	var filtered []gin.H
	if len(whitelist) == 0 {
		filtered = modelsList
	} else {
		for _, m := range modelsList {
			id := m["id"].(string)
			if h.keyMgr.CheckModelAllowed(key, id) {
				filtered = append(filtered, m)
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"object": "list",
		"data":   filtered,
	})
}

// ChatCompletions implements POST /v1/chat/completions (Stream and Non-stream).
func (h *GatewayHandler) ChatCompletions(c *gin.Context) {
	key := GetContextAPIKey(c)
	if key == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	var req adapter.ChatRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": gin.H{
				"message": fmt.Sprintf("Invalid request payload: %v", err),
				"type":    "invalid_request_error",
				"code":    "bad_request",
			},
		})
		return
	}

	if req.Model == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": gin.H{
				"message": "Model parameter is required",
				"type":    "invalid_request_error",
				"code":    "missing_required_parameter",
			},
		})
		return
	}

	sessionHdr := c.GetHeader("X-Session-ID")
	if sessionHdr == "" {
		sessionHdr = c.GetHeader("X-Conversation-ID")
	}
	fingerprint := h.router.Affinity().BuildSessionFingerprint(sessionHdr, &req)
	req.SessionFingerprint = fingerprint

	if key.IsMaster {
		preferredSubID, _, _, epoch, _ := h.router.Affinity().GetAffinity(key.ID, req.Model, fingerprint)
		resolvedKey, err := h.keyMgr.ResolveChildKeyWithPreference(key, preferredSubID, nil)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": gin.H{
					"message": fmt.Sprintf("Master API key dispatch failed: %v", err),
					"type":    "invalid_request_error",
					"code":    "master_key_routing_error",
				},
			})
			return
		}
		// Keep master key's sticky sub-key binding updated alongside resolved key's affinity
		h.router.Affinity().SetAffinity(key.ID, req.Model, fingerprint, resolvedKey.ID, "", epoch)
		key = resolvedKey
	}

	// Stream handler
	if req.Stream {
		h.handleStreamCompletion(c, key, &req)
		return
	}

	// Non-streaming handler
	resp, _, err := h.router.ForwardChat(c.Request.Context(), key, &req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": err.Error(),
				"type":    "api_error",
				"code":    "upstream_error",
			},
		})
		return
	}

	adapter.SanitizeChatResponse(resp)
	c.JSON(http.StatusOK, resp)
}

func (h *GatewayHandler) handleStreamCompletion(c *gin.Context, key *models.APIKey, req *adapter.ChatRequest) {
	streamCh, _, err := h.router.ForwardChatStream(c.Request.Context(), key, req)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": err.Error(),
				"type":    "api_error",
				"code":    "upstream_stream_error",
			},
		})
		return
	}

	// Set SSE Headers
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("Transfer-Encoding", "chunked")
	c.Writer.Flush()

	sanitizer := adapter.NewToolCallSanitizer()

	c.Stream(func(w io.Writer) bool {
		event, ok := <-streamCh
		if !ok {
			fmt.Fprintf(w, "data: [DONE]\n\n")
			return false
		}

		switch event.Type {
		case adapter.StreamEventData:
			if event.Chunk != nil {
				if !sanitizer.SanitizeStreamChunk(event.Chunk) {
					return true
				}
				dataBytes, err := json.Marshal(event.Chunk)
				if err == nil {
					fmt.Fprintf(w, "data: %s\n\n", string(dataBytes))
				}
			}
			return true
		case adapter.StreamEventDone:
			fmt.Fprintf(w, "data: [DONE]\n\n")
			return false
		case adapter.StreamEventError:
			// If stream failed mid-way, log and stop
			return false
		}
		return true
	})
}

// GetSelfQuota implements GET /api/self/quota.
func (h *GatewayHandler) GetSelfQuota(c *gin.Context) {
	key := GetContextAPIKey(c)
	if key == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	info, err := h.keyMgr.GetKeyQuotaInfo(key)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, info)
}

// GetSelfUsage implements GET /api/self/usage.
func (h *GatewayHandler) GetSelfUsage(c *gin.Context) {
	key := GetContextAPIKey(c)
	if key == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	requests, err := h.db.ListRequests(100, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	var keyRequests []gin.H
	var totalIn, totalOut int64
	var totalCredits float64

	for _, r := range requests {
		if r.KeyID == key.ID {
			if r.InputTokens != nil {
				totalIn += *r.InputTokens
			}
			if r.OutputTokens != nil {
				totalOut += *r.OutputTokens
			}
			if r.UpstreamCreditsConsumed != nil {
				totalCredits += *r.UpstreamCreditsConsumed
			}
			keyRequests = append(keyRequests, gin.H{
				"request_id":       r.RequestID,
				"model":            r.RequestedModel,
				"upstream_model":   r.UpstreamModel,
				"status":           r.Status,
				"start_time":       r.StartTime,
				"end_time":         r.EndTime,
				"input_tokens":     r.InputTokens,
				"output_tokens":    r.OutputTokens,
				"credits_consumed": r.UpstreamCreditsConsumed,
				"usage_source":     r.UsageSource,
			})
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"key_id":                key.ID,
		"key_name":              key.Name,
		"total_requests":        len(keyRequests),
		"total_input_tokens":    totalIn,
		"total_output_tokens":   totalOut,
		"total_credits_consumed": totalCredits,
		"recent_requests":       keyRequests,
	})
}
