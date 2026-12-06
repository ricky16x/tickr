// Package store implements authoritative PostgreSQL persistence for user identity,
// RBAC roles, refresh token rotation/revocation, preferences, and trading accounts in tickr_trading.
package store

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/user-service/internal/auth"
	"tickr/pkg/database"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
)

// TradingAccount represents a simulated cash trading account owned by a user.
type TradingAccount struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id"`
	Currency  string    `json:"currency"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

// UserPreferences stores non-sensitive UI/trading defaults for a user.
type UserPreferences struct {
	DefaultExchange string `json:"default_exchange"`
	DefaultCurrency string `json:"default_currency"`
	Theme           string `json:"theme"`
}

// UserRecord represents a sanitized user profile (never includes password hashes).
type UserRecord struct {
	ID              string           `json:"id"`
	Email           string           `json:"email"`
	DisplayName     string           `json:"display_name"`
	Status          string           `json:"status"`
	Roles           []string         `json:"roles"`
	Preferences     UserPreferences  `json:"preferences"`
	TradingAccounts []TradingAccount `json:"trading_accounts"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
}

// PostgresUserStore manages authoritative user persistence in PostgreSQL.
type PostgresUserStore struct {
	pool *pgxpool.Pool
}

// NewPostgresUserStore creates a PostgresUserStore backed by pool.
func NewPostgresUserStore(pool *pgxpool.Pool) *PostgresUserStore {
	return &PostgresUserStore{pool: pool}
}

