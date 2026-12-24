// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxtest"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/dbstore"
	"github.com/pingcap/tidb-dashboard/pkg/httpc"
	"github.com/pingcap/tidb-dashboard/pkg/pd"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func newLogSearchTopologyService(t *testing.T, status int, members string) *Service {
	return newLogSearchTopologyServiceWithHandler(t, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/pd/api/v1/members" {
			t.Errorf("unexpected topology request: %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.WriteHeader(status)
		_, _ = writer.Write([]byte(members))
	}))
}

func newLogSearchTopologyServiceWithHandler(t *testing.T, handler http.Handler) *Service {
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	lifecycle := fxtest.NewLifecycle(t)
	cfg := &config.Config{PDEndPoint: server.URL}
	gormDB, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.sqlite.db")))
	require.NoError(t, err)
	sqlDB, err := gormDB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	service := &Service{
		lifecycleCtx:      context.Background(),
		config:            cfg,
		logStoreDirectory: t.TempDir(),
		db:                &dbstore.DB{DB: gormDB},
		pdClient:          pd.NewPDClient(lifecycle, httpc.NewHTTPClient(lifecycle, cfg), cfg),
	}
	service.scheduler = NewScheduler(service)
	require.NoError(t, autoMigrate(service.db))
	return service
}

func TestLogSearchRejectsUnvalidatedTargetsBeforeCreatingTasks(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		host   string
		port   int
		status int
	}{
		{name: "unknown host", host: "other.local", port: 2379, status: http.StatusOK},
		{name: "wrong port", host: "pd.local", port: 2380, status: http.StatusOK},
		{name: "invalid host", host: "bad/host", port: 2379, status: http.StatusOK},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			service := newLogSearchTopologyService(t, testCase.status, `{"members":[{"client_urls":["http://pd.local:2379"]}]}`)
			router := gin.New()
			router.Use(rest.ErrorHandlerFn())
			router.PUT("/logs/taskgroup", service.CreateTaskGroup)
			body := fmt.Sprintf(`{"targets":[{"kind":"pd","ip":%q,"port":%d}],"request":{"start_time":1,"end_time":2}}`, testCase.host, testCase.port)
			request := httptest.NewRequest(http.MethodPut, "/logs/taskgroup", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			require.Equal(t, http.StatusBadRequest, response.Code)
			var count int64
			require.NoError(t, service.db.Model(&TaskGroupModel{}).Count(&count).Error)
			require.Zero(t, count)
			require.NoError(t, service.db.Model(&TaskModel{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func TestLogSearchRetryRevalidatesPersistedTargets(t *testing.T) {
	service := newLogSearchTopologyService(t, http.StatusOK, `{"members":[]}`)
	group := &TaskGroupModel{State: TaskGroupStateFinished}
	require.NoError(t, service.db.Create(group).Error)
	task := &TaskModel{
		TaskGroupID: group.ID,
		State:       TaskStateError,
		Target:      &model.RequestTargetNode{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379},
	}
	require.NoError(t, service.db.Create(task).Error)
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.POST("/logs/taskgroups/:id/retry", service.RetryTask)
	request := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/logs/taskgroups/%d/retry", group.ID), nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.NoError(t, service.db.First(group, group.ID).Error)
	require.Equal(t, TaskGroupStateFinished, group.State)
	require.NoError(t, service.db.First(task, task.ID).Error)
	require.Equal(t, TaskStateError, task.State)
}

func TestLogSearchAcceptsRegisteredDiagnosticEndpoint(t *testing.T) {
	service := newLogSearchTopologyService(t, http.StatusOK, `{"members":[{"client_urls":["http://pd.local:2379"]}]}`)
	require.NoError(t, service.validateTargets(context.Background(), []model.RequestTargetNode{{Kind: model.NodeKindPD, IP: "pd.local", Port: 2379}}))
}

func TestLogSearchAllowsTargetsWhenTopologyUnavailable(t *testing.T) {
	service := newLogSearchTopologyService(t, http.StatusServiceUnavailable, "unavailable")
	targets := []model.RequestTargetNode{{Kind: model.NodeKindPD, IP: "other.local", Port: 2379}}
	require.NoError(t, service.validateTargets(context.Background(), targets))
	targets[0].IP = "bad/host"
	require.Error(t, service.validateTargets(context.Background(), targets))
}
