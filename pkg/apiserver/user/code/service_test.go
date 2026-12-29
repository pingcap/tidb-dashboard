// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package code

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/vmihailenco/msgpack/v5"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/internal/authtest"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/cryptoutil"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func TestSharingCodeDoesNotDelegateOIDCIDToken(t *testing.T) {
	s := NewService()
	original := &utils.SessionUser{
		Version: utils.SessionVersion, DisplayName: "SSO user", HasTiDBAuth: true,
		TiDBUsername: "operator", TiDBPassword: "sql-password", IsShareable: true, IsWriteable: true,
		OIDCIDToken: "idp-token-for-original-session", SSOConfigRevision: "current-revision",
	}
	sharingCode := s.SharingCodeFromSession(original, time.Hour, true)
	require.NotNil(t, sharingCode)
	encrypted, err := hex.DecodeString(*sharingCode)
	require.NoError(t, err)
	plain, err := cryptoutil.Decrypt(encrypted, s.loadShareingSecret())
	require.NoError(t, err)
	var payload struct {
		Session         map[string]interface{}
		ExpireAt        time.Time
		RevokeWritePriv bool
	}
	require.NoError(t, msgpack.Unmarshal(plain, &payload))
	require.NotContains(t, payload.Session, "OIDCIDToken", "the ID token must not be serialized into the sharing code")

	for _, tc := range []struct {
		name string
		code string
	}{
		{"new code", *sharingCode},
		{"old code containing an ID token", func() string {
			// Reproduce the previous wire format without changing the session version or encryption key.
			payload.Session["OIDCIDToken"] = original.OIDCIDToken
			legacyPlain, marshalErr := msgpack.Marshal(payload)
			require.NoError(t, marshalErr)
			legacyEncrypted, encryptErr := cryptoutil.Encrypt(legacyPlain, s.loadShareingSecret())
			require.NoError(t, encryptErr)
			return hex.EncodeToString(legacyEncrypted)
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shared := s.NewSessionFromSharingCode(tc.code)
			require.NotNil(t, shared)
			require.Empty(t, shared.OIDCIDToken)
			require.Equal(t, original.TiDBUsername, shared.TiDBUsername)
			require.Equal(t, original.TiDBPassword, shared.TiDBPassword)
			require.True(t, shared.HasTiDBAuth)
			require.Equal(t, original.SSOConfigRevision, shared.SSOConfigRevision)
			require.WithinDuration(t, payload.ExpireAt, shared.SharedSessionExpireAt, time.Millisecond)
			require.False(t, shared.IsShareable)
			require.False(t, shared.IsWriteable)
		})
	}

	// The original SSO session still needs its ID token for IdP logout, including after JWT serialization.
	originalJSON, err := json.Marshal(original)
	require.NoError(t, err)
	var restored utils.SessionUser
	require.NoError(t, json.Unmarshal(originalJSON, &restored))
	require.Equal(t, "idp-token-for-original-session", restored.OIDCIDToken)
	require.True(t, original.IsWriteable)
}

func TestSharingCodeExpiryLimit(t *testing.T) {
	s := NewService()
	session := &utils.SessionUser{Version: utils.SessionVersion, IsShareable: true}
	for _, tc := range []struct {
		name     string
		expiry   time.Duration
		accepted bool
	}{
		{"negative", -time.Second, false},
		{"at limit", MaxSessionShareExpiry, true},
		{"over limit", MaxSessionShareExpiry + time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := s.SharingCodeFromSession(session, tc.expiry, false)
			if tc.accepted {
				require.NotNil(t, code)
			} else {
				require.Nil(t, code)
			}
		})
	}
}

func TestShareHandlerExpiryLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := NewService()
	r := gin.New()
	r.Use(rest.ErrorHandlerFn())
	r.POST("/share", func(c *gin.Context) {
		c.Set(utils.SessionUserKey, &utils.SessionUser{Version: utils.SessionVersion, IsShareable: true})
		s.ShareHandler(c)
	})

	maxSeconds := int64(MaxSessionShareExpiry / time.Second)
	for _, tc := range []struct {
		name    string
		seconds int64
		status  int
	}{
		{"negative", -1, http.StatusBadRequest},
		{"at limit", maxSeconds, http.StatusOK},
		{"over limit", maxSeconds + 1, http.StatusBadRequest},
		{"duration overflow", math.MaxInt64, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(ShareRequest{ExpireInSeconds: tc.seconds})
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodPost, "/share", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			resp := httptest.NewRecorder()
			r.ServeHTTP(resp, req)
			require.Equal(t, tc.status, resp.Code, resp.Body.String())
		})
	}
}