func normalizeEmail(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || len(trimmed) > 254 {
		return "", apperrors.New(apperrors.CodeInvalidArgument, "valid email is required")
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || strings.ToLower(parsed.Address) != trimmed {
		return "", apperrors.New(apperrors.CodeInvalidArgument, "valid email is required")
	}
	return trimmed, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// RegisterUser creates a new user account, assigns the standard USER role only,
// initializes preferences, and creates simulated INR and USD trading accounts atomically.
func (s *PostgresUserStore) RegisterUser(ctx context.Context, rawEmail, displayName, password string) (UserRecord, error) {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		return UserRecord{}, err
	}
	displayName = strings.TrimSpace(displayName)
	if len(displayName) < 2 || len(displayName) > 80 {
		return UserRecord{}, apperrors.New(apperrors.CodeInvalidArgument, "display_name must be between 2 and 80 characters")
	}
	passwordHash, err := auth.HashPassword(password)
	if err != nil {
		return UserRecord{}, apperrors.New(apperrors.CodeInvalidArgument, err.Error())
	}

	userID := uuid.NewString()
	now := time.Now().UTC()
	prefs := UserPreferences{
		DefaultExchange: "NSE-SIM",
		DefaultCurrency: string(money.INR),
		Theme:           "terminal-dark",
	}

	var out UserRecord
	err = database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO users (id, email, display_name, password_hash, status, created_at, updated_at)
			VALUES ($1, $2, $3, $4, 'ACTIVE', $5, $5)`,
			userID, email, displayName, passwordHash, now,
		); err != nil {
			if isUniqueViolation(err) {
				return apperrors.New(apperrors.CodeAlreadyExists, "email already registered")
			}
			return err
		}

		// Public registration always assigns standard USER role; client role requests are ignored.
		if _, err := tx.Exec(ctx, `
			INSERT INTO user_roles (user_id, role_id, assigned_at)
			VALUES ($1, 'role_user', $2)`,
			userID, now,
		); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO user_preferences (user_id, default_exchange, default_currency, theme, updated_at)
			VALUES ($1, $2, $3, $4, $5)`,
			userID, prefs.DefaultExchange, prefs.DefaultCurrency, prefs.Theme, now,
		); err != nil {
			return err
		}

		accounts := make([]TradingAccount, 0, 2)
		for _, cur := range []money.Currency{money.INR, money.USD} {
			acct := TradingAccount{
				ID:        uuid.NewString(),
				UserID:    userID,
				Currency:  string(cur),
				Status:    "ACTIVE",
				CreatedAt: now,
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO trading_accounts (id, user_id, currency, status, created_at)
				VALUES ($1, $2, $3, 'ACTIVE', $4)`,
				acct.ID, acct.UserID, acct.Currency, acct.CreatedAt,
			); err != nil {
				return err
			}
			accounts = append(accounts, acct)
		}

		out = UserRecord{
			ID:              userID,
			Email:           email,
			DisplayName:     displayName,
			Status:          "ACTIVE",
			Roles:           []string{"USER"},
			Preferences:     prefs,
			TradingAccounts: accounts,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		return nil
	})
	return out, err
}

// AuthenticateUser validates email/password credentials using constant-time anti-enumeration checks.
func (s *PostgresUserStore) AuthenticateUser(ctx context.Context, rawEmail, password string) (UserRecord, error) {
	email, err := normalizeEmail(rawEmail)
	if err != nil {
		auth.VerifyDummyPassword(password)
		return UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid credentials")
	}

	var userID, storedHash, status string
	err = s.pool.QueryRow(ctx, `
		SELECT id, password_hash, status
		FROM users
		WHERE email = $1`, email,
	).Scan(&userID, &storedHash, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		auth.VerifyDummyPassword(password)
		return UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid credentials")
	}
	if err != nil {
		return UserRecord{}, err
	}

	ok, verifyErr := auth.VerifyPassword(password, storedHash)
	if verifyErr != nil || !ok {
		return UserRecord{}, apperrors.New(apperrors.CodeUnauthorized, "invalid credentials")
	}
	if status != "ACTIVE" {
		return UserRecord{}, apperrors.New(apperrors.CodeForbidden, "account is not active")
	}

	return s.GetUserProfile(ctx, userID)
}

// StoreRefreshToken persists a newly issued hashed refresh token.
func (s *PostgresUserStore) StoreRefreshToken(
	ctx context.Context,
	userID, tokenHash string,
	expiresAt time.Time,
	userAgent, ipAddr string,
) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, user_agent, ip_address)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		uuid.NewString(), userID, tokenHash, expiresAt.UTC(), truncateStr(userAgent, 256), truncateStr(ipAddr, 64),
	)
	return err
}

const refreshGraceWindow = 10 * time.Second

// RotateRefreshToken atomically verifies an active refresh token, marks it revoked,
// persists its replacement hash, and returns the user's current profile and roles.
func (s *PostgresUserStore) RotateRefreshToken(
	ctx context.Context,
	oldTokenHash, newTokenHash string,
	newExpiresAt time.Time,
	userAgent, ipAddr string,
) (UserRecord, error) {
	var userID string
	var tokenReuseDetected bool
	now := time.Now().UTC()

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		var tokenID, userStatus string
		var expiresAt time.Time
		var revokedAt *time.Time
		var revokedReason string
		err := tx.QueryRow(ctx, `
			SELECT rt.id, rt.user_id, rt.expires_at, rt.revoked_at, COALESCE(rt.revoked_reason, ''), u.status
			FROM refresh_tokens rt
			JOIN users u ON u.id = rt.user_id
			WHERE rt.token_hash = $1
			FOR UPDATE OF rt`, oldTokenHash,
		).Scan(&tokenID, &userID, &expiresAt, &revokedAt, &revokedReason, &userStatus)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.New(apperrors.CodeUnauthorized, "invalid refresh token")
		}
		if err != nil {
			return err
		}
		if userStatus != "ACTIVE" {
			return apperrors.New(apperrors.CodeForbidden, "account is not active")
		}

		if !expiresAt.After(now) {
			return apperrors.New(apperrors.CodeUnauthorized, "refresh token expired")
		}

		if revokedAt != nil {
			// Allow a single concurrent-tab grace replacement within 10s of normal rotation,
			// flipping revoked_reason to ROTATED_GRACE so replayed tokens cannot mint unbounded tokens.
			if revokedReason == "ROTATED" && now.Sub(*revokedAt) <= refreshGraceWindow {
				if _, err := tx.Exec(ctx, `
					UPDATE refresh_tokens SET revoked_reason = 'ROTATED_GRACE' WHERE id = $1`, tokenID,
				); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, user_agent, ip_address)
					VALUES ($1, $2, $3, $4, $5, $6)`,
					uuid.NewString(), userID, newTokenHash, newExpiresAt.UTC(), truncateStr(userAgent, 256), truncateStr(ipAddr, 64),
				); err != nil {
					return err
				}
				return nil
			}
			if (revokedReason == "ROTATED" || revokedReason == "ROTATED_GRACE") && now.Sub(*revokedAt) > refreshGraceWindow {
				tokenReuseDetected = true
			}
			return apperrors.New(apperrors.CodeUnauthorized, "refresh token already revoked")
		}

		if _, err := tx.Exec(ctx, `
			UPDATE refresh_tokens SET revoked_at = $2, revoked_reason = 'ROTATED' WHERE id = $1`, tokenID, now,
		); err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
			INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, user_agent, ip_address)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			uuid.NewString(), userID, newTokenHash, newExpiresAt.UTC(), truncateStr(userAgent, 256), truncateStr(ipAddr, 64),
		); err != nil {
			return err
		}
		return nil
	})
	if tokenReuseDetected && userID != "" {
		// Commit revocation outside the rolled-back rotation transaction so compromised sessions are terminated.
		if revErr := s.RevokeAllUserTokens(ctx, userID); revErr != nil {
			return UserRecord{}, apperrors.Wrap(apperrors.CodeInternal, "revoke compromised user sessions", revErr)
		}
	}
	if err != nil {
		return UserRecord{}, err
	}

	rec, err := s.GetUserProfile(ctx, userID)
	if err != nil {
		return UserRecord{}, err
	}
	if rec.Status != "ACTIVE" {
		return UserRecord{}, apperrors.New(apperrors.CodeForbidden, "account is not active")
	}
	return rec, nil
}

