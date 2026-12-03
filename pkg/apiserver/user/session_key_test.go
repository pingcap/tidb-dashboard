// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package user

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/featureflag"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

type sessionKeyAuthenticator struct {
	BaseAuthenticator
}

func (sessionKeyAuthenticator) Authenticate(_ AuthenticateForm) (*utils.SessionUser, error) {
	return &utils.SessionUser{
		Version: utils.SessionVersion, DisplayName: "session-key-test", HasTiDBAuth: true,
	}, nil
}

func TestSessionKeyRandomRestartRevokes(t *testing.T) {
	t.Setenv("DASHBOARD_SESSION_SECRET", "")
	before := newSessionKeyTestService()
	oldToken := issueSessionKeyTestToken(t, before)
	assertSessionKeyTestStatus(t, before, oldToken, http.StatusNoContent)

	after := newSessionKeyTestService()
	assertSessionKeyTestStatus(t, after, oldToken, http.StatusUnauthorized)
	assertSessionKeyTestStatus(t, after, issueSessionKeyTestToken(t, after), http.StatusNoContent)
}

func TestSessionKeyFixedRestartAndReplacement(t *testing.T) {
	t.Setenv("DASHBOARD_SESSION_SECRET", strings.Repeat("a", 32))
	before := newSessionKeyTestService()
	oldToken := issueSessionKeyTestToken(t, before)
	assertSessionKeyTestStatus(t, before, oldToken, http.StatusNoContent)

	// Recreating the service with the same fixed key does not revoke sessions.
	sameKey := newSessionKeyTestService()
	assertSessionKeyTestStatus(t, sameKey, oldToken, http.StatusNoContent)

	t.Setenv("DASHBOARD_SESSION_SECRET", strings.Repeat("b", 32))
	after := newSessionKeyTestService()
	assertSessionKeyTestStatus(t, after, oldToken, http.StatusUnauthorized)
	assertSessionKeyTestStatus(t, after, issueSessionKeyTestToken(t, after), http.StatusNoContent)
	// Every old process must be replaced: changing the env alone is insufficient.
	assertSessionKeyTestStatus(t, before, oldToken, http.StatusNoContent)
}

func newSessionKeyTestService() *AuthService {
	s := NewAuthService(featureflag.NewRegistry("999.999.999"))
	s.RegisterAuthenticator(utils.AuthTypeSQL, sessionKeyAuthenticator{})
	return s
}

func issueSessionKeyTestToken(t *testing.T, s *AuthService) string {
	t.Helper()
	u, err := s.authForm(AuthenticateForm{Type: utils.AuthTypeSQL})
	require.NoError(t, err)
	before := time.Now()
	token, expiry, err := s.middleware.TokenGenerator(u)
	require.NoError(t, err)
	require.WithinDuration(t, before.Add(24*time.Hour), expiry, time.Second)
	return token
}

func assertSessionKeyTestStatus(t *testing.T, s *AuthService, token string, status int) {
	t.Helper()
	engine := gin.New()
	engine.Use(rest.ErrorHandlerFn())
	engine.GET("/protected", s.MWAuthRequired(), func(c *gin.Context) {
		u := utils.GetSession(c)
		require.NotNil(t, u)
		require.Equal(t, "session-key-test", u.DisplayName)
		c.Status(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodGet, "/protected", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	require.Equal(t, status, response.Code)
}
