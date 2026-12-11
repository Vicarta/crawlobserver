package crawler

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
)

// newTestManager creates a Manager with manually initialized fields,
// bypassing NewManager so we don't need a real store.
func newTestManager(maxSessions int) *Manager {
	if maxSessions <= 0 {
		maxSessions = 20
	}
	return &Manager{
		engines:    make(map[string]*Engine),
		lastErrors: make(map[string]string),
		cfg:        &config.Config{},
		sem:        make(chan struct{}, maxSessions),
		queuedSet:  make(map[string]bool),
	}
}

func TestApplySavedCrawlerConfigLinkPositionOptIn(t *testing.T) {
	tests := []struct {
		name       string
		current    bool
		saved      bool
		newSession bool
		want       bool
	}{
		{name: "existing session requires both opt-ins", current: true, saved: true, want: true},
		{name: "process opt-out disables existing session", current: false, saved: true, want: false},
		{name: "existing session opt-out stays disabled", current: true, saved: false, want: false},
		{name: "new full recrawl uses current opt-in", current: true, saved: false, newSession: true, want: true},
		{name: "new full recrawl respects process opt-out", current: false, saved: true, newSession: true, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Crawler: config.CrawlerConfig{StoreLinkPosition: tt.current}}
			applySavedCrawlerConfig(cfg, config.CrawlerConfig{StoreLinkPosition: tt.saved}, tt.newSession)
			if cfg.Crawler.StoreLinkPosition != tt.want {
				t.Errorf("StoreLinkPosition = %t, want %t", cfg.Crawler.StoreLinkPosition, tt.want)
			}
		})
	}
}

func TestRestoreSavedCrawlerConfigLinkPositionOptIn(t *testing.T) {
	tests := []struct {
		name             string
		serialized       string
		newSession       bool
		wantLinkPosition bool
		wantMaxPages     int
		wantStoreHTML    bool
	}{
		{name: "empty existing session config disables opt-in", wantLinkPosition: false, wantMaxPages: 77, wantStoreHTML: true},
		{name: "empty object preserves process defaults", serialized: `{}`, wantLinkPosition: false, wantMaxPages: 77, wantStoreHTML: true},
		{name: "null config preserves process defaults", serialized: `null`, wantLinkPosition: false, wantMaxPages: 77, wantStoreHTML: true},
		{name: "malformed existing session config disables opt-in", serialized: `{"crawler":`, wantLinkPosition: false, wantMaxPages: 77, wantStoreHTML: true},
		{name: "malformed full recrawl keeps process config", serialized: `{"crawler":`, newSession: true, wantLinkPosition: true, wantMaxPages: 77, wantStoreHTML: true},
		{name: "legacy saved config without flag stays opt-out", serialized: `{"Crawler":{"MaxPages":23,"StoreHTML":false}}`, wantLinkPosition: false, wantMaxPages: 23, wantStoreHTML: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Crawler: config.CrawlerConfig{
				MaxPages:          77,
				StoreHTML:         true,
				StoreLinkPosition: true,
			}}
			restoreSavedCrawlerConfig(cfg, tt.serialized, tt.newSession)
			if cfg.Crawler.StoreLinkPosition != tt.wantLinkPosition {
				t.Errorf("StoreLinkPosition = %t, want %t", cfg.Crawler.StoreLinkPosition, tt.wantLinkPosition)
			}
			if cfg.Crawler.MaxPages != tt.wantMaxPages {
				t.Errorf("MaxPages = %d, want %d", cfg.Crawler.MaxPages, tt.wantMaxPages)
			}
			if cfg.Crawler.StoreHTML != tt.wantStoreHTML {
				t.Errorf("StoreHTML = %t, want %t", cfg.Crawler.StoreHTML, tt.wantStoreHTML)
			}
		})
	}
}

