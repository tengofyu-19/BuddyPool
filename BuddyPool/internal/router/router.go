package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/adapter"
	"github.com/nicegui/buddypool/internal/adapter/workbuddy"
	"github.com/nicegui/buddypool/internal/apikey"
	"github.com/nicegui/buddypool/internal/ledger"
	"github.com/nicegui/buddypool/internal/models"
	"github.com/nicegui/buddypool/internal/pool"
)

const (
	DefaultEstimatedCreditsPerRequest = 0.5 // Estimated reservation hold
	MaxRetries                        = 3
)

type Router struct {
	accountMgr *account.Manager
	poolMgr    *pool.Manager
	keyMgr     *apikey.Manager
	ledger     *ledger.Ledger
	affinity   *SessionAffinityManager
}

func NewRouter(accMgr *account.Manager, pMgr *pool.Manager, kMgr *apikey.Manager, led *ledger.Ledger) *Router {
	return &Router{
		accountMgr: accMgr,
		poolMgr:    pMgr,
		keyMgr:     kMgr,
		ledger:     led,
		affinity:   NewSessionAffinityManager(DefaultSessionAffinityTTL),
	}
}

// Affinity exposes the session affinity & model negative-cache manager.
func (r *Router) Affinity() *SessionAffinityManager {
	return r.affinity
}

func isUnsupportedModelError(err error) bool {
	if err == nil {
		return false
	}
	var upErr *workbuddy.UpstreamError
	if errors.As(err, &upErr) {
		if upErr.ErrorCode == "11158" {
			return true
		}
	}
	msg := err.Error()
	return strings.Contains(msg, "(11158)") || strings.Contains(msg, `"code":11158`) || strings.Contains(msg, "is not allowed for user type")
}

func cloneRequestWithConv(req *adapter.ChatRequest, convID string) *adapter.ChatRequest {
	if req == nil {
		return nil
	}
	cp := *req
	cp.UpstreamConversationID = convID
	return &cp
}

func extractCacheCounts(u *adapter.UsageInfo) (hitTokens, missTokens *int64) {
	if u == nil {
		return nil, nil
	}
	var hit int64
	hasHit := false
	if u.PromptCacheHitTokens != nil {
		hit = *u.PromptCacheHitTokens
		hasHit = true
	} else if u.PromptTokensDetails != nil {
		hit = u.PromptTokensDetails.CachedTokens
		hasHit = true
	} else if u.CacheTokens != nil {
		hit = *u.CacheTokens
		hasHit = true
	}
	if hasHit {
		hitVal := hit
		hitTokens = &hitVal
	}
	if u.PromptCacheMissTokens != nil {
		missVal := *u.PromptCacheMissTokens
		missTokens = &missVal
	} else if hasHit && u.PromptTokens != nil {
		diff := *u.PromptTokens - hit
		if diff < 0 {
			diff = 0
		}
		missTokens = &diff
	}
	return hitTokens, missTokens
}

