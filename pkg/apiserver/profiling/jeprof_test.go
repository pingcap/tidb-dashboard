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
<<<<<<< HEAD
	fetcherPath := filepath.Join(dir, "jeprof-test-fetcher")
	//nolint:gosec // The test helper must be executable.
	if err := os.WriteFile(fetcherPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
=======
	fetcherPath := filepath.Join(dir, "curl")
	if err := os.WriteFile(fetcherPath, []byte("#!/bin/sh\necho curl-invoked >&2\nexit 0\n"), 0o700); err != nil {
>>>>>>> 2a03236c3 (logsearch, profiling: validate diagnostic targets and reject redirects (#2034))
		t.Fatal(err)
	}

	marker := "jeprof-command-executed"
	maliciousHost := "127.0.0.1'';touch " + marker + ";echo '''"
	profileURL := "http://" + maliciousHost + ":20180/pprof/heap"

	cmd := exec.Command("perl", "/dev/stdin", "--raw", profileURL)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(jeprof)
	cmd.Stdout = &bytes.Buffer{}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Env = append(os.Environ(),
		"URL_FETCHER="+fetcherPath, "LC_ALL=C", "LANG=C", "LC_CTYPE=C",
		"JEPROF_TMPDIR="+dir,
	)
	_ = cmd.Run()
	require.Contains(t, stderr.String(), "curl-invoked")

	if _, err := os.Stat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile URL was interpreted as shell input, stat error: %v", err)
	}
}

func requireJeprofTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"perl", "curl", "mv"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
}

