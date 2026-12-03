package checkin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/account"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
)

const (
	DefaultActivityID = "act_daily_checkin"
	DefaultTimezone   = "Asia/Shanghai"
)

type ExecutionStatus string

const (
	StatusSuccess      ExecutionStatus = "success"
	StatusAlreadyDone  ExecutionStatus = "already_done"
	StatusActivityOver ExecutionStatus = "activity_ended"
	StatusUnsupported  ExecutionStatus = "unsupported"
	StatusNeedsLogin   ExecutionStatus = "needs_login"
	StatusUncertain    ExecutionStatus = "uncertain"
	StatusFailed       ExecutionStatus = "failed"
)

type CheckinOutcome struct {
	AccountID    string          `json:"account_id"`
	AccountName  string          `json:"account_name"`
	AccountNotes string          `json:"account_notes"`
	AccountRegion string         `json:"account_region"`
	BusinessDate string          `json:"business_date"`
	Status       ExecutionStatus `json:"status"`
	RewardAmount *float64        `json:"reward_amount,omitempty"`
	Message      string          `json:"message"`
	ExecutedAt   time.Time       `json:"executed_at"`
}

type Scheduler struct {
	db         *database.DB
	accountMgr *account.Manager
	location   *time.Location

	mu                sync.Mutex
	stopCh            chan struct{}
	running           bool
	autoEnabled       bool
	lastScheduledSlot string
	lastCheckAt       time.Time
	invalidator       func(accountID string)
}

func NewScheduler(db *database.DB, accMgr *account.Manager, tzName string) *Scheduler {
	if tzName == "" {
		tzName = DefaultTimezone
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600) // Default to UTC+8
	}

	val, err := db.GetSetting("auto_checkin_enabled")
	autoEnabled := (err == nil && (val == "true" || val == "1"))

	return &Scheduler{
		db:          db,
		accountMgr:  accMgr,
		location:    loc,
		stopCh:      make(chan struct{}),
		autoEnabled: autoEnabled,
	}
}

func (s *Scheduler) IsAutoCheckinEnabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.autoEnabled
}

func (s *Scheduler) SetAutoCheckinEnabled(enabled bool) error {
	s.mu.Lock()
	s.autoEnabled = enabled
	s.mu.Unlock()

	val := "false"
	if enabled {
		val = "true"
	}
	return s.db.SetSetting("auto_checkin_enabled", val)
}

