// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/internal/authtest"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/dbstore"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

type nopLifecycle struct{}

func (nopLifecycle) Append(fx.Hook) {}

func newTestDB(t *testing.T) *dbstore.DB {
	t.Helper()
	gormDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.sqlite.db")))
	require.NoError(t, err)
	db := &dbstore.DB{DB: gormDB}
	require.NoError(t, autoMigrate(db))
	t.Cleanup(func() {
		sqlDB, err := gormDB.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	})
	return db
}

func newTestRouter(t *testing.T, cfg *config.Config, db *dbstore.DB) (*gin.Engine, *user.AuthService, *Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	service := &Service{
		config:            cfg,
		db:                db,
		logStoreDirectory: t.TempDir(),
	}
	auth := authtest.New(t)
	engine := gin.New()
	engine.Use(rest.ErrorHandlerFn())
	RegisterRouter(engine.Group("/dashboard/api"), auth, service)
	return engine, auth, service
}

func TestRoutesBlockedWhenLogSearchDisabled(t *testing.T) {
	cfg := config.Default()
	cfg.EnableLogSearch = false
	db := newTestDB(t)
	engine, auth, _ := newTestRouter(t, cfg, db)

	// A logged-in user must be blocked as well, so request both anonymously
	// and with a valid session token.
	session := utils.SessionUser{AuthFrom: utils.AuthTypeSQL, HasTiDBAuth: true, IsWriteable: true}
	token := authtest.Token(t, auth, session)

	taskGroupBody := `{"request":{"start_time":1,"end_time":2,"log_level":[],"patterns":[]},"targets":[{"target":{"kind":"tidb","ip":"127.0.0.1","port":4000}}]}`
	paths := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/dashboard/api/logs/download", ""},
		{http.MethodGet, "/dashboard/api/logs/download/acquire_token", ""},
		{http.MethodPut, "/dashboard/api/logs/taskgroup", taskGroupBody},
		{http.MethodGet, "/dashboard/api/logs/taskgroups", ""},
		{http.MethodGet, "/dashboard/api/logs/taskgroups/1", ""},
		{http.MethodGet, "/dashboard/api/logs/taskgroups/1/preview", ""},
		{http.MethodPost, "/dashboard/api/logs/taskgroups/1/retry", ""},
		{http.MethodPost, "/dashboard/api/logs/taskgroups/1/cancel", ""},
		{http.MethodDelete, "/dashboard/api/logs/taskgroups/1", ""},
	}

	for _, p := range paths {
		for _, withToken := range []bool{false, true} {
			req := httptest.NewRequest(p.method, p.path, strings.NewReader(p.body))
			req.Header.Set("Content-Type", "application/json")
			if withToken {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, req)
			name := p.method + " " + p.path
			if withToken {
				name += " (authenticated)"
			}
			require.Equalf(t, http.StatusForbidden, response.Code, "%s: unexpected status, body: %s", name, response.Body.String())

			var errResp struct {
				Code string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &errResp), "%s: body: %s", name, response.Body.String())
			// The `error.` namespace prefix is stripped from API error codes.
			require.Equalf(t, "api.log_search_disabled", errResp.Code, "%s: unexpected error code, body: %s", name, response.Body.String())
		}
	}

	var taskGroupCount int64
	require.NoError(t, db.Model(&TaskGroupModel{}).Count(&taskGroupCount).Error)
	require.Equal(t, int64(0), taskGroupCount, "disabled Log Search must not insert task groups")
}

func TestRoutesPassMiddlewareWhenLogSearchEnabled(t *testing.T) {
	cfg := config.Default()
	require.True(t, cfg.EnableLogSearch, "Log Search must be enabled by default")
	db := newTestDB(t)
	engine, auth, _ := newTestRouter(t, cfg, db)

	session := utils.SessionUser{AuthFrom: utils.AuthTypeSQL, HasTiDBAuth: true, IsWriteable: true}
	token := authtest.Token(t, auth, session)

	// Authenticated list request passes the middleware and reaches the handler.
	req := httptest.NewRequest(http.MethodGet, "/dashboard/api/logs/taskgroups", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, req)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	// The unauthenticated download endpoint passes the middleware too; the
	// missing token yields a handler-side 400, not a middleware 403.
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/dashboard/api/logs/download", nil))
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())

	var errResp struct {
		Code string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &errResp))
	require.NotEqual(t, "api.log_search_disabled", errResp.Code)
}

func TestNewServiceDisabledKeepsNoLogStoreDirectory(t *testing.T) {
	dataDir := t.TempDir()
	cfg := config.Default()
	cfg.EnableLogSearch = false
	cfg.DataDir = dataDir
	cfg.TempDir = ""
	db := newTestDB(t)

	expectedDir, err := filepath.Abs(filepath.Join(dataDir, "logs"))
	require.NoError(t, err)

	service := NewService(nopLifecycle{}, cfg, db)
	require.Equal(t, expectedDir, service.logStoreDirectory, "disabled Log Search must still resolve the default log store directory for cleanup")

	_, err = os.Stat(expectedDir)
	require.ErrorIs(t, err, fs.ErrNotExist, "disabled Log Search must not create the default log directory")
}

func TestNewServiceDisabledCleansUpExistingTaskGroups(t *testing.T) {
	dataDir := t.TempDir()
	logRoot := filepath.Join(dataDir, "logs")
	taskDir := filepath.Join(logRoot, "1")
	require.NoError(t, os.MkdirAll(taskDir, 0o700))
	archivePath := filepath.Join(taskDir, "task.zip")
	require.NoError(t, os.WriteFile(archivePath, []byte("stale"), 0o600))

	db := newTestDB(t)
	logStoreDir := taskDir
	taskGroup := &TaskGroupModel{
		SearchRequest: &SearchLogRequest{StartTime: 1, EndTime: 2},
		State:         TaskGroupStateFinished,
		LogStoreDir:   &logStoreDir,
	}
	require.NoError(t, db.Create(taskGroup).Error)
	task := &TaskModel{
		TaskGroupID: taskGroup.ID,
		State:       TaskStateFinished,
	}
	require.NoError(t, db.Create(task).Error)
	preview := &PreviewModel{
		TaskID:      task.ID,
		TaskGroupID: taskGroup.ID,
		Message:     "stale preview",
	}
	require.NoError(t, db.Create(preview).Error)

	cfg := config.Default()
	cfg.EnableLogSearch = false
	cfg.DataDir = dataDir
	cfg.TempDir = ""

	_ = NewService(nopLifecycle{}, cfg, db)

	_, err := os.Stat(taskDir)
	require.ErrorIs(t, err, fs.ErrNotExist, "disabled Log Search startup must remove stale task archive directories")

	for _, m := range []interface{}{&TaskGroupModel{}, &TaskModel{}, &PreviewModel{}} {
		var count int64
		require.NoError(t, db.Model(m).Count(&count).Error)
		require.Equal(t, int64(0), count, "disabled Log Search startup must clear stale database rows for %T", m)
	}
}
