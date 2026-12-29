// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package sso

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/joomcode/errorx"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/user"
	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func registerRouter(r *gin.RouterGroup, auth *user.AuthService, s *Service) {
	endpoint := r.Group("/user/sso")
	endpoint.GET("/auth_url", s.getAuthURLHandler)
	endpoint.Use(auth.MWAuthRequired())
	endpoint.GET("/impersonations/list", s.listImpersonationHandler)
	endpoint.POST("/impersonation", user.AuditAction("sso.impersonation"), requireSQLManagement(), s.createImpersonationHandler)
	endpoint.GET("/config", s.getConfig)
	endpoint.PUT("/config", user.AuditAction("sso.config"), requireSQLManagement(), s.setConfig)
}

func requireSQLManagement() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !utils.GetSession(c).CanManageSSO() {
			rest.Error(c, rest.ErrForbidden.New("Sign in with SQL credentials to manage SSO"))
			c.Abort()
			return
		}
		c.Next()
	}
}

type GetAuthURLRequest struct {
	RedirectURL  string `json:"redirect_url" form:"redirect_url"`
	CodeVerifier string `json:"code_verifier" form:"code_verifier"`
	State        string `json:"state" form:"state"`
}

// @ID userSSOGetAuthURL
// @Summary Get SSO Auth URL
// @Param q query GetAuthURLRequest true "Query"
// @Success 200 {string} string
// @Router /user/sso/auth_url [get]
func (s *Service) getAuthURLHandler(c *gin.Context) {
	var req GetAuthURLRequest
	if err := c.ShouldBindQuery(&req); err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}
	authURL, err := s.buildOAuthURL(req.RedirectURL, req.State, req.CodeVerifier)
	if err != nil {
		rest.Error(c, err)
		return
	}
	c.String(http.StatusOK, authURL)
}

// @ID userSSOListImpersonations
// @Summary List all impersonations
// @Success 200 {array} SSOImpersonationModel
// @Router /user/sso/impersonations/list [get]
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
func (s *Service) listImpersonationHandler(c *gin.Context) {
	var resp []SSOImpersonationModel
	err := s.params.LocalStore.Find(&resp).Error
	if err != nil {
		rest.Error(c, err)
		return
	}
	c.JSON(http.StatusOK, resp)
}

type CreateImpersonationRequest struct {
	SQLUser  string `json:"sql_user"`
	Password string `json:"password"`
}

// @ID userSSOCreateImpersonation
// @Summary Create an impersonation
// @Param request body CreateImpersonationRequest true "Request body"
// @Success 200 {object} SSOImpersonationModel
// @Router /user/sso/impersonation [post]
// @Security JwtAuth
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
func (s *Service) createImpersonationHandler(c *gin.Context) {
	var req CreateImpersonationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}

	rec, err := s.createImpersonation(req.SQLUser, req.Password)
	if err != nil {
		rest.Error(c, err)
		if errorx.IsOfType(err, ErrUnsupportedUser) || errorx.IsOfType(err, ErrInvalidImpersonateCredential) {
			c.Status(http.StatusBadRequest)
		}
		return
	}

	c.JSON(http.StatusOK, rec)
}

// @ID userSSOGetConfig
// @Summary Get SSO config
// @Success 200 {object} config.SSOCoreConfig
// @Router /user/sso/config [get]
// @Security JwtAuth
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
func (s *Service) getConfig(c *gin.Context) {
	dc, err := s.configManager.Get()
	if err != nil {
		rest.Error(c, err)
		return
	}
	// Hide client secret for security
	dc.SSO.CoreConfig.ClientSecret = ""
	c.JSON(http.StatusOK, dc.SSO.CoreConfig)
}

type SetConfigRequest struct {
	Config   config.SSOCoreConfig `json:"config"`
	SQLUser  string               `json:"sql_user" binding:"required"`
	Password string               `json:"password"`
	// ClearClientSecret explicitly removes a stored secret instead of preserving a redacted value.
	ClearClientSecret bool `json:"clear_client_secret"`
}

// @ID userSSOSetConfig
// @Summary Set SSO config
// @Param request body SetConfigRequest true "Request body"
// @Success 200 {object} config.SSOCoreConfig
// @Router /user/sso/config [put]
// @Security JwtAuth
// @Failure 400 {object} rest.ErrorResponse
// @Failure 401 {object} rest.ErrorResponse
// @Failure 500 {object} rest.ErrorResponse
func (s *Service) setConfig(c *gin.Context) {
	var req SetConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		rest.Error(c, rest.ErrBadRequest.NewWithNoMessage())
		return
	}
	if !req.Config.Enabled && req.SQLUser != utils.GetSession(c).TiDBUsername {
		rest.Error(c, rest.ErrForbidden.New("Use the currently signed-in SQL account to clear SSO"))
		return
	}

	if _, err := s.saveConfig(req); err != nil {
		rest.Error(c, err)
		if errorx.IsOfType(err, ErrInvalidImpersonateCredential) {
			c.Status(http.StatusBadRequest)
		}
		return
	}
	if !req.Config.Enabled {
		req.Config = config.SSOCoreConfig{}
	}
	req.Config.ClientSecret = ""
	c.JSON(http.StatusOK, req.Config)
}