// RevokeRefreshToken invalidates a refresh token hash on logout.
func (s *PostgresUserStore) RevokeRefreshToken(ctx context.Context, tokenHash, expectedUserID string) error {
	now := time.Now().UTC()
	var (
		tag pgconn.CommandTag
		err error
	)
	if strings.TrimSpace(expectedUserID) != "" {
		tag, err = s.pool.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = COALESCE(revoked_at, $3),
			    revoked_reason = CASE WHEN revoked_at IS NULL THEN 'LOGOUT' ELSE revoked_reason END
			WHERE token_hash = $1 AND user_id = $2`,
			tokenHash, expectedUserID, now,
		)
	} else {
		tag, err = s.pool.Exec(ctx, `
			UPDATE refresh_tokens
			SET revoked_at = COALESCE(revoked_at, $2),
			    revoked_reason = CASE WHEN revoked_at IS NULL THEN 'LOGOUT' ELSE revoked_reason END
			WHERE token_hash = $1`,
			tokenHash, now,
		)
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperrors.New(apperrors.CodeUnauthorized, "refresh token not found")
	}
	return nil
}

// RevokeAllUserTokens invalidates all active refresh tokens owned by userID.
func (s *PostgresUserStore) RevokeAllUserTokens(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE refresh_tokens
		SET revoked_at = COALESCE(revoked_at, $2),
		    revoked_reason = CASE WHEN revoked_at IS NULL THEN 'REVOKED' ELSE revoked_reason END
		WHERE user_id = $1 AND revoked_at IS NULL`,
		userID, time.Now().UTC(),
	)
	return err
}

// GetUserProfile fetches a sanitized user profile, roles, preferences, and simulated trading accounts.
func (s *PostgresUserStore) GetUserProfile(ctx context.Context, userID string) (UserRecord, error) {
	if strings.TrimSpace(userID) == "" {
		return UserRecord{}, apperrors.New(apperrors.CodeInvalidArgument, "user_id is required")
	}
	var out UserRecord
	err := s.pool.QueryRow(ctx, `
		SELECT u.id, u.email, u.display_name, u.status, u.created_at, u.updated_at,
		       COALESCE(p.default_exchange, 'NSE-SIM'),
		       COALESCE(p.default_currency, 'INR'),
		       COALESCE(p.theme, 'terminal-dark')
		FROM users u
		LEFT JOIN user_preferences p ON p.user_id = u.id
		WHERE u.id = $1`, userID,
	).Scan(
		&out.ID, &out.Email, &out.DisplayName, &out.Status, &out.CreatedAt, &out.UpdatedAt,
		&out.Preferences.DefaultExchange, &out.Preferences.DefaultCurrency, &out.Preferences.Theme,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return UserRecord{}, apperrors.New(apperrors.CodeNotFound, "user not found")
	}
	if err != nil {
		return UserRecord{}, err
	}

	roleRows, err := s.pool.Query(ctx, `
		SELECT r.name
		FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1
		ORDER BY r.name ASC`, userID)
	if err != nil {
		return UserRecord{}, err
	}
	defer roleRows.Close()
	for roleRows.Next() {
		var r string
		if err := roleRows.Scan(&r); err != nil {
			return UserRecord{}, err
		}
		out.Roles = append(out.Roles, r)
	}
	if err := roleRows.Err(); err != nil {
		return UserRecord{}, err
	}

	acctRows, err := s.pool.Query(ctx, `
		SELECT id, user_id, currency, status, created_at
		FROM trading_accounts
		WHERE user_id = $1
		ORDER BY currency ASC`, userID)
	if err != nil {
		return UserRecord{}, err
	}
	defer acctRows.Close()
	for acctRows.Next() {
		var a TradingAccount
		if err := acctRows.Scan(&a.ID, &a.UserID, &a.Currency, &a.Status, &a.CreatedAt); err != nil {
			return UserRecord{}, err
		}
		out.TradingAccounts = append(out.TradingAccounts, a)
	}
	if err := acctRows.Err(); err != nil {
		return UserRecord{}, err
	}

	return out, nil
}

func truncateStr(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 {
		return ""
	}
	if len(s) <= maxLen {
		return s
	}
	for i, r := range s {
		w := utf8.RuneLen(r)
		if i+w > maxLen {
			return s[:i]
		}
	}
	return s
}
