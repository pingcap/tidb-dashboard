// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/joomcode/errorx"
	"github.com/pingcap/log"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"golang.org/x/sync/singleflight"

	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/utils/topology"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

var (
	NgmErrNS       = errorx.NewNamespace("ngm")
	ErrNgmNotStart = NgmErrNS.NewType("ngm_not_started")
)

type NgmState string

const (
	NgmStateNotSupported NgmState = "not_supported"
	NgmStateNotStarted   NgmState = "not_started"
	NgmStateStarted      NgmState = "started"
)

const (
	ngmCacheTTL            = time.Second * 5
	ngmDashboardAuthHeader = "X-Ng-Monitoring-Dashboard-Token"
)

type ngmTarget struct {
	address            string
	dashboardAuthToken string
	configWrite        string
}

type ngmTargetCacheEntity struct {
	target  ngmTarget
	err     error
	cacheAt time.Time
}

type NgmProxy struct {
	lifecycleCtx   context.Context
	etcdClient     *clientv3.Client
	ngmReqGroup    singleflight.Group
	ngmTargetCache atomic.Value
	timeout        time.Duration
}

func NewNgmProxy(lc fx.Lifecycle, etcdClient *clientv3.Client, config *config.Config) (*NgmProxy, error) {
	s := &NgmProxy{
		etcdClient: etcdClient,
		timeout:    time.Duration(config.NgmTimeout) * time.Second,
	}
	lc.Append(fx.Hook{
		OnStart: func(ctx context.Context) error {
			s.lifecycleCtx = ctx
			return nil
		},
	})

	return s, nil
}

const (
	actorHeader   = "X-Ngm-Actor"
	requestHeader = "X-Ngm-Request-Id"
)

// Keep privileged events at INFO even when the application filters ordinary
// INFO logs. Reuse the configured sink without changing the global log level.
func logAdminAudit(message string, fields ...zap.Field) {
	logger := log.L()
	entry := logger.Check(zap.InfoLevel, message)
	if entry == nil {
		entry = entry.AddCore(zapcore.Entry{Time: time.Now(), Level: zap.InfoLevel, Message: message}, logger.Core())
		entry.ErrorOutput = zapcore.AddSync(os.Stderr)
	}
	entry.Write(fields...)
}

// AuditConfigWrite runs before authentication so rejected attempts are included.
func AuditConfigWrite(c *gin.Context) {
	id := uuid.NewString()
	c.Set(requestHeader, id)
	completed := false
	defer func() {
		// The reverse proxy can abort a partially written response. Retain its
		// actual wire status, but never report an interrupted write as success.
		user := GetSession(c)
		actor, _ := auditActor(user)
		var account string
		if user != nil && user.TiDBUsername != "" {
			account = fmt.Sprintf("%x", sha256.Sum256([]byte(user.TiDBUsername)))
		}
		status := rest.ResponseStatus(c)
		if !completed && !c.Writer.Written() {
			status = http.StatusInternalServerError
		}
		logAdminAudit("NGM configuration request", zap.String("request_id", id), zap.String("actor", actor),
			zap.String("sql_account", account), zap.Bool("forwarded", c.GetBool("ngm.forwarded")), zap.Int("status", status),
			zap.Bool("interrupted", !completed), zap.Bool("failed", !completed || len(c.Errors) > 0 || status >= 400))
	}()
	c.Next()
	completed = true
}

func auditActor(u *SessionUser) (string, bool) {
	if u == nil {
		return "", false
	}
	kind, subject := "sql", u.TiDBUsername
	if u.AuthFrom == AuthTypeSSO || u.SSOConfigRevision != "" {
		kind, subject = "sso", u.AuditSubject
		if subject == "" {
			kind, subject = "sso-legacy", u.DisplayName
		}
	}
	if subject == "" {
		return "", false
	}
	if kind != "sql" {
		subject = u.SSOConfigRevision + "\x00" + subject
	}
	actor := fmt.Sprintf("%s:%x", kind, sha256.Sum256([]byte(subject)))
	if u.AuthFrom == AuthTypeCode {
		// The sharing account is not the person using the shared session.
		if u.SharedAuditID != "" {
			return "shared-" + actor + ":" + u.SharedAuditID, true
		}
		return "legacy-shared-" + actor, true
	}
	return actor, true
}

