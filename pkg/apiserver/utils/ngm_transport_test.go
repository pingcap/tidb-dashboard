// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
)

func TestNGMTransport(t *testing.T) {
	dir := t.TempDir()
	save := func(name, typ string, value []byte) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: value}), 0o600))
		return path
	}
	clients := x509.NewCertPool()
	issue := func(name string) (string, string) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		cert := &x509.Certificate{Subject: pkix.Name{CommonName: name}, SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
		require.NoError(t, err)
		leaf, err := x509.ParseCertificate(der)
		require.NoError(t, err)
		clients.AddCert(leaf)
		sec, err := x509.MarshalECPrivateKey(key)
		require.NoError(t, err)
		return save(name+".pem", "CERTIFICATE", der), save(name+".key", "EC PRIVATE KEY", sec)
	}
	type received struct {
		peer, conn, path, query string
		headers                 http.Header
	}
	observations := make(chan received, 8)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observations <- received{r.TLS.VerifiedChains[0][0].Subject.CommonName, r.RemoteAddr, r.URL.Path, r.URL.RawQuery, r.Header.Clone()}
		if r.URL.Query().Has("fail") {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(200)
	}))
	p := ngmPolicy{Targets: []string{server.Listener.Addr().String()}}
	p.ReadCert, p.ReadKey = issue("read")
	p.WriteCert, p.WriteKey = issue("write")
	server.TLS = &tls.Config{ClientCAs: clients, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	defer server.Close()
	p.CA = save("server.pem", "CERTIFICATE", server.Certificate().Raw)
	configure := func(n *NgmProxy, p ngmPolicy) error {
		path := filepath.Join(dir, "policy.json")
		data, err := json.Marshal(p)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, data, 0o600))
		return n.configure(path)
	}
	for _, address := range []string{"https://ngm:12020", "ngm", ":12020", "ngm:65536", "ngm:12020/path", "ngm%invalid:12020"} {
		invalid := p
		invalid.Targets = []string{address}
		require.Error(t, configure(&NgmProxy{}, invalid), address)
		invalid = ngmPolicy{Legacy: []string{address}, Until: time.Now().Add(time.Minute)}
		require.Error(t, configure(&NgmProxy{}, invalid), address)
	}
	require.NoError(t, configure(&NgmProxy{}, ngmPolicy{Legacy: []string{"[::1]:12020"}, Until: time.Now().Add(time.Minute)}))
	invalid := p
	invalid.WriteCert, invalid.WriteKey = p.ReadCert, p.ReadKey
	require.Error(t, configure(&NgmProxy{}, invalid))
	invalid = p
	invalid.Legacy, invalid.Until = p.Targets, time.Now().Add(time.Minute)
	require.Error(t, configure(&NgmProxy{}, invalid))
	n := &NgmProxy{timeout: 5 * time.Second}
	require.NoError(t, configure(n, p))
	defer n.closeIdle()
	require.False(t, n.allowed(topology.NgMonitoringTopology{Address: p.Targets[0]}))
	require.True(t, n.allowed(topology.NgMonitoringTopology{Address: p.Targets[0], MTLS: true}))
	n.ngmTargetCache.Store(&ngmTargetCacheEntity{cacheAt: time.Now(), target: ngmTarget{address: p.Targets[0], secure: true}})
	u := &SessionUser{TiDBUsername: "alice", IsWriteable: true}
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(SessionUserKey, u) })
	router.GET("/view", n.Route("/continuous_profiling/download"))
	router.POST("/edit", AuditConfigWrite, n.Route("/config"))
	do := func(method, path, site string, want int) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := httptest.NewRequest(method, path, strings.NewReader("{}")).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", site)
		for _, name := range []string{actorHeader, requestHeader, "Authorization", "Cookie", ngmDashboardAuthHeader, "Idempotency-Key"} {
			r.Header.Set(name, "untrusted")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, want, w.Code)
	}
	do("GET", "/view?ts=42", "same-origin", 200)
	read := <-observations
	require.Equal(t, "read", read.peer)
	require.Equal(t, "/continuous_profiling/download", read.path)
	require.Equal(t, "ts=42", read.query)
	require.Empty(t, read.headers.Get(actorHeader))
	do("POST", "/edit", "cross-site", 403)
	u.IsWriteable = false
	do("POST", "/edit", "same-origin", 403)
	require.Empty(t, observations)
	u.IsWriteable = true
	do("POST", "/edit", "same-origin", 200)
	write := <-observations
	require.Equal(t, "write", write.peer)
	require.NotEqual(t, read.conn, write.conn)
	require.Equal(t, "/config", write.path)
	require.True(t, strings.HasPrefix(write.headers.Get(actorHeader), "sql:"))
	require.NotContains(t, write.headers.Get(actorHeader), "alice")
	require.NotEmpty(t, write.headers.Get(requestHeader))
	require.NotContains(t, fmt.Sprint(write.headers), "untrusted")
	do("GET", "/view", "same-origin", 200)
	require.Equal(t, read.conn, (<-observations).conn)
	do("POST", "/edit?fail", "same-origin", 502)
	require.Len(t, observations, 1)
	require.True(t, n.ngmTargetCache.Load().(*ngmTargetCacheEntity).cacheAt.IsZero())
}

func TestNGMLegacyScope(t *testing.T) {
	n := &NgmProxy{policy: ngmPolicy{Legacy: []string{"old:12020"}, Until: time.Now().Add(time.Minute)}, legacy: &http.Transport{}}
	old := topology.NgMonitoringTopology{Address: "old:12020", DashboardAuthToken: "local"}
	require.True(t, n.allowed(old))
	require.False(t, n.allowed(topology.NgMonitoringTopology{Address: "other:12020"}))
	n.policy.Until = time.Now().Add(-time.Second)
	require.False(t, n.allowed(old))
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

func TestConfigAuditOnAbort(t *testing.T) {
	core, logs := observer.New(zap.InfoLevel)
	restore := log.ReplaceGlobals(zap.New(core), &log.ZapProperties{Level: zap.NewAtomicLevelAt(zap.InfoLevel)})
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
	fields := events[0].ContextMap()
	require.NotEmpty(t, id)
	require.Equal(t, id, fields["request_id"])
	require.Equal(t, true, fields["failed"])
	require.Equal(t, true, fields["interrupted"])
	require.NotContains(t, fmt.Sprint(fields), "test-user")
}
