package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errExit = exec.Command("false").Run()

// fakeMaster behaves like an OpenSSH ControlMaster: an identical forward
// succeeds again, and cancelling an unknown forward fails.
type fakeMaster struct {
	mu       sync.Mutex
	state    masterState
	forwards map[int]bool
	calls    []string
}

type masterState int

const (
	masterUp masterState = iota
	masterGone
	masterHung
	sshBroken // ssh cannot start
)

func (m *fakeMaster) ssh(ctx context.Context, op string, port int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, op)
	if ctx.Err() != nil {
		return errNotStarted
	}
	switch m.state {
	case sshBroken:
		return errNotStarted
	case masterGone:
		return fmt.Errorf("control socket connect: no such file or directory: %w", errExit)
	case masterHung:
		m.mu.Unlock()
		<-ctx.Done()
		m.mu.Lock()
		return ctx.Err()
	}
	if op == "cancel" && !m.forwards[port] {
		return fmt.Errorf("port not forwarded: %w", errExit)
	}
	m.forwards[port] = op == "forward"
	return nil
}

// set replaces the master, which loses all forwards.
func (m *fakeMaster) set(s masterState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.state = s
	m.forwards = make(map[int]bool)
}

func (m *fakeMaster) has(port int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.forwards[port]
}

func (m *fakeMaster) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

func newTestForwarder() (*forwarder, *fakeMaster) {
	m := &fakeMaster{forwards: make(map[int]bool)}
	f := newForwarder(config{ServerTTL: 24 * time.Hour, CallbackTTL: time.Minute})
	f.ssh = m.ssh
	f.inUse = func(context.Context, int) bool { return false }
	return f, m
}

// runTicks starts the tick loop in a synctest bubble. Sleep just past a tick to
// see its effect.
func runTicks(t *testing.T, f *forwarder) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go f.run(ctx)
	time.Sleep(time.Millisecond)
}

func isTracked(t *testing.T, f *forwarder, port int) bool {
	p := f.state(port)
	require.True(t, p.lock(t.Context()))
	defer p.unlock()
	return p.tracked
}

func TestForwardReturnsAfterMasterIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		runTicks(t, f)
		require.NoError(t, f.open(t.Context(), 3000, kindServer))
		require.True(t, m.has(3000))

		m.set(masterUp)
		require.False(t, m.has(3000))
		time.Sleep(tickInterval)
		assert.True(t, m.has(3000), "replaced between two ticks")

		m.set(masterGone)
		time.Sleep(10 * tickInterval)
		m.set(masterUp)
		time.Sleep(tickInterval)
		assert.True(t, m.has(3000), "replaced after a long absence")
	})
}

func TestExpiry(t *testing.T) {
	const minute = time.Minute
	tests := []struct {
		name  string
		opens []kind // one per 30s
		alive time.Duration
	}{
		{"callback", []kind{kindCallback}, minute},
		{"server", []kind{kindServer}, 24 * time.Hour},
		{"opening again refreshes", []kind{kindCallback, kindCallback, kindCallback}, 2 * minute},
		{"callback does not shorten server", []kind{kindServer, kindCallback}, 24 * time.Hour},
		{"server extends callback", []kind{kindCallback, kindServer}, 24*time.Hour + minute/2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, m := newTestForwarder()
				runTicks(t, f)
				start := time.Now()
				for i, k := range tt.opens {
					time.Sleep(time.Until(start.Add(time.Duration(i) * minute / 2)))
					require.NoError(t, f.open(t.Context(), 3000, k))
				}
				time.Sleep(time.Until(start.Add(tt.alive - time.Second)))
				assert.True(t, m.has(3000), "still forwarded before the expiry")
				time.Sleep(time.Second + tickInterval)
				assert.False(t, m.has(3000), "cancelled after the expiry")
			})
		})
	}
}

func TestExpiredPortIsDroppedWhenCancelFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		runTicks(t, f)
		require.NoError(t, f.open(t.Context(), 3000, kindCallback))
		m.set(masterGone)
		time.Sleep(time.Minute + tickInterval)

		assert.False(t, isTracked(t, f, 3000))
		calls := m.callCount()
		time.Sleep(time.Minute)
		assert.Equal(t, calls, m.callCount(), "a dropped port causes no more ssh calls")
	})
}

func TestCancelIsRetriedAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		runTicks(t, f)
		require.NoError(t, f.open(t.Context(), 3000, kindCallback))
		m.mu.Lock()
		m.state = masterHung
		m.mu.Unlock()
		time.Sleep(2 * time.Minute)
		m.mu.Lock()
		m.state = masterUp
		m.mu.Unlock()
		require.True(t, m.has(3000))
		time.Sleep(tickInterval + sshTimeout)
		assert.False(t, m.has(3000))
		assert.False(t, isTracked(t, f, 3000))
	})
}

func TestCancelIsRetriedWhenSSHCannotStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		runTicks(t, f)
		require.NoError(t, f.open(t.Context(), 3000, kindCallback))
		m.mu.Lock()
		m.state = sshBroken
		m.mu.Unlock()
		time.Sleep(2 * time.Minute)
		require.True(t, m.has(3000))
		assert.True(t, isTracked(t, f, 3000), "the forward is still up")

		m.mu.Lock()
		m.state = masterUp
		m.mu.Unlock()
		time.Sleep(tickInterval)
		assert.False(t, m.has(3000))
		assert.False(t, isTracked(t, f, 3000))
	})
}