func TestApplyPreservedCrawlerConfigKeepsFullBaselineAndRefreshesSitemap(t *testing.T) {
	pressure := config.PrimaryRequestPressureConfig{MaxInFlightPerOrigin: 4, FailureWindow: 12, FailureTrigger: 2, InitialCooldown: 3, MaximumCooldown: 9, RecoverySuccesses: 2}
	currentCloudflare := config.CloudflareConfig{
		Enabled: true, Resolver: "api", APIURL: "https://current.test/solve", APIKey: "runtime-key",
		SolveTimeout: 30, MaxHoldURLs: 11,
	}
	cfg := &config.Config{Crawler: config.CrawlerConfig{
		AllowPrivateIPs: false, SourceIP: "198.51.100.8", ForceIPv4: true,
		Cloudflare: currentCloudflare, PrimaryRequestPressure: pressure,
	}}
	saved := config.CrawlerConfig{
		MaxPages: 777, MaxDepth: 8, Workers: 50, CrawlScope: "domain",
		StoreHTML: true, StoreLinkPosition: true, CrawlSitemapOnly: false,
		FetchSitemaps: boolPtr(false), FollowJSLinks: true, MeasureCWV: true,
		ExcludePatterns: []string{"/private/"},
		AllowPrivateIPs: true, SourceIP: "203.0.113.55", ForceIPv4: false,
		Cloudflare:             config.CloudflareConfig{Enabled: false, Resolver: "old", APIURL: "https://old.test", APIKey: "historical-secret"},
		PrimaryRequestPressure: config.PrimaryRequestPressureConfig{MaxInFlightPerOrigin: 9},
	}
	applyPreservedCrawlerConfig(cfg, saved, boolPtr(true), false)
	applyCrawlGuardrails(&cfg.Crawler, 8)
	got := cfg.Crawler
	if got.MaxPages != 777 || got.MaxDepth != 8 || got.Workers != 8 || got.CrawlScope != "domain" ||
		!got.StoreHTML || !got.StoreLinkPosition || !got.FollowJSLinks || !got.MeasureCWV ||
		got.FetchSitemaps == nil || !*got.FetchSitemaps || got.Cloudflare.APIKey != "runtime-key" {
		t.Fatalf("preserved crawler config = %#v", got)
	}
	if len(got.ExcludePatterns) != 1 || got.ExcludePatterns[0] != "/private/" {
		t.Fatalf("preserved exclude patterns = %#v", got.ExcludePatterns)
	}
	if got.AllowPrivateIPs || got.SourceIP != "198.51.100.8" || !got.ForceIPv4 || got.Cloudflare != currentCloudflare || got.PrimaryRequestPressure != pressure {
		t.Fatalf("runtime network and request policy = %#v", got)
	}
}

func TestApplyCrawlGuardrailsDefaultsUnsetPageLimit(t *testing.T) {
	cfg := config.CrawlerConfig{Workers: 10}
	applyCrawlGuardrails(&cfg, 0)
	if cfg.Workers != 10 || cfg.MaxPages != defaultMaxPages {
		t.Fatalf("crawl guardrails = workers %d, max pages %d", cfg.Workers, cfg.MaxPages)
	}
}

func TestPromoteNextKeepsQueuedEntryWhenSemaphoreWasTaken(t *testing.T) {
	manager := newTestManager(1)
	manager.sem <- struct{}{}
	engine := NewEngine(&config.Config{Crawler: config.CrawlerConfig{Workers: 1}}, nil)
	manager.queue = []queuedCrawl{{sessionID: "queued-session", engine: engine, seeds: []string{"https://example.test/"}}}
	manager.queuedSet["queued-session"] = true

	manager.promoteNext()
	if !manager.IsQueued("queued-session") || manager.IsRunning("queued-session") {
		t.Fatalf("semaphore contention lost queued visibility: queued=%v running=%v", manager.IsQueued("queued-session"), manager.IsRunning("queued-session"))
	}
}

