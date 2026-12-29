// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package user

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/pingcap/log"
	"go.uber.org/zap"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
)

const (
	auditActionKey = "dashboard.audit.action"
	auditLoginKey  = "dashboard.audit.login"
)

// AuditAction marks selected routes for logging after error handling completes.
func AuditAction(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(auditActionKey, action)
	}
}

type auditIdentity struct {
	method    string
	actorHash string
}

// Keep only a pseudonymous correlation identifier, never the form or session.
func newAuditIdentity(method utils.AuthType, name string) auditIdentity {
	id := auditIdentity{method: "unknown"}
	switch method {
	case utils.AuthTypeSQL:
		id.method = "sql"
	case utils.AuthTypeSSO:
		id.method = "sso"
	case utils.AuthTypeCode:
		id.method = "share"
	}
	if name != "" {
		sum := sha256.Sum256([]byte(name))
		id.actorHash = hex.EncodeToString(sum[:])
	}
	return id
}

// AuditRequest runs outside recovery and error handling so that denied requests
// and handler errors are logged once with the final HTTP status.
func AuditRequest(c *gin.Context) {
	c.Next()

	status := c.Writer.Status()
	action := c.GetString(auditActionKey)
	if action == "" {
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			return
		}
		action = "access_denied"
	}

	login, _ := c.Get(auditLoginKey)
	id, hasLogin := login.(auditIdentity)
	if !hasLogin {
		value, _ := c.Get(utils.SessionUserKey)
		if session, ok := value.(*utils.SessionUser); ok && session != nil {
			id = newAuditIdentity(session.AuthFrom, session.DisplayName)
		}
	}

	// Use the immediate peer and route template, independent of forwarding
	// headers, path parameters and query strings.
	log.Info("Dashboard audit",
		zap.String("action", action),
		zap.String("method", c.Request.Method),
		zap.String("route", c.FullPath()),
		zap.Int("status", status),
		zap.String("peer", c.RemoteIP()),
		zap.String("authType", id.method),
		zap.String("actorHash", id.actorHash))
}
