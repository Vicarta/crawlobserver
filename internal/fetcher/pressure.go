package fetcher

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/config"
)

// PressureConfig controls concurrency and adaptive cooldown for primary page
// requests. Auxiliary HTTP clients do not use this policy.
type PressureConfig struct {
	MaxInFlightPerOrigin int
	MinimumStartInterval time.Duration
	FailureWindow        int
	FailureTrigger       int
	InitialCooldown      time.Duration
	MaximumCooldown      time.Duration
	RecoverySuccesses    int
}

type pressureController struct {
	config  PressureConfig
	mu      sync.Mutex
	states  map[string]*originPressureState
	waiters atomic.Int64
}

type originPressureState struct {
	stats          config.PrimaryRequestPressureObservation
	inFlight       int
	nextStart      time.Time
	cooldownUntil  time.Time
	cooldownLevel  int
	recentFailures []bool
	recentCount    int
	failureCount   int
	successStreak  int
	changed        chan struct{}
}

type pressurePermit struct {
	controller *pressureController
	state      *originPressureState
	once       sync.Once
}

type primaryPressureRequestKey struct{}

type primaryPressureTransport struct {
	base       http.RoundTripper
	controller *pressureController
	timeout    time.Duration
}

type pressureResponseBody struct {
	ioReadCloser
	permit   *pressurePermit
	cancel   context.CancelFunc
	status   int
	timedOut atomic.Bool
	once     sync.Once
}

type ioReadCloser interface {
	Read([]byte) (int, error)
	Close() error
}

func newPressureController(cfg PressureConfig) *pressureController {
	return &pressureController{
		config: cfg,
		states: make(map[string]*originPressureState),
	}
}

func (t *primaryPressureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Context().Value(primaryPressureRequestKey{}) != true {
		return t.base.RoundTrip(req)
	}
	permit, err := t.controller.acquire(req.Context(), req.URL)
	if err != nil {
		return nil, err
	}
	networkContext, cancel := context.WithCancel(req.Context())
	if t.timeout > 0 {
		cancel()
		networkContext, cancel = context.WithTimeout(req.Context(), t.timeout)
	}
	resp, err := t.base.RoundTrip(req.Clone(networkContext))
	if err != nil {
		permit.complete(0, isTimeoutError(err))
		cancel()
		return nil, err
	}
	if resp.Body == nil {
		resp.Body = http.NoBody
	}
	resp.Body = &pressureResponseBody{
		ioReadCloser: resp.Body,
		permit:       permit,
		cancel:       cancel,
		status:       resp.StatusCode,
	}
	return resp, nil
}

func (b *pressureResponseBody) Read(p []byte) (int, error) {
	n, err := b.ioReadCloser.Read(p)
	if isTimeoutError(err) {
		b.timedOut.Store(true)
	}
	return n, err
}

func (b *pressureResponseBody) Close() error {
	var closeErr error
	b.once.Do(func() {
		defer b.cancel()
		closeErr = b.ioReadCloser.Close()
		b.permit.complete(b.status, b.timedOut.Load() || isTimeoutError(closeErr))
	})
	return closeErr
}

func (c *pressureController) acquire(ctx context.Context, target *url.URL) (*pressurePermit, error) {
	started := time.Now()
	origin, err := normalizeRequestOrigin(target)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	state := c.stateLocked(origin)
	c.mu.Unlock()
	waiting := false
	defer func() {
		if waiting {
			c.waiters.Add(-1)
		}
	}()

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		now := time.Now()
		readyAt := laterTime(state.nextStart, state.cooldownUntil)
		if state.inFlight < c.config.MaxInFlightPerOrigin && !readyAt.After(now) {
			state.inFlight++
			state.stats.PeakInFlight = max(state.stats.PeakInFlight, state.inFlight)
			state.stats.Requests++
			waited := now.Sub(started).Milliseconds()
			state.stats.WaitMS += waited
			state.stats.MaxWaitMS = max(state.stats.MaxWaitMS, waited)
			if c.config.MinimumStartInterval > 0 {
				state.nextStart = now.Add(c.config.MinimumStartInterval)
			}
			c.mu.Unlock()
			return &pressurePermit{controller: c, state: state}, nil
		}
		changed := state.changed
		wait := readyAt.Sub(now)
		c.mu.Unlock()
		if !waiting {
			c.waiters.Add(1)
			waiting = true
		}

		if wait <= 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-changed:
			}
			continue
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return nil, ctx.Err()
		case <-changed:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
		case <-timer.C:
		}
	}
}

