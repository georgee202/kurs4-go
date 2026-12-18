package gateway

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const issuer = "kurs4-auth"
const audience = "kurs4-gateway"

var subjectPattern = regexp.MustCompile(`^[a-zA-Z0-9._@-]{1,128}$`)

func ValidateSecret(secret string) error {
	if len(secret) < 32 {
		return errors.New("GATEWAY_JWT_SECRET must contain at least 32 bytes")
	}
	return nil
}

func IssueToken(secret, subject string, lifetime time.Duration) (string, error) {
	if err := ValidateSecret(secret); err != nil {
		return "", err
	}
	if !subjectPattern.MatchString(subject) || lifetime <= 0 || lifetime > time.Hour {
		return "", errors.New("invalid subject or lifetime (maximum one hour)")
	}
	now := time.Now()
	claims := jwt.RegisteredClaims{
		Issuer: issuer, Subject: subject, Audience: jwt.ClaimStrings{audience},
		IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(lifetime)),
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
}

func authenticate(secret, authorization string) (string, error) {
	fields := strings.Fields(authorization)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || len(fields[1]) > 4096 {
		return "", errors.New("bearer token required")
	}
	claims := &jwt.RegisteredClaims{}
	token, err := jwt.ParseWithClaims(fields[1], claims, func(_ *jwt.Token) (any, error) {
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer(issuer), jwt.WithAudience(audience),
		jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(2*time.Second))
	if err != nil || !token.Valid || !subjectPattern.MatchString(claims.Subject) || claims.IssuedAt == nil ||
		claims.ExpiresAt.Time.Sub(claims.IssuedAt.Time) > time.Hour {
		return "", errors.New("invalid bearer token")
	}
	return claims.Subject, nil
}