func (n *NgmProxy) Route(targetPath string) gin.HandlerFunc {
	return func(c *gin.Context) {
		write := c.Request.Method == http.MethodPost
		var actor, id string
		if write {
			u := GetSession(c)
			var ok bool
			actor, ok = auditActor(u)
			id = c.GetString(requestHeader)
			if targetPath != "/config" || !ok || !u.IsWriteable || id == "" || c.GetHeader("Sec-Fetch-Site") == "cross-site" {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			if c.ContentType() != "application/json" {
				c.AbortWithStatus(http.StatusUnsupportedMediaType)
				return
			}
		}
		target, err := n.getNgmTargetFromCache()
		if err != nil {
			rest.Error(c, err)
			return
		}

		c.Request.URL.Path = targetPath
		prepareNgmProxyRequest(c.Request, target.dashboardAuthToken)

		if write {
			if target.configWrite != "" {
				if target.configWrite != "grant-v1" || target.dashboardAuthToken == "" {
					c.AbortWithStatus(http.StatusBadGateway)
					return
				}
				body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
				if err != nil {
					c.AbortWithStatus(http.StatusRequestEntityTooLarge)
					return
				}
				if err := n.grantConfigWrite(c.Request.Context(), target.dashboardAuthToken, id, actor, body); err != nil {
					log.Warn("NGM configuration authorization unavailable", zap.String("request_id", id))
					c.AbortWithStatus(http.StatusServiceUnavailable)
					return
				}
				c.Request.Body = io.NopCloser(bytes.NewReader(body))
				c.Request.Header.Set(requestHeader, id)
			}
			c.Set("ngm.forwarded", true)
		}
		ngmURL, _ := url.Parse(target.address)
		proxy := httputil.NewSingleHostReverseProxy(ngmURL)
		proxy.ModifyResponse = n.modifyNgmResponse
		proxy.Transport = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: defaultTransportDialContext(&net.Dialer{
				Timeout:   n.timeout,
				KeepAlive: n.timeout,
			}),
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		// An older NGM can be upgraded while the tokenless target is cached.
		if c.Request.Method == http.MethodGet {
			proxy.Transport = refreshReadToken{proxy.Transport, target, func() (ngmTarget, error) {
				n.ngmTargetCache.Store(&ngmTargetCacheEntity{})
				return n.getNgmTargetFromCache()
			}}
		}
		proxy.ServeHTTP(c.Writer, c.Request)
	}
}

// A restart can change the token while the same endpoint is still cached.
// Retry once, only for a bodyless read against that same instance.
type refreshReadToken struct {
	http.RoundTripper
	target  ngmTarget
	refresh func() (ngmTarget, error)
}

func (t refreshReadToken) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || req.Method != http.MethodGet || (req.Body != nil && req.Body != http.NoBody) {
		return resp, err
	}
	fresh, err := t.refresh()
	if err != nil || fresh.address != t.target.address || fresh.dashboardAuthToken == "" || fresh.dashboardAuthToken == t.target.dashboardAuthToken {
		return resp, nil
	}
	_ = resp.Body.Close()
	retry := req.Clone(req.Context())
	retry.Header.Set(ngmDashboardAuthHeader, fresh.dashboardAuthToken)
	return t.RoundTripper.RoundTrip(retry)
}

func (n *NgmProxy) modifyNgmResponse(response *http.Response) error {
	if response.StatusCode == http.StatusUnauthorized {
		// A restarted ng-monitoring instance advertises a new token. Expire
		// the cached target so the next request immediately refreshes it.
		n.ngmTargetCache.Store(&ngmTargetCacheEntity{})

		// Do not expose an internal authentication failure as a Dashboard
		// authentication failure, which may cause clients to log users out.
		response.StatusCode = http.StatusBadGateway
		response.Status = fmt.Sprintf("%d %s", http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
	}
	return nil
}

// Only a configuration POST to an upgraded NGM needs this short-lived grant.
// NGM consumes it with an atomic delete. A failed forward leaves no durable key.
func (n *NgmProxy) grantConfigWrite(ctx context.Context, token, id, actor string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	lease, err := n.etcdClient.Grant(ctx, 30)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("/ng-monitoring/config-writes/%x", sha256.Sum256([]byte(token+"\n"+id+"\n"+string(body))))
	_, err = n.etcdClient.Put(ctx, key, actor, clientv3.WithLease(lease.ID))
	return err
}

func prepareNgmProxyRequest(request *http.Request, token string) {
	// Dashboard authenticates and authorizes the caller before proxying the
	// request. Do not expose those credentials to another service.
	request.Header.Del("Authorization")
	request.Header.Del("Cookie")
	request.Header.Del(actorHeader)
	request.Header.Del(requestHeader)
	request.Header.Del("Idempotency-Key")
	request.Header.Del("X-Idempotency-Key")

	// Never trust or forward a caller-supplied internal credential.
	request.Header.Del(ngmDashboardAuthHeader)
	if token != "" {
		request.Header.Set(ngmDashboardAuthHeader, token)
	}
}

func (n *NgmProxy) getNgmTargetFromCache() (ngmTarget, error) {
	fn := func() (ngmTarget, error) {
		// Check whether cache is valid, and use the cache if possible.
		if v := n.ngmTargetCache.Load(); v != nil {
			entity := v.(*ngmTargetCacheEntity)
			if entity.cacheAt.Add(ngmCacheTTL).After(time.Now()) {
				return entity.target, entity.err
			}
		}

		target, err := n.resolveNgmTarget()

		n.ngmTargetCache.Store(&ngmTargetCacheEntity{
			target:  target,
			err:     err,
			cacheAt: time.Now(),
		})

		return target, err
	}

	resolveResult, err, _ := n.ngmReqGroup.Do("any_key", func() (interface{}, error) {
		return fn()
	})
	return resolveResult.(ngmTarget), err
}

func (n *NgmProxy) resolveNgmTarget() (ngmTarget, error) {
	info, err := topology.FetchNgMonitoringTopologyInfo(n.lifecycleCtx, n.etcdClient)
	if err == nil && info != nil && info.Address != "" {
		return ngmTarget{
			address:            fmt.Sprintf("http://%s", info.Address),
			dashboardAuthToken: info.DashboardAuthToken,
			configWrite:        info.ConfigWrite,
		}, nil
	}
	return ngmTarget{}, ErrNgmNotStart.Wrap(err, "NgMonitoring component is not started")
}

func defaultTransportDialContext(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return dialer.DialContext
}
