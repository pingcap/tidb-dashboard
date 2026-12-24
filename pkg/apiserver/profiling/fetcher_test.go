// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.etcd.io/etcd/client/pkg/v3/transport"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.uber.org/fx/fxtest"
	"go.uber.org/zap"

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

func TestTiFlashHeapClusterTLS(t *testing.T) {
	requireJeprofTools(t)
	t.Run("CA only", func(t *testing.T) { testTiFlashHeapClusterTLS(t, false) })
	t.Run("mutual TLS", func(t *testing.T) { testTiFlashHeapClusterTLS(t, true) })
}

func testTiFlashHeapClusterTLS(t *testing.T, mutual bool) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("CURL_HOME", dir)
	t.Setenv("JEPROF_TMPDIR", t.TempDir())
	t.Setenv("LC_ALL", "C")
	t.Setenv("LC_CTYPE", "C")
	t.Setenv("LANG", "C")
	t.Setenv("NO_PROXY", "*")
	t.Setenv("no_proxy", "*")
	t.Setenv("URL_FETCHER", "")
	if mutual {
		t.Setenv("URL_FETCHER", "curl --max-time 10 -s -L --user-agent jeprof-test")
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".curlrc"), []byte("location\n"), 0o600))

	var redirect atomic.Bool
	var redirected atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mutual && r.UserAgent() != "jeprof-test" {
			t.Error("cluster TLS settings replaced URL_FETCHER options")
		}
		switch r.URL.Path {
		case "/debug/pprof/symbol":
			if r.Method == http.MethodPost {
				_, _ = w.Write([]byte("0x1234 test_function\n"))
			} else {
				_, _ = w.Write([]byte("num_symbols: 1\n"))
			}
		case "/debug/pprof/cmdline":
			_, _ = w.Write([]byte("test-program\n"))
		case "/debug/pprof/heap":
			if redirect.Load() {
				http.Redirect(w, r, "/destination", http.StatusFound)
				return
			}
			_, _ = w.Write([]byte("heap profile: 1: 8 [1: 8] @ heapprofile\n1: 8 [1: 8] @ 0x1234\n"))
		case "/destination":
			redirected.Add(1)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	info := &transport.TLSInfo{}
	if mutual {
		client, err := transport.SelfCert(zap.NewNop(), filepath.Join(dir, "client cert"), []string{"127.0.0.1:0"}, 1, x509.ExtKeyUsageClientAuth)
		require.NoError(t, err)
		info.CertFile, info.KeyFile = client.CertFile, client.KeyFile
		pair, err := tls.LoadX509KeyPair(info.CertFile, info.KeyFile)
		require.NoError(t, err)
		leaf, err := x509.ParseCertificate(pair.Certificate[0])
		require.NoError(t, err)
		roots := x509.NewCertPool()
		roots.AddCert(leaf)
		server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots}
	}
	server.StartTLS()
	defer server.Close()

	ca := filepath.Join(dir, "cluster CA.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	require.NoError(t, os.WriteFile(ca, cert, 0o600))
	info.TrustedCAFile = ca
	cfg := &config.Config{
		ClusterTLSConfig: server.Client().Transport.(*http.Transport).TLSClientConfig,
		ClusterTLSInfo:   info,
	}
	lifecycle := fxtest.NewLifecycle(t)
	profiles := buildFetchers(lifecycle, httpc.NewHTTPClient(lifecycle, cfg), nil, cfg)
	require.NoError(t, lifecycle.Start(context.Background()))
	t.Cleanup(func() { require.NoError(t, lifecycle.Stop(context.Background())) })
	addr := server.Listener.Addr().(*net.TCPAddr)
	op := &fetchOptions{ip: addr.IP.String(), port: addr.Port, path: "/debug/pprof/heap"}
	data, err := profiles.tiflash.fetch(op)
	require.NoError(t, err)
	require.Contains(t, string(data), "test_function")

	redirect.Store(true)
	data, err = profiles.tiflash.fetch(op)
	require.ErrorContains(t, err, "HTTP status 302")
	require.Empty(t, data)
	require.Zero(t, redirected.Load())

	redirect.Store(false)
	require.NoError(t, os.Remove(ca))
	_, err = profiles.tiflash.fetch(op)
	require.Error(t, err)
}
