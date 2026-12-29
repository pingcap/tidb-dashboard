// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

type grantClient struct {
	clientv3.KV
	clientv3.Lease
	err        error
	key, actor string
}

func (g *grantClient) Grant(_ context.Context, ttl int64) (*clientv3.LeaseGrantResponse, error) {
	if ttl != 30 {
		return nil, errors.New("unexpected lease duration")
	}
	return &clientv3.LeaseGrantResponse{ID: 42}, g.err
}

func (g *grantClient) Put(_ context.Context, k, v string, opts ...clientv3.OpOption) (*clientv3.PutResponse, error) {
	g.key, g.actor = k, v
	return &clientv3.PutResponse{}, nil
}

func TestWriteGrant(t *testing.T) {
	g := &grantClient{}
	n := &NgmProxy{etcdClient: &clientv3.Client{KV: g, Lease: g}}
	require.NoError(t, n.grantConfigWrite(context.Background(), "test-dashboard-token", "test-request", "sql:verified", []byte("{}")))
	require.Equal(t, "/ng-monitoring/config-writes/20e3ce8998a18ab0a523d563529e874cb031207e6f09fe679b963cd1560b4648", g.key)
	require.Equal(t, "sql:verified", g.actor)
}

func TestLegacyConfigWrite(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/config", r.URL.Path)
		assert.Equal(t, "old", r.Header.Get(ngmDashboardAuthHeader))
		for _, name := range []string{actorHeader, requestHeader, "Authorization", "Cookie"} {
			assert.Empty(t, r.Header.Get(name))
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	user := &SessionUser{TiDBUsername: "operator", IsWriteable: true}
	n := &NgmProxy{timeout: time.Second}
	target := ngmTarget{address: upstream.URL, dashboardAuthToken: "old"}
	engine := gin.New()
	engine.Use(func(c *gin.Context) { c.Set(SessionUserKey, user) })
	engine.POST("/config", AuditConfigWrite, n.Route("/config"))
	send := func(want int, site, contentType string) {
		n.ngmTargetCache.Store(&ngmTargetCacheEntity{cacheAt: time.Now(), target: target})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/config", strings.NewReader("{}"))
		r.Header.Set("Content-Type", contentType)
		r.Header.Set("Sec-Fetch-Site", site)
		for _, name := range []string{actorHeader, requestHeader, "Cookie", "Authorization", ngmDashboardAuthHeader} {
			r.Header.Set(name, "untrusted")
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		require.Equal(t, want, w.Code)
	}
	send(200, "same-origin", "application/json")
	send(403, "cross-site", "application/json")
	send(415, "", "text/plain")
	user.IsWriteable = false
	send(403, "", "application/json")
	user.IsWriteable = true
	g := &grantClient{err: errors.New("unavailable")}
	n.etcdClient = &clientv3.Client{KV: g, Lease: g}
	target.configWrite = "grant-v1"
	send(503, "", "application/json")
	require.Empty(t, g.key)
	target.configWrite = "unknown"
	send(502, "", "application/json")
}

func TestNGMActor(t *testing.T) {
	u := &SessionUser{AuthFrom: AuthTypeSSO, TiDBUsername: "proxy-user", AuditSubject: "principal", SSOConfigRevision: "revision"}
	first, ok := auditActor(u)
	require.True(t, ok)
	require.True(t, strings.HasPrefix(first, "sso:"))
	require.NotContains(t, first, u.AuditSubject)
	u.AuthFrom = AuthTypeCode
	u.SharedAuditID = "session-1"
	shared, ok := auditActor(u)
	require.True(t, ok)
	require.Equal(t, "shared-"+first+":session-1", shared)
	u.SharedAuditID = ""
	legacy, ok := auditActor(u)
	require.True(t, ok)
	require.Equal(t, "legacy-shared-"+first, legacy)
	u.AuditSubject = ""
	_, ok = auditActor(u)
	require.False(t, ok)
}

type upgradedNGM struct {
	clientv3.KV
	address string
}

func (n upgradedNGM) Get(context.Context, string, ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	prefix := "/topology/ng-monitoring/" + n.address
	return &clientv3.GetResponse{Kvs: []*mvccpb.KeyValue{
		{Key: []byte(prefix + "/info"), Value: []byte(`{"dashboard_auth":{"scheme":"token-v1","token":"new","config_write":"grant-v1"}}`)},
		{Key: []byte(prefix + "/ttl"), Value: []byte("1")},
	}}, nil
}

func TestReadAcrossLegacyNGMUpgrade(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/config", r.URL.Path)
		if calls.Add(1) == 1 {
			assert.Empty(t, r.Header.Get(ngmDashboardAuthHeader))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		assert.Equal(t, "new", r.Header.Get(ngmDashboardAuthHeader))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	n := &NgmProxy{lifecycleCtx: context.Background(), etcdClient: &clientv3.Client{
		KV: upgradedNGM{address: strings.TrimPrefix(server.URL, "http://")},
	}}
	// The legacy target in the five-second cache has no dashboard_auth.
	n.ngmTargetCache.Store(&ngmTargetCacheEntity{cacheAt: time.Now(), target: ngmTarget{address: server.URL}})
	router := gin.New()
	router.GET("/config", n.Route("/config"))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/config", nil))
	require.Equal(t, http.StatusNoContent, w.Code)
	require.EqualValues(t, 2, calls.Load())
}

func TestConfigAuditOnAbort(t *testing.T) {
	for _, level := range []zapcore.Level{zap.InfoLevel, zap.WarnLevel, zap.ErrorLevel} {
		t.Run(level.String(), func(t *testing.T) { testConfigAuditOnAbort(t, level) })
	}
}

func testConfigAuditOnAbort(t *testing.T, level zapcore.Level) {
	core, logs := observer.New(level)
	restore := log.ReplaceGlobals(zap.New(core), &log.ZapProperties{Level: zap.NewAtomicLevelAt(level)})
	defer restore()
	router := gin.New()
	var id string
	router.POST("/config", AuditConfigWrite, func(c *gin.Context) {
		id = c.GetString(requestHeader)
		c.Set("ngm.forwarded", true)
		c.Set(SessionUserKey, &SessionUser{TiDBUsername: "test-user"})
		c.Writer.WriteHeaderNow()
		panic(http.ErrAbortHandler)
	})
	require.PanicsWithValue(t, http.ErrAbortHandler, func() { router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/config", nil)) })
	events := logs.FilterMessage("NGM configuration request").All()
	require.Len(t, events, 1)
	require.Equal(t, level, log.GetLevel())
	fields := events[0].ContextMap()
	require.NotEmpty(t, id)
	require.Equal(t, id, fields["request_id"])
	require.Equal(t, true, fields["failed"])
	require.Equal(t, true, fields["interrupted"])
	require.NotContains(t, fmt.Sprint(fields), "test-user")
}
