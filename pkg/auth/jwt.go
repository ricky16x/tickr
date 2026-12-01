// Package auth provides shared JWT issuance and verification primitives for TICKR services.
package auth

import (
	"errors"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// TokenClaims captures the authenticated identity claims stored inside access JWTs.
type TokenClaims struct {
	UserID    string   `json:"uid"`
	Email     string   `json:"email"`
	Roles     []string `json:"roles"`
	TokenType string   `json:"typ"`
	jwt.RegisteredClaims
}

// TokenManager issues and verifies HS256 access tokens with explicit algorithm pinning.
type TokenManager struct {
	secret []byte
	ttl    time.Duration
	issuer string
}

// NewTokenManager constructs a TokenManager using secret and access token TTL.
func NewTokenManager(secret string, ttl time.Duration) (*TokenManager, error) {
	if len(strings.TrimSpace(secret)) < 16 {
		return nil, errors.New("jwt secret must be at least 16 characters")
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &TokenManager{
		secret: []byte(secret),
		ttl:    ttl,
		issuer: "tickr-user-service",
	}, nil
}

// IssueAccessToken signs a new short-lived HS256 JWT for the given user identity and roles.
func (m *TokenManager) IssueAccessToken(userID, email string, roles []string) (string, time.Time, error) {
	now := time.Now().UTC()
	exp := now.Add(m.ttl)
	roleCopy := append([]string(nil), roles...)
	claims := TokenClaims{
		UserID:    userID,
		Email:     email,
		Roles:     roleCopy,
		TokenType: "access",
		RegisteredClaims: jwt.RegisteredClaims{
			ID:        uuid.NewString(),
			Issuer:    m.issuer,
			Subject:   userID,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := tok.SignedString(m.secret)
	if err != nil {
		return "", time.Time{}, err
	}
	return signed, exp, nil
}

// VerifyAccessToken validates signature, algorithm (HS256 only), expiration, and subject claims.
func (m *TokenManager) VerifyAccessToken(tokenStr string) (*TokenClaims, error) {
	tokenStr = strings.TrimSpace(tokenStr)
	if tokenStr == "" {
		return nil, errors.New("empty token")
	}
	claims := &TokenClaims{}
	parsed, err := jwt.ParseWithClaims(tokenStr, claims, func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, errors.New("unexpected signing algorithm")
		}
		return m.secret, nil
	}, jwt.WithIssuer(m.issuer), jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
	if err != nil || !parsed.Valid {
		return nil, errors.New("invalid or expired token")
	}
	if claims.TokenType != "access" || strings.TrimSpace(claims.Subject) == "" {
		return nil, errors.New("invalid token claims")
	}
	if claims.UserID == "" {
		claims.UserID = claims.Subject
	}
	return claims, nil
}

// ExtractBearerToken extracts a Bearer token from an Authorization header value.
func ExtractBearerToken(header string) (string, bool) {
	parts := strings.Fields(strings.TrimSpace(header))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
		return "", false
	}
	return parts[1], true
}

// HasRole checks whether roles contains requiredRole (case-insensitive).
func HasRole(roles []string, requiredRole string) bool {
	for _, r := range roles {
		if strings.EqualFold(strings.TrimSpace(r), strings.TrimSpace(requiredRole)) {
			return true
		}
	}
	return false
}
