package database

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nicegui/buddypool/internal/models"
	_ "modernc.org/sqlite"
)

// DB wraps a sql.DB connection with BuddyPool repositories.
type DB struct {
	*sql.DB
	mu sync.RWMutex
}

// Open initializes the SQLite database at dbPath and executes migrations.
func Open(dbPath string) (*DB, error) {
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("database: failed to create directory %s: %w", dir, err)
	}

	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", dbPath)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("database: failed to open sqlite connection: %w", err)
	}

	conn.SetMaxOpenConns(1) // SQLite performs best with serialized writes
	conn.SetMaxIdleConns(1)
	conn.SetConnMaxLifetime(0)

	db := &DB{DB: conn}
	if err := db.migrate(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("database: migrations failed: %w", err)
	}

	return db, nil
}

func (db *DB) migrate() error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at DATETIME NOT NULL
		);`,

		`CREATE TABLE IF NOT EXISTS accounts (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			type TEXT NOT NULL,
			region TEXT NOT NULL,
			auth_token_encrypted BLOB,
			refresh_token_encrypted BLOB,
			status TEXT NOT NULL,
			capabilities TEXT NOT NULL DEFAULT '{}',
			upstream_uid TEXT NOT NULL UNIQUE,
			account_group TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL,
			updated_at DATETIME NOT NULL
		);`,

		`CREATE TABLE IF NOT EXISTS pools (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			strategy TEXT NOT NULL,
			settings TEXT NOT NULL DEFAULT '{}'
		);`,

		`CREATE TABLE IF NOT EXISTS pool_accounts (
			pool_id TEXT NOT NULL,
			account_id TEXT NOT NULL,
			priority INTEGER NOT NULL DEFAULT 0,
			weight INTEGER NOT NULL DEFAULT 1,
			max_concurrency INTEGER NOT NULL DEFAULT 5,
			min_balance_threshold REAL NOT NULL DEFAULT 0.0,
			PRIMARY KEY (pool_id, account_id),
			FOREIGN KEY (pool_id) REFERENCES pools(id) ON DELETE CASCADE,
			FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
		);`,

		`CREATE TABLE IF NOT EXISTS api_keys (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			key_hash TEXT NOT NULL,
			key_prefix TEXT NOT NULL,
			pool_ids TEXT NOT NULL DEFAULT '[]',
			model_whitelist TEXT NOT NULL DEFAULT '[]',
			total_budget REAL,
			period_budget REAL,
			rpm_limit INTEGER,
			tpm_limit INTEGER,
			concurrency_limit INTEGER,
			status TEXT NOT NULL,
			expires_at DATETIME,
			created_at DATETIME NOT NULL,
			full_key TEXT NOT NULL DEFAULT '',
			is_master INTEGER NOT NULL DEFAULT 0,
			child_key_ids TEXT NOT NULL DEFAULT '[]',
			routing_strategy TEXT NOT NULL DEFAULT 'balance-desc',
			color TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS idx_api_keys_prefix ON api_keys(key_prefix);`,

		`CREATE TABLE IF NOT EXISTS requests (
			request_id TEXT PRIMARY KEY,
			key_id TEXT NOT NULL,
			pool_id TEXT NOT NULL,
			requested_model TEXT NOT NULL,
			mapped_model TEXT NOT NULL,
			upstream_model TEXT NOT NULL,
			status TEXT NOT NULL,
			start_time DATETIME NOT NULL,
			end_time DATETIME,
			first_token_time DATETIME,
			input_tokens INTEGER,
			output_tokens INTEGER,
			cache_tokens INTEGER,
			upstream_credits_consumed REAL,
			usage_source TEXT NOT NULL,
			retry_count INTEGER NOT NULL DEFAULT 0,
			is_stream INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_requests_key ON requests(key_id);
		CREATE INDEX IF NOT EXISTS idx_requests_pool ON requests(pool_id);
		CREATE INDEX IF NOT EXISTS idx_requests_start_time ON requests(start_time);`,

		`CREATE TABLE IF NOT EXISTS request_attempts (
			attempt_id TEXT PRIMARY KEY,
			request_id TEXT NOT NULL,
			account_id TEXT NOT NULL,
			status TEXT NOT NULL,
			error_code TEXT NOT NULL DEFAULT '',
			error_message TEXT NOT NULL DEFAULT '',
			start_time DATETIME NOT NULL,
			end_time DATETIME,
			tokens_in INTEGER,
			tokens_out INTEGER,
			credits_consumed REAL,
			usage_source TEXT NOT NULL,
			FOREIGN KEY (request_id) REFERENCES requests(request_id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_attempts_req ON request_attempts(request_id);
		CREATE INDEX IF NOT EXISTS idx_attempts_acc ON request_attempts(account_id);`,

		`CREATE TABLE IF NOT EXISTS reservations (
			id TEXT PRIMARY KEY,
			request_id TEXT NOT NULL,
			key_id TEXT NOT NULL,
			account_id TEXT NOT NULL,
			amount REAL NOT NULL,
			unit TEXT NOT NULL,
			status TEXT NOT NULL,
			created_at DATETIME NOT NULL,
			settled_at DATETIME
		);
		CREATE INDEX IF NOT EXISTS idx_reservations_status ON reservations(status);
		CREATE INDEX IF NOT EXISTS idx_reservations_account ON reservations(account_id);`,

		`CREATE TABLE IF NOT EXISTS checkin_records (
			id TEXT PRIMARY KEY,
			account_id TEXT NOT NULL,
			activity_id TEXT NOT NULL,
			business_date TEXT NOT NULL,
			status TEXT NOT NULL,
			reward_amount REAL,
			error_message TEXT NOT NULL DEFAULT '',
			executed_at DATETIME NOT NULL,
			UNIQUE (account_id, activity_id, business_date),
			FOREIGN KEY (account_id) REFERENCES accounts(id) ON DELETE CASCADE
		);
		CREATE INDEX IF NOT EXISTS idx_checkin_date ON checkin_records(business_date);`,

		`CREATE TABLE IF NOT EXISTS announcements (
			id TEXT PRIMARY KEY,
			source TEXT NOT NULL,
			title TEXT NOT NULL,
			url TEXT NOT NULL,
			published_at DATETIME,
			discovered_at DATETIME NOT NULL,
			content_hash TEXT NOT NULL UNIQUE,
			summary TEXT NOT NULL DEFAULT '',
			body_snippet TEXT NOT NULL DEFAULT '',
			is_read INTEGER NOT NULL DEFAULT 0,
			ann_type TEXT NOT NULL DEFAULT 'notice'
		);
		CREATE INDEX IF NOT EXISTS idx_ann_discovered ON announcements(discovered_at);`,

		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
	}

	for _, stmt := range migrations {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("migration statement failed: %w (stmt: %s)", err, stmt)
		}
	}

	// Schema alter migrations for existing databases (strictly additive & idempotent)
	_, _ = db.Exec(`ALTER TABLE api_keys ADD COLUMN full_key TEXT NOT NULL DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE api_keys ADD COLUMN is_master INTEGER NOT NULL DEFAULT 0`)
	_, _ = db.Exec(`ALTER TABLE api_keys ADD COLUMN child_key_ids TEXT NOT NULL DEFAULT '[]'`)
	_, _ = db.Exec(`ALTER TABLE api_keys ADD COLUMN routing_strategy TEXT NOT NULL DEFAULT 'balance-desc'`)
	_, _ = db.Exec(`ALTER TABLE api_keys ADD COLUMN color TEXT NOT NULL DEFAULT ''`)
	_, _ = db.Exec(`ALTER TABLE requests ADD COLUMN cache_miss_tokens INTEGER`)

	// Data fix migrations: repair legacy NULL credits for successful requests without overwriting valid 0.0 credits
	_, _ = db.Exec(`UPDATE requests SET upstream_credits_consumed = 0.5 WHERE status = 'success' AND upstream_credits_consumed IS NULL`)
	_, _ = db.Exec(`UPDATE request_attempts SET credits_consumed = 0.5 WHERE status = 'success' AND credits_consumed IS NULL`)

	return nil
}

// ---------------------------------------------------------------------
// Accounts Repository
// ---------------------------------------------------------------------

func (db *DB) InsertAccount(acc *models.Account) error {
	query := `INSERT INTO accounts (
		id, name, type, region, auth_token_encrypted, refresh_token_encrypted,
		status, capabilities, upstream_uid, account_group, notes, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := db.Exec(query,
		acc.ID, acc.Name, acc.Type, acc.Region, acc.AuthTokenEncrypted, acc.RefreshTokenEncrypted,
		acc.Status, acc.Capabilities, acc.UpstreamUID, acc.Group, acc.Notes, acc.CreatedAt, acc.UpdatedAt,
	)
	return err
}

func (db *DB) UpdateAccount(acc *models.Account) error {
	query := `UPDATE accounts SET
		name = ?, type = ?, region = ?, auth_token_encrypted = ?, refresh_token_encrypted = ?,
		status = ?, capabilities = ?, account_group = ?, notes = ?, updated_at = ?
		WHERE id = ?`
	_, err := db.Exec(query,
		acc.Name, acc.Type, acc.Region, acc.AuthTokenEncrypted, acc.RefreshTokenEncrypted,
		acc.Status, acc.Capabilities, acc.Group, acc.Notes, time.Now(), acc.ID,
	)
	return err
}

func (db *DB) UpdateAccountStatus(id string, status models.AccountStatus) error {
	query := `UPDATE accounts SET status = ?, updated_at = ? WHERE id = ?`
	_, err := db.Exec(query, status, time.Now(), id)
	return err
}

func (db *DB) UpdateAccountNotes(id string, notes string) error {
	query := `UPDATE accounts SET notes = ?, updated_at = ? WHERE id = ?`
	_, err := db.Exec(query, notes, time.Now(), id)
	return err
}

func (db *DB) GetAccountByID(id string) (*models.Account, error) {
	query := `SELECT id, name, type, region, auth_token_encrypted, refresh_token_encrypted,
		status, capabilities, upstream_uid, account_group, notes, created_at, updated_at
		FROM accounts WHERE id = ?`
	row := db.QueryRow(query, id)
	var acc models.Account
	err := row.Scan(
		&acc.ID, &acc.Name, &acc.Type, &acc.Region, &acc.AuthTokenEncrypted, &acc.RefreshTokenEncrypted,
		&acc.Status, &acc.Capabilities, &acc.UpstreamUID, &acc.Group, &acc.Notes, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &acc, nil
}

func (db *DB) GetAccountByUpstreamUID(upstreamUID string) (*models.Account, error) {
	query := `SELECT id, name, type, region, auth_token_encrypted, refresh_token_encrypted,
		status, capabilities, upstream_uid, account_group, notes, created_at, updated_at
		FROM accounts WHERE upstream_uid = ?`
	row := db.QueryRow(query, upstreamUID)
	var acc models.Account
	err := row.Scan(
		&acc.ID, &acc.Name, &acc.Type, &acc.Region, &acc.AuthTokenEncrypted, &acc.RefreshTokenEncrypted,
		&acc.Status, &acc.Capabilities, &acc.UpstreamUID, &acc.Group, &acc.Notes, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &acc, nil
}

func (db *DB) ListAccounts() ([]models.Account, error) {
	query := `SELECT id, name, type, region, auth_token_encrypted, refresh_token_encrypted,
		status, capabilities, upstream_uid, account_group, notes, created_at, updated_at
		FROM accounts ORDER BY created_at DESC`
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Account
	for rows.Next() {
		var acc models.Account
		if err := rows.Scan(
			&acc.ID, &acc.Name, &acc.Type, &acc.Region, &acc.AuthTokenEncrypted, &acc.RefreshTokenEncrypted,
			&acc.Status, &acc.Capabilities, &acc.UpstreamUID, &acc.Group, &acc.Notes, &acc.CreatedAt, &acc.UpdatedAt,
		); err != nil {
			return nil, err
		}
		list = append(list, acc)
	}
	return list, nil
}

func (db *DB) DeleteAccount(id string) error {
	_, err := db.Exec(`DELETE FROM accounts WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------------
// Pools Repository
// ---------------------------------------------------------------------

func (db *DB) InsertPool(pool *models.Pool) error {
	_, err := db.Exec(`INSERT INTO pools (id, name, strategy, settings) VALUES (?, ?, ?, ?)`,
		pool.ID, pool.Name, pool.Strategy, pool.Settings)
	return err
}

func (db *DB) UpdatePool(pool *models.Pool) error {
	_, err := db.Exec(`UPDATE pools SET name = ?, strategy = ?, settings = ? WHERE id = ?`,
		pool.Name, pool.Strategy, pool.Settings, pool.ID)
	return err
}

func (db *DB) GetPoolByID(id string) (*models.Pool, error) {
	row := db.QueryRow(`SELECT id, name, strategy, settings FROM pools WHERE id = ?`, id)
	var p models.Pool
	if err := row.Scan(&p.ID, &p.Name, &p.Strategy, &p.Settings); err != nil {
		return nil, err
	}
	return &p, nil
}

func (db *DB) ListPools() ([]models.Pool, error) {
	rows, err := db.Query(`SELECT id, name, strategy, settings FROM pools ORDER BY name ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Pool
	for rows.Next() {
		var p models.Pool
		if err := rows.Scan(&p.ID, &p.Name, &p.Strategy, &p.Settings); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, nil
}

func (db *DB) DeletePool(id string) error {
	_, err := db.Exec(`DELETE FROM pools WHERE id = ?`, id)
	return err
}

func (db *DB) SetPoolAccounts(poolID string, accounts []models.PoolAccount) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM pool_accounts WHERE pool_id = ?`, poolID); err != nil {
		return err
	}

	for _, pa := range accounts {
		_, err := tx.Exec(`INSERT INTO pool_accounts (
			pool_id, account_id, priority, weight, max_concurrency, min_balance_threshold
		) VALUES (?, ?, ?, ?, ?, ?)`,
			poolID, pa.AccountID, pa.Priority, pa.Weight, pa.MaxConcurrency, pa.MinBalanceThreshold)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) GetPoolAccounts(poolID string) ([]models.PoolAccount, error) {
	rows, err := db.Query(`SELECT pool_id, account_id, priority, weight, max_concurrency, min_balance_threshold
		FROM pool_accounts WHERE pool_id = ? ORDER BY priority ASC, weight DESC`, poolID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.PoolAccount
	for rows.Next() {
		var pa models.PoolAccount
		if err := rows.Scan(&pa.PoolID, &pa.AccountID, &pa.Priority, &pa.Weight, &pa.MaxConcurrency, &pa.MinBalanceThreshold); err != nil {
			return nil, err
		}
		list = append(list, pa)
	}
	return list, nil
}

// ---------------------------------------------------------------------
// API Keys Repository
// ---------------------------------------------------------------------

func (db *DB) InsertAPIKey(k *models.APIKey) error {
	query := `INSERT INTO api_keys (
		id, name, key_hash, key_prefix, pool_ids, model_whitelist,
		total_budget, period_budget, rpm_limit, tpm_limit, concurrency_limit, status, expires_at, created_at, full_key,
		is_master, child_key_ids, routing_strategy, color
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	isMaster := 0
	if k.IsMaster {
		isMaster = 1
	}
	routingStrategy := k.RoutingStrategy
	if routingStrategy == "" {
		routingStrategy = "balance-desc"
	}
	childKeys := k.ChildKeyIDs
	if childKeys == "" {
		childKeys = "[]"
	}
	_, err := db.Exec(query,
		k.ID, k.Name, k.KeyHash, k.KeyPrefix, k.PoolIDs, k.ModelWhitelist,
		k.TotalBudget, k.PeriodBudget, k.RPMLimit, k.TPMLimit, k.ConcurrencyLimit, k.Status, k.ExpiresAt, k.CreatedAt, k.FullKey,
		isMaster, childKeys, routingStrategy, k.Color,
	)
	return err
}

func (db *DB) GetAPIKeyByPrefix(prefix string) ([]models.APIKey, error) {
	query := `SELECT id, name, key_hash, key_prefix, pool_ids, model_whitelist,
		total_budget, period_budget, rpm_limit, tpm_limit, concurrency_limit, status, expires_at, created_at, COALESCE(full_key, ''),
		COALESCE(is_master, 0), COALESCE(child_key_ids, '[]'), COALESCE(routing_strategy, 'balance-desc'), COALESCE(color, '')
		FROM api_keys WHERE key_prefix = ?`
	rows, err := db.Query(query, prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.APIKey
	for rows.Next() {
		var k models.APIKey
		var isMaster int
		if err := rows.Scan(
			&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.PoolIDs, &k.ModelWhitelist,
			&k.TotalBudget, &k.PeriodBudget, &k.RPMLimit, &k.TPMLimit, &k.ConcurrencyLimit, &k.Status, &k.ExpiresAt, &k.CreatedAt, &k.FullKey,
			&isMaster, &k.ChildKeyIDs, &k.RoutingStrategy, &k.Color,
		); err != nil {
			return nil, err
		}
		k.IsMaster = (isMaster == 1)
		list = append(list, k)
	}
	return list, nil
}

func (db *DB) GetAPIKeyByID(id string) (*models.APIKey, error) {
	query := `SELECT id, name, key_hash, key_prefix, pool_ids, model_whitelist,
		total_budget, period_budget, rpm_limit, tpm_limit, concurrency_limit, status, expires_at, created_at, COALESCE(full_key, ''),
		COALESCE(is_master, 0), COALESCE(child_key_ids, '[]'), COALESCE(routing_strategy, 'balance-desc'), COALESCE(color, '')
		FROM api_keys WHERE id = ?`
	row := db.QueryRow(query, id)
	var k models.APIKey
	var isMaster int
	if err := row.Scan(
		&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.PoolIDs, &k.ModelWhitelist,
		&k.TotalBudget, &k.PeriodBudget, &k.RPMLimit, &k.TPMLimit, &k.ConcurrencyLimit, &k.Status, &k.ExpiresAt, &k.CreatedAt, &k.FullKey,
		&isMaster, &k.ChildKeyIDs, &k.RoutingStrategy, &k.Color,
	); err != nil {
		return nil, err
	}
	k.IsMaster = (isMaster == 1)
	return &k, nil
}

func (db *DB) ListAPIKeys() ([]models.APIKey, error) {
	query := `SELECT id, name, key_hash, key_prefix, pool_ids, model_whitelist,
		total_budget, period_budget, rpm_limit, tpm_limit, concurrency_limit, status, expires_at, created_at, COALESCE(full_key, ''),
		COALESCE(is_master, 0), COALESCE(child_key_ids, '[]'), COALESCE(routing_strategy, 'balance-desc'), COALESCE(color, '')
		FROM api_keys ORDER BY created_at DESC`
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.APIKey
	for rows.Next() {
		var k models.APIKey
		var isMaster int
		if err := rows.Scan(
			&k.ID, &k.Name, &k.KeyHash, &k.KeyPrefix, &k.PoolIDs, &k.ModelWhitelist,
			&k.TotalBudget, &k.PeriodBudget, &k.RPMLimit, &k.TPMLimit, &k.ConcurrencyLimit, &k.Status, &k.ExpiresAt, &k.CreatedAt, &k.FullKey,
			&isMaster, &k.ChildKeyIDs, &k.RoutingStrategy, &k.Color,
		); err != nil {
			return nil, err
		}
		k.IsMaster = (isMaster == 1)
		list = append(list, k)
	}
	return list, nil
}

func (db *DB) UpdateAPIKey(k *models.APIKey) error {
	query := `UPDATE api_keys SET
		name = ?, pool_ids = ?, model_whitelist = ?,
		total_budget = ?, period_budget = ?, rpm_limit = ?, tpm_limit = ?, concurrency_limit = ?,
		status = ?, expires_at = ?, is_master = ?, child_key_ids = ?, routing_strategy = ?, color = ?
		WHERE id = ?`
	isMaster := 0
	if k.IsMaster {
		isMaster = 1
	}
	routingStrategy := k.RoutingStrategy
	if routingStrategy == "" {
		routingStrategy = "balance-desc"
	}
	childKeys := k.ChildKeyIDs
	if childKeys == "" {
		childKeys = "[]"
	}
	_, err := db.Exec(query,
		k.Name, k.PoolIDs, k.ModelWhitelist,
		k.TotalBudget, k.PeriodBudget, k.RPMLimit, k.TPMLimit, k.ConcurrencyLimit,
		k.Status, k.ExpiresAt, isMaster, childKeys, routingStrategy, k.Color,
		k.ID,
	)
	return err
}

func (db *DB) UpdateAPIKeyStatus(id string, status models.APIKeyStatus) error {
	_, err := db.Exec(`UPDATE api_keys SET status = ? WHERE id = ?`, status, id)
	return err
}

func (db *DB) UpdateAPIKeyBudget(id string, totalBudget *float64) error {
	_, err := db.Exec(`UPDATE api_keys SET total_budget = ? WHERE id = ?`, totalBudget, id)
	return err
}

func (db *DB) DeleteAPIKey(id string) error {
	_, err := db.Exec(`DELETE FROM api_keys WHERE id = ?`, id)
	return err
}

type APIKeyUsageStats struct {
	TotalRequests     int     `json:"total_requests"`
	SuccessRequests   int     `json:"success_requests"`
	FailedRequests    int     `json:"failed_requests"`
	TotalInputTokens  int64   `json:"total_input_tokens"`
	TotalOutputTokens int64   `json:"total_output_tokens"`
	TotalCacheTokens  int64   `json:"total_cache_tokens"`
	TotalTokens       int64   `json:"total_tokens"`
	TotalCredits      float64 `json:"total_credits"`
}

func (db *DB) GetKeyUsageStats(keyID string) (*APIKeyUsageStats, error) {
	query := `SELECT 
		COUNT(*),
		COALESCE(SUM(CASE WHEN status='success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status!='success' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(input_tokens), 0),
		COALESCE(SUM(output_tokens), 0),
		COALESCE(SUM(cache_tokens), 0),
		COALESCE(SUM(upstream_credits_consumed), 0.0)
		FROM requests WHERE key_id = ?`
	row := db.QueryRow(query, keyID)
	var stats APIKeyUsageStats
	err := row.Scan(&stats.TotalRequests, &stats.SuccessRequests, &stats.FailedRequests, &stats.TotalInputTokens, &stats.TotalOutputTokens, &stats.TotalCacheTokens, &stats.TotalCredits)
	if err != nil {
		return nil, err
	}
	stats.TotalTokens = stats.TotalInputTokens + stats.TotalOutputTokens
	return &stats, nil
}

func (db *DB) ListRequestsByKey(keyID string, limit int) ([]models.Request, error) {
	query := `SELECT request_id, key_id, pool_id, requested_model, mapped_model, upstream_model,
		status, start_time, end_time, first_token_time, input_tokens, output_tokens, cache_tokens, cache_miss_tokens,
		upstream_credits_consumed, usage_source, retry_count, is_stream
		FROM requests WHERE key_id = ? ORDER BY start_time DESC LIMIT ?`
	rows, err := db.Query(query, keyID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Request
	for rows.Next() {
		var r models.Request
		var isStream int
		if err := rows.Scan(
			&r.RequestID, &r.KeyID, &r.PoolID, &r.RequestedModel, &r.MappedModel, &r.UpstreamModel,
			&r.Status, &r.StartTime, &r.EndTime, &r.FirstTokenTime, &r.InputTokens, &r.OutputTokens, &r.CacheTokens, &r.CacheMissTokens,
			&r.UpstreamCreditsConsumed, &r.UsageSource, &r.RetryCount, &isStream,
		); err != nil {
			return nil, err
		}
		r.IsStream = (isStream == 1)
		list = append(list, r)
	}
	return list, nil
}

// ---------------------------------------------------------------------
// Requests & Ledger Repository
// ---------------------------------------------------------------------

func (db *DB) InsertRequest(r *models.Request) error {
	query := `INSERT INTO requests (
		request_id, key_id, pool_id, requested_model, mapped_model, upstream_model,
		status, start_time, end_time, first_token_time, input_tokens, output_tokens, cache_tokens, cache_miss_tokens,
		upstream_credits_consumed, usage_source, retry_count, is_stream
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	isStream := 0
	if r.IsStream {
		isStream = 1
	}
	_, err := db.Exec(query,
		r.RequestID, r.KeyID, r.PoolID, r.RequestedModel, r.MappedModel, r.UpstreamModel,
		r.Status, r.StartTime, r.EndTime, r.FirstTokenTime, r.InputTokens, r.OutputTokens, r.CacheTokens, r.CacheMissTokens,
		r.UpstreamCreditsConsumed, r.UsageSource, r.RetryCount, isStream,
	)
	return err
}

func (db *DB) UpdateRequest(r *models.Request) error {
	query := `UPDATE requests SET
		status = ?, end_time = ?, first_token_time = ?, input_tokens = ?, output_tokens = ?,
		cache_tokens = ?, cache_miss_tokens = ?, upstream_credits_consumed = ?, usage_source = ?, retry_count = ?, upstream_model = ?
		WHERE request_id = ?`
	_, err := db.Exec(query,
		r.Status, r.EndTime, r.FirstTokenTime, r.InputTokens, r.OutputTokens,
		r.CacheTokens, r.CacheMissTokens, r.UpstreamCreditsConsumed, r.UsageSource, r.RetryCount, r.UpstreamModel, r.RequestID,
	)
	return err
}

func (db *DB) InsertRequestAttempt(att *models.RequestAttempt) error {
	query := `INSERT INTO request_attempts (
		attempt_id, request_id, account_id, status, error_code, error_message,
		start_time, end_time, tokens_in, tokens_out, credits_consumed, usage_source
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := db.Exec(query,
		att.AttemptID, att.RequestID, att.AccountID, att.Status, att.ErrorCode, att.ErrorMessage,
		att.StartTime, att.EndTime, att.TokensIn, att.TokensOut, att.CreditsConsumed, att.UsageSource,
	)
	return err
}

func (db *DB) ListRequests(limit, offset int) ([]models.Request, error) {
	query := `SELECT request_id, key_id, pool_id, requested_model, mapped_model, upstream_model,
		status, start_time, end_time, first_token_time, input_tokens, output_tokens, cache_tokens, cache_miss_tokens,
		upstream_credits_consumed, usage_source, retry_count, is_stream
		FROM requests ORDER BY start_time DESC LIMIT ? OFFSET ?`
	rows, err := db.Query(query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Request
	for rows.Next() {
		var r models.Request
		var isStream int
		if err := rows.Scan(
			&r.RequestID, &r.KeyID, &r.PoolID, &r.RequestedModel, &r.MappedModel, &r.UpstreamModel,
			&r.Status, &r.StartTime, &r.EndTime, &r.FirstTokenTime, &r.InputTokens, &r.OutputTokens, &r.CacheTokens, &r.CacheMissTokens,
			&r.UpstreamCreditsConsumed, &r.UsageSource, &r.RetryCount, &isStream,
		); err != nil {
			return nil, err
		}
		r.IsStream = (isStream == 1)
		list = append(list, r)
	}
	return list, nil
}

func (db *DB) GetRequestAttempts(requestID string) ([]models.RequestAttempt, error) {
	query := `SELECT attempt_id, request_id, account_id, status, error_code, error_message,
		start_time, end_time, tokens_in, tokens_out, credits_consumed, usage_source
		FROM request_attempts WHERE request_id = ? ORDER BY start_time ASC`
	rows, err := db.Query(query, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.RequestAttempt
	for rows.Next() {
		var att models.RequestAttempt
		if err := rows.Scan(
			&att.AttemptID, &att.RequestID, &att.AccountID, &att.Status, &att.ErrorCode, &att.ErrorMessage,
			&att.StartTime, &att.EndTime, &att.TokensIn, &att.TokensOut, &att.CreditsConsumed, &att.UsageSource,
		); err != nil {
			return nil, err
		}
		list = append(list, att)
	}
	return list, nil
}

// ---------------------------------------------------------------------
// Reservations Repository
// ---------------------------------------------------------------------

func (db *DB) InsertReservation(res *models.Reservation) error {
	query := `INSERT INTO reservations (
		id, request_id, key_id, account_id, amount, unit, status, created_at, settled_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	_, err := db.Exec(query,
		res.ID, res.RequestID, res.KeyID, res.AccountID, res.Amount, res.Unit, res.Status, res.CreatedAt, res.SettledAt,
	)
	return err
}

func (db *DB) UpdateReservationStatus(id string, status models.ReservationStatus) error {
	now := time.Now()
	_, err := db.Exec(`UPDATE reservations SET status = ?, settled_at = ? WHERE id = ?`, status, now, id)
	return err
}

func (db *DB) GetActiveReservedAmount(accountID string) (float64, error) {
	query := `SELECT COALESCE(SUM(amount), 0.0) FROM reservations WHERE account_id = ? AND status = 'reserved'`
	row := db.QueryRow(query, accountID)
	var sum float64
	err := row.Scan(&sum)
	return sum, err
}

func (db *DB) GetKeyConsumedBudget(keyID string) (float64, error) {
	query := `SELECT COALESCE(SUM(upstream_credits_consumed), 0.0) FROM requests WHERE key_id = ? AND status = 'success'`
	row := db.QueryRow(query, keyID)
	var sum float64
	err := row.Scan(&sum)
	return sum, err
}

type SystemUsageMetrics struct {
	TotalTokens      int64   `json:"total_tokens"`
	TotalCredits     float64 `json:"total_credits"`
	TodayTokens      int64   `json:"today_tokens"`
	WeekTokens       int64   `json:"week_tokens"`
	TotalCacheTokens int64   `json:"total_cache_tokens"`
	TodayCacheTokens int64   `json:"today_cache_tokens"`
	TodayInputTokens int64   `json:"today_input_tokens"`
	CacheHitRate     float64 `json:"cache_hit_rate"`
	TotalRequests    int64   `json:"total_requests"`
	SuccessRequests  int64   `json:"success_requests"`
}

// GetSystemUsageMetrics queries all-time, today, and weekly token, cache, and credit statistics across all requests.
func (db *DB) GetSystemUsageMetrics(todayStartStr, weekStartStr string) (*SystemUsageMetrics, error) {
	query := `SELECT 
		COALESCE(SUM(COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0)), 0),
		COALESCE(SUM(COALESCE(upstream_credits_consumed, 0.0)), 0.0),
		COALESCE(SUM(CASE WHEN start_time >= ? THEN (COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0)) ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN start_time >= ? THEN (COALESCE(input_tokens, 0) + COALESCE(output_tokens, 0)) ELSE 0 END), 0),
		COALESCE(SUM(COALESCE(cache_tokens, 0)), 0),
		COALESCE(SUM(CASE WHEN start_time >= ? THEN COALESCE(cache_tokens, 0) ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN start_time >= ? THEN COALESCE(input_tokens, 0) ELSE 0 END), 0),
		COUNT(*),
		COALESCE(SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END), 0)
	FROM requests`

	var m SystemUsageMetrics
	row := db.QueryRow(query, todayStartStr, weekStartStr, todayStartStr, todayStartStr)
	err := row.Scan(
		&m.TotalTokens, &m.TotalCredits, &m.TodayTokens, &m.WeekTokens,
		&m.TotalCacheTokens, &m.TodayCacheTokens, &m.TodayInputTokens,
		&m.TotalRequests, &m.SuccessRequests,
	)
	if err != nil {
		return nil, err
	}
	if m.TodayInputTokens > 0 {
		m.CacheHitRate = float64(m.TodayCacheTokens) / float64(m.TodayInputTokens) * 100.0
	}
	return &m, nil
}

func (db *DB) MarkHangingReservationsOrphaned() (int64, error) {
	// Any reservation still in 'reserved' state upon startup is considered orphaned
	res, err := db.Exec(`UPDATE reservations SET status = 'orphaned', settled_at = ? WHERE status = 'reserved'`, time.Now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// ---------------------------------------------------------------------
// Checkin Records Repository
// ---------------------------------------------------------------------

func (db *DB) InsertCheckinRecord(c *models.CheckinRecord) error {
	query := `INSERT INTO checkin_records (
		id, account_id, activity_id, business_date, status, reward_amount, error_message, executed_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT(account_id, activity_id, business_date) DO UPDATE SET
		status = excluded.status,
		reward_amount = excluded.reward_amount,
		error_message = excluded.error_message,
		executed_at = excluded.executed_at`
	_, err := db.Exec(query,
		c.ID, c.AccountID, c.ActivityID, c.BusinessDate, c.Status, c.RewardAmount, c.ErrorMessage, c.ExecutedAt,
	)
	return err
}

func (db *DB) GetCheckinRecord(accountID, activityID, businessDate string) (*models.CheckinRecord, error) {
	query := `SELECT c.id, c.account_id, c.activity_id, c.business_date, c.status, c.reward_amount, c.error_message, c.executed_at,
		COALESCE(a.name, ''), COALESCE(a.notes, ''), COALESCE(a.region, '')
		FROM checkin_records c
		LEFT JOIN accounts a ON c.account_id = a.id
		WHERE c.account_id = ? AND c.activity_id = ? AND c.business_date = ?`
	row := db.QueryRow(query, accountID, activityID, businessDate)
	var c models.CheckinRecord
	if err := row.Scan(&c.ID, &c.AccountID, &c.ActivityID, &c.BusinessDate, &c.Status, &c.RewardAmount, &c.ErrorMessage, &c.ExecutedAt,
		&c.AccountName, &c.AccountNotes, &c.AccountRegion); err != nil {
		return nil, err
	}
	return &c, nil
}

func (db *DB) ListCheckinRecords(limit int) ([]models.CheckinRecord, error) {
	query := `SELECT c.id, c.account_id, c.activity_id, c.business_date, c.status, c.reward_amount, c.error_message, c.executed_at,
		COALESCE(a.name, ''), COALESCE(a.notes, ''), COALESCE(a.region, '')
		FROM checkin_records c
		LEFT JOIN accounts a ON c.account_id = a.id
		ORDER BY c.executed_at DESC LIMIT ?`
	rows, err := db.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.CheckinRecord
	for rows.Next() {
		var c models.CheckinRecord
		if err := rows.Scan(&c.ID, &c.AccountID, &c.ActivityID, &c.BusinessDate, &c.Status, &c.RewardAmount, &c.ErrorMessage, &c.ExecutedAt,
			&c.AccountName, &c.AccountNotes, &c.AccountRegion); err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, nil
}

// ---------------------------------------------------------------------
// Announcements Repository
// ---------------------------------------------------------------------

func (db *DB) InsertAnnouncement(a *models.Announcement) error {
	query := `INSERT OR IGNORE INTO announcements (
		id, source, title, url, published_at, discovered_at, content_hash, summary, body_snippet, is_read, ann_type
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	isRead := 0
	if a.IsRead {
		isRead = 1
	}
	_, err := db.Exec(query,
		a.ID, a.Source, a.Title, a.URL, a.PublishedAt, a.DiscoveredAt, a.ContentHash, a.Summary, a.BodySnippet, isRead, a.AnnType,
	)
	return err
}

func (db *DB) ListAnnouncements(limit int) ([]models.Announcement, error) {
	query := `SELECT id, source, title, url, published_at, discovered_at, content_hash, summary, body_snippet, is_read, ann_type
		FROM announcements ORDER BY discovered_at DESC LIMIT ?`
	rows, err := db.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []models.Announcement
	for rows.Next() {
		var a models.Announcement
		var isRead int
		if err := rows.Scan(
			&a.ID, &a.Source, &a.Title, &a.URL, &a.PublishedAt, &a.DiscoveredAt, &a.ContentHash,
			&a.Summary, &a.BodySnippet, &isRead, &a.AnnType,
		); err != nil {
			return nil, err
		}
		a.IsRead = (isRead == 1)
		list = append(list, a)
	}
	return list, nil
}

func (db *DB) MarkAnnouncementRead(id string) error {
	_, err := db.Exec(`UPDATE announcements SET is_read = 1 WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------------
// Settings Repository
// ---------------------------------------------------------------------

func (db *DB) GetSetting(key string) (string, error) {
	row := db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key)
	var val string
	err := row.Scan(&val)
	return val, err
}

func (db *DB) SetSetting(key, value string) error {
	_, err := db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = ?`,
		key, value, value)
	return err
}
