// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package utils

import (
	"github.com/joomcode/errorx"
)

var ErrNS = errorx.NewNamespace("error.api")

var ErrExpNotEnabled = ErrNS.NewType("experimental_feature_not_enabled")

var ErrLogSearchDisabled = ErrNS.NewType("log_search_disabled")
