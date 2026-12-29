// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package apiserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pingcap/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/configuration"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/internal/authtest"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/logsearch"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user/code"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/tidb"
)

func TestManagementRouteAudit(t *testing.T) {
	auth := authtest.New(t)
	engine, endpoint := newAPIHandlerEngine()
	// Conflicting endpoint overrides make OpenSQLConn fail before any network I/O.
	t.Setenv("TIDB_OVERRIDE_ENDPOINT", "127.0.0.1:0")
	cfg := configuration.NewService(fxtest.NewLifecycle(t), configuration.ServiceParams{
		Config:     &config.Config{EnableExperimental: true},
		TiDBClient: (&tidb.Client{}).WithSQLAPIAddress("127.0.0.1", 0),
	})
	configuration.RegisterRouter(endpoint, auth, cfg)
	logsearch.RegisterRouter(endpoint, auth, &logsearch.Service{})
	app := fxtest.New(t, fx.Supply(endpoint, auth), code.Module)
	app.RequireStart()
	t.Cleanup(func() { app.RequireStop() })

	reader := authtest.Token(t, auth, utils.SessionUser{AuthFrom: utils.AuthTypeSSO, DisplayName: "reader"})
	writer := authtest.Token(t, auth, utils.SessionUser{HasTiDBAuth: true, IsWriteable: true, IsShareable: true, DisplayName: "writer"})
	for _, tc := range []struct {
		name, method, path, token string
		status                    int
		action, route             string
	}{
		{"edit without session", http.MethodPost, "/configuration/edit", "", http.StatusUnauthorized, "access_denied", "/configuration/edit"},
		{"connection failure", http.MethodPost, "/configuration/edit", writer, http.StatusInternalServerError, "configuration.edit", "/configuration/edit"},
		{"read not audited", http.MethodGet, "/configuration/all", writer, http.StatusInternalServerError, "", ""},
		{"unauthenticated", http.MethodPost, "/logs/taskgroups/42/retry", "", http.StatusUnauthorized, "access_denied", "/logs/taskgroups/:id/retry"},
		{"read only", http.MethodPost, "/logs/taskgroups/42/retry", reader, http.StatusForbidden, "logsearch.retry", "/logs/taskgroups/:id/retry"},
		{"invalid task", http.MethodPost, "/logs/taskgroups/invalid/retry", writer, http.StatusBadRequest, "logsearch.retry", "/logs/taskgroups/:id/retry"},
		{"revoke without session", http.MethodPost, "/user/share/revoke", "", http.StatusUnauthorized, "access_denied", "/user/share/revoke"},
		{"revoke forbidden", http.MethodPost, "/user/share/revoke", reader, http.StatusForbidden, "share.revoke", "/user/share/revoke"},
		{"revoke", http.MethodPost, "/user/share/revoke", writer, http.StatusOK, "share.revoke", "/user/share/revoke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.InfoLevel)
			t.Cleanup(log.ReplaceGlobals(zap.New(core), &log.ZapProperties{Level: zap.NewAtomicLevel()}))
			req := httptest.NewRequest(tc.method, "/dashboard/api"+tc.path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res := httptest.NewRecorder()
			engine.ServeHTTP(res, req)
			require.Equal(t, tc.status, res.Code)
			if tc.status == http.StatusInternalServerError {
				require.Contains(t, res.Body.String(), "tidb_conn_failed")
			}
			require.Empty(t, res.Header().Get("Cache-Control"))
			require.Empty(t, res.Header().Get("Referrer-Policy"))
			entries := logs.FilterMessage("Dashboard audit").All()
			if tc.action == "" {
				require.Empty(t, entries)
				return
			}
			require.Len(t, entries, 1)
			fields := entries[0].ContextMap()
			require.Equal(t, tc.action, fields["action"])
			require.Equal(t, "/dashboard/api"+tc.route, fields["route"])
			require.EqualValues(t, tc.status, fields["status"])
		})
	}
}
