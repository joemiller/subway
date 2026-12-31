package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sshTimeout   = 3 * time.Second
	tickInterval = 10 * time.Second
	dialTimeout  = 500 * time.Millisecond

	// waitDelay bounds the wait for a killed command whose children still hold
	// its output open.
	waitDelay = 250 * time.Millisecond
)

var errNotStarted = errors.New("could not start ssh")

// forwarder keeps the wanted ports forwarded through an SSH ControlMaster. It
// does not remember which forwards exist: it asks for every wanted port again
// on each tick, so a new master gets them back.
type forwarder struct {
	serverTTL   time.Duration
	callbackTTL time.Duration
	ssh         func(ctx context.Context, op string, port int) error
	inUse       func(ctx context.Context, port int) bool

	mu    sync.Mutex // guards the map only, and is never held while ssh runs
	ports map[int]*portState
}

// portState is owned by whoever holds sem. A channel is used instead of a mutex
// so that waiting for it can time out. States are never removed from the map,
// otherwise two callers could hold different states for one port.
type portState struct {
	sem     chan struct{}
	tracked bool
	up      bool // the last ssh forward succeeded; only decides what to log
	expiry  time.Time
}

func newForwarder(cfg config) *forwarder {
	return &forwarder{
		serverTTL:   cfg.ServerTTL,
		callbackTTL: cfg.CallbackTTL,
		ssh:         sshControl(cfg.ControlSocket),
		inUse:       portInUse,
		ports:       make(map[int]*portState),
	}
}

func (p *portState) lock(ctx context.Context) bool {
	select {
	case p.sem <- struct{}{}:
		// select picks at random if ctx is done too.
		if ctx.Err() != nil {
			p.unlock()
			return false
		}
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *portState) unlock() { <-p.sem }

// open makes sure port is reachable and marks it as wanted. An error means that
// the URL would not work in the browser.
func (f *forwarder) open(ctx context.Context, port int, k kind) error {
	// One deadline covers both the wait for a running tick and our own ssh.
	ctx, cancel := context.WithTimeout(ctx, sshTimeout)
	defer cancel()

	p := f.state(port)
	if !p.lock(ctx) {
		return fmt.Errorf("forward port %d: timed out waiting for ssh", port)
	}
	defer p.unlock()

	log := slog.With("port", port, "kind", k)
	if !p.tracked {
		used := f.inUse(ctx, port)
		if ctx.Err() != nil {
			return fmt.Errorf("forward port %d: check if it is in use: %w", port, ctx.Err())
		}
		if used {
			log.Warn("port is already in use locally, not forwarding it")
			return nil
		}
	}

	err := f.ssh(ctx, "forward", port)
	switch {
	case err == nil:
		if !p.up {
			log.Info("port forwarded")
		}
		p.tracked, p.up = true, true
		p.extend(f.ttl(k))
		return nil
	case errors.Is(err, errNotStarted):
		// The master did not get the request.
	case !refused(err):
		// The master may still act on the request. Track a new port as already
		// expired, so that the next tick or the shutdown cancels it.
		p.tracked = true
	case p.tracked && f.inUse(ctx, port):
		p.up = false
		log.Warn("tracked port is in use locally by something else", "error", err)
		return nil
	}
	p.up = false
	return fmt.Errorf("forward port %d: %w", port, err)
}

func (f *forwarder) run(ctx context.Context) {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			f.tick(ctx)
		}
	}
}

func (f *forwarder) tick(ctx context.Context) {
	f.eachTracked(ctx, func(ctx context.Context, port int, p *portState) {
		if time.Now().Before(p.expiry) {
			f.renew(ctx, port, p)
		} else {
			f.drop(ctx, port, p)
		}
	})
}

func (f *forwarder) shutdown() {
	f.eachTracked(context.Background(), f.drop)
}

// eachTracked calls fn for all tracked ports at once, so that one ssh timeout
// bounds the whole pass.
func (f *forwarder) eachTracked(ctx context.Context, fn func(context.Context, int, *portState)) {
	ctx, cancel := context.WithTimeout(ctx, sshTimeout)
	defer cancel()

	f.mu.Lock()
	ports := maps.Clone(f.ports)
	f.mu.Unlock()

	var wg sync.WaitGroup
	for port, p := range ports {
		wg.Go(func() {
			if !p.lock(ctx) {
				return
			}
			defer p.unlock()
			if p.tracked {
				fn(ctx, port, p)
			}
		})
	}
	wg.Wait()
}

func (f *forwarder) renew(ctx context.Context, port int, p *portState) {
	err := f.ssh(ctx, "forward", port)
	if err != nil && p.up {
		slog.Warn("port forward lost, will keep trying", "port", port, "error", err)
	}
	if err == nil && !p.up {
		slog.Info("port forward restored", "port", port)
	}
	p.up = err == nil
}

func (f *forwarder) drop(ctx context.Context, port int, p *portState) {
	err := f.ssh(ctx, "cancel", port)
	if err != nil && !refused(err) {
		if p.up {
			slog.Warn("could not remove port forward, will keep trying", "port", port, "error", err)
		}
		p.up = false
		return
	}
	// A refusal means that the master is gone or does not have the forward, so
	// there is nothing left to remove.
	p.tracked, p.up, p.expiry = false, false, time.Time{}
	slog.Info("port forward removed", "port", port)
}

func (f *forwarder) state(port int) *portState {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.ports[port]
	if !ok {
		p = &portState{sem: make(chan struct{}, 1)}
		f.ports[port] = p
	}
	return p
}

func (f *forwarder) ttl(k kind) time.Duration {
	if k == kindServer {
		return f.serverTTL
	}
	return f.callbackTTL
}

func (p *portState) extend(ttl time.Duration) {
	// Round(0) drops the monotonic clock, which stops while the Mac sleeps.
	if expiry := time.Now().Round(0).Add(ttl); expiry.After(p.expiry) {
		p.expiry = expiry
	}
}

func sshControl(socket string) func(ctx context.Context, op string, port int) error {
	return func(ctx context.Context, op string, port int) error {
		spec := fmt.Sprintf("%d:localhost:%d", port, port)
		// ssh also sends the forwards that its config sets for all hosts, so a
		// cancel would remove those. -F /dev/null keeps them out.
		cmd := exec.CommandContext(ctx, "ssh", "-F", "/dev/null", "-S", socket, "-O", op, "-L", spec, "none")
		cmd.WaitDelay = waitDelay
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			return fmt.Errorf("%w: %w", errNotStarted, err)
		}
		err := cmd.Wait()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("ssh -O %s: %w", op, ctx.Err())
		}
		return fmt.Errorf("ssh -O %s: %w: %s", op, err, strings.Join(strings.Fields(out.String()), " "))
	}
}

// refused reports whether ssh ran and exited with an error. After any other
// error, the state of the forward is unknown.
func refused(err error) bool {
	exitErr, ok := errors.AsType[*exec.ExitError](err)
	return ok && exitErr.Exited()
}

// portInUse dials instead of binding, because on macOS a bind to a loopback
// address succeeds next to a wildcard listener.
func portInUse(ctx context.Context, port int) bool {
	dialer := net.Dialer{Timeout: dialTimeout}
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			_ = conn.Close()
			return true
		}
		// A listener with a full backlog does not answer.
		if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() && ctx.Err() == nil {
			return true
		}
	}
	return false
}
