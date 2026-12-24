// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package logsearch

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/kvproto/pkg/diagnosticspb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"gorm.io/gorm"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/model"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

type retryDiagnostics struct {
	searches atomic.Int32
	fail     atomic.Bool
}

func (server *retryDiagnostics) SearchLog(_ *diagnosticspb.SearchLogRequest, stream diagnosticspb.Diagnostics_SearchLogServer) error {
	searchNumber := server.searches.Add(1)
	if server.fail.Load() {
		return fmt.Errorf("diagnostics unavailable")
	}
	return stream.Send(&diagnosticspb.SearchLogResponse{Messages: []*diagnosticspb.LogMessage{{Message: fmt.Sprintf("run %d", searchNumber)}}})
}

func (server *retryDiagnostics) ServerInfo(context.Context, *diagnosticspb.ServerInfoRequest) (*diagnosticspb.ServerInfoResponse, error) {
	return &diagnosticspb.ServerInfoResponse{}, nil
}

type logSearchRetryFixture struct {
	service            *Service
	router             *gin.Engine
	group              *TaskGroupModel
	task               *TaskModel
	diagnostics        *retryDiagnostics
	topologyRequests   *atomic.Int32
	retrySnapshotReady <-chan struct{}
	releaseValidation  func()
	requests           sync.WaitGroup
}

func newLogSearchRetryFixture(t *testing.T) *logSearchRetryFixture {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	diagnostics := &retryDiagnostics{}
	grpcServer := grpc.NewServer()
	diagnosticspb.RegisterDiagnosticsServer(grpcServer, diagnostics)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(grpcServer.Stop)
	address := listener.Addr().(*net.TCPAddr)
	retrySnapshotReady := make(chan struct{})
	validationReleased := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(validationReleased) }) }
	var topologyRequests atomic.Int32
	service := newLogSearchTopologyServiceWithHandler(t, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		topologyRequests.Add(1)
		_, _ = fmt.Fprintf(writer, `{"members":[{"client_urls":["http://127.0.0.1:%d"]}]}`, address.Port)
	}))
	group := &TaskGroupModel{State: TaskGroupStateFinished, SearchRequest: &SearchLogRequest{}}
	require.NoError(t, service.db.Create(group).Error)
	groupDirectory := filepath.Join(service.logStoreDirectory, fmt.Sprint(group.ID))
	require.NoError(t, os.MkdirAll(groupDirectory, 0o700))
	group.LogStoreDir = &groupDirectory
	require.NoError(t, service.db.Save(group).Error)
	errorMessage := "previous failure"
	task := &TaskModel{
		TaskGroupID: group.ID,
		State:       TaskStateError,
		Error:       &errorMessage,
		Target:      &model.RequestTargetNode{Kind: model.NodeKindPD, IP: "127.0.0.1", Port: address.Port},
	}
	require.NoError(t, service.db.Create(task).Error)
	var snapshotPaused atomic.Bool
	require.NoError(t, service.db.Callback().Query().After("gorm:query").Register("test:pause_retry_snapshot", func(transaction *gorm.DB) {
		tasks, snapshotQuery := transaction.Statement.Dest.(*[]*TaskModel)
		if transaction.Error != nil || !snapshotQuery || len(*tasks) == 0 || !snapshotPaused.CompareAndSwap(false, true) {
			return
		}
		close(retrySnapshotReady)
		select {
		case <-validationReleased:
		case <-transaction.Statement.Context.Done():
		}
	}))
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.POST("/logs/taskgroups/:id/retry", service.RetryTask)
	router.DELETE("/logs/taskgroups/:id", service.DeleteTaskGroup)
	fixture := &logSearchRetryFixture{
		service:            service,
		router:             router,
		group:              group,
		task:               task,
		diagnostics:        diagnostics,
		topologyRequests:   &topologyRequests,
		retrySnapshotReady: retrySnapshotReady,
		releaseValidation:  release,
	}
	t.Cleanup(func() {
		release()
		fixture.requests.Wait()
		fixture.waitForIdle(t)
	})
	return fixture
}

func (fixture *logSearchRetryFixture) startRetry() <-chan *httptest.ResponseRecorder {
	responses := make(chan *httptest.ResponseRecorder, 1)
	fixture.requests.Add(1)
	go func() {
		defer fixture.requests.Done()
		response := httptest.NewRecorder()
		fixture.router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, fmt.Sprintf("/logs/taskgroups/%d/retry", fixture.group.ID), nil))
		responses <- response
	}()
	return responses
}