// ForwardChat handles non-streaming Chat completions following steps 1-8.
func (r *Router) ForwardChat(ctx context.Context, key *models.APIKey, req *adapter.ChatRequest) (*adapter.ChatResponse, *models.Request, error) {
	requestID := uuid.New().String()
	startTime := time.Now()

	// Step 1 & 2: Model whitelist check
	if !r.keyMgr.CheckModelAllowed(key, req.Model) {
		return nil, nil, apikey.ErrModelNotAllowed
	}

	// Resolve pool
	poolID, err := r.resolvePoolID(key)
	if err != nil {
		return nil, nil, err
	}

	record := &models.Request{
		RequestID:      requestID,
		KeyID:          key.ID,
		PoolID:         poolID,
		RequestedModel: req.Model,
		MappedModel:    req.Model,
		UpstreamModel:  "unknown",
		Status:         models.RequestStatusPending,
		StartTime:      startTime,
		UsageSource:    models.UsageSourceUnknown,
		IsStream:       false,
	}
	_ = r.ledger.RecordRequest(record)

	fp := req.SessionFingerprint
	if fp == "" {
		fp = r.affinity.BuildSessionFingerprint("", req)
	}
	_, preferredAcc, _, baseEpoch, hasAffinity := r.affinity.GetAffinity(key.ID, req.Model, fp)
	excludeAccs := make(map[string]bool)
	refreshedTried := make(map[string]bool)

	var lastErr error
	var response *adapter.ChatResponse

	for attemptIndex := 0; attemptIndex <= MaxRetries; attemptIndex++ {
		// Step 3, 4, 5: Select eligible account with session affinity & exclusions
		candidate, err := r.poolMgr.SelectAccountWithOptions(ctx, poolID, req.Model, &pool.AccountSelectOptions{
			PreferredAccountID: preferredAcc,
			ExcludeAccountIDs:  excludeAccs,
			IsModelBlocked:     r.affinity.IsModelUnsupported,
		})
		if err != nil {
			lastErr = err
			break
		}

		acc := candidate.Account
		pa := candidate.PoolAccount

		// Determine deterministic UpstreamConversationID (new UUIDv5 if account changed/failover)
		epoch := baseEpoch
		if hasAffinity && acc.ID != preferredAcc {
			epoch = baseEpoch + 1
		}
		convID := DeriveConversationUUID(fp, acc.ID, epoch)

		// Step 6: Atomic reservation & concurrency lease
		reservation, err := r.ledger.Reserve(ctx, requestID, key.ID, acc.ID, DefaultEstimatedCreditsPerRequest, "credits")
		if err != nil {
			lastErr = err
			break
		}

		if !r.poolMgr.AcquireConcurrencyLease(acc.ID, pa.MaxConcurrency) {
			_ = r.ledger.Release(ctx, reservation.ID)
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			continue
		}

		attemptID := uuid.New().String()
		attStartTime := time.Now()
		attempt := &models.RequestAttempt{
			AttemptID:   attemptID,
			RequestID:   requestID,
			AccountID:   acc.ID,
			StartTime:   attStartTime,
			UsageSource: models.UsageSourceUnknown,
		}

		// Step 7: Invoke upstream adapter
		auth, err := r.accountMgr.GetDecryptedAuth(&acc)
		if err != nil {
			r.poolMgr.ReleaseConcurrencyLease(acc.ID)
			_ = r.ledger.Release(ctx, reservation.ID)
			attempt.Status = models.AttemptStatusFailed
			attempt.ErrorMessage = err.Error()
			attEndTime := time.Now()
			attempt.EndTime = &attEndTime
			_ = r.ledger.RecordAttempt(attempt)
			lastErr = err
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			continue
		}

		adp := r.accountMgr.GetAdapter(&acc)
		reqAttempt := cloneRequestWithConv(req, convID)
		resp, chatErr := adp.ChatCompletion(ctx, auth, reqAttempt)

		attEndTime := time.Now()
		attempt.EndTime = &attEndTime
		r.poolMgr.ReleaseConcurrencyLease(acc.ID)

		if chatErr != nil {
			attempt.Status = models.AttemptStatusFailed
			attempt.ErrorMessage = chatErr.Error()
			_ = r.ledger.Release(ctx, reservation.ID)

			if isUnsupportedModelError(chatErr) {
				attempt.ErrorCode = "11158"
				_ = r.ledger.RecordAttempt(attempt)
				r.affinity.MarkModelUnsupported(acc.ID, req.Model, DefaultModelUnsupportedNegTTL)
				excludeAccs[acc.ID] = true
				preferredAcc = ""
				lastErr = chatErr
				record.RetryCount++
				continue
			}

			var upErr *workbuddy.UpstreamError
			if errors.As(chatErr, &upErr) {
				attempt.ErrorCode = fmt.Sprintf("%d", upErr.StatusCode)
				// Case 1: 401 Unauthorized -> Serialized refresh and retry once on same account
				if upErr.StatusCode == 401 && !refreshedTried[acc.ID] {
					refreshedTried[acc.ID] = true
					_ = r.ledger.RecordAttempt(attempt)
					_, refErr := r.accountMgr.RefreshTokenSerialized(ctx, acc.ID)
					if refErr == nil {
						record.RetryCount++
						continue
					}
				}
				// Case 2: 429 Rate Limited -> Enforce cooldown and failover
				if upErr.StatusCode == 429 {
					_ = r.ledger.RecordAttempt(attempt)
					dur := upErr.RetryAfter
					if dur <= 0 {
						dur = 30 * time.Second
					}
					r.accountMgr.SetAccountCooldown(acc.ID, dur)
					excludeAccs[acc.ID] = true
					preferredAcc = ""
					lastErr = chatErr
					record.RetryCount++
					continue
				}
				// Case 3: 403 Forbidden / Banned -> Do NOT switch account to bypass
				if upErr.StatusCode == 403 {
					_ = r.ledger.RecordAttempt(attempt)
					lastErr = fmt.Errorf("upstream forbidden (403): %s", upErr.Message)
					break
				}
			}

			_ = r.ledger.RecordAttempt(attempt)
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			lastErr = chatErr
			record.RetryCount++
			continue
		}

		// Commit/refresh session affinity binding
		r.affinity.SetAffinity(key.ID, req.Model, fp, "", acc.ID, epoch)

		// Step 8: Success - settle reservation and record actual usage (including cache metrics & real credits)
		attempt.Status = models.AttemptStatusSuccess
		if resp.Usage != nil {
			attempt.TokensIn = resp.Usage.PromptTokens
			attempt.TokensOut = resp.Usage.CompletionTokens
			attempt.CreditsConsumed = resp.Usage.CreditsConsumed
			attempt.UsageSource = models.UsageSource(resp.Usage.Source)

			cacheHit, cacheMiss := extractCacheCounts(resp.Usage)
			record.InputTokens = resp.Usage.PromptTokens
			record.OutputTokens = resp.Usage.CompletionTokens
			record.CacheTokens = cacheHit
			record.CacheMissTokens = cacheMiss
			record.UpstreamCreditsConsumed = resp.Usage.CreditsConsumed
			record.UsageSource = models.UsageSource(resp.Usage.Source)

			if resp.Usage.TotalTokens != nil {
				r.keyMgr.RecordTokenUsage(key.ID, *resp.Usage.TotalTokens)
			}
		} else {
			attempt.UsageSource = models.UsageSourceUnknown
		}
		creditsSettled := record.UpstreamCreditsConsumed
		if creditsSettled == nil {
			val := DefaultEstimatedCreditsPerRequest
			creditsSettled = &val
		}
		record.UpstreamCreditsConsumed = creditsSettled
		if attempt.CreditsConsumed == nil {
			attempt.CreditsConsumed = creditsSettled
		}
		_ = r.ledger.RecordAttempt(attempt)
		_ = r.ledger.Settle(ctx, reservation.ID, creditsSettled)

		record.Status = models.RequestStatusSuccess
		record.UpstreamModel = resp.Model
		endTime := time.Now()
		record.EndTime = &endTime
		_ = r.ledger.UpdateRequest(record)

		response = resp
		break
	}

	if response == nil {
		record.Status = models.RequestStatusFailed
		endTime := time.Now()
		record.EndTime = &endTime
		_ = r.ledger.UpdateRequest(record)
		return nil, record, fmt.Errorf("request failed: %w", lastErr)
	}

	return response, record, nil
}