func TestJeprofRejectsUnsupportedFetcherBeforeRequest(t *testing.T) {
	requireJeprofTools(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	for _, tlsArgs := range [][]string{nil, {"--tls-ca=cluster.pem"}} {
		args := append([]string{"/dev/stdin", "--raw"}, tlsArgs...)
		cmd := exec.Command("perl", append(args, server.URL+"/pprof/heap")...)
		cmd.Stdin = strings.NewReader(jeprof)
		cmd.Env = append(os.Environ(), "URL_FETCHER=env curl -s", "CURL_HOME="+t.TempDir(), "no_proxy=*", "LC_ALL=C", "LANG=C", "LC_CTYPE=C")
		output, err := cmd.CombinedOutput()
		require.Error(t, err)
		require.Contains(t, string(output), "URL_FETCHER must invoke curl directly")
		require.Zero(t, requests.Load())
	}
}

func TestJeprofDoesNotFollowRedirects(t *testing.T) {
	requireJeprofTools(t)
	for _, testCase := range []struct {
		name       string
		redirectAt string
		status     int
		demangler  string
		fetcher    string
		duplicate  bool
		checkView  bool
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
		{name: "explicit location", redirectAt: "heap", fetcher: "curl -s -L"},
		{name: "symbol post without fail", redirectAt: "symbol post", status: http.StatusServiceUnavailable, fetcher: "curl -s"},
		{name: "successful collection without symbol HEAD", checkView: true},
		{name: "duplicate targets in parallel", duplicate: true},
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
				// Honor unrelated .curlrc settings while overriding location.
				if request.Header.Get("X-Jeprof-Config") != "loaded" {
					t.Error("curl ignored the configured header")
				}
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
			profileDir := t.TempDir()
			url := server.URL + "/pprof/heap"
			args := []string{"/dev/stdin", "--raw", url}
			if testCase.duplicate {
				args = []string{"/dev/stdin", "--text", url, url}
			}
			command := exec.CommandContext(ctx, "perl", args...)
			command.Stdin = strings.NewReader(jeprof)
			config := "location\nheader = \"X-Jeprof-Config: loaded\"\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".curlrc"), []byte(config), 0o600))
			fetcher := testCase.fetcher
			if fetcher == "" {
				fetcher = "curl -s --fail"
			}
			command.Env = append(os.Environ(), "URL_FETCHER="+fetcher+" --noproxy *", "JEPROF_TMPDIR="+profileDir, "HOME="+dir, "CURL_HOME="+dir, "LC_ALL=C", "LANG=C", "LC_CTYPE=C")
			if testCase.demangler != "" {
				for _, tool := range []string{"curl", "mv"} {
					path, err := exec.LookPath(tool)
					require.NoError(t, err)
					require.NoError(t, os.Symlink(path, filepath.Join(dir, tool)))
				}
				if testCase.demangler == "failed" {
					// Emit a partial symbol map and then fail.
					script := "#!/bin/sh\necho '0x1234 partial_symbol'\nexit 1\n"
					require.NoError(t, os.WriteFile(filepath.Join(dir, "c++filt"), []byte(script), 0o700))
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
			files, readErr := os.ReadDir(profileDir)
			require.NoError(t, readErr)
			require.Empty(t, files, output)
			if testCase.redirectAt == "" {
				require.NoError(t, err, output)
				require.Zero(t, redirectResponses.Load(), output)
				require.EqualValues(t, 1, symbolPosts.Load(), output)
				require.Contains(t, stdout.String(), "test_function")
				require.NotContains(t, stdout.String(), "partial_symbol")
				if testCase.checkView {
					// Viewing a downloaded profile does not use a remote fetcher.
					profile := filepath.Join(dir, "heap.prof")
					require.NoError(t, os.WriteFile(profile, stdout.Bytes(), 0o600))
					for _, format := range []string{"--collapsed", "--dot"} {
						view := exec.CommandContext(ctx, "perl", "/dev/stdin", format, profile)
						view.Stdin = strings.NewReader(jeprof)
						view.Env = append(command.Environ(), "URL_FETCHER=env curl -s")
						data, err := view.Output()
						require.NoError(t, err)
						require.Contains(t, string(data), "test_function")
					}
				}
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

func TestJeprofConcurrentHeapCleanup(t *testing.T) {
	requireJeprofTools(t)
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	started := make(chan struct{})
	resume := make(chan struct{})
	var heaps atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pprof/symbol":
			if r.Method == http.MethodPost {
				_, _ = w.Write([]byte("0x1234 test_function\n"))
			} else {
				_, _ = w.Write([]byte("num_symbols: 1\n"))
			}
		case "/pprof/cmdline":
			_, _ = w.Write([]byte("test-program\n"))
		case "/pprof/heap":
			if heaps.Add(1) != 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			close(started)
			select {
			case <-resume:
			case <-ctx.Done():
				return
			}
			_, _ = w.Write([]byte("heap profile: 1: 8 [1: 8] @ heapprofile\n1: 8 [1: 8] @ 0x1234\n"))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	collect := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, "perl", "/dev/stdin", "--raw", server.URL+"/pprof/heap")
		// Force both processes to collect the same target in the same second.
		cmd.Stdin = strings.NewReader("BEGIN { *CORE::GLOBAL::time = sub () { 1234567890 } }\n" + jeprof)
		cmd.Env = append(os.Environ(), "URL_FETCHER=curl -s --noproxy *", "JEPROF_TMPDIR="+dir, "HOME="+dir, "CURL_HOME="+dir, "LC_ALL=C", "LANG=C", "LC_CTYPE=C")
		return cmd
	}
	var stdout, stderr bytes.Buffer
	first := collect()
	first.Stdout, first.Stderr = &stdout, &stderr
	require.NoError(t, first.Start())
	done := make(chan error, 1)
	go func() { done <- first.Wait() }()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first collection exited before heap fetch: %v: %s", err, stderr.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// Let the failed collection finish cleanup before the first one writes.
	output, err := collect().CombinedOutput()
	close(resume)
	firstErr := <-done
	require.NoError(t, ctx.Err())
	require.Error(t, err)
	require.Contains(t, string(output), "HTTP status 503")
	require.NoError(t, firstErr, stderr.String())
	require.Contains(t, stdout.String(), "test_function")
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Empty(t, files)
}
