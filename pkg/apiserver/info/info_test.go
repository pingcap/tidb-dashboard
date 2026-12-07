// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package info

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pingcap/tidb-dashboard/pkg/apiserver/internal/authtest"
	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/util/featureflag"
	"github.com/pingcap/tidb-dashboard/util/rest"
)

func TestInfoResponseReportsEnableLogSearch(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := config.Default()
		cfg.EnableLogSearch = enabled
		// Keep the feature version below the NGM support threshold so the
		// handler does not need an etcd client in tests.
		cfg.FeatureVersion = "v5.3.0"
		service := &Service{
			params: ServiceParams{
				Config:       cfg,
				FeatureFlags: featureflag.NewRegistry("999.999.999"),
			},
		}

		gin.SetMode(gin.TestMode)
		engine := gin.New()
		engine.Use(rest.ErrorHandlerFn())
		RegisterRouter(engine.Group("/dashboard/api"), authtest.New(t), service)

		response := httptest.NewRecorder()
		engine.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/dashboard/api/info/info", nil))
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())

		var info struct {
			EnableLogSearch bool `json:"enable_log_search"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &info), "body: %s", response.Body.String())
		require.Equal(t, enabled, info.EnableLogSearch, "enable_log_search must match the configuration")
	}
}

func TestDefaultConfigEnablesLogSearch(t *testing.T) {
	require.True(t, config.Default().EnableLogSearch, "Log Search must be enabled by default")
}