// ForwardChatStream handles streaming Chat completions following steps 1-8.
func (r *Router) ForwardChatStream(ctx context.Context, key *models.APIKey, req *adapter.ChatRequest) (<-chan adapter.StreamEvent, *models.Request, error) {
	requestID := uuid.New().String()
	startTime := time.Now()

	if !r.keyMgr.CheckModelAllowed(key, req.Model) {
		return nil, nil, apikey.ErrModelNotAllowed
	}

	poolID, err := r.resolvePoolID(key)
	if err != nil {
		return nil, nil, err
	}

	record := &models.Request{
		RequestID:      requestID,
		KeyID:          key.ID,
		PoolID:         poolID,
		RequestedModel: req.Model,
		MappedModel:    req.Model,
		UpstreamModel:  "unknown",
		Status:         models.RequestStatusPending,
		StartTime:      startTime,
		UsageSource:    models.UsageSourceUnknown,
		IsStream:       true,
	}
	_ = r.ledger.RecordRequest(record)

	fp := req.SessionFingerprint
	if fp == "" {
		fp = r.affinity.BuildSessionFingerprint("", req)
	}
	_, preferredAcc, _, baseEpoch, hasAffinity := r.affinity.GetAffinity(key.ID, req.Model, fp)
	excludeAccs := make(map[string]bool)
	refreshedTried := make(map[string]bool)

	var (
		selectedAcc     models.Account
		selectedEpoch   int
		selectedReserve *models.Reservation
		streamCh        <-chan adapter.StreamEvent
		lastErr         error
	)

	for attemptIndex := 0; attemptIndex <= MaxRetries; attemptIndex++ {
		candidate, selErr := r.poolMgr.SelectAccountWithOptions(ctx, poolID, req.Model, &pool.AccountSelectOptions{
			PreferredAccountID: preferredAcc,
			ExcludeAccountIDs:  excludeAccs,
			IsModelBlocked:     r.affinity.IsModelUnsupported,
		})
		if selErr != nil {
			lastErr = selErr
			break
		}

		acc := candidate.Account
		pa := candidate.PoolAccount

		epoch := baseEpoch
		if hasAffinity && acc.ID != preferredAcc {
			epoch = baseEpoch + 1
		}
		convID := DeriveConversationUUID(fp, acc.ID, epoch)

		reservation, resErr := r.ledger.Reserve(ctx, requestID, key.ID, acc.ID, DefaultEstimatedCreditsPerRequest, "credits")
		if resErr != nil {
			lastErr = resErr
			break
		}

		if !r.poolMgr.AcquireConcurrencyLease(acc.ID, pa.MaxConcurrency) {
			_ = r.ledger.Release(ctx, reservation.ID)
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			lastErr = pool.ErrConcurrencyLimitReached
			continue
		}

		attempt := &models.RequestAttempt{
			AttemptID:   uuid.New().String(),
			RequestID:   requestID,
			AccountID:   acc.ID,
			StartTime:   time.Now(),
			UsageSource: models.UsageSourceUnknown,
		}

		auth, authErr := r.accountMgr.GetDecryptedAuth(&acc)
		if authErr != nil {
			r.poolMgr.ReleaseConcurrencyLease(acc.ID)
			_ = r.ledger.Release(ctx, reservation.ID)
			attempt.Status = models.AttemptStatusFailed
			attempt.ErrorMessage = authErr.Error()
			endT := time.Now()
			attempt.EndTime = &endT
			_ = r.ledger.RecordAttempt(attempt)
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			lastErr = authErr
			continue
		}

		adp := r.accountMgr.GetAdapter(&acc)
		reqAttempt := cloneRequestWithConv(req, convID)
		ch, stErr := adp.ChatCompletionStream(ctx, auth, reqAttempt)
		if stErr != nil {
			r.poolMgr.ReleaseConcurrencyLease(acc.ID)
			_ = r.ledger.Release(ctx, reservation.ID)
			attempt.Status = models.AttemptStatusFailed
			attempt.ErrorMessage = stErr.Error()
			endT := time.Now()
			attempt.EndTime = &endT

			if isUnsupportedModelError(stErr) {
				attempt.ErrorCode = "11158"
				_ = r.ledger.RecordAttempt(attempt)
				r.affinity.MarkModelUnsupported(acc.ID, req.Model, DefaultModelUnsupportedNegTTL)
				excludeAccs[acc.ID] = true
				preferredAcc = ""
				lastErr = stErr
				record.RetryCount++
				continue
			}

			var upErr *workbuddy.UpstreamError
			if errors.As(stErr, &upErr) {
				attempt.ErrorCode = fmt.Sprintf("%d", upErr.StatusCode)
				if upErr.StatusCode == 401 && !refreshedTried[acc.ID] {
					refreshedTried[acc.ID] = true
					_ = r.ledger.RecordAttempt(attempt)
					if _, refErr := r.accountMgr.RefreshTokenSerialized(ctx, acc.ID); refErr == nil {
						record.RetryCount++
						continue
					}
				}
				if upErr.StatusCode == 429 {
					_ = r.ledger.RecordAttempt(attempt)
					dur := upErr.RetryAfter
					if dur <= 0 {
						dur = 30 * time.Second
					}
					r.accountMgr.SetAccountCooldown(acc.ID, dur)
					excludeAccs[acc.ID] = true
					preferredAcc = ""
					lastErr = stErr
					record.RetryCount++
					continue
				}
				if upErr.StatusCode == 403 {
					_ = r.ledger.RecordAttempt(attempt)
					lastErr = fmt.Errorf("upstream forbidden (403): %s", upErr.Message)
					break
				}
			}

			_ = r.ledger.RecordAttempt(attempt)
			excludeAccs[acc.ID] = true
			preferredAcc = ""
			lastErr = stErr
			record.RetryCount++
			continue
		}

		// Pre-stream connection succeeded -> commit sticky binding and transfer lease to stream goroutine
		selectedAcc = acc
		selectedEpoch = epoch
		selectedReserve = reservation
		streamCh = ch
		break
	}

	if streamCh == nil {
		record.Status = models.RequestStatusFailed
		endTime := time.Now()
		record.EndTime = &endTime
		_ = r.ledger.UpdateRequest(record)
		return nil, record, lastErr
	}

	r.affinity.SetAffinity(key.ID, req.Model, fp, "", selectedAcc.ID, selectedEpoch)

	outCh := make(chan adapter.StreamEvent, 100)
	go func() {
		defer close(outCh)

		var firstTokenRecorded bool
		var totalTokensIn, totalTokensOut int64
		var lastUsage *adapter.UsageInfo
		var upstreamModel string
		var streamFailed bool
		var streamErrMsg string
		var finalized bool

		finalizeStream := func() {
			if finalized {
				return
			}
			finalized = true
			r.poolMgr.ReleaseConcurrencyLease(selectedAcc.ID)

			endTime := time.Now()
			record.EndTime = &endTime
			if upstreamModel != "" {
				record.UpstreamModel = upstreamModel
			}

			attempt := &models.RequestAttempt{
				AttemptID: uuid.New().String(),
				RequestID: requestID,
				AccountID: selectedAcc.ID,
				StartTime: startTime,
				EndTime:   &endTime,
			}

			if streamFailed {
				record.Status = models.RequestStatusFailed
				attempt.Status = models.AttemptStatusFailed
				attempt.ErrorMessage = streamErrMsg
				attempt.UsageSource = models.UsageSourceUnknown
				_ = r.ledger.RecordAttempt(attempt)
				_ = r.ledger.Release(ctx, selectedReserve.ID)
			} else {
				record.Status = models.RequestStatusSuccess
				attempt.Status = models.AttemptStatusSuccess

				if totalTokensIn > 0 || totalTokensOut > 0 {
					record.InputTokens = &totalTokensIn
					record.OutputTokens = &totalTokensOut
					record.UsageSource = models.UsageSourceReported
					attempt.TokensIn = &totalTokensIn
					attempt.TokensOut = &totalTokensOut
					attempt.UsageSource = models.UsageSourceReported
					r.keyMgr.RecordTokenUsage(key.ID, totalTokensIn+totalTokensOut)
				} else {
					attempt.UsageSource = models.UsageSourceUnknown
				}

				var creditsVal float64 = DefaultEstimatedCreditsPerRequest
				if lastUsage != nil {
					cacheHit, cacheMiss := extractCacheCounts(lastUsage)
					record.CacheTokens = cacheHit
					record.CacheMissTokens = cacheMiss
					if lastUsage.CreditsConsumed != nil {
						creditsVal = *lastUsage.CreditsConsumed
					}
				}
				record.UpstreamCreditsConsumed = &creditsVal
				attempt.CreditsConsumed = &creditsVal

				_ = r.ledger.RecordAttempt(attempt)
				_ = r.ledger.Settle(ctx, selectedReserve.ID, &creditsVal)
			}

			_ = r.ledger.UpdateRequest(record)
		}
		defer finalizeStream()

		for event := range streamCh {
			if event.Type == adapter.StreamEventData && event.Chunk != nil {
				if !firstTokenRecorded {
					firstTokenRecorded = true
					now := time.Now()
					record.FirstTokenTime = &now
				}
				if event.Chunk.Model != "" {
					upstreamModel = event.Chunk.Model
				}
				if event.Chunk.Usage != nil {
					lastUsage = event.Chunk.Usage
					if event.Chunk.Usage.PromptTokens != nil {
						totalTokensIn = *event.Chunk.Usage.PromptTokens
					}
					if event.Chunk.Usage.CompletionTokens != nil {
						totalTokensOut = *event.Chunk.Usage.CompletionTokens
					}
				}
			} else if event.Type == adapter.StreamEventError {
				streamFailed = true
				if event.Err != nil {
					streamErrMsg = event.Err.Error()
				}
				finalizeStream()
			} else if event.Type == adapter.StreamEventDone {
				finalizeStream()
			}

			outCh <- event
		}
	}()

	return outCh, record, nil
}

func (r *Router) resolvePoolID(key *models.APIKey) (string, error) {
	var poolIDs []string
	if err := json.Unmarshal([]byte(key.PoolIDs), &poolIDs); err == nil && len(poolIDs) > 0 {
		return poolIDs[0], nil
	}

	// Fallback to first existing pool
	pools, err := r.poolMgr.ListPools()
	if err != nil || len(pools) == 0 {
		return "", errors.New("no quota pool available for key")
	}
	return pools[0].ID, nil
}
