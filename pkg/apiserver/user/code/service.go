// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package code

import (
	"encoding/hex"
	"fmt"
	"sync/atomic"
	"time"
	"unsafe"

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
	sharingSecret *[32]byte
}

type sharedSession struct {
	Session         *utils.SessionUser
	ExpireAt        time.Time
	RevokeWritePriv bool
}

func NewService() *Service {
	return &Service{
		sharingSecret: cryptoutil.NewKey(),
	}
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

	b, err := cryptoutil.Decrypt(encrypted, s.loadShareingSecret())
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
	//nolint:gosec // Using unsafe is necessary because atomic pointer operations are required.
	atomic.StorePointer((*unsafe.Pointer)(unsafe.Pointer(&s.sharingSecret)), unsafe.Pointer(cryptoutil.NewKey()))
}

func (s *Service) loadShareingSecret() *[32]byte {
	//nolint:gosec // Using unsafe is necessary because atomic pointer operations are required.
	return (*[32]byte)(atomic.LoadPointer((*unsafe.Pointer)(unsafe.Pointer(&s.sharingSecret))))
}
