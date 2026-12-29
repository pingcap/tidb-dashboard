// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/joomcode/errorx"
	"github.com/pingcap/log"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx"
	"go.uber.org/zap"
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
	secure             bool
	dashboardAuthToken string
}

type ngmTargetCacheEntity struct {
	target  ngmTarget
	err     error
	cacheAt time.Time
}

type NgmProxy struct {
	lifecycleCtx        context.Context
	etcdClient          *clientv3.Client
	ngmReqGroup         singleflight.Group
	ngmTargetCache      atomic.Value
	timeout             time.Duration
	policy              ngmPolicy
	read, write, legacy *http.Transport
}

func NewNgmProxy(lc fx.Lifecycle, etcdClient *clientv3.Client, config *config.Config) (*NgmProxy, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &NgmProxy{
		lifecycleCtx: ctx,
		etcdClient:   etcdClient,
		timeout:      time.Duration(config.NgmTimeout) * time.Second,
	}
	if err := s.configure(config.NgmConfigFile); err != nil {
		// A broken optional service must not take down PD.
		log.Error("NGM proxy disabled: invalid configuration", zap.Error(err))
	}
	lc.Append(fx.Hook{
		OnStop: func(context.Context) error {
			cancel()
			s.closeIdle()
			return nil
		},
	})

	return s, nil
}

const (
	actorHeader   = "X-Ngm-Actor"
	requestHeader = "X-Ngm-Request-Id"
)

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
		log.Info("NGM configuration request", zap.String("request_id", id), zap.String("actor", actor),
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

func (n *NgmProxy) Available() bool {
	_, err := n.getNgmTargetFromCache()
	return err == nil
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
		} else if c.Request.Method != http.MethodGet {
			c.AbortWithStatus(http.StatusMethodNotAllowed)
			return
		}
		target, err := n.getNgmTargetFromCache()
		if err != nil {
			rest.Error(c, err)
			return
		}
		transport := n.legacy
		scheme := "http"
		if target.secure {
			scheme = "https"
			transport = n.read
			if write {
				transport = n.write
			}
		} else if !time.Now().Before(n.policy.Until) {
			c.AbortWithStatus(http.StatusBadGateway)
			return
		}
		if transport == nil {
			c.AbortWithStatus(http.StatusBadGateway)
			return
		}
		endpoint := &url.URL{Scheme: scheme, Host: target.address}
		proxy := httputil.ReverseProxy{
			Transport: transport, ModifyResponse: n.modifyNgmResponse,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(endpoint)
				pr.Out.URL.Path = targetPath
				pr.Out.URL.RawPath = ""
				pr.Out.URL.RawQuery = pr.In.URL.RawQuery
				prepareNgmProxyRequest(pr.Out, target.dashboardAuthToken)
				if write && target.secure {
					pr.Out.Header.Set(actorHeader, actor)
					pr.Out.Header.Set(requestHeader, id)
				}
			},
		}
		c.Set("ngm.forwarded", true)
		proxy.ServeHTTP(c.Writer, c.Request)
	}
}

func (n *NgmProxy) modifyNgmResponse(response *http.Response) error {
	if response.StatusCode == http.StatusUnauthorized {
		// A restarted ng-monitoring instance advertises a new token. Expire
		// the cached target so the next request immediately refreshes it.
		n.ngmTargetCache.Store(&ngmTargetCacheEntity{})
		n.closeIdle()

		// Do not expose an internal authentication failure as a Dashboard
		// authentication failure, which may cause clients to log users out.
		response.StatusCode = http.StatusBadGateway
		response.Status = fmt.Sprintf("%d %s", http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
	}
	return nil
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
			if entity.cacheAt.Add(ngmCacheTTL).After(time.Now()) && (entity.err != nil || entity.target.secure || time.Now().Before(n.policy.Until)) {
				return entity.target, entity.err
			}
		}

		target, err := n.resolveNgmTarget()
		if prev := n.ngmTargetCache.Load(); prev != nil && prev.(*ngmTargetCacheEntity).target != target {
			n.closeIdle()
		}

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
	if n.read == nil && n.legacy == nil {
		return ngmTarget{}, ErrNgmNotStart.New("NgMonitoring access is not configured")
	}
	info, err := topology.FetchAllowedNgMonitoring(n.lifecycleCtx, n.etcdClient, n.allowed)
	if err == nil && info != nil && info.Address != "" {
		return ngmTarget{
			address: info.Address, secure: info.MTLS,
			dashboardAuthToken: info.DashboardAuthToken,
		}, nil
	}
	return ngmTarget{}, ErrNgmNotStart.Wrap(err, "NgMonitoring component is not started")
}
