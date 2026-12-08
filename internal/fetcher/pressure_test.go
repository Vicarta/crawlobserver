package fetcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pressureTestConfig(maxInFlight int) PressureConfig {
	return PressureConfig{
		MaxInFlightPerOrigin: maxInFlight,
		FailureWindow:        4,
		FailureTrigger:       2,
		InitialCooldown:      80 * time.Millisecond,
		MaximumCooldown:      160 * time.Millisecond,
		RecoverySuccesses:    2,
	}
}

func TestNormalizeRequestOriginUsesSchemeHostAndEffectivePort(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"HTTPS://EXAMPLE.com:443/a", "https://example.com:443"},
		{"https://example.com/b", "https://example.com:443"},
		{"http://example.com:080/c", "http://example.com:80"},
		{"https://[2001:db8::1]/", "https://[2001:db8::1]:443"},
		{"https://example.com:8443/", "https://example.com:8443"},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			parsed, err := url.Parse(tt.url)
			if err != nil {
				t.Fatal(err)
			}
			got, err := normalizeRequestOrigin(parsed)
			if err != nil || got != tt.want {
				t.Fatalf("normalizeRequestOrigin() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestPrimaryPressureSummaryReportsOutcomeWithoutRequestDetails(t *testing.T) {
	settings := pressureTestConfig(2)
	settings.FailureTrigger = 1
	controller := newPressureController(settings)
	f := &Fetcher{pressure: controller}
	target, err := url.Parse("https://person:secret@example.com/path?token=hidden")
	if err != nil {
		t.Fatal(err)
	}
	permit, err := controller.acquire(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	permit.complete(503, false)
	got := f.PressureSummary()
	if len(got) != 1 || got[0].Origin != "https://example.com:443" || got[0].Requests != 1 ||
		got[0].PeakInFlight != 1 || got[0].ServerErrors != 1 || got[0].Cooldowns != 1 || got[0].LastReason != "http_5xx" {
		t.Fatalf("unexpected origin pressure evidence: %+v", got)
	}
}

func TestPrimaryPressureCooldownDoesNotConsumeNetworkTimeout(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html>ready</html>")
	}))
	defer server.Close()
	cfg := pressureTestConfig(1)
	cfg.FailureTrigger = 1
	cfg.InitialCooldown, cfg.MaximumCooldown = 200*time.Millisecond, 200*time.Millisecond
	f := New("PressureTest/1.0", 80*time.Millisecond, 1024, DialOptions{AllowPrivateIPs: true}, "", cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if got := f.FetchWithContext(ctx, server.URL, 0, ""); got.StatusCode != 503 {
		t.Fatalf("first response = %+v", got)
	}
	if got := f.FetchWithContext(ctx, server.URL, 0, ""); got.StatusCode != 200 || got.Error != "" {
		t.Fatalf("cooldown created a fetch timeout: %+v", got)
	}
}

func TestPrimaryPressureCapsPerOriginAndKeepsOriginsIndependent(t *testing.T) {
	started := make(chan struct{}, 8)
	release := make(chan struct{}, 8)
	var inFlight, peak atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current := inFlight.Add(1)
		updatePeak(&peak, current)
		defer inFlight.Add(-1)
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html><body>ok</body></html>")
	}))
	defer server.Close()

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html><body>other origin</body></html>")
	}))
	defer other.Close()

	f := New("PressureTest/1.0", 3*time.Second, 1024, DialOptions{AllowPrivateIPs: true}, "", pressureTestConfig(2))
	results := make(chan *FetchResult, 4)
	for i := 0; i < 4; i++ {
		go func(i int) {
			results <- f.Fetch(server.URL+fmt.Sprintf("/page-%d", i), 0, "")
		}(i)
	}

	waitForSignals(t, started, 2)
	select {
	case <-started:
		t.Fatal("more than two requests entered one origin")
	case <-time.After(30 * time.Millisecond):
	}

	otherResult := f.Fetch(other.URL+"/page", 0, "")
	if otherResult.Error != "" {
		t.Fatalf("unrelated origin fetch failed: %s", otherResult.Error)
	}

	release <- struct{}{}
	waitForSignals(t, started, 1)
	for i := 0; i < 4; i++ {
		release <- struct{}{}
	}
	for i := 0; i < 4; i++ {
		select {
		case result := <-results:
			if result.Error != "" {
				t.Errorf("page fetch failed: %s", result.Error)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for page fetches")
		}
	}
	if got := peak.Load(); got > 2 {
		t.Fatalf("peak in-flight requests = %d, want <= 2", got)
	}
}

