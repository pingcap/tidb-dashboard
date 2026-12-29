// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package user

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func captureAudit(t *testing.T) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zap.InfoLevel)
	t.Cleanup(log.ReplaceGlobals(zap.New(core), &log.ZapProperties{Level: zap.NewAtomicLevel()}))
	return logs
}

type auditAuthenticator struct{ BaseAuthenticator }

func (auditAuthenticator) Authenticate(form AuthenticateForm) (*utils.SessionUser, error) {
	if form.Password == "private-rejected" {
		return nil, rest.ErrUnauthenticated.NewWithNoMessage()
	}
	return &utils.SessionUser{
		Version: utils.SessionVersion, DisplayName: form.Username,
		TiDBPassword: form.Password, OIDCIDToken: form.Extra,
	}, nil
}

func TestLoginAudit(t *testing.T) {
	auth := newSessionKeyTestService()
	for _, kind := range []utils.AuthType{utils.AuthTypeSQL, utils.AuthTypeSSO, utils.AuthTypeCode} {
		auth.RegisterAuthenticator(kind, auditAuthenticator{})
	}
	engine := gin.New()
	engine.Use(AuditRequest, rest.ErrorHandlerFn())
	registerRouter(engine.Group("/dashboard/api"), auth)

	for _, tc := range []struct {
		name     string
		kind     utils.AuthType
		password string
		want     int
	}{
		{"sql", utils.AuthTypeSQL, "private-password", http.StatusOK},
		{"sso", utils.AuthTypeSSO, "private-password", http.StatusOK},
		{"share", utils.AuthTypeCode, "private-password", http.StatusOK},
		{"sql", utils.AuthTypeSQL, "private-rejected", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureAudit(t)
			data, err := json.Marshal(AuthenticateForm{
				Type: tc.kind, Username: "private-account", Password: tc.password, Extra: "private-extra",
			})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/dashboard/api/user/login?token=private-token", strings.NewReader(string(data)))
			req.Header.Set("Cookie", "session=private-cookie")
			req.Header.Set("Authorization", "Bearer private-header")
			req.Header.Set("X-Forwarded-For", "192.0.2.2")
			req.RemoteAddr = "192.0.2.1:1234"
			res := httptest.NewRecorder()
			engine.ServeHTTP(res, req)
			require.Equal(t, tc.want, res.Code)
			require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
			require.Equal(t, "no-referrer", res.Header().Get("Referrer-Policy"))
			entries := logs.FilterMessage("Dashboard audit").All()
			require.Len(t, entries, 1)
			fields := entries[0].ContextMap()
			require.Equal(t, "login", fields["action"])
			require.Equal(t, tc.name, fields["authType"])
			require.Equal(t, "192.0.2.1", fields["peer"])
			require.EqualValues(t, tc.want, fields["status"])
			require.NotEmpty(t, fields["actorHash"])
			for _, entry := range logs.All() {
				if uri, ok := entry.ContextMap()["uri"]; ok {
					require.NotContains(t, uri, "private-token")
				}
			}
			encoded, err := json.Marshal(fields)
			require.NoError(t, err)
			require.NotContains(t, string(encoded), "private-")
			if tc.want == http.StatusOK {
				var response TokenResponse
				require.NoError(t, json.Unmarshal(res.Body.Bytes(), &response))
				require.NotEmpty(t, response.Token)
				require.NotContains(t, string(encoded), response.Token)
			}
		})
	}
}

func TestAuditSelectedActionsAndDenials(t *testing.T) {
	auth := &AuthService{}
	r := gin.New()
	r.Use(AuditRequest, rest.ErrorHandlerFn())
	r.Use(func(c *gin.Context) {
		c.Set(utils.SessionUserKey, &utils.SessionUser{AuthFrom: utils.AuthTypeSSO, DisplayName: "private-user"})
	})
	r.GET("/read", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.POST("/write", auth.MWRequireWritePriv())
	r.POST("/admin/:id", AuditAction("admin.edit"), func(c *gin.Context) {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
	})
	logs := captureAudit(t)
	for _, tc := range []struct {
		method, path, action, route string
		status                      int
	}{
		{http.MethodGet, "/read", "", "/read", http.StatusOK},
		{http.MethodPost, "/write", "access_denied", "/write", http.StatusForbidden},
		{http.MethodPost, "/admin/private-id?q=private-query", "admin.edit", "/admin/:id", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader("private-sql"))
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		require.Equal(t, tc.status, res.Code)
		require.Empty(t, res.Header().Get("Cache-Control"))
		entries := logs.FilterMessage("Dashboard audit").All()
		logs.TakeAll()
		if tc.action == "" {
			require.Empty(t, entries)
			continue
		}
		require.Len(t, entries, 1)
		fields := entries[0].ContextMap()
		require.Equal(t, tc.action, fields["action"])
		require.Equal(t, tc.route, fields["route"])
		require.EqualValues(t, tc.status, fields["status"])
		require.Equal(t, "sso", fields["authType"])
		require.NotEmpty(t, fields["actorHash"])
		encoded, err := json.Marshal(fields)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "private-")
	}
}