// SetBalanceInvalidator registers a callback to invalidate cached account balances after check-in.
func (s *Scheduler) SetBalanceInvalidator(fn func(accountID string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidator = fn
}

func (s *Scheduler) invalidate(accountID string) {
	s.mu.Lock()
	fn := s.invalidator
	s.mu.Unlock()
	if fn != nil {
		fn(accountID)
	}
}

// TodayBusinessDate returns current YYYY-MM-DD in Asia/Shanghai.
func (s *Scheduler) TodayBusinessDate() string {
	return time.Now().In(s.location).Format("2006-01-02")
}

// ExecuteCheckin performs safe check-in for a single account.
// Pre-checks status -> performs check-in -> confirms status.
func (s *Scheduler) ExecuteCheckin(ctx context.Context, accountID string) (*CheckinOutcome, error) {
	acc, err := s.accountMgr.GetAccount(accountID)
	if err != nil {
		return nil, err
	}

	businessDate := s.TodayBusinessDate()
	now := time.Now()

	outcome := &CheckinOutcome{
		AccountID:     acc.ID,
		AccountName:   acc.Name,
		AccountNotes:  acc.Notes,
		AccountRegion: acc.Region,
		BusinessDate:  businessDate,
		ExecutedAt:    now,
	}

	// Step 1: Check database deduplication
	existing, _ := s.db.GetCheckinRecord(acc.ID, DefaultActivityID, businessDate)
	if existing != nil && existing.Status == models.CheckinStatusSuccess {
		outcome.Status = StatusAlreadyDone
		outcome.Message = "已签到"
		outcome.RewardAmount = existing.RewardAmount
		outcome.ExecutedAt = existing.ExecutedAt
		return outcome, nil
	}

	// Step 2: Validate account state
	if acc.Status == models.AccountStatusDisabled {
		outcome.Status = StatusUnsupported
		outcome.Message = "账号已停用，跳过签到"
		return outcome, nil
	}
	if acc.Status == models.AccountStatusExpired {
		outcome.Status = StatusNeedsLogin
		outcome.Message = "账号凭证已过期，请重新登录"
		return outcome, nil
	}

	// Step 3: Decrypt auth & get adapter
	auth, err := s.accountMgr.GetDecryptedAuth(acc)
	if err != nil {
		outcome.Status = StatusNeedsLogin
		outcome.Message = "凭证解密失败"
		return outcome, nil
	}

	// Check if this is an international account (workbuddy.ai) - Tencent official platform does not offer daily checkin for international version
	if acc.Region == "intl" || strings.Contains(auth.Domain, ".ai") {
		outcome.Status = StatusUnsupported
		outcome.Message = "官方暂未对国际版开放每日签到活动 (仅限国内版)"
		s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSkipped, nil, outcome.Message)
		return outcome, nil
	}

	adp := s.accountMgr.GetAdapter(acc)

	// Step 4: Upstream status pre-check
	statusInfo, statusErr := adp.GetCheckinStatus(ctx, auth)
	if statusErr == nil && statusInfo != nil && statusInfo.HasCheckedInToday {
		outcome.Status = StatusAlreadyDone
		outcome.Message = "已签到"
		outcome.RewardAmount = statusInfo.NextReward
		s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSuccess, statusInfo.NextReward, outcome.Message)
		return outcome, nil
	}

	// Step 5: Perform check-in
	checkinRes, err := adp.DoCheckin(ctx, auth)
	if err != nil {
		errStr := err.Error()
		if strings.Contains(errStr, "已签到") || strings.Contains(errStr, "已经签到") || strings.Contains(errStr, "重复") {
			outcome.Status = StatusAlreadyDone
			outcome.Message = "已签到"
			s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSuccess, nil, outcome.Message)
			return outcome, nil
		}
		if strings.Contains(errStr, "10001") || strings.Contains(errStr, "签到活动未开启或已过期") {
			outcome.Status = StatusActivityOver
			outcome.Message = "官方签到活动未开启或已过期 (国际版暂不支持)"
			s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSkipped, nil, outcome.Message)
			return outcome, nil
		}

		// Timeout handling: Query status to check if it actually went through
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(ctx.Err(), context.Canceled) {
			statusConfirm, confirmErr := adp.GetCheckinStatus(context.Background(), auth)
			if confirmErr == nil && statusConfirm != nil && statusConfirm.HasCheckedInToday {
				outcome.Status = StatusSuccess
				exactTime := now.In(s.location).Format("2006-01-02 15:04:05")
				outcome.Message = fmt.Sprintf("签到成功 (%s)", exactTime)
				outcome.RewardAmount = statusConfirm.NextReward
				s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSuccess, statusConfirm.NextReward, outcome.Message)
				s.invalidate(acc.ID)
				return outcome, nil
			}
			outcome.Status = StatusUncertain
			outcome.Message = "请求超时，核验状态待定"
			s.recordCheckin(acc.ID, businessDate, models.CheckinStatusFailed, nil, outcome.Message)
			return outcome, nil
		}

		outcome.Status = StatusFailed
		outcome.Message = fmt.Sprintf("上游签到失败: %v", err)
		s.recordCheckin(acc.ID, businessDate, models.CheckinStatusFailed, nil, outcome.Message)
		return outcome, nil
	}

	if checkinRes.Success {
		outcome.Status = StatusSuccess
		exactTime := now.In(s.location).Format("2006-01-02 15:04:05")
		rewardStr := ""
		if checkinRes.RewardAmount != nil && *checkinRes.RewardAmount > 0 {
			rewardStr = fmt.Sprintf("，获得 +%.1f 积分", *checkinRes.RewardAmount)
		}
		outcome.Message = fmt.Sprintf("签到成功 (%s%s)", exactTime, rewardStr)
		outcome.RewardAmount = checkinRes.RewardAmount
		s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSuccess, checkinRes.RewardAmount, outcome.Message)
		s.invalidate(acc.ID)
	} else {
		if strings.Contains(checkinRes.Message, "已签到") || strings.Contains(checkinRes.Message, "已经签到") {
			outcome.Status = StatusAlreadyDone
			outcome.Message = "已签到"
			s.recordCheckin(acc.ID, businessDate, models.CheckinStatusSuccess, checkinRes.RewardAmount, outcome.Message)
		} else {
			outcome.Status = StatusFailed
			outcome.Message = checkinRes.Message
			s.recordCheckin(acc.ID, businessDate, models.CheckinStatusFailed, nil, checkinRes.Message)
		}
	}

	return outcome, nil
}