func (f *Fetcher) WaitingForOrigin() bool {
	return f != nil && f.pressure != nil && f.pressure.waiters.Load() > 0
}

func (c *pressureController) stateLocked(origin string) *originPressureState {
	state := c.states[origin]
	if state == nil {
		state = &originPressureState{
			stats:          config.PrimaryRequestPressureObservation{Origin: origin},
			recentFailures: make([]bool, c.config.FailureWindow),
			changed:        make(chan struct{}),
		}
		c.states[origin] = state
	}
	return state
}

func (p *pressurePermit) complete(status int, timedOut bool) {
	p.once.Do(func() {
		c := p.controller
		c.mu.Lock()
		state := p.state
		if state.inFlight > 0 {
			state.inFlight--
		}
		serverError := status >= 500 && status <= 599
		failure := timedOut || serverError
		success := !timedOut && status >= http.StatusOK && status < http.StatusBadRequest
		if serverError {
			state.stats.ServerErrors++
		}
		if timedOut {
			state.stats.Timeouts++
		}
		previousCooldowns := state.stats.Cooldowns
		previousLevel := state.cooldownLevel
		c.recordOutcomeLocked(state, failure, success)
		if state.cooldownLevel > previousLevel {
			state.stats.Cooldowns = previousCooldowns + 1
			state.stats.LastReason = "http_5xx"
			if timedOut {
				state.stats.LastReason = "timeout"
			}
			applog.Warnf("crawler", "Origin pressure cooldown: origin=%s reason=%s level=%d", state.stats.Origin, state.stats.LastReason, state.cooldownLevel)
		} else if state.cooldownLevel < previousLevel {
			applog.Infof("crawler", "Origin pressure recovered: origin=%s level=%d", state.stats.Origin, state.cooldownLevel)
		}
		close(state.changed)
		state.changed = make(chan struct{})
		c.mu.Unlock()
	})
}

func (f *Fetcher) PressureSummary() []config.PrimaryRequestPressureObservation {
	if f == nil || f.pressure == nil {
		return nil
	}
	c := f.pressure
	c.mu.Lock()
	rows := make([]config.PrimaryRequestPressureObservation, 0, len(c.states))
	for _, state := range c.states {
		if state.stats.Requests > 0 {
			rows = append(rows, state.stats)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(rows, func(a, b config.PrimaryRequestPressureObservation) int {
		if a.Cooldowns != b.Cooldowns {
			if a.Cooldowns > b.Cooldowns {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Origin, b.Origin)
	})
	return rows[:min(20, len(rows))]
}

func (c *pressureController) recordOutcomeLocked(state *originPressureState, failure, success bool) {
	if state.recentCount == len(state.recentFailures) {
		if state.recentFailures[0] {
			state.failureCount--
		}
		copy(state.recentFailures, state.recentFailures[1:])
		state.recentCount--
	}
	state.recentFailures[state.recentCount] = failure
	state.recentCount++
	if failure {
		state.failureCount++
		state.successStreak = 0
		if state.failureCount >= c.config.FailureTrigger && !state.cooldownUntil.After(time.Now()) {
			state.cooldownLevel++
			state.cooldownUntil = time.Now().Add(c.cooldownDuration(state.cooldownLevel))
		}
		return
	}
	if !success {
		state.successStreak = 0
		return
	}

	state.successStreak++
	if state.cooldownLevel > 0 && state.successStreak >= c.config.RecoverySuccesses {
		state.cooldownLevel--
		state.successStreak = 0
		state.failureCount = 0
		state.recentCount = 0
		for i := range state.recentFailures {
			state.recentFailures[i] = false
		}
	}
}

func (c *pressureController) cooldownDuration(level int) time.Duration {
	delay := c.config.InitialCooldown
	for step := 1; step < level && delay < c.config.MaximumCooldown; step++ {
		if delay > c.config.MaximumCooldown/2 {
			return c.config.MaximumCooldown
		}
		delay *= 2
	}
	if delay > c.config.MaximumCooldown {
		return c.config.MaximumCooldown
	}
	return delay
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func normalizeRequestOrigin(target *url.URL) (string, error) {
	if target == nil {
		return "", errors.New("request URL is missing")
	}
	scheme := strings.ToLower(target.Scheme)
	host := strings.ToLower(target.Hostname())
	if host == "" || (scheme != "http" && scheme != "https") {
		return "", fmt.Errorf("invalid HTTP origin %q", target.String())
	}
	port := target.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	} else if numericPort, err := strconv.Atoi(port); err == nil {
		port = strconv.Itoa(numericPort)
	}
	return scheme + "://" + net.JoinHostPort(host, port), nil
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}
