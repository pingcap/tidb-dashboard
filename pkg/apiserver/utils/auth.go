// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"time"

	"github.com/gin-gonic/gin"
)

type AuthType int

const (
	AuthTypeSQL AuthType = iota
	AuthTypeCode
	AuthTypeSSO
)

// Invalidate legacy sessions and sharing codes that do not track SSO provenance.
const SessionVersion = 3

// The content of this structure will be encrypted and stored as both Session Token and Sharing Token.
// For fields that don't need to be cloned during session sharing, mark fields as `msgpack:"-"`.
type SessionUser struct {
	// This field is used to invalidate outdated sessions after schema change.
	Version int

	DisplayName   string
	AuditSubject  string `json:",omitempty"`
	SharedAuditID string `msgpack:"-" json:",omitempty"`

	HasTiDBAuth  bool
	TiDBUsername string
	TiDBPassword string

	// This field only exists for CodeAuth.
	SharedSessionExpireAt time.Time `msgpack:"-"`
	SharedSessionRevision string    `msgpack:"-" json:",omitempty"`

	// Only the original SSO session needs the ID token for IdP logout; shared sessions use CodeAuth.
	OIDCIDToken string `msgpack:"-" json:",omitempty"`
	// Also preserved in sharing codes so config changes revoke derived sessions.
	SSOConfigRevision string `json:",omitempty"`

	// These fields should not be updated by individual authenticators.
	AuthFrom AuthType `msgpack:"-" json:",omitempty"`

	// TODO: Make them table fields
	IsShareable bool
	IsWriteable bool
}

func (u *SessionUser) CanManageSSO() bool {
	return u != nil && u.HasTiDBAuth && u.IsWriteable && u.AuthFrom == AuthTypeSQL && u.SSOConfigRevision == ""
}

const (
	// The key that attached the SessionUser in the gin Context.
	SessionUserKey = "user"
)

func GetSession(c *gin.Context) *SessionUser {
	i, ok := c.Get(SessionUserKey)
	if !ok {
		return nil
	}
	return i.(*SessionUser)
}