func (fixture *logSearchRetryFixture) waitForRetrySnapshot(t *testing.T) {
	select {
	case <-fixture.retrySnapshotReady:
	case <-time.After(time.Second):
		t.Fatal("retry never captured the failed-task snapshot")
	}
	require.Zero(t, fixture.topologyRequests.Load())
}

func (fixture *logSearchRetryFixture) waitForIdle(t *testing.T) {
	require.Eventually(t, func() bool {
		_, running := fixture.service.scheduler.runningTaskGroups.Load(fixture.group.ID)
		return !running
	}, 5*time.Second, 10*time.Millisecond)
}

func TestLogSearchRetryDoesNotResurrectDeletedTasks(t *testing.T) {
	fixture := newLogSearchRetryFixture(t)
	completedTask := &TaskModel{TaskGroupID: fixture.group.ID, State: TaskStateFinished, Target: fixture.task.Target}
	require.NoError(t, fixture.service.db.Create(completedTask).Error)
	responses := fixture.startRetry()
	fixture.waitForRetrySnapshot(t)
	deletion := httptest.NewRecorder()
	fixture.router.ServeHTTP(deletion, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/logs/taskgroups/%d", fixture.group.ID), nil))
	require.Equal(t, http.StatusOK, deletion.Code)
	fixture.releaseValidation()
	response := <-responses
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	var count int64
	require.NoError(t, fixture.service.db.Model(&TaskGroupModel{}).Count(&count).Error)
	require.Zero(t, count)
	require.NoError(t, fixture.service.db.Model(&TaskModel{}).Count(&count).Error)
	require.Zero(t, count)
	require.NoDirExists(t, *fixture.group.LogStoreDir)
	require.Zero(t, fixture.diagnostics.searches.Load())
}

func TestLogSearchRejectsOverlappingRetries(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail=%t", fail), func(t *testing.T) {
			fixture := newLogSearchRetryFixture(t)
			fixture.diagnostics.fail.Store(fail)
			first := fixture.startRetry()
			fixture.waitForRetrySnapshot(t)
			select {
			case response := <-fixture.startRetry():
				require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
				require.Zero(t, fixture.topologyRequests.Load())
			case <-time.After(time.Second):
				t.Fatal("overlapping retry waited for the first request")
			}
			fixture.releaseValidation()
			require.Equal(t, http.StatusOK, (<-first).Code)
			fixture.waitForIdle(t)
			require.EqualValues(t, 1, fixture.diagnostics.searches.Load())

			// A later explicit retry may run only if the first attempt failed.
			fixture.diagnostics.fail.Store(false)
			require.Equal(t, http.StatusOK, (<-fixture.startRetry()).Code)
			fixture.waitForIdle(t)
			wantSearches := 1
			if fail {
				wantSearches++
			}
			require.EqualValues(t, wantSearches, fixture.diagnostics.searches.Load())
			var task TaskModel
			require.NoError(t, fixture.service.db.First(&task, fixture.task.ID).Error)
			require.Equal(t, TaskStateFinished, task.State)
			var group TaskGroupModel
			require.NoError(t, fixture.service.db.First(&group, fixture.group.ID).Error)
			require.Equal(t, TaskGroupStateFinished, group.State)
		})
	}
}

func TestLogSearchRetryWhileSchedulerFinishes(t *testing.T) {
	fixture := newLogSearchRetryFixture(t)
	fixture.diagnostics.fail.Store(true)
	fixture.releaseValidation()

	// Hold SyncRun after the final commit, before the scheduler removes the group.
	finished := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	require.NoError(t, fixture.service.db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register("test:pause_finished_group", func(tx *gorm.DB) {
		group, ok := tx.Statement.Dest.(*TaskGroupModel)
		if ok && group.State == TaskGroupStateFinished {
			close(finished)
			<-release
		}
	}))
	require.Equal(t, http.StatusOK, (<-fixture.startRetry()).Code)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("task group did not finish")
	}

	response := <-fixture.startRetry()
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.Contains(t, response.Body.String(), "still finishing")
	var group TaskGroupModel
	require.NoError(t, fixture.service.db.First(&group, fixture.group.ID).Error)
	require.Equal(t, TaskGroupStateFinished, group.State)
	var task TaskModel
	require.NoError(t, fixture.service.db.First(&task, fixture.task.ID).Error)
	require.Equal(t, TaskStateError, task.State)
	require.NotNil(t, task.Error)
	require.Contains(t, *task.Error, "diagnostics unavailable")
	require.EqualValues(t, 1, fixture.diagnostics.searches.Load())
}