// A port that ssh was never asked to forward must stay untracked. Otherwise a
// later cancel could remove an identical forward that subway did not make.
func TestPortIsNotTrackedWhenSSHDidNotStart(t *testing.T) {
	t.Run("context is done before the lock", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		f, m := newTestForwarder()
		f.inUse = func(context.Context, int) bool {
			t.Error("took the lock")
			return false
		}
		for range 100 { // the lock and the context race in a select
			require.Error(t, f.open(ctx, 3000, kindServer))
		}
		assert.Zero(t, m.callCount())
		assert.False(t, isTracked(t, f, 3000))
	})
	t.Run("context is done during the in-use check", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		f, m := newTestForwarder()
		f.inUse = func(context.Context, int) bool {
			cancel()
			return false
		}
		require.ErrorIs(t, f.open(ctx, 3000, kindServer), context.Canceled)
		assert.Zero(t, m.callCount())
		assert.False(t, isTracked(t, f, 3000))
	})
	t.Run("ssh cannot start", func(t *testing.T) {
		f, m := newTestForwarder()
		m.set(sshBroken)
		require.ErrorIs(t, f.open(t.Context(), 3000, kindServer), errNotStarted)
		assert.False(t, isTracked(t, f, 3000))
	})
}

func TestSSHControlErrors(t *testing.T) {
	tests := []struct {
		name       string
		script     string
		notStarted bool
		refused    bool
	}{
		{"no ssh binary", "", true, false},
		{"exit code", "exit 255", false, true},
		{"killed by a signal", "kill -9 $$", false, false},
		{"timeout", "exec /bin/sleep 10", false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("PATH", dir)
			if tt.script != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o700))
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := sshControl("/unused")(ctx, "cancel", 3000)
			require.Error(t, err)
			assert.Equal(t, tt.notStarted, errors.Is(err, errNotStarted))
			assert.Equal(t, tt.refused, refused(err))
		})
	}
}

func TestForwardThatTimedOutIsCancelledLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		m.set(masterHung)
		require.ErrorIs(t, f.open(t.Context(), 3000, kindServer), context.DeadlineExceeded)

		// The master wakes up and acts on the old request.
		m.set(masterUp)
		require.NoError(t, m.ssh(t.Context(), "forward", 3000))
		f.tick(t.Context())
		assert.False(t, m.has(3000))
	})
}

func TestFailedForward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		m.set(masterGone)
		require.Error(t, f.open(t.Context(), 3000, kindServer))
		m.set(masterUp)
		f.tick(t.Context())
		assert.False(t, m.has(3000), "a port that never worked is not tracked")

		require.NoError(t, f.open(t.Context(), 3000, kindServer))
		m.set(masterGone)
		require.Error(t, f.open(t.Context(), 3000, kindServer))
		m.set(masterUp)
		f.tick(t.Context())
		assert.True(t, m.has(3000), "a tracked port survives a failed open")
	})
}

func TestHungMasterDoesNotBlockOpenBeyondTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		require.NoError(t, f.open(t.Context(), 3000, kindServer))
		m.set(masterHung)
		go f.tick(t.Context())
		synctest.Wait()

		start := time.Now()
		var wg sync.WaitGroup
		for _, port := range []int{3000, 3000, 3000, 4000} {
			wg.Go(func() { assert.Error(t, f.open(t.Context(), port, kindServer)) })
		}
		wg.Wait()
		assert.LessOrEqual(t, time.Since(start), sshTimeout)
	})
}

func TestShutdownIsBoundedAndCancelsForwards(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		for port := 3000; port < 3010; port++ {
			require.NoError(t, f.open(t.Context(), port, kindServer))
		}
		m.mu.Lock()
		m.state = masterHung
		m.mu.Unlock()
		start := time.Now()
		f.shutdown()
		assert.LessOrEqual(t, time.Since(start), sshTimeout)

		m.mu.Lock()
		m.state = masterUp
		m.mu.Unlock()
		f.shutdown()
		for port := 3000; port < 3010; port++ {
			assert.False(t, m.has(port))
		}
	})
}

func TestConcurrentOpenTickAndExpiry(t *testing.T) {
	f, m := newTestForwarder()
	f.callbackTTL = time.Microsecond
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				assert.NoError(t, f.open(t.Context(), 3000, kindCallback))
			}
		})
		wg.Go(func() {
			for range 200 {
				f.tick(t.Context())
			}
		})
	}
	wg.Wait()
	assert.Equal(t, isTracked(t, f, 3000), m.has(3000), "subway and the master agree")
}

func TestUntrackedListeningPortIsLeftAlone(t *testing.T) {
	for name, address := range map[string]string{"IPv4": "127.0.0.1:0", "IPv6": "[::1]:0"} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", address)
			require.NoError(t, err)
			defer func() { _ = ln.Close() }()
			port := ln.Addr().(*net.TCPAddr).Port

			f, m := newTestForwarder()
			f.inUse = portInUse
			f.callbackTTL = time.Nanosecond
			require.NoError(t, f.open(t.Context(), port, kindCallback))
			f.tick(t.Context())
			f.shutdown()
			assert.Zero(t, m.callCount())
		})
	}
}

func TestPortInUseIsFalseForFreePort(t *testing.T) {
	assert.False(t, portInUse(t.Context(), freePort(t)))
}

func TestTrackedPortTakenByStaticForward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, m := newTestForwarder()
		require.NoError(t, f.open(t.Context(), 3000, kindServer))
		m.set(masterGone)
		f.inUse = func(context.Context, int) bool { return true }
		assert.NoError(t, f.open(t.Context(), 3000, kindServer), "the URL works through the other listener")
	})
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}
