// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package codeauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user/code"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/featureflag"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

type testSSOValidator struct{ valid bool }

func (v *testSSOValidator) IsSessionValid(*utils.SessionUser) bool { return v.valid }

func TestRevokedSSOSharingCodeCannotMintOrUseSession(t *testing.T) {
	gin.SetMode(gin.TestMode)
	validator := &testSSOValidator{valid: true}
	sharing := code.NewService()
	sharingCode := sharing.SharingCodeFromSession(&utils.SessionUser{
		Version: utils.SessionVersion, IsShareable: true, HasTiDBAuth: true,
		TiDBUsername: "root", SSOConfigRevision: "authorized-config", OIDCIDToken: "original-idp-token",
	}, time.Hour, false)
	require.NotNil(t, sharingCode)
	auth := user.NewAuthService(featureflag.NewRegistry("999.999.999"))
	auth.RegisterAuthenticator(typeID, &Authenticator{sharingCodeService: sharing, ssoService: validator})
	engine := gin.New()
	engine.Use(rest.ErrorHandlerFn())
	engine.POST("/login", auth.LoginHandler)
	engine.GET("/protected", auth.MWAuthRequired(), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	login := func() *httptest.ResponseRecorder {
		body, err := json.Marshal(user.AuthenticateForm{Type: typeID, Password: *sharingCode})
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		engine.ServeHTTP(resp, req)
		return resp
	}
	resp := login()
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var token user.TokenResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &token))
	access := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+token.Token)
		resp := httptest.NewRecorder()
		engine.ServeHTTP(resp, req)
		return resp
	}
	require.Equal(t, http.StatusNoContent, access().Code)
	validator.valid = false
	// gin-jwt reports a rejected session identity as HTTP 403; the API error is unauthenticated.
	denied := access()
	require.Equal(t, http.StatusForbidden, denied.Code, "an already minted shared session must be revoked")
	require.Contains(t, denied.Body.String(), "common.unauthenticated")
	resp = login()
	require.Equal(t, http.StatusUnauthorized, resp.Code, "the old sharing code must not mint a fresh JWT")
}

type revocationOriginalAuthenticator struct {
	user.BaseAuthenticator
	session utils.SessionUser
}

func (authenticator *revocationOriginalAuthenticator) Authenticate(user.AuthenticateForm) (*utils.SessionUser, error) {
	session := authenticator.session
	return &session, nil
}

type revocationSSOValidator struct {
	valid bool
}

func (validator *revocationSSOValidator) IsSessionValid(*utils.SessionUser) bool {
	return validator.valid
}

