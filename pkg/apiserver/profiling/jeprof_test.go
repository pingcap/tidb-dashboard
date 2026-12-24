// Copyright 2026 PingCAP, Inc. Licensed under Apache-2.0.

package profiling

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestJeprofDoesNotInterpretProfileURLAsShell(t *testing.T) {
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("perl is not installed")
	}

	dir := t.TempDir()
	fetcherPath := filepath.Join(dir, "jeprof-test-fetcher")
	//nolint:gosec // The test helper must be executable.
	if err := os.WriteFile(fetcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	marker := "jeprof-command-executed"
	maliciousHost := "127.0.0.1'';touch " + marker + ";echo '''"
	profileURL := "http://" + maliciousHost + ":20180/pprof/heap"

	cmd := exec.Command("perl", "/dev/stdin", "--raw", profileURL)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(jeprof)
	cmd.Stdout = &bytes.Buffer{}
	cmd.Stderr = &bytes.Buffer{}
	cmd.Env = append(os.Environ(),
		"URL_FETCHER=jeprof-test-fetcher",
		"JEPROF_TMPDIR="+dir,
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	_ = cmd.Run()

	if _, err := os.Stat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile URL was interpreted as shell input, stat error: %v", err)
	}
}

func TestJeprofDoesNotFollowRedirects(t *testing.T) {
	for _, tool := range []string{"perl", "curl", "mv"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	for _, testCase := range []struct {
		name       string
		redirectAt string
		status     int
		demangler  string
	}{
		{name: "symbol get", redirectAt: "symbol get"},
		{name: "cmdline", redirectAt: "cmdline"},
		{name: "heap", redirectAt: "heap"},
		{name: "symbol post", redirectAt: "symbol post"},
		{name: "symbol post temporary redirect", redirectAt: "symbol post", status: http.StatusTemporaryRedirect},
		{name: "symbol get fetch failure", redirectAt: "symbol get", status: http.StatusServiceUnavailable},
		{name: "cmdline fetch failure", redirectAt: "cmdline", status: http.StatusServiceUnavailable},
		{name: "heap fetch failure", redirectAt: "heap", status: http.StatusServiceUnavailable},
		{name: "symbol post fetch failure", redirectAt: "symbol post", status: http.StatusServiceUnavailable},
		{name: "successful collection without symbol HEAD"},
		{name: "missing c++filt", demangler: "missing"},
		{name: "failed c++filt", demangler: "failed"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var redirectedRequests atomic.Int32
			var redirectResponses atomic.Int32
			var symbolPosts atomic.Int32
			var symbolHeads atomic.Int32
			destination := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				redirectedRequests.Add(1)
				_, _ = writer.Write([]byte("unexpected redirect target"))
			}))
			defer destination.Close()
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				var step, body string
				switch request.URL.Path {
				case "/pprof/symbol":
					switch request.Method {
					case http.MethodPost:
						step, body = "symbol post", "0x1234 test_function\n"
						symbolPosts.Add(1)
					case http.MethodHead:
						step = "symbol head"
						symbolHeads.Add(1)
					default:
						step, body = "symbol get", "num_symbols: 1\n"
					}
				case "/pprof/cmdline":
					step, body = "cmdline", "test-program\n"
				case "/pprof/heap":
					step, body = "heap", "heap profile: 1: 8 [1: 8] @ heapprofile\n1: 8 [1: 8] @ 0x1234\n"
				default:
					t.Errorf("unexpected request: %s", request.URL.Path)
					writer.WriteHeader(http.StatusNotFound)
					return
				}
				if step == "symbol head" || step == testCase.redirectAt {
					redirectResponses.Add(1)
					writer.Header().Set("Location", destination.URL)
					status := testCase.status
					if status == 0 {
						status = http.StatusFound
					}
					writer.WriteHeader(status)
					_, _ = writer.Write([]byte(body))
					return
				}
				_, _ = writer.Write([]byte(body))
			}))
			defer server.Close()
			dir := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, "perl", "/dev/stdin", "--raw", server.URL+"/pprof/heap")
			command.Stdin = strings.NewReader(jeprof)
			command.Env = append(os.Environ(), "URL_FETCHER=curl -s --fail --noproxy *", "JEPROF_TMPDIR="+dir, "HOME="+dir, "CURL_HOME="+dir, "LC_ALL=C", "LANG=C", "LC_CTYPE=C")
			if testCase.demangler != "" {
				for _, tool := range []string{"curl", "mv"} {
					path, err := exec.LookPath(tool)
					require.NoError(t, err)
					require.NoError(t, os.Symlink(path, filepath.Join(dir, tool)))
				}
				if testCase.demangler == "failed" {
					// Emit a partial symbol map and then fail.
					script := "#!/bin/sh\necho '0x1234 partial_symbol'\nexit 1\n"
					require.NoError(t, os.WriteFile(filepath.Join(dir, "c++filt"), []byte(script), 0o700)) // #nosec G306 -- executable fixture in t.TempDir, accessible only to its owner.
				}
				command.Env = append(command.Env, "PATH="+dir)
			}
			var stdout, stderr bytes.Buffer
			command.Stdout = &stdout
			command.Stderr = &stderr
			err := command.Run()
			output := stdout.String() + stderr.String()
			require.NoError(t, ctx.Err(), output)
			require.Zero(t, redirectedRequests.Load(), output)
			require.Zero(t, symbolHeads.Load(), output)
			if testCase.redirectAt == "" {
				require.NoError(t, err, output)
				require.Zero(t, redirectResponses.Load(), output)
				require.EqualValues(t, 1, symbolPosts.Load(), output)
				require.Contains(t, stdout.String(), "test_function")
				require.NotContains(t, stdout.String(), "partial_symbol")
			} else {
				require.Error(t, err, output)
				require.EqualValues(t, 1, redirectResponses.Load(), output)
				if testCase.status == http.StatusServiceUnavailable {
					require.Contains(t, stderr.String(), "Failed to fetch", output)
				} else {
					status := testCase.status
					if status == 0 {
						status = http.StatusFound
					}
					require.Contains(t, stderr.String(), "HTTP status "+strconv.Itoa(status), output)
				}
				require.Empty(t, stdout.String(), output)
			}
		})
	}
}