func TestStartCrawlSerializesPreservedFullConfigAfterRequestDefaultsAndCaps(t *testing.T) {
	manager := newTestManager(1)
	manager.cfg.Crawler = config.CrawlerConfig{
		Workers: 8, MaxWorkers: 4, MaxPages: 500, Timeout: 2 * time.Second,
		MaxBodySize: 1024 * 1024, UserAgent: "runtime-agent", SourceIP: "198.51.100.8",
		ForceIPv4: true, AllowPrivateIPs: false,
		DiscoveryBudget:        intPtr(31),
		Cloudflare:             config.CloudflareConfig{Enabled: true, Resolver: "api", APIURL: "https://runtime.test/solve", APIKey: "runtime-secret", MaxHoldURLs: 11},
		PrimaryRequestPressure: config.DefaultPrimaryRequestPressureConfig(),
	}
	manager.sem <- struct{}{}

	saved := config.CrawlerConfig{
		Workers: 20, MaxPages: 777, MaxDepth: 8, Timeout: 3 * time.Second,
		MaxBodySize: 2 * 1024 * 1024, UserAgent: "baseline-agent", CrawlScope: "domain",
		StoreHTML: true, CheckExternalLinks: boolPtr(false), ExternalLinkWorkers: 11,
		CheckPageResources: boolPtr(false), ResourceWorkers: 9, FollowJSLinks: true,
		MeasureCWV: true, ExtractorSetID: "baseline-extractor", FetchSitemaps: boolPtr(true),
		AllowPrivateIPs: true, SourceIP: "203.0.113.55", ForceIPv4: false,
		Cloudflare: config.CloudflareConfig{Enabled: false, Resolver: "old", APIURL: "https://old.test/solve", APIKey: "historical-secret"},
	}
	projectID := "project-test"
	pressure := config.PrimaryRequestPressureConfig{
		MaxInFlightPerOrigin: 7, MinimumStartInterval: 75 * time.Millisecond,
		FailureWindow: 10, FailureTrigger: 2, InitialCooldown: 3 * time.Second,
		MaximumCooldown: 9 * time.Second, RecoverySuccesses: 2,
	}
	sessionID, err := manager.StartCrawl(CrawlRequest{
		Seeds: []string{"https://example.test/"}, ProjectID: &projectID,
		PreservedCfg: &saved, FetchSitemaps: boolPtr(true), PrimaryRequestPressure: &pressure,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(manager.queue) != 1 || manager.queue[0].sessionID != sessionID {
		t.Fatalf("queued sessions = %#v", manager.queue)
	}
	var serialized struct {
		Crawler config.CrawlerConfig
	}
	if err := json.Unmarshal([]byte(manager.queue[0].engine.session.ToStorageRow().Config), &serialized); err != nil {
		t.Fatal(err)
	}
	got := serialized.Crawler
	if got.QualityLinkMetricRevision != config.QualityLinkMetricRevisionDistinctDestinations {
		t.Fatalf("quality link metric revision = %q, want %q", got.QualityLinkMetricRevision, config.QualityLinkMetricRevisionDistinctDestinations)
	}
	if got.Workers != 4 || got.MaxPages != 777 || got.MaxDepth != 8 || got.UserAgent != "baseline-agent" || got.CrawlScope != "domain" {
		t.Fatalf("saved profile/limits were not preserved and capped: %#v", got)
	}
	if got.DiscoveryBudget != nil {
		t.Fatalf("Delta discovery budget leaked into preserved full crawl: %#v", got.DiscoveryBudget)
	}
	if !got.StoreHTML || got.CheckExternalLinks == nil || *got.CheckExternalLinks || got.ExternalLinkWorkers != 11 ||
		got.CheckPageResources == nil || *got.CheckPageResources || got.ResourceWorkers != 9 ||
		!got.FollowJSLinks || !got.MeasureCWV || got.ExtractorSetID != "baseline-extractor" {
		t.Fatalf("saved collection config was overwritten by zero-value request defaults: %#v", got)
	}
	if got.AllowPrivateIPs || got.SourceIP != "198.51.100.8" || !got.ForceIPv4 ||
		!got.Cloudflare.Enabled || got.Cloudflare.Resolver != "api" || got.Cloudflare.APIURL != "https://runtime.test/solve" ||
		got.Cloudflare.MaxHoldURLs != 11 || got.Cloudflare.APIKey != "" || got.PrimaryRequestPressure != pressure {
		t.Fatalf("runtime policy was not applied to serialized config: %#v", got)
	}
}

func TestStartCrawlDoesNotStampDeltaQualityLinkMetric(t *testing.T) {
	manager := newTestManager(1)
	manager.sem <- struct{}{}
	projectID := "project-delta"
	_, err := manager.StartCrawl(CrawlRequest{
		Seeds: []string{"https://example.test/"}, ProjectID: &projectID,
		Label: "Daily Delta Crawl", DeltaPlannedPages: 10, DeltaPlan: &config.DeltaPlanConfig{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Crawler config.CrawlerConfig
	}
	if err := json.Unmarshal([]byte(manager.queue[0].engine.session.ToStorageRow().Config), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Crawler.QualityLinkMetricRevision != "" {
		t.Fatalf("Daily Delta got Full-only quality link metric revision %q", saved.Crawler.QualityLinkMetricRevision)
	}
}

func TestStartCrawlSchedulesSitemapsOnlyForFreshFullCrawls(t *testing.T) {
	tests := []struct {
		name      string
		request   CrawlRequest
		wantFetch bool
		wantQueue bool
	}{
		{
			name:      "full crawl",
			request:   CrawlRequest{Seeds: []string{"https://example.test/"}, Label: "Full Crawl", FetchSitemaps: boolPtr(true)},
			wantFetch: true,
			wantQueue: true,
		},
		{
			name:      "daily delta label",
			request:   CrawlRequest{Seeds: []string{"https://example.test/"}, Label: "Daily Delta Crawl", FetchSitemaps: boolPtr(true)},
			wantFetch: true,
		},
		{
			name:      "delta plan",
			request:   CrawlRequest{Seeds: []string{"https://example.test/"}, DeltaPlan: &config.DeltaPlanConfig{}, FetchSitemaps: boolPtr(true)},
			wantFetch: true,
		},
		{
			name:      "sitemap only",
			request:   CrawlRequest{Seeds: []string{"https://example.test/"}, CrawlSitemapOnly: true, FetchSitemaps: boolPtr(false)},
			wantFetch: true,
		},
		{
			name:    "fetch disabled",
			request: CrawlRequest{Seeds: []string{"https://example.test/"}, Label: "Full Crawl", FetchSitemaps: boolPtr(false)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manager := newTestManager(1)
			manager.sem <- struct{}{}
			if _, err := manager.StartCrawl(tt.request); err != nil {
				t.Fatalf("StartCrawl() error = %v", err)
			}
			if len(manager.queue) != 1 {
				t.Fatalf("queued crawls = %d, want 1", len(manager.queue))
			}
			engine := manager.queue[0].engine
			if engine.fetchSitemaps != tt.wantFetch || engine.scheduleSitemaps != tt.wantQueue {
				t.Fatalf("sitemap modes fetch=%t schedule=%t, want fetch=%t schedule=%t", engine.fetchSitemaps, engine.scheduleSitemaps, tt.wantFetch, tt.wantQueue)
			}
		})
	}
}

func TestApplyStoreLinkPositionRequestOverride(t *testing.T) {
	tests := []struct {
		name     string
		current  bool
		override *bool
		want     bool
	}{
		{name: "omitted request keeps default off", want: false},
		{name: "omitted request keeps default on", current: true, want: true},
		{name: "explicit true", override: boolPtr(true), want: true},
		{name: "explicit false", current: true, override: boolPtr(false), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.CrawlerConfig{StoreLinkPosition: tt.current}
			applyStoreLinkPositionOverride(&cfg, tt.override)
			if cfg.StoreLinkPosition != tt.want {
				t.Errorf("StoreLinkPosition = %t, want %t", cfg.StoreLinkPosition, tt.want)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// NewManager
// ---------------------------------------------------------------------------

func TestNewManagerSemaphoreCapacity(t *testing.T) {
	cfg := &config.Config{}
	cfg.Crawler.MaxConcurrentSessions = 5
	m := NewManager(cfg, nil)
	if cap(m.sem) != 5 {
		t.Fatalf("expected sem capacity 5, got %d", cap(m.sem))
	}
}

func TestNewManagerDefaultCapacity(t *testing.T) {
	cfg := &config.Config{}
	cfg.Crawler.MaxConcurrentSessions = 0 // should default to 20
	m := NewManager(cfg, nil)
	if cap(m.sem) != 20 {
		t.Fatalf("expected sem capacity 20, got %d", cap(m.sem))
	}
}

// ---------------------------------------------------------------------------
// dequeue
// ---------------------------------------------------------------------------

func TestDequeueExisting(t *testing.T) {
	m := newTestManager(5)
	// Manually populate queue with 3 items.
	m.queue = []queuedCrawl{
		{sessionID: "aaa"},
		{sessionID: "bbb"},
		{sessionID: "ccc"},
	}
	m.queuedSet["aaa"] = true
	m.queuedSet["bbb"] = true
	m.queuedSet["ccc"] = true

	ok := m.dequeue("bbb")
	if !ok {
		t.Fatal("dequeue should return true for existing item")
	}
	if len(m.queue) != 2 {
		t.Fatalf("expected queue length 2, got %d", len(m.queue))
	}
	if m.queuedSet["bbb"] {
		t.Fatal("bbb should be removed from queuedSet")
	}
	// Verify remaining order.
	if m.queue[0].sessionID != "aaa" || m.queue[1].sessionID != "ccc" {
		t.Fatalf("unexpected queue order: %v, %v", m.queue[0].sessionID, m.queue[1].sessionID)
	}
}

func TestDequeueNotFound(t *testing.T) {
	m := newTestManager(5)
	m.queue = []queuedCrawl{{sessionID: "aaa"}}
	m.queuedSet["aaa"] = true

	ok := m.dequeue("zzz")
	if ok {
		t.Fatal("dequeue should return false for non-existent item")
	}
	if len(m.queue) != 1 {
		t.Fatal("queue should remain unchanged")
	}
}

func TestDequeueEmpty(t *testing.T) {
	m := newTestManager(5)
	ok := m.dequeue("anything")
	if ok {
		t.Fatal("dequeue on empty queue should return false")
	}
}

// ---------------------------------------------------------------------------
// IsQueued
// ---------------------------------------------------------------------------

func TestIsQueued(t *testing.T) {
	m := newTestManager(5)
	m.queuedSet["abc"] = true

	if !m.IsQueued("abc") {
		t.Fatal("IsQueued should return true for existing ID")
	}
	if m.IsQueued("xyz") {
		t.Fatal("IsQueued should return false for unknown ID")
	}
}

// ---------------------------------------------------------------------------
// QueuedSessions
// ---------------------------------------------------------------------------

func TestQueuedSessions(t *testing.T) {
	m := newTestManager(5)
	m.queue = []queuedCrawl{
		{sessionID: "first"},
		{sessionID: "second"},
		{sessionID: "third"},
	}
	m.queuedSet["first"] = true
	m.queuedSet["second"] = true
	m.queuedSet["third"] = true

	ids := m.QueuedSessions()
	if len(ids) != 3 {
		t.Fatalf("expected 3 queued sessions, got %d", len(ids))
	}
	// Verify FIFO order.
	expected := []string{"first", "second", "third"}
	for i, want := range expected {
		if ids[i] != want {
			t.Fatalf("QueuedSessions[%d] = %q, want %q", i, ids[i], want)
		}
	}
}

func TestQueuedSessionsEmpty(t *testing.T) {
	m := newTestManager(5)
	ids := m.QueuedSessions()
	if len(ids) != 0 {
		t.Fatalf("expected 0 queued sessions, got %d", len(ids))
	}
}

// ---------------------------------------------------------------------------
// Semaphore
// ---------------------------------------------------------------------------

func TestSemaphoreFull(t *testing.T) {
	m := newTestManager(2)
	// Fill semaphore to capacity.
	m.sem <- struct{}{}
	m.sem <- struct{}{}

	// Non-blocking send should fail.
	select {
	case m.sem <- struct{}{}:
		t.Fatal("semaphore should be full; non-blocking send should not succeed")
	default:
		// expected
	}
}

func TestSemaphoreRelease(t *testing.T) {
	m := newTestManager(2)
	// Fill semaphore.
	m.sem <- struct{}{}
	m.sem <- struct{}{}

	// Release one slot.
	<-m.sem

	// Non-blocking send should now succeed.
	select {
	case m.sem <- struct{}{}:
		// expected
	default:
		t.Fatal("semaphore should have a free slot after release")
	}
}

// ---------------------------------------------------------------------------
// promoteNext
// ---------------------------------------------------------------------------

func TestPromoteNextEmpty(t *testing.T) {
	m := newTestManager(5)
	// Should not panic on empty queue.
	m.promoteNext()
	if len(m.queue) != 0 {
		t.Fatal("queue should still be empty after promoteNext on empty queue")
	}
}

// ---------------------------------------------------------------------------
// Concurrent access
// ---------------------------------------------------------------------------

func TestQueueConcurrentAccess(t *testing.T) {
	m := newTestManager(5)
	// Pre-populate queue.
	m.queue = []queuedCrawl{
		{sessionID: "s1"},
		{sessionID: "s2"},
		{sessionID: "s3"},
	}
	m.queuedSet["s1"] = true
	m.queuedSet["s2"] = true
	m.queuedSet["s3"] = true

	var wg sync.WaitGroup
	const goroutines = 50

	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			_ = m.IsQueued("s1")
			_ = m.IsQueued("s2")
			_ = m.IsQueued("unknown")
			_ = m.QueuedSessions()
		}()
	}
	wg.Wait()

	// If we get here without a race detector complaint, the test passes.
	// Verify queue is still intact.
	ids := m.QueuedSessions()
	if len(ids) != 3 {
		t.Fatalf("expected 3 queued sessions after concurrent reads, got %d", len(ids))
	}
}