func TestSharingRevocationInvalidatesExistingJWT(test *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, scenario := range []struct {
		name        string
		readOnly    bool
		ssoRevision string
	}{
		{name: "SQL read-only", readOnly: true},
		{name: "SQL writable"},
		{name: "SSO read-only", readOnly: true, ssoRevision: "valid-config"},
		{name: "SSO writable", ssoRevision: "valid-config"},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			sharing := code.NewService()
			original := utils.SessionUser{
				Version: utils.SessionVersion, IsShareable: true, IsWriteable: true,
				SSOConfigRevision: scenario.ssoRevision,
			}
			sharedCode := sharing.SharingCodeFromSession(&original, time.Hour, scenario.readOnly)
			require.NotNil(test, sharedCode)
			auth := user.NewAuthService(featureflag.NewRegistry("999.999.999"))
			auth.RegisterAuthenticator(utils.AuthTypeSQL, &revocationOriginalAuthenticator{session: original})
			auth.RegisterAuthenticator(utils.AuthTypeSSO, &revocationOriginalAuthenticator{session: original})
			auth.RegisterAuthenticator(typeID, &Authenticator{
				sharingCodeService: sharing, ssoService: &revocationSSOValidator{valid: true},
			})
			engine := gin.New()
			engine.Use(rest.ErrorHandlerFn())
			engine.POST("/login", auth.LoginHandler)
			engine.GET("/protected", auth.MWAuthRequired(), func(context *gin.Context) {
				context.Status(http.StatusNoContent)
			})
			engine.POST("/write", auth.MWAuthRequired(), auth.MWRequireWritePriv(), func(context *gin.Context) {
				context.Status(http.StatusNoContent)
			})
			engine.POST("/revoke", auth.MWAuthRequired(), auth.MWRequireSharePriv(), sharing.RevokeHandler)
			login := func(authType utils.AuthType, password string) *httptest.ResponseRecorder {
				payload, err := json.Marshal(user.AuthenticateForm{Type: authType, Password: password})
				require.NoError(test, err)
				request := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(string(payload)))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, request)
				return response
			}
			readToken := func(response *httptest.ResponseRecorder) string {
				require.Equal(test, http.StatusOK, response.Code, response.Body.String())
				var token user.TokenResponse
				require.NoError(test, json.Unmarshal(response.Body.Bytes(), &token))
				return token.Token
			}
			requestWithToken := func(method, route, token string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(method, route, nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, request)
				return response
			}
			originalTokens := []string{
				readToken(login(utils.AuthTypeSQL, "")),
				readToken(login(utils.AuthTypeSSO, "")),
			}
			sharedToken := readToken(login(typeID, *sharedCode))
			require.Equal(test, http.StatusNoContent, requestWithToken(http.MethodGet, "/protected", sharedToken).Code)
			writeStatus := http.StatusNoContent
			if scenario.readOnly {
				writeStatus = http.StatusForbidden
			}
			require.Equal(test, writeStatus, requestWithToken(http.MethodPost, "/write", sharedToken).Code)
			require.Equal(test, http.StatusForbidden, requestWithToken(http.MethodPost, "/revoke", sharedToken).Code)
			require.Equal(test, http.StatusOK, requestWithToken(http.MethodPost, "/revoke", originalTokens[0]).Code)
			require.Equal(test, http.StatusUnauthorized, login(typeID, *sharedCode).Code)
			for _, request := range []struct{ method, route string }{
				{http.MethodGet, "/protected"},
				{http.MethodPost, "/write"},
			} {
				response := requestWithToken(request.method, request.route, sharedToken)
				require.Equal(test, http.StatusForbidden, response.Code, response.Body.String())
				require.Contains(test, response.Body.String(), "common.unauthenticated")
			}
			for _, token := range originalTokens {
				require.Equal(test, http.StatusNoContent, requestWithToken(http.MethodGet, "/protected", token).Code)
				require.Equal(test, http.StatusNoContent, requestWithToken(http.MethodPost, "/write", token).Code)
			}
			freshCode := sharing.SharingCodeFromSession(&original, time.Hour, scenario.readOnly)
			require.NotNil(test, freshCode)
			freshToken := readToken(login(typeID, *freshCode))
			require.Equal(test, http.StatusNoContent, requestWithToken(http.MethodGet, "/protected", freshToken).Code)
			require.Equal(test, writeStatus, requestWithToken(http.MethodPost, "/write", freshToken).Code)
		})
	}
}

func TestSharingRevocationPreservesExpiryAndSSOChecks(test *testing.T) {
	sharing := code.NewService()
	validator := &revocationSSOValidator{valid: true}
	auth := &Authenticator{sharingCodeService: sharing, ssoService: validator}
	sharingCode := sharing.SharingCodeFromSession(&utils.SessionUser{
		Version: utils.SessionVersion, IsShareable: true, SSOConfigRevision: "valid-config",
	}, time.Hour, true)
	require.NotNil(test, sharingCode)
	session := sharing.NewSessionFromSharingCode(*sharingCode)
	require.NotNil(test, session)
	require.True(test, auth.ProcessSession(session))
	legacy := *session
	legacy.SharedSessionRevision = ""
	require.False(test, auth.ProcessSession(&legacy))
	expired := *session
	expired.SharedSessionExpireAt = time.Now().Add(-time.Second)
	require.False(test, auth.ProcessSession(&expired))
	validator.valid = false
	require.False(test, auth.ProcessSession(session))
	validator.valid = true
	sharing.ResetEncryptionKey()
	require.False(test, auth.ProcessSession(session))
}
