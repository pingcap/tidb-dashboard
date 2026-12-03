// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"fmt"
	"sync"
	"time"

	jwt "github.com/golang-jwt/jwt/v4"

	"github.com/pingcap/tidb-dashboard/util/cryptoutil"
)

const (
	actionTokenMaxTTL         = 24 * time.Hour
	actionTokenRotationPeriod = 24 * time.Hour
)

var actionTokenKeys = newActionTokenKeyRing(time.Now())

// Action token keys are process-local, just like the tokens they replace.
// Keep one retired key until all tokens issued before rotation have expired.
type actionTokenKeyRing struct {
	mu            sync.Mutex
	current       [32]byte
	previous      [32]byte
	rotateAt      time.Time
	previousUntil time.Time
}

func newActionTokenKeyRing(now time.Time) *actionTokenKeyRing {
	return &actionTokenKeyRing{
		current:  *cryptoutil.NewKey(),
		rotateAt: now.Add(actionTokenRotationPeriod),
	}
}

func (r *actionTokenKeyRing) keys(now time.Time) [][32]byte {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !now.Before(r.rotateAt) {
		r.previous = r.current
		// Base retirement on the scheduled rotation, not the next request.
		// An idle process must not extend a retired key's lifetime.
		r.previousUntil = r.rotateAt.Add(actionTokenMaxTTL)
		r.current = *cryptoutil.NewKey()
		r.rotateAt = now.Add(actionTokenRotationPeriod)
	}
	if !now.Before(r.previousUntil) {
		r.previous = [32]byte{}
		r.previousUntil = time.Time{}
	}

	keys := make([][32]byte, 1, 2)
	keys[0] = r.current
	if !r.previousUntil.IsZero() {
		keys = append(keys, r.previous)
	}
	return keys
}

// Claims is a struct that will be encoded to a JWT.
type Claims struct {
	Data string `json:"data"`
	jwt.StandardClaims
}

type actionTokenClaims struct {
	Claims
	now time.Time
}

func (c *actionTokenClaims) Valid() error {
	now := c.now.Unix()
	if !c.VerifyExpiresAt(now, true) {
		return fmt.Errorf("token is invalid (missing expiration or expired)")
	}
	if !c.VerifyIssuedAt(now, false) || !c.VerifyNotBefore(now, false) {
		return fmt.Errorf("token is not yet valid")
	}
	return nil
}

// NewJWTString create a JWT string by given data, expire in 24 hours.
func NewJWTString(issuer string, data string) (string, error) {
	return NewJWTStringWithExpire(issuer, data, actionTokenMaxTTL)
}

// NewJWTStringWithExpire creates an action token valid for at most 24 hours.
func NewJWTStringWithExpire(issuer string, data string, expireIn time.Duration) (string, error) {
	return actionTokenKeys.sign(issuer, data, expireIn, time.Now())
}

func (r *actionTokenKeyRing) sign(issuer, data string, expireIn time.Duration, now time.Time) (string, error) {
	if expireIn <= 0 || expireIn > actionTokenMaxTTL {
		return "", fmt.Errorf("action token lifetime must be positive and at most 24 hours")
	}
	claims := &Claims{
		Data: data,
		StandardClaims: jwt.StandardClaims{ //nolint:staticcheck // Preserve the existing claims representation.
			ExpiresAt: now.Add(expireIn).Unix(),
			IssuedAt:  now.Unix(),
			Issuer:    issuer,
		},
	}
	key := r.keys(now)[0]
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key[:])
}

// ParseJWTString parse the JWT string and return the raw data.
func ParseJWTString(requiredIssuer string, tokenStr string) (string, error) {
	return actionTokenKeys.parse(requiredIssuer, tokenStr, time.Now())
}

func (r *actionTokenKeyRing) parse(requiredIssuer, tokenStr string, now time.Time) (string, error) {
	var parseErr error
	for _, key := range r.keys(now) {
		claims := &actionTokenClaims{now: now}
		token, err := jwt.ParseWithClaims(tokenStr, claims, func(_ *jwt.Token) (interface{}, error) {
			return key[:], nil
		}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))
		if err != nil {
			parseErr = err
			continue
		}
		if !token.Valid {
			return "", fmt.Errorf("token is invalid or expired")
		}
		if claims.Issuer != requiredIssuer {
			return "", fmt.Errorf("token is invalid (invalid issuer)")
		}
		return claims.Data, nil
	}
	return "", parseErr
}
