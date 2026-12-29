// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package code

import (
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/joomcode/errorx"
	"github.com/vmihailenco/msgpack/v5"
	"go.uber.org/fx"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/utils"
	"github.com/pingcap/tidb-dashboard/util/cryptoutil"
)

var (
	ErrNS          = errorx.NewNamespace("error.api.user.code")
	ErrShareFailed = ErrNS.NewType("share_failed")
)

// MaxSessionShareExpiry is the longest permitted lifetime of a sharing code.
const MaxSessionShareExpiry = 30 * 24 * time.Hour

type Service struct {
	state atomic.Pointer[sharingState]
}

type sharingState struct {
	secret   *[32]byte
	revision string
}

type sharedSession struct {
	Session         *utils.SessionUser
	ExpireAt        time.Time
	RevokeWritePriv bool
}

func NewService() *Service {
	service := &Service{}
	service.ResetEncryptionKey()
	return service
}

var Module = fx.Options(
	fx.Provide(NewService),
	fx.Invoke(registerRouter),
)

func (s *Service) NewSessionFromSharingCode(codeInHex string) *utils.SessionUser {
	encrypted, err := hex.DecodeString(codeInHex)
	if err != nil {
		return nil
	}

	state := s.state.Load()
	b, err := cryptoutil.Decrypt(encrypted, state.secret)
	if err != nil {
		return nil
	}

	var shared sharedSession
	if err := msgpack.Unmarshal(b, &shared); err != nil {
		return nil
	}

	if shared.Session == nil || shared.Session.Version != utils.SessionVersion || time.Now().After(shared.ExpireAt) {
		return nil
	}

	shared.Session.SharedSessionExpireAt = shared.ExpireAt
	shared.Session.SharedSessionRevision = state.revision
	shared.Session.SharedAuditID = uuid.NewString()
	shared.Session.DisplayName = fmt.Sprintf("Shared from %s", shared.Session.DisplayName)
	shared.Session.IsShareable = false
	if shared.RevokeWritePriv {
		shared.Session.IsWriteable = false
	}

	return shared.Session
}

func (s *Service) SharingCodeFromSession(session *utils.SessionUser, expireIn time.Duration, revokeWritePriv bool) *string {
	if !session.IsShareable {
		return nil
	}

	if expireIn < 0 || expireIn > MaxSessionShareExpiry {
		return nil
	}

	shared := sharedSession{
		Session:         session,
		ExpireAt:        time.Now().Add(expireIn),
		RevokeWritePriv: revokeWritePriv,
	}

	b, err := msgpack.Marshal(&shared)
	if err != nil {
		// Do not output anything about how serialization is failed to avoid potential leaks.
		return nil
	}

	encrypted, err := cryptoutil.Encrypt(b, s.loadShareingSecret())
	if err != nil {
		return nil
	}

	codeInHex := hex.EncodeToString(encrypted)
	return &codeInHex
}

func (s *Service) ResetEncryptionKey() {
	s.state.Store(&sharingState{
		secret:   cryptoutil.NewKey(),
		revision: uuid.NewString(),
	})
}

func (service *Service) IsSessionValid(session *utils.SessionUser) bool {
	return session != nil && session.SharedSessionRevision != "" && session.SharedSessionRevision == service.state.Load().revision
}

func (s *Service) loadShareingSecret() *[32]byte {
	return s.state.Load().secret
}
