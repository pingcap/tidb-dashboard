// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/pkg/config"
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
		name       string
		status     int
		body       string
		wantStatus int
	}{
		{name: "known target", status: http.StatusOK, body: `{"members":[{"client_urls":["http://pd.local:2379"]}]}`, wantStatus: http.StatusOK},
		{name: "lookup failure", status: http.StatusServiceUnavailable, body: "unavailable", wantStatus: http.StatusOK},
		{name: "empty topology", status: http.StatusOK, body: `{"members":[]}`, wantStatus: http.StatusBadRequest},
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
			require.Equal(t, testCase.wantStatus, response.Code)
			if testCase.wantStatus == http.StatusOK {
				require.Contains(t, response.Body.String(), `"id":42`)
			} else {
				require.Empty(t, service.sessionCh)
			}
		})
	}
}

func TestManualProfilingBeforeFirstConfig(t *testing.T) {
	service := newProfilingTopologyService(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(`{"members":[{"client_urls":["http://pd.local:2379"]}]}`))
	})
	service.params.ConfigManager = &config.DynamicConfigManager{}
	service.sessionCh = make(chan *StartRequestSession, 1)
	ctx, cancel := context.WithCancel(context.Background())
	service.lifecycleCtx = ctx
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		service.serviceLoop(ctx)
	}()
	defer func() {
		cancel()
		<-loopDone
	}()

	// The loop must stay alive after rejecting a request without configuration.
	for range 2 {
		finished, response := serveManualProfilingRequest(service, ctx)
		select {
		case <-finished:
			require.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
			require.Contains(t, response.Body.String(), "configuration is not ready")
		case <-time.After(Timeout):
			t.Fatal("request was not notified while awaiting the first configuration")
		}
	}
}

func TestManualProfilingRejectsAdmissionAfterServiceStops(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			lookupStarted := make(chan struct{})
			releaseLookup := make(chan struct{}, 1)
			service := newProfilingTopologyService(t, func(writer http.ResponseWriter, request *http.Request) {
				close(lookupStarted)
				select {
				case <-releaseLookup:
					writer.WriteHeader(status)
					_, _ = writer.Write([]byte(`{"members":[{"client_urls":["http://pd.local:2379"]}]}`))
				case <-request.Context().Done():
				}
			})
			t.Cleanup(func() { close(releaseLookup) })
			serviceCtx, stopService := context.WithCancel(context.Background())
			t.Cleanup(stopService)
			service.lifecycleCtx = serviceCtx
			service.sessionCh = make(chan *StartRequestSession, 1)
			service.params.ConfigManager = &config.DynamicConfigManager{}
			service.lastTaskGroup = &TaskGroup{TaskGroupModel: &TaskGroupModel{ID: 7}}
			previousGroup := service.lastTaskGroup
			loopFinished := make(chan struct{})
			go func() {
				defer close(loopFinished)
				service.serviceLoop(serviceCtx)
			}()
			finished, response := serveManualProfilingRequest(service, context.Background())
			select {
			case <-lookupStarted:
			case <-time.After(time.Second):
				t.Fatal("topology lookup did not start")
			}
			stopService()
			select {
			case <-loopFinished:
			case <-time.After(time.Second):
				t.Fatal("profiling service loop did not stop")
			}
			releaseLookup <- struct{}{}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("request did not reject admission after topology lookup")
			}
			require.Equal(t, http.StatusServiceUnavailable, response.Code)
			require.Contains(t, response.Body.String(), "profiling service is stopping")
			require.Empty(t, service.sessionCh)
			require.Same(t, previousGroup, service.lastTaskGroup)
		})
	}
}

func TestEnqueueManualRequestHonorsServiceStop(t *testing.T) {
	for _, alreadyStopped := range []bool{false, true} {
		name := "blocked on full queue"
		if alreadyStopped {
			name = "already stopped"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				service := &Service{lifecycleCtx: ctx, sessionCh: make(chan *StartRequestSession, 1)}
				previousRequest := &StartRequestSession{}
				if alreadyStopped {
					cancel()
				} else {
					service.sessionCh <- previousRequest
				}
				finished := make(chan error, 1)
				go func() { finished <- service.enqueueManualRequest(&StartRequestSession{}) }()
				synctest.Wait()
				if !alreadyStopped {
					require.Len(t, finished, 0)
					cancel()
				}
				require.ErrorIs(t, <-finished, context.Canceled)
				if alreadyStopped {
					require.Empty(t, service.sessionCh)
				} else {
					require.Same(t, previousRequest, <-service.sessionCh)
				}
			})
		})
	}
}

func TestProfilingServiceLoopLeavesRequestQueueOpen(t *testing.T) {
	for _, queuedRequest := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		service := &Service{
			params:    ServiceParams{ConfigManager: &config.DynamicConfigManager{}},
			sessionCh: make(chan *StartRequestSession, 1),
		}
		if queuedRequest {
			service.sessionCh <- &StartRequestSession{ch: make(chan struct{})}
		}
		service.serviceLoop(ctx)
		select {
		case _, open := <-service.sessionCh:
			require.True(t, open, "the service must not close a queue with concurrent request senders")
		default:
		}
	}
}

type cancelOnSessionCheckContext struct {
	context.Context
	cancel context.CancelFunc
}

func (ctx cancelOnSessionCheckContext) Err() error {
	ctx.cancel()
	return ctx.Context.Err()
}

func TestProfilingServiceLoopCompletesReceivedRequestOnServiceStop(test *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := &StartRequestSession{ch: make(chan struct{})}
	pendingSession := &StartRequestSession{ch: make(chan struct{})}
	service := &Service{
		params:    ServiceParams{ConfigManager: &config.DynamicConfigManager{}},
		sessionCh: make(chan *StartRequestSession, 2),
	}
	service.sessionCh <- session
	service.sessionCh <- pendingSession
	service.serviceLoop(cancelOnSessionCheckContext{Context: ctx, cancel: cancel})
	require.Len(test, service.sessionCh, 1)
	require.Same(test, pendingSession, <-service.sessionCh)
	select {
	case <-pendingSession.ch:
		test.Fatal("unreceived request was completed during service shutdown")
	default:
	}
	require.NoError(test, pendingSession.err)
	select {
	case _, open := <-session.ch:
		require.False(test, open)
	default:
		test.Fatal("received request was not notified when the service stopped")
	}
	require.ErrorContains(test, session.err, "profiling service is stopping")
	require.ErrorContains(test, session.err, context.Canceled.Error())
	require.Nil(test, session.taskGroup)
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.GET("/result", func(request *gin.Context) { rest.Error(request, session.err) })
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/result", nil))
	require.Equal(test, http.StatusServiceUnavailable, response.Code)
	require.Contains(test, response.Body.String(), "api.profiling.ignored_request")
}

func serveManualProfilingRequest(service *Service, ctx context.Context) (<-chan struct{}, *httptest.ResponseRecorder) {
	router := gin.New()
	router.Use(rest.ErrorHandlerFn())
	router.POST("/profiling/group/start", service.handleStartGroup)
	request := httptest.NewRequest(http.MethodPost, "/profiling/group/start", strings.NewReader(`{"targets":[{"kind":"pd","ip":"pd.local","port":2379}],"requsted_profiling_types":["cpu"]}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		router.ServeHTTP(response, request)
	}()
	return finished, response
}
