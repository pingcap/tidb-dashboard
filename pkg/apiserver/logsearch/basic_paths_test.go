// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/internal/authtest"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func TestLogSearchRouteAuthorization(testContext *testing.T) {
	for _, identity := range []struct {
		name string
		kind utils.AuthType
	}{
		{name: "SQL", kind: utils.AuthTypeSQL},
		{name: "sharing code", kind: utils.AuthTypeCode},
		{name: "SSO", kind: utils.AuthTypeSSO},
	} {
		testContext.Run(identity.name, func(testContext *testing.T) {
			fixture := newLogSearchRetryFixture(testContext)
			fixture.releaseValidation()
			auth := authtest.New(testContext)
			router := gin.New()
			router.Use(rest.ErrorHandlerFn())
			RegisterRouter(router.Group("/api"), auth, fixture.service)
			request := func(method, endpoint, token, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, "/api/logs"+endpoint, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				if token != "" {
					req.Header.Set("Authorization", "Bearer "+token)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, req)
				return response
			}
			groupPath := fmt.Sprintf("/taskgroups/%d", fixture.group.ID)
			mutations := []struct {
				method   string
				endpoint string
				body     string
			}{
				{method: http.MethodPut, endpoint: "/taskgroup", body: fmt.Sprintf(`{"targets":[{"kind":"pd","ip":"127.0.0.1","port":%d}],"request":{"start_time":1,"end_time":2}}`, fixture.task.Target.Port)},
				{method: http.MethodPost, endpoint: groupPath + "/retry"},
				{method: http.MethodPost, endpoint: groupPath + "/cancel"},
				{method: http.MethodDelete, endpoint: groupPath},
			}
			reader := authtest.Token(testContext, auth, utils.SessionUser{AuthFrom: identity.kind})
			for _, mutation := range mutations {
				for _, session := range []struct {
					token  string
					status int
				}{
					{status: http.StatusUnauthorized},
					{token: reader, status: http.StatusForbidden},
				} {
					response := request(mutation.method, mutation.endpoint, session.token, mutation.body)
					require.Equal(testContext, session.status, response.Code, response.Body.String())
				}
			}
			var groups []TaskGroupModel
			require.NoError(testContext, fixture.service.db.Find(&groups).Error)
			require.Equal(testContext, []TaskGroupModel{*fixture.group}, groups)
			var tasks []TaskModel
			require.NoError(testContext, fixture.service.db.Find(&tasks).Error)
			require.Equal(testContext, []TaskModel{*fixture.task}, tasks)
			require.DirExists(testContext, *fixture.group.LogStoreDir)
			require.Zero(testContext, fixture.topologyRequests.Load())
			require.Zero(testContext, fixture.diagnostics.searches.Load())
			for _, endpoint := range []string{"/taskgroups", groupPath, groupPath + "/preview"} {
				response := request(http.MethodGet, endpoint, reader, "")
				require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			}

			writer := authtest.Token(testContext, auth, utils.SessionUser{AuthFrom: identity.kind, IsWriteable: true})
			response := request(http.MethodPut, "/taskgroup", writer, "{")
			require.Equal(testContext, http.StatusBadRequest, response.Code, response.Body.String())
			response = request(http.MethodPost, groupPath+"/retry", writer, "")
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			fixture.waitForIdle(testContext)
			require.EqualValues(testContext, 1, fixture.diagnostics.searches.Load())
			response = request(http.MethodGet, fmt.Sprintf("/download/acquire_token?id=%d", fixture.task.ID), reader, "")
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			require.NotEmpty(testContext, response.Body.String())
			response = request(http.MethodPut, "/taskgroup", writer, mutations[0].body)
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			var created TaskGroupResponse
			require.NoError(testContext, json.Unmarshal(response.Body.Bytes(), &created))
			require.Eventually(testContext, func() bool {
				var group TaskGroupModel
				if err := fixture.service.db.First(&group, created.TaskGroup.ID).Error; err != nil {
					return false
				}
				_, running := fixture.service.scheduler.runningTaskGroups.Load(group.ID)
				return group.State == TaskGroupStateFinished && !running
			}, 5*time.Second, 10*time.Millisecond)
			response = request(http.MethodDelete, fmt.Sprintf("/taskgroups/%d", created.TaskGroup.ID), writer, "")
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			require.NoError(testContext, fixture.service.db.Model(fixture.group).Update("state", TaskGroupStateRunning).Error)
			response = request(http.MethodPost, groupPath+"/cancel", writer, "")
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			require.NoError(testContext, fixture.service.db.Model(fixture.group).Update("state", TaskGroupStateFinished).Error)
			response = request(http.MethodDelete, groupPath, writer, "")
			require.Equal(testContext, http.StatusOK, response.Code, response.Body.String())
			var count int64
			require.NoError(testContext, fixture.service.db.Model(&TaskGroupModel{}).Count(&count).Error)
			require.Zero(testContext, count)
			require.NoError(testContext, fixture.service.db.Model(&TaskModel{}).Count(&count).Error)
			require.Zero(testContext, count)
			require.NoDirExists(testContext, *fixture.group.LogStoreDir)
		})
	}
}

