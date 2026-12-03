// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"strings"
	"sync"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v4"
	"github.com/stretchr/testify/require"
)

func TestParseJWTStringOnlyAcceptsHS256(t *testing.T) {
	signingKey := actionTokenKeys.keys(time.Now())[0]
	for _, method := range []jwt.SigningMethod{
		jwt.SigningMethodHS256, jwt.SigningMethodHS384, jwt.SigningMethodHS512, jwt.SigningMethodNone,
	} {
		t.Run(method.Alg(), func(t *testing.T) {
			var key interface{} = signingKey[:]
			if method == jwt.SigningMethodNone {
				key = jwt.UnsafeAllowNoneSignatureType
			}
			token, err := jwt.NewWithClaims(method, newActionTokenTestClaims("download", "fixture", time.Hour)).SignedString(key)
			require.NoError(t, err)
			data, err := ParseJWTString("download", token)
			if method == jwt.SigningMethodHS256 {
				require.NoError(t, err)
				require.Equal(t, "fixture", data)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestParseJWTStringPreservesExistingTokens(t *testing.T) {
	signingKey := actionTokenKeys.keys(time.Now())[0]
	for _, issuer := range []string{
		"statements/download", "slowquery/download", "logs/download",
		"profiling/group_download", "profiling/single_download", "profiling/single_view",
		"diagnose/report", "diagnose/metrics", "conprof",
	} {
		t.Run(issuer, func(t *testing.T) {
			// Use the existing signing format, independently of the issuing helper.
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, newActionTokenTestClaims(issuer, "fixture", time.Hour)).SignedString(signingKey[:])
			require.NoError(t, err)
			data, err := ParseJWTString(issuer, token)
			require.NoError(t, err)
			require.Equal(t, "fixture", data)
			_, err = ParseJWTString("different-issuer", token)
			require.Error(t, err)
		})
	}
	for _, tc := range []struct {
		name string
		key  []byte
		ttl  time.Duration
	}{
		{name: "wrong signature", key: []byte("different-key"), ttl: time.Hour},
		{name: "expired", key: signingKey[:], ttl: -time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, newActionTokenTestClaims("download", "fixture", tc.ttl)).SignedString(tc.key)
			require.NoError(t, err)
			_, err = ParseJWTString("download", token)
			require.Error(t, err)
		})
	}
}

func TestActionTokenRoundTrip(t *testing.T) {
	token, err := NewJWTString("download", "report-id")
	require.NoError(t, err)
	data, err := ParseJWTString("download", token)
	require.NoError(t, err)
	require.Equal(t, "report-id", data)
	_, err = ParseJWTString("another-action", token)
	require.Error(t, err)
}

func TestActionTokenRotation(t *testing.T) {
	now := time.Unix(1800000000, 0)
	ring := newActionTokenKeyRing(now)
	oldKey := ring.keys(now)[0]
	oldToken, err := ring.sign("download", "old", actionTokenMaxTTL, now.Add(23*time.Hour))
	require.NoError(t, err)

	rotation := now.Add(actionTokenRotationPeriod)
	newToken, err := ring.sign("download", "new", actionTokenMaxTTL, rotation)
	require.NoError(t, err)
	require.NotEqual(t, oldKey, ring.keys(rotation)[0])
	for _, token := range []string{oldToken, newToken} {
		_, err = ring.parse("download", token, rotation.Add(time.Hour))
		require.NoError(t, err)
	}

	// Rotation must not extend the original token's expiration.
	_, err = ring.parse("download", oldToken, now.Add(47*time.Hour))
	require.Error(t, err)
	_, err = ring.parse("download", newToken, now.Add(48*time.Hour))
	require.Error(t, err)
}

func TestActionTokenRetirementDeadline(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, delay := range []time.Duration{25 * time.Hour, 49 * time.Hour} {
		t.Run(delay.String(), func(t *testing.T) {
			ring := newActionTokenKeyRing(now)
			oldKey := ring.keys(now)[0]
			// Model an attacker using a stolen old key to extend exp.
			forged := signActionTokenForTest(t, oldKey, jwt.SigningMethodHS256, jwt.MapClaims{
				"iss": "download", "data": "forged", "exp": now.Add(7 * 24 * time.Hour).Unix(),
			})
			_, err := ring.parse("download", forged, now.Add(delay))
			if delay < 48*time.Hour {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			// A delayed first request cannot move the old key's deadline.
			deadline := now.Add(48 * time.Hour)
			if firstRequest := now.Add(delay); firstRequest.After(deadline) {
				deadline = firstRequest
			}
			_, err = ring.parse("download", forged, deadline)
			require.Error(t, err)
			require.Len(t, ring.keys(deadline), 1)
		})
	}
}

func TestActionTokenValidation(t *testing.T) {
	now := time.Unix(1800000000, 0)
	ring := newActionTokenKeyRing(now)
	key := ring.keys(now)[0]
	for _, test := range []struct {
		name   string
		method jwt.SigningMethod
		claims jwt.MapClaims
	}{
		{"wrong algorithm", jwt.SigningMethodHS384, jwt.MapClaims{"iss": "download", "exp": now.Add(time.Hour).Unix()}},
		{"missing expiration", jwt.SigningMethodHS256, jwt.MapClaims{"iss": "download"}},
		{"expired", jwt.SigningMethodHS256, jwt.MapClaims{"iss": "download", "exp": now.Unix()}},
		{"future issued at", jwt.SigningMethodHS256, jwt.MapClaims{"iss": "download", "exp": now.Add(time.Hour).Unix(), "iat": now.Add(time.Minute).Unix()}},
		{"not yet valid", jwt.SigningMethodHS256, jwt.MapClaims{"iss": "download", "exp": now.Add(time.Hour).Unix(), "nbf": now.Add(time.Minute).Unix()}},
	} {
		t.Run(test.name, func(t *testing.T) {
			token := signActionTokenForTest(t, key, test.method, test.claims)
			_, err := ring.parse("download", token, now)
			require.Error(t, err)
		})
	}

	// Existing tokens have neither iat nor kid and remain compatible.
	legacy := signActionTokenForTest(t, key, jwt.SigningMethodHS256, jwt.MapClaims{
		"iss": "download", "data": "legacy", "exp": now.Add(time.Hour).Unix(),
	})
	data, err := ring.parse("download", legacy, now)
	require.NoError(t, err)
	require.Equal(t, "legacy", data)
	parts := strings.Split(legacy, ".")
	parts[1] += "tampered"
	_, err = ring.parse("download", strings.Join(parts, "."), now)
	require.Error(t, err)
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"iss": "download", "exp": now.Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)
	_, err = ring.parse("download", unsigned, now)
	require.Error(t, err)
}

func TestActionTokenLifetime(t *testing.T) {
	now := time.Unix(1800000000, 0)
	ring := newActionTokenKeyRing(now)
	for _, ttl := range []time.Duration{0, -time.Second, actionTokenMaxTTL + time.Second} {
		_, err := ring.sign("download", "report-id", ttl, now)
		require.Error(t, err)
	}
	token, err := ring.sign("download", "report-id", time.Minute, now.Add(24*time.Hour-time.Second))
	require.NoError(t, err)
	_, err = ring.parse("download", token, now.Add(24*time.Hour))
	require.NoError(t, err)
	_, err = ring.parse("download", token, now.Add(24*time.Hour+time.Minute))
	require.Error(t, err)
}

func TestActionTokenRestart(t *testing.T) {
	now := time.Unix(1800000000, 0)
	before := newActionTokenKeyRing(now)
	token, err := before.sign("download", "old", actionTokenMaxTTL, now)
	require.NoError(t, err)
	after := newActionTokenKeyRing(now)
	_, err = after.parse("download", token, now)
	require.Error(t, err)
	fresh, err := after.sign("download", "new", actionTokenMaxTTL, now)
	require.NoError(t, err)
	_, err = after.parse("download", fresh, now)
	require.NoError(t, err)
}

func TestActionTokenConcurrentRotation(t *testing.T) {
	now := time.Unix(1800000000, 0)
	ring := newActionTokenKeyRing(now)
	oldToken, err := ring.sign("download", "old", actionTokenMaxTTL, now.Add(23*time.Hour))
	require.NoError(t, err)
	rotation := now.Add(actionTokenRotationPeriod)
	start := make(chan struct{})
	errors := make(chan error, 96)
	var workers sync.WaitGroup
	for i := 0; i < 32; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			token, err := ring.sign("download", "new", actionTokenMaxTTL, rotation)
			errors <- err
			_, err = ring.parse("download", token, rotation)
			errors <- err
			_, err = ring.parse("download", oldToken, rotation)
			errors <- err
		}()
	}
	close(start)
	workers.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
}

func signActionTokenForTest(t *testing.T, key [32]byte, method jwt.SigningMethod, claims jwt.MapClaims) string {
	t.Helper()
	token, err := jwt.NewWithClaims(method, claims).SignedString(key[:])
	require.NoError(t, err)
	return token
}

func newActionTokenTestClaims(issuer, data string, ttl time.Duration) *Claims {
	return &Claims{
		Data: data,
		StandardClaims: jwt.StandardClaims{ //nolint:staticcheck // Test the legacy token format.
			Issuer:    issuer,
			ExpiresAt: time.Now().Add(ttl).Unix(),
		},
	}
}