func TestLogSearchRetryRollsBackWhenTaskChanges(t *testing.T) {
	for _, change := range []string{"finished", "deleted"} {
		t.Run(change, func(t *testing.T) {
			fixture := newLogSearchRetryFixture(t)
			secondTask := &TaskModel{TaskGroupID: fixture.group.ID, State: TaskStateError, Error: fixture.task.Error, Target: fixture.task.Target}
			require.NoError(t, fixture.service.db.Create(secondTask).Error)
			responses := fixture.startRetry()
			fixture.waitForRetrySnapshot(t)
			if change == "finished" {
				require.NoError(t, fixture.service.db.Model(secondTask).Update("state", TaskStateFinished).Error)
			} else {
				require.NoError(t, fixture.service.db.Delete(secondTask).Error)
			}
			fixture.releaseValidation()
			response := <-responses
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			require.NoError(t, fixture.service.db.First(fixture.group, fixture.group.ID).Error)
			require.Equal(t, TaskGroupStateFinished, fixture.group.State)
			require.NoError(t, fixture.service.db.First(fixture.task, fixture.task.ID).Error)
			require.Equal(t, TaskStateError, fixture.task.State)
			require.Equal(t, "previous failure", *fixture.task.Error)
			require.Zero(t, fixture.diagnostics.searches.Load())
		})
	}
}

func TestLogSearchRetryRollsBackOnWriteFailure(t *testing.T) {
	for _, table := range []string{"log_search_task_groups", "log_search_tasks"} {
		t.Run(table, func(t *testing.T) {
			fixture := newLogSearchRetryFixture(t)
			secondTask := &TaskModel{TaskGroupID: fixture.group.ID, State: TaskStateError, Error: fixture.task.Error, Target: fixture.task.Target}
			require.NoError(t, fixture.service.db.Create(secondTask).Error)
			failedID := fixture.group.ID
			if table == "log_search_tasks" {
				failedID = secondTask.ID
			}
			require.NoError(t, fixture.service.db.Exec(fmt.Sprintf("CREATE TRIGGER fail_retry BEFORE UPDATE ON %s WHEN NEW.id = %d BEGIN SELECT RAISE(ABORT, 'retry write failed'); END", table, failedID)).Error)
			fixture.releaseValidation()
			response := <-fixture.startRetry()
			require.Equal(t, http.StatusInternalServerError, response.Code, response.Body.String())
			require.NoError(t, fixture.service.db.First(fixture.group, fixture.group.ID).Error)
			require.Equal(t, TaskGroupStateFinished, fixture.group.State)
			for _, task := range []*TaskModel{fixture.task, secondTask} {
				require.NoError(t, fixture.service.db.First(task, task.ID).Error)
				require.Equal(t, TaskStateError, task.State)
				require.Equal(t, "previous failure", *task.Error)
			}
			require.Zero(t, fixture.diagnostics.searches.Load())

			// Rollback must release both the retry guard and the scheduler slot.
			require.NoError(t, fixture.service.db.Exec("DROP TRIGGER fail_retry").Error)
			require.Equal(t, http.StatusOK, (<-fixture.startRetry()).Code)
			fixture.waitForIdle(t)
			require.EqualValues(t, 2, fixture.diagnostics.searches.Load())
		})
	}
}

func TestLogSearchDeleteRechecksTaskGroupState(t *testing.T) {
	fixture := newLogSearchRetryFixture(t)
	require.NoError(t, fixture.service.db.Callback().Query().After("gorm:query").Register("test:change_group_state", func(transaction *gorm.DB) {
		if transaction.Statement.Table == "log_search_task_groups" && strings.Contains(transaction.Statement.SQL.String(), "state !=") {
			require.NoError(t, fixture.service.db.Model(fixture.group).Update("state", TaskGroupStateRunning).Error)
		}
	}))
	response := httptest.NewRecorder()
	fixture.router.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/logs/taskgroups/%d", fixture.group.ID), nil))
	require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
	require.NoError(t, fixture.service.db.First(fixture.group, fixture.group.ID).Error)
	require.Equal(t, TaskGroupStateRunning, fixture.group.State)
	require.NoError(t, fixture.service.db.First(fixture.task, fixture.task.ID).Error)
	require.DirExists(t, *fixture.group.LogStoreDir)
}
