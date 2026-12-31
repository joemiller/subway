package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	readTimeout  = 5 * time.Second
	writeTimeout = 5 * time.Second
	maxLine      = 64 << 10
)

type server struct {
	forwards *forwarder // nil when no control socket is configured
	browse   func(ctx context.Context, rawURL string) error
}

func listen(path string) (net.Listener, error) {
	if err := removeStaleSocket(path); err != nil {
		return nil, err
	}
	// chmod after the bind would leave a moment in which others can connect.
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.Listen("unix", path)
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s exists and is not a socket, refusing to remove it", path)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("another daemon is already listening on %s", path)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot tell if %s is in use: %w", path, err)
	}
	return os.Remove(path)
}

// serve runs until ctx is done or ln fails, then removes the socket and the
// forwards.
func (s *server) serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	context.AfterFunc(ctx, func() { _ = ln.Close() })

	var wg sync.WaitGroup
	if s.forwards != nil {
		wg.Go(func() { s.forwards.run(ctx) })
	}

	var serveErr error
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				serveErr = err
			}
			break
		}
		wg.Go(func() { s.handle(ctx, conn) })
	}

	slog.Info("shutting down")
	cancel()
	_ = ln.Close()
	wg.Wait()
	if s.forwards != nil {
		s.forwards.shutdown()
	}
	return serveErr
}

func (s *server) handle(ctx context.Context, conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()

	line, err := bufio.NewReaderSize(conn, maxLine).ReadSlice('\n')
	switch {
	case errors.Is(err, io.EOF) && len(line) == 0:
		return // another subway checking if this socket is alive
	case errors.Is(err, bufio.ErrBufferFull):
		err = errors.New("line too long")
	case err != nil:
		err = fmt.Errorf("no complete line received: %w", err)
	default:
		err = s.open(ctx, strings.TrimSpace(string(line)))
	}

	reply := "ok"
	if err != nil {
		slog.Error("request failed", "error", err)
		reply = "error: " + strings.Join(strings.Fields(err.Error()), " ")
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := fmt.Fprintln(conn, reply); err != nil {
		slog.Warn("reply failed", "error", err)
	}
}

func (s *server) open(ctx context.Context, rawURL string) error {
	u, err := parseURL(rawURL)
	if err != nil {
		return err
	}
	if s.forwards != nil {
		if port, k, ok := neededPort(u); ok {
			if err := s.forwards.open(ctx, port, k); err != nil {
				return err
			}
		}
	}
	// The rest of the URL can hold OAuth secrets.
	slog.Info("opening URL", "scheme", u.Scheme, "host", u.Hostname(), "port", u.Port())
	return s.browse(ctx, rawURL)
}