func TestLogSearchRetryOnlyRestartsFailedTasksAndPreservesResults(test *testing.T) {
	fixture := newLogSearchRetryFixture(test)
	completedPath := filepath.Join(*fixture.group.LogStoreDir, "completed.zip")
	require.NoError(test, os.WriteFile(completedPath, []byte("existing completed result"), 0o600))
	completedTask := &TaskModel{
		TaskGroupID:  fixture.group.ID,
		State:        TaskStateFinished,
		Target:       fixture.task.Target,
		LogStorePath: &completedPath,
		Size:         25,
	}
	require.NoError(test, fixture.service.db.Create(completedTask).Error)
	require.NoError(test, fixture.service.db.Create(&PreviewModel{TaskID: completedTask.ID, TaskGroupID: fixture.group.ID, Message: "completed preview"}).Error)
	fixture.releaseValidation()
	response := <-fixture.startRetry()
	require.Equal(test, http.StatusOK, response.Code, response.Body.String())
	fixture.waitForIdle(test)
	var group TaskGroupModel
	require.NoError(test, fixture.service.db.First(&group, fixture.group.ID).Error)
	require.Equal(test, TaskGroupStateFinished, group.State)
	var retried TaskModel
	require.NoError(test, fixture.service.db.First(&retried, fixture.task.ID).Error)
	require.Equal(test, TaskStateFinished, retried.State)
	require.Nil(test, retried.Error)
	require.NotNil(test, retried.LogStorePath)
	require.Positive(test, retried.Size)
	require.EqualValues(test, 1, fixture.diagnostics.searches.Load())
	var completed TaskModel
	require.NoError(test, fixture.service.db.First(&completed, completedTask.ID).Error)
	require.Equal(test, *completedTask, completed)
	completedData, err := os.ReadFile(completedPath)
	require.NoError(test, err)
	require.Equal(test, "existing completed result", string(completedData))
	fixture.router.GET("/logs/taskgroups/:id/preview", fixture.service.GetTaskGroupPreview)
	previewResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(previewResponse, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/logs/taskgroups/%d/preview", fixture.group.ID), nil))
	require.Equal(test, http.StatusOK, previewResponse.Code)
	var previews []PreviewModel
	require.NoError(test, json.Unmarshal(previewResponse.Body.Bytes(), &previews))
	require.Len(test, previews, 2)
	require.Contains(test, previewResponse.Body.String(), "completed preview")
	require.Contains(test, previewResponse.Body.String(), "run 1")
	fixture.router.GET("/logs/download/acquire_token", fixture.service.GetDownloadToken)
	fixture.router.GET("/logs/download", fixture.service.DownloadLogs)
	tokenResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(tokenResponse, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/logs/download/acquire_token?id=%d", retried.ID), nil))
	require.Equal(test, http.StatusOK, tokenResponse.Code, tokenResponse.Body.String())
	downloadResponse := httptest.NewRecorder()
	fixture.router.ServeHTTP(downloadResponse, httptest.NewRequest(http.MethodGet, "/logs/download?token="+tokenResponse.Body.String(), nil))
	require.Equal(test, http.StatusOK, downloadResponse.Code, downloadResponse.Body.String())
	archive, err := zip.NewReader(bytes.NewReader(downloadResponse.Body.Bytes()), int64(downloadResponse.Body.Len()))
	require.NoError(test, err)
	require.Len(test, archive.File, 1)
	content, err := archive.File[0].Open()
	require.NoError(test, err)
	defer content.Close()
	logData, err := io.ReadAll(content)
	require.NoError(test, err)
	require.Contains(test, string(logData), "run 1")
}

func TestLogSearchRetryWithoutFailuresDoesNotQueryTopology(test *testing.T) {
	fixture := newLogSearchRetryFixture(test)
	require.NoError(test, fixture.service.db.Model(fixture.task).Updates(map[string]interface{}{"state": TaskStateFinished, "error": nil}).Error)
	response := <-fixture.startRetry()
	require.Equal(test, http.StatusOK, response.Code, response.Body.String())
	require.Zero(test, fixture.topologyRequests.Load())
	var group TaskGroupModel
	require.NoError(test, fixture.service.db.First(&group, fixture.group.ID).Error)
	require.Equal(test, TaskGroupStateFinished, group.State)
	require.Zero(test, fixture.diagnostics.searches.Load())
}

func TestLogSearchRejectsMixedTargetsBeforeCreatingTasks(test *testing.T) {
	service := newLogSearchTopologyService(test, http.StatusOK, `{"members":[{"client_urls":["http://pd.local:2379"]}]}`)
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.PUT("/logs/taskgroup", service.CreateTaskGroup)
	body := `{"targets":[{"kind":"pd","ip":"pd.local","port":2379},{"kind":"pd","ip":"other.local","port":2379}],"request":{"start_time":1,"end_time":2}}`
	request := httptest.NewRequest(http.MethodPut, "/logs/taskgroup", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(test, http.StatusBadRequest, response.Code, response.Body.String())
	var count int64
	require.NoError(test, service.db.Model(&TaskGroupModel{}).Count(&count).Error)
	require.Zero(test, count)
	require.NoError(test, service.db.Model(&TaskModel{}).Count(&count).Error)
	require.Zero(test, count)
}