func TestRejectLegacySharingCodes(t *testing.T) {
	s := NewService()
	legacy := &utils.SessionUser{Version: utils.SessionVersion - 1, IsShareable: true, HasTiDBAuth: true}
	code := s.SharingCodeFromSession(legacy, time.Hour, false)
	require.NotNil(t, code)
	require.Nil(t, s.NewSessionFromSharingCode(*code))

	current := &utils.SessionUser{Version: utils.SessionVersion, IsShareable: true, SSOConfigRevision: "current-revision"}
	code = s.SharingCodeFromSession(current, time.Hour, false)
	require.NotNil(t, code)
	session := s.NewSessionFromSharingCode(*code)
	require.NotNil(t, session)
	require.Equal(t, current.SSOConfigRevision, session.SSOConfigRevision)
	require.False(t, session.IsShareable)
}

func TestShareResponseHeaders(t *testing.T) {
	auth := authtest.New(t)
	r := gin.New()
	r.Use(user.AuditRequest, rest.ErrorHandlerFn())
	registerRouter(r.Group("/dashboard/api"), auth, NewService())
	for _, tc := range []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{authtest.Token(t, auth, utils.SessionUser{}), http.StatusForbidden},
		{authtest.Token(t, auth, utils.SessionUser{IsShareable: true}), http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodPost, "/dashboard/api/user/share/code", strings.NewReader(`{"expire_in_sec":60}`))
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		require.Equal(t, tc.want, res.Code)
		require.Equal(t, "no-store", res.Header().Get("Cache-Control"))
		require.Equal(t, "no-referrer", res.Header().Get("Referrer-Policy"))
		if tc.want != http.StatusOK {
			continue
		}
		var response ShareResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &response))
		require.NotEmpty(t, response.Code)
	}
}

func TestSharingRevocation(test *testing.T) {
	service := NewService()
	original := &utils.SessionUser{Version: utils.SessionVersion, IsShareable: true, IsWriteable: true}
	oldCode := service.SharingCodeFromSession(original, time.Hour, false)
	require.NotNil(test, oldCode)
	session := service.NewSessionFromSharingCode(*oldCode)
	require.NotNil(test, session)
	require.True(test, service.IsSessionValid(session))
	require.NotEmpty(test, session.SharedSessionRevision)
	require.NotEmpty(test, session.SharedAuditID)
	another := service.NewSessionFromSharingCode(*oldCode)
	require.NotNil(test, another)
	require.Equal(test, session.SharedSessionRevision, another.SharedSessionRevision)
	require.NotEqual(test, session.SharedAuditID, another.SharedAuditID)
	require.Empty(test, original.SharedSessionRevision)

	payload, err := json.Marshal(session)
	require.NoError(test, err)
	var restored utils.SessionUser
	require.NoError(test, json.Unmarshal(payload, &restored))
	require.True(test, service.IsSessionValid(&restored))
	require.Equal(test, session.SharedAuditID, restored.SharedAuditID)
	require.False(test, service.IsSessionValid(nil))
	require.False(test, service.IsSessionValid(&utils.SessionUser{}))
	require.False(test, NewService().IsSessionValid(&restored))

	service.ResetEncryptionKey()
	require.Nil(test, service.NewSessionFromSharingCode(*oldCode))
	require.False(test, service.IsSessionValid(session))
	require.False(test, service.IsSessionValid(another))
	require.False(test, service.IsSessionValid(&restored))
	freshCode := service.SharingCodeFromSession(original, time.Hour, true)
	require.NotNil(test, freshCode)
	freshSession := service.NewSessionFromSharingCode(*freshCode)
	require.NotNil(test, freshSession)
	require.True(test, service.IsSessionValid(freshSession))
	require.NotEqual(test, session.SharedSessionRevision, freshSession.SharedSessionRevision)
	require.False(test, freshSession.IsWriteable)
}

func TestSharingRevocationConcurrent(test *testing.T) {
	service := NewService()
	original := &utils.SessionUser{Version: utils.SessionVersion, IsShareable: true}
	const workers = 8
	const iterations = 100
	sessions := make(chan *utils.SessionUser, workers*iterations)
	start := make(chan struct{})
	var pending sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		pending.Add(1)
		go func() {
			defer pending.Done()
			<-start
			for iteration := 0; iteration < iterations; iteration++ {
				sharingCode := service.SharingCodeFromSession(original, time.Hour, true)
				if sharingCode == nil {
					test.Error("failed to generate sharing code")
					return
				}
				if session := service.NewSessionFromSharingCode(*sharingCode); session != nil {
					service.IsSessionValid(session)
					sessions <- session
				}
			}
		}()
	}
	pending.Add(1)
	go func() {
		defer pending.Done()
		<-start
		for iteration := 0; iteration < iterations; iteration++ {
			service.ResetEncryptionKey()
		}
	}()
	close(start)
	pending.Wait()
	close(sessions)
	service.ResetEncryptionKey()
	for session := range sessions {
		require.False(test, service.IsSessionValid(session))
	}
	freshCode := service.SharingCodeFromSession(original, time.Hour, true)
	require.NotNil(test, freshCode)
	require.True(test, service.IsSessionValid(service.NewSessionFromSharingCode(*freshCode)))
}
