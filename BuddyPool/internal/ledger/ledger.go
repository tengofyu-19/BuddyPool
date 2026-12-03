package ledger

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nicegui/buddypool/internal/database"
	"github.com/nicegui/buddypool/internal/models"
)

var (
	ErrReservationNotFound = errors.New("reservation not found")
	ErrAlreadySettled      = errors.New("reservation already settled or released")
)

// Ledger coordinates reservations, settlements, and request history.
type Ledger struct {
	db *database.DB
	mu sync.RWMutex

	// In-memory active reservations map for fast concurrency tracking
	activeReservations map[string]*models.Reservation
}

func NewLedger(db *database.DB) *Ledger {
	return &Ledger{
		db:                 db,
		activeReservations: make(map[string]*models.Reservation),
	}
}

// RecoverOrphaned scans for in-flight reservations left hanging by an unexpected shutdown.
func (l *Ledger) RecoverOrphaned() (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	count, err := l.db.MarkHangingReservationsOrphaned()
	if err != nil {
		return 0, fmt.Errorf("ledger: failed to mark orphaned reservations: %w", err)
	}
	return count, nil
}

// Reserve pre-allocates an estimated budget amount for an account before sending the upstream request.
func (l *Ledger) Reserve(ctx context.Context, requestID, keyID, accountID string, estimatedAmount float64, unit string) (*models.Reservation, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	res := &models.Reservation{
		ID:        uuid.New().String(),
		RequestID: requestID,
		KeyID:     keyID,
		AccountID: accountID,
		Amount:    estimatedAmount,
		Unit:      unit,
		Status:    models.ReservationStatusReserved,
		CreatedAt: now,
	}

	if err := l.db.InsertReservation(res); err != nil {
		return nil, fmt.Errorf("ledger: failed to insert reservation: %w", err)
	}

	l.activeReservations[res.ID] = res
	return res, nil
}

// Settle finalizes a reservation with actual consumed amounts.
func (l *Ledger) Settle(ctx context.Context, reservationID string, actualCredits *float64) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.activeReservations, reservationID)
	return l.db.UpdateReservationStatus(reservationID, models.ReservationStatusSettled)
}

// Release cancels a reservation when an attempt failed without upstream execution.
func (l *Ledger) Release(ctx context.Context, reservationID string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.activeReservations, reservationID)
	return l.db.UpdateReservationStatus(reservationID, models.ReservationStatusReleased)
}

// RecordRequest records the overall client-facing request.
func (l *Ledger) RecordRequest(req *models.Request) error {
	return l.db.InsertRequest(req)
}

// UpdateRequest updates the final status, usage, and metrics of a request.
func (l *Ledger) UpdateRequest(req *models.Request) error {
	return l.db.UpdateRequest(req)
}

// RecordAttempt records a single physical attempt made to an upstream account.
func (l *Ledger) RecordAttempt(att *models.RequestAttempt) error {
	return l.db.InsertRequestAttempt(att)
}

// GetAccountReservedAmount calculates the total in-flight reserved amount on an account.
func (l *Ledger) GetAccountReservedAmount(accountID string) (float64, error) {
	return l.db.GetActiveReservedAmount(accountID)
}

// GetKeyConsumedBudget gets the total settled budget consumed by an API key.
func (l *Ledger) GetKeyConsumedBudget(keyID string) (float64, error) {
	return l.db.GetKeyConsumedBudget(keyID)
}

// ListRequests returns paginated request logs.
func (l *Ledger) ListRequests(limit, offset int) ([]models.Request, error) {
	return l.db.ListRequests(limit, offset)
}

// GetRequestAttempts returns all attempts for a given request ID.
func (l *Ledger) GetRequestAttempts(requestID string) ([]models.RequestAttempt, error) {
	return l.db.GetRequestAttempts(requestID)
}