// ExecuteBatchCheckin runs check-ins across multiple accounts sequentially.
func (s *Scheduler) ExecuteBatchCheckin(ctx context.Context, accountIDs []string) ([]CheckinOutcome, error) {
	var outcomes []CheckinOutcome
	for _, id := range accountIDs {
		select {
		case <-ctx.Done():
			return outcomes, ctx.Err()
		default:
		}
		outcome, err := s.ExecuteCheckin(ctx, id)
		if err == nil && outcome != nil {
			outcomes = append(outcomes, *outcome)
		}
		time.Sleep(250 * time.Millisecond) // Polite delay between requests
	}
	return outcomes, nil
}

// checkCronTrigger checks if current time matches scheduled hours (UTC+8 08:00 and 20:00).
func (s *Scheduler) checkCronTrigger() {
	if !s.IsAutoCheckinEnabled() {
		return
	}
	now := time.Now().In(s.location)
	hour := now.Hour()
	min := now.Minute()

	// Daily UTC+8 08:00 and 20:00
	if (hour == 8 || hour == 20) && min == 0 {
		slot := fmt.Sprintf("%s %02d:00", now.Format("2006-01-02"), hour)
		s.mu.Lock()
		if s.lastScheduledSlot == slot {
			s.mu.Unlock()
			return
		}
		s.lastScheduledSlot = slot
		s.mu.Unlock()

		go s.runScheduledJob()
	}
}

// StartAutoCheckinLoop starts the background timer and cron triggers.
func (s *Scheduler) StartAutoCheckinLoop(interval time.Duration) {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	s.running = true
	s.mu.Unlock()

	// Startup check: if enabled, check all accounts' status upon service start
	go func() {
		time.Sleep(3 * time.Second)
		if s.IsAutoCheckinEnabled() {
			s.runScheduledJob()
		}
	}()

	go func() {
		cronTicker := time.NewTicker(20 * time.Second)
		defer cronTicker.Stop()

		var intervalTicker *time.Ticker
		if interval > 0 {
			intervalTicker = time.NewTicker(interval)
			defer intervalTicker.Stop()
		}

		for {
			select {
			case <-s.stopCh:
				return
			case <-cronTicker.C:
				s.checkCronTrigger()
			}
		}
	}()
}

func (s *Scheduler) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		close(s.stopCh)
		s.running = false
	}
}

func (s *Scheduler) runScheduledJob() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	accounts, err := s.accountMgr.ListAccounts()
	if err != nil {
		return
	}

	for _, acc := range accounts {
		if acc.Status == models.AccountStatusHealthy {
			_, _ = s.ExecuteCheckin(ctx, acc.ID)
		}
	}
	s.lastCheckAt = time.Now()
}

func (s *Scheduler) recordCheckin(accID, date string, status models.CheckinStatus, reward *float64, msg string) {
	rec := &models.CheckinRecord{
		ID:           uuid.New().String(),
		AccountID:    accID,
		ActivityID:   DefaultActivityID,
		BusinessDate: date,
		Status:       status,
		RewardAmount: reward,
		ErrorMessage: msg,
		ExecutedAt:   time.Now(),
	}
	_ = s.db.InsertCheckinRecord(rec)
}

func (s *Scheduler) ListCheckinHistory(limit int) ([]models.CheckinRecord, error) {
	return s.db.ListCheckinRecords(limit)
}
