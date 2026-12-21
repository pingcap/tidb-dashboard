// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/util/rest"
)

func TestManualProfilingRejectsUnknownTargetBeforeEnqueue(t *testing.T) {
	service := newProfilingTopologyService(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(`{"members":[]}`))
	})
	service.sessionCh = make(chan *StartRequestSession, 1)
	service.lastTaskGroup = &TaskGroup{TaskGroupModel: &TaskGroupModel{ID: 7}}
	previousGroup := service.lastTaskGroup
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.POST("/profiling/group/start", service.handleStartGroup)
	request := httptest.NewRequest(http.MethodPost, "/profiling/group/start", strings.NewReader(`{"targets":[{"kind":"pd","ip":"other.local","port":2379}],"requsted_profiling_types":["cpu"]}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusBadRequest, response.Code)
	require.Contains(t, response.Body.String(), "refresh the instance list")
	require.Empty(t, service.sessionCh)
	require.Same(t, previousGroup, service.lastTaskGroup)
}

func TestManualProfilingEnqueuesAfterTopologyLookup(t *testing.T) {
	testCases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "known target", status: http.StatusOK, body: `{"members":[{"client_urls":["http://pd.local:2379"]}]}`},
		{name: "lookup failure", status: http.StatusServiceUnavailable, body: "unavailable"},
	}
	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			service := newProfilingTopologyService(t, func(writer http.ResponseWriter, _ *http.Request) {
				writer.WriteHeader(testCase.status)
				_, _ = writer.Write([]byte(testCase.body))
			})
			service.sessionCh = make(chan *StartRequestSession, 1)
			workerCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				select {
				case session := <-service.sessionCh:
					session.taskGroup = &TaskGroup{TaskGroupModel: &TaskGroupModel{ID: 42}}
					close(session.ch)
				case <-workerCtx.Done():
				}
			}()
			router := gin.New()
			router.Use(rest.ErrorHandlerFn())
			router.POST("/profiling/group/start", service.handleStartGroup)
			request := httptest.NewRequest(http.MethodPost, "/profiling/group/start", strings.NewReader(`{"targets":[{"kind":"pd","ip":"pd.local","port":2379}],"requsted_profiling_types":["cpu"]}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			cancel()
			<-finished
			require.Equal(t, http.StatusOK, response.Code)
			require.Contains(t, response.Body.String(), `"id":42`)
		})
	}
}
