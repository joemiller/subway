package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	os.Exit(m.Run())
}

// shortTempDir exists because a unix socket path is limited to 104 bytes on
// macOS, which t.TempDir can exceed.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "subway")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

type testServer struct {
	path   string
	opened []string // read only after stop
	stop   func()
}

func startServer(t *testing.T, f *forwarder, browseErr error) *testServer {
	t.Helper()
	ts := &testServer{path: filepath.Join(shortTempDir(t), "s")}
	ln, err := listen(ts.path)
	require.NoError(t, err)
	s := &server{forwards: f, browse: func(_ context.Context, rawURL string) error {
		ts.opened = append(ts.opened, rawURL)
		return browseErr
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.serve(ctx, ln) }()
	stopped := false
	ts.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		assert.NoError(t, <-done)
	}
	t.Cleanup(ts.stop)
	return ts
}

func (ts *testServer) send(t *testing.T, data string) string {
	t.Helper()
	conn, err := net.Dial("unix", ts.path)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = io.WriteString(conn, data)
	require.NoError(t, err)
	require.NoError(t, conn.(*net.UnixConn).CloseWrite())
	reply, err := io.ReadAll(conn)
	require.NoError(t, err)
	return string(reply)
}

func TestServerOpensURL(t *testing.T) {
	ts := startServer(t, nil, nil)
	assert.Equal(t, "ok\n", ts.send(t, "https://example.com/?a=b&c=d#e\n"))
	ts.stop()
	assert.Equal(t, []string{"https://example.com/?a=b&c=d#e"}, ts.opened)
}

func TestServerRejectsBadRequests(t *testing.T) {
	tests := map[string]string{
		"file URL":      "file:///etc/passwd\n",
		"flag":          "-aCalculator\n",
		"empty line":    "\n",
		"no newline":    "https://example.com/",
		"line too long": "https://example.com/" + strings.Repeat("a", maxLine-len("https://example.com/")),
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			f, m := newTestForwarder()
			ts := startServer(t, f, nil)
			reply := ts.send(t, data)
			assert.Regexp(t, "^error: [^\n]+\n$", reply)
			ts.stop()
			assert.Empty(t, ts.opened)
			assert.Zero(t, m.callCount())
		})
	}
}

func TestServerDoesNotOpenWhenForwardFails(t *testing.T) {
	f, m := newTestForwarder()
	m.set(masterGone)
	ts := startServer(t, f, nil)
	assert.Contains(t, ts.send(t, "http://localhost:3000/\n"), "error: forward port 3000")
	assert.Equal(t, "ok\n", ts.send(t, "https://example.com/\n"), "other URLs do not need the master")
	ts.stop()
	assert.Equal(t, []string{"https://example.com/"}, ts.opened)
}

func TestServerReportsBrowserFailure(t *testing.T) {
	ts := startServer(t, nil, errors.New("no\nbrowser"))
	assert.Equal(t, "error: no browser\n", ts.send(t, "https://example.com/\n"))
}

func TestShutdownRemovesSocketAndForwards(t *testing.T) {
	f, m := newTestForwarder()
	ts := startServer(t, f, nil)
	require.Equal(t, "ok\n", ts.send(t, "http://localhost:3000/\n"))
	require.True(t, m.has(3000))

	idle, err := net.Dial("unix", ts.path)
	require.NoError(t, err)
	defer func() { _ = idle.Close() }()

	start := time.Now()
	ts.stop()
	assert.Less(t, time.Since(start), readTimeout, "an idle client does not delay the shutdown")
	assert.False(t, m.has(3000))
	assert.NoFileExists(t, ts.path)
}

func TestLogsNeverContainQuery(t *testing.T) {
	logs := captureLogs(t)
	f, m := newTestForwarder()
	ts := startServer(t, f, errors.New("exit status 1"))
	ts.send(t, "https://example.com:8443/cb?code=SECRET#SECRET\n")
	ts.send(t, "https://user:SECRET@example.com/?redirect_uri=http%3A%2F%2Flocalhost%3A3000%2F%3FSECRET\n")
	ts.send(t, "http://localhost:abc/?code=SECRET\n")
	ts.send(t, "ftp://example.com/?code=SECRET\n")
	ts.send(t, "https://example.com/?code=SECRET")
	m.set(masterGone)
	ts.send(t, "http://localhost:3000/?code=SECRET\n")
	ts.stop()

	assert.NotContains(t, logs.String(), "SECRET")
	assert.Contains(t, logs.String(), "scheme=https host=example.com port=8443")
}

func TestListen(t *testing.T) {
	t.Run("socket is private", func(t *testing.T) {
		path := filepath.Join(shortTempDir(t), "s")
		ln, err := listen(path)
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})
	t.Run("regular file is left alone", func(t *testing.T) {
		path := filepath.Join(shortTempDir(t), "s")
		require.NoError(t, os.WriteFile(path, []byte("data"), 0o600))
		_, err := listen(path)
		require.ErrorContains(t, err, "not a socket")
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "data", string(data))
	})
	t.Run("stale socket is replaced", func(t *testing.T) {
		path := filepath.Join(shortTempDir(t), "s")
		old, err := net.Listen("unix", path)
		require.NoError(t, err)
		old.(*net.UnixListener).SetUnlinkOnClose(false)
		require.NoError(t, old.Close())
		require.FileExists(t, path)
		ln, err := listen(path)
		require.NoError(t, err)
		_ = ln.Close()
	})
	t.Run("live socket is not stolen", func(t *testing.T) {
		ts := startServer(t, nil, nil)
		_, err := listen(ts.path)
		require.ErrorContains(t, err, "already listening")
		assert.Equal(t, "ok\n", ts.send(t, fmt.Sprintln("https://example.com/")))
	})
}
