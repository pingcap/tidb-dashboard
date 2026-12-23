// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx/fxtest"

	"github.com/pingcap/tidb-dashboard/pkg/config"
	"github.com/pingcap/tidb-dashboard/pkg/httpc"
	"github.com/pingcap/tidb-dashboard/pkg/tidb"
)

func TestProfilingFetchersRejectRedirectsWithoutChangingSharedClient(t *testing.T) {
	var redirectedRequests atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		redirectedRequests.Add(1)
		_, _ = writer.Write([]byte("redirected profile"))
	}))
	defer destination.Close()

	lifecycle := fxtest.NewLifecycle(t)
	cfg := &config.Config{}
	sharedClient := httpc.NewHTTPClient(lifecycle, cfg)
	tidbClient := tidb.NewTiDBClient(lifecycle, cfg, &clientv3.Client{KV: &profilingTopologyKV{}}, sharedClient)
	profiles := buildFetchers(lifecycle, sharedClient, tidbClient, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		require.NoError(t, lifecycle.Stop(context.Background()))
	})
	require.NoError(t, lifecycle.Start(ctx))

	components := map[string]profileFetcher{
		"tidb": profiles.tidb, "tikv": profiles.tikv, "tiflash": profiles.tiflash,
		"pd": profiles.pd, "ticdc": profiles.ticdc, "tiproxy": profiles.tiproxy,
		"tso": profiles.tso, "scheduling": profiles.scheduling,
	}
	for _, status := range []int{301, 302, 303, 307, 308} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				http.Redirect(writer, request, destination.URL, status)
			}))
			defer server.Close()
			host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
			require.NoError(t, err)
			port, err := strconv.Atoi(portText)
			require.NoError(t, err)
			for name, fetcher := range components {
				t.Run(name, func(t *testing.T) {
					_, err := fetcher.fetch(&fetchOptions{ip: host, port: port, path: "/debug/pprof/profile?seconds=1"})
					require.Error(t, err)
					require.Zero(t, redirectedRequests.Load())
				})
			}
		})
	}

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/redirect" {
			http.Redirect(writer, request, destination.URL, http.StatusFound)
			return
		}
		_, _ = writer.Write([]byte("profile data"))
	}))
	defer server.Close()
	host, portText, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	for name, fetcher := range components {
		t.Run(name+" direct", func(t *testing.T) {
			data, err := fetcher.fetch(&fetchOptions{ip: host, port: port, path: "/debug/pprof/profile"})
			require.NoError(t, err)
			require.Equal(t, "profile data", string(data))
		})
	}
	require.Nil(t, sharedClient.CheckRedirect)
	response, err := sharedClient.Get(server.URL + "/redirect")
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.EqualValues(t, 1, redirectedRequests.Load())
}