func TestPrimaryPressureIncludesRedirectHopsAndIgnoresUnmarkedClientRequests(t *testing.T) {
	started := make(chan struct{}, 4)
	release := make(chan struct{}, 4)
	var inFlight, peak atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/final" {
			_, _ = fmt.Fprint(w, "auxiliary request")
			return
		}
		current := inFlight.Add(1)
		updatePeak(&peak, current)
		defer inFlight.Add(-1)
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, "<html><body>final</body></html>")
	}))
	defer target.Close()

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/final", http.StatusFound)
	}))
	defer source.Close()

	f := New("PressureTest/1.0", 3*time.Second, 1024, DialOptions{AllowPrivateIPs: true}, "", pressureTestConfig(1))
	results := make(chan *FetchResult, 2)
	for i := 0; i < 2; i++ {
		go func(i int) {
			results <- f.Fetch(source.URL+fmt.Sprintf("/redirect-%d", i), 0, "")
		}(i)
	}
	waitForSignals(t, started, 1)

	response, err := f.Client().Get(target.URL + "/aux")
	if err != nil {
		t.Fatalf("unmarked client request was unexpectedly gated: %v", err)
	}
	_ = response.Body.Close()
	select {
	case <-started:
		t.Fatal("second redirect hop exceeded the target-origin cap")
	case <-time.After(25 * time.Millisecond):
	}

	release <- struct{}{}
	waitForSignals(t, started, 1)
	release <- struct{}{}
	for i := 0; i < 2; i++ {
		select {
		case result := <-results:
			if result.Error != "" || result.StatusCode != http.StatusOK {
				t.Errorf("redirected fetch = status %d, error %q", result.StatusCode, result.Error)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for redirected fetches")
		}
	}
	if got := peak.Load(); got > 1 {
		t.Fatalf("target-origin peak = %d, want <= 1", got)
	}
}

func TestPrimaryPressureCooldownIsBoundedOriginScopedAndRecovers(t *testing.T) {
	config := pressureTestConfig(1)
	config.FailureWindow = 4
	config.FailureTrigger = 2
	controller := newPressureController(config)
	badURL, _ := url.Parse("https://bad.example.test/one")
	otherURL, _ := url.Parse("https://healthy.example.test/one")

	first, err := controller.acquire(context.Background(), badURL)
	if err != nil {
		t.Fatal(err)
	}
	first.complete(0, true)
	second, err := controller.acquire(context.Background(), badURL)
	if err != nil {
		t.Fatal(err)
	}
	second.complete(http.StatusServiceUnavailable, false)

	startedAt := time.Now()
	thirdCh := make(chan *pressurePermit, 1)
	go func() {
		permit, _ := controller.acquire(context.Background(), badURL)
		thirdCh <- permit
	}()
	other, err := controller.acquire(context.Background(), otherURL)
	if err != nil {
		t.Fatalf("healthy origin was held by another origin's cooldown: %v", err)
	}
	other.complete(http.StatusOK, false)
	select {
	case <-thirdCh:
		t.Fatal("same-origin request bypassed its cooldown")
	case <-time.After(30 * time.Millisecond):
	}
	third := <-thirdCh
	firstCooldownWait := time.Since(startedAt)
	if firstCooldownWait < 50*time.Millisecond || firstCooldownWait > 300*time.Millisecond {
		t.Fatalf("initial cooldown wait = %v, want approximately 80ms", firstCooldownWait)
	}
	third.complete(http.StatusInternalServerError, false)

	startedAt = time.Now()
	fourth, err := controller.acquire(context.Background(), badURL)
	if err != nil {
		t.Fatal(err)
	}
	secondCooldownWait := time.Since(startedAt)
	if secondCooldownWait < 120*time.Millisecond || secondCooldownWait > 400*time.Millisecond {
		t.Fatalf("increased cooldown wait = %v, want approximately 160ms", secondCooldownWait)
	}
	fourth.complete(http.StatusTooManyRequests, false)
	fifth, err := controller.acquire(context.Background(), badURL)
	if err != nil {
		t.Fatal(err)
	}
	fifth.complete(http.StatusOK, false)
	sixth, err := controller.acquire(context.Background(), badURL)
	if err != nil {
		t.Fatal(err)
	}
	sixth.complete(http.StatusOK, false)

	controller.mu.Lock()
	state := controller.states["https://bad.example.test:443"]
	level := state.cooldownLevel
	controller.mu.Unlock()
	if level != 1 {
		t.Fatalf("cooldown recovery level = %d, want one step down from 2", level)
	}
}

func TestPrimaryPressureCancellationDoesNotLeakPermit(t *testing.T) {
	controller := newPressureController(pressureTestConfig(1))
	target, _ := url.Parse("http://example.test/page")
	first, err := controller.acquire(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := controller.acquire(ctx, target); err == nil || !strings.Contains(err.Error(), "deadline exceeded") {
		t.Fatalf("waiting acquire error = %v, want context deadline exceeded", err)
	}
	first.complete(http.StatusOK, false)
	if _, err := controller.acquire(context.Background(), target); err != nil {
		t.Fatalf("permit was leaked after cancellation: %v", err)
	}
}

func TestPrimaryPressureMinimumStartInterval(t *testing.T) {
	config := pressureTestConfig(1)
	config.MinimumStartInterval = 45 * time.Millisecond
	controller := newPressureController(config)
	target, _ := url.Parse("http://example.test/page")
	first, err := controller.acquire(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	first.complete(http.StatusOK, false)

	startedAt := time.Now()
	second, err := controller.acquire(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	wait := time.Since(startedAt)
	if wait < 30*time.Millisecond || wait > 250*time.Millisecond {
		t.Fatalf("start interval wait = %v, want approximately 45ms", wait)
	}
	second.complete(http.StatusOK, false)
}

func updatePeak(peak *atomic.Int64, current int64) {
	for {
		old := peak.Load()
		if current <= old || peak.CompareAndSwap(old, current) {
			return
		}
	}
}

func waitForSignals(t *testing.T, signals <-chan struct{}, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		select {
		case <-signals:
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for signal %d of %d", i+1, count)
		}
	}
}
