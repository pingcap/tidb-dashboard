// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package apiserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAPIHandlerDoesNotAdvertiseCrossOriginAccess(testContext *testing.T) {
	for _, testCase := range []struct {
		name   string
		origin string
	}{
		{name: "direct request"},
		{name: "same origin", origin: "http://dashboard.example"},
		{name: "external proxy origin", origin: "https://clinic.example"},
	} {
		testContext.Run(testCase.name, func(testContext *testing.T) {
			engine, endpoint := newAPIHandlerEngine()
			endpoint.GET("/test", func(ctx *gin.Context) {
				ctx.String(http.StatusOK, "ok")
			})
			request := httptest.NewRequest(http.MethodGet, "http://dashboard.example/dashboard/api/test", nil)
			if testCase.origin != "" {
				request.Header.Set("Origin", testCase.origin)
			}
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			require.Equal(testContext, http.StatusOK, response.Code)
			require.Equal(testContext, "ok", response.Body.String())
			require.Empty(testContext, response.Header().Get("Access-Control-Allow-Origin"))
			require.Empty(testContext, response.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
}

func TestAPIHandlerDoesNotGrantCORSPreflight(testContext *testing.T) {
	engine, endpoint := newAPIHandlerEngine()
	endpoint.POST("/test", func(ctx *gin.Context) {
		ctx.Status(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodOptions, "/dashboard/api/test", nil)
	request.Header.Set("Origin", "https://clinic.example")
	request.Header.Set("Access-Control-Request-Method", http.MethodPost)
	request.Header.Set("Access-Control-Request-Headers", "authorization,content-type")
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	require.Equal(testContext, http.StatusNotFound, response.Code)
	require.Empty(testContext, response.Header().Get("Access-Control-Allow-Origin"))
	require.Empty(testContext, response.Header().Get("Access-Control-Allow-Methods"))
	require.Empty(testContext, response.Header().Get("Access-Control-Allow-Headers"))
}
