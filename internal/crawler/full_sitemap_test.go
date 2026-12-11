package crawler

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/fetcher"
	"github.com/SEObserver/crawlobserver/internal/frontier"
	"github.com/SEObserver/crawlobserver/internal/storage"
)

func TestFullCrawlQueuesSitemapOrphansAndRespectsRobots(t *testing.T) {
	var mu sync.Mutex
	pageRequests := make(map[string]int)
	var server *httptest.Server
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "User-agent: *\nDisallow: /blocked\nSitemap: %s/sitemap.xml\n", server.URL)
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<urlset><url><loc>%s/orphan</loc></url><url><loc>%s/blocked</loc></url><url><loc>%s/excluded</loc></url></urlset>`, server.URL, server.URL, server.URL)
		case "/sitemap_index.xml":
			http.NotFound(w, r)
		case "/orphan", "/blocked", "/excluded", "/linked":
			mu.Lock()
			pageRequests[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, testHTMLPage())
		default:
			http.NotFound(w, r)
		}
	})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on IPv4 loopback: %v", err)
	}
	server = httptest.NewUnstartedServer(handler)
	server.Listener = listener
	server.Start()
	defer server.Close()

	cfg := e2eCrawlerConfig("host")
	cfg.Crawler.Delay = 0
	cfg.Crawler.MaxPages = 10
	cfg.Crawler.MaxDepth = 1
	cfg.Crawler.ExcludePatterns = []string{"/excluded"}
	seeds := []string{server.URL + "/seed-a", server.URL + "/seed-b", server.URL + "/seed-c"}
	engine := NewEngine(cfg, nil)
	t.Cleanup(engine.cancel)
	engine.session = NewSession(seeds, cfg)
	engine.scheduleSitemaps = true
	engine.maxPages = int64(cfg.Crawler.MaxPages)
	engine.excludePatterns = cfg.Crawler.ExcludePatterns
	engine.buildScope()
	engine.seedFrontier(seeds)
	engine.robots.IsAllowed(seeds[0])

	roots := engine.robots.SitemapURLs()
	observation := fetcher.ObserveSitemaps(context.Background(), engine.fetch.Client(), cfg.Crawler.UserAgent, roots)
	_, evidence := storage.SitemapAuditFromObservation(engine.session.ID, roots, observation)
	rows := make([]storage.SitemapURLRow, 0)
	for _, entry := range observation.Entries {
		for _, item := range entry.URLs {
			rows = append(rows, storage.SitemapURLRow{SitemapURL: entry.URL, Loc: item.Loc})
		}
	}
	if len(rows) != 3 {
		t.Fatalf("observed sitemap URL rows = %d, want 3", len(rows))
	}
	seedSitemapDispositionState(engine, evidence)
	engine.scheduleFullCrawlSitemapURLs(rows)
	blockedURL := server.URL + "/blocked"
	if got := dispositionForURL(engine, blockedURL); got.State != storage.SitemapDispositionRobotsBlocked || got.ReasonCode != "robots_blocked" {
		t.Fatalf("early robots disposition = %#v, want retained robots_blocked", got)
	}

	for _, seed := range seeds {
		queued := engine.front.Next()
		if queued == nil || queued.URL != seed {
			t.Fatalf("explicit seed order got %v, want %s", queued, seed)
		}
	}
	orphan := engine.front.Next()
	if orphan == nil || orphan.URL != server.URL+"/orphan" || orphan.Depth != 1 || orphan.FoundOn != server.URL+"/sitemap.xml" {
		t.Fatalf("sitemap URL provenance = %#v, want depth-1 orphan from sitemap.xml", orphan)
	}
	if engine.front.SeenCount() != 4 {
		t.Fatalf("queued URLs = %d, want 3 seeds plus the orphan", engine.front.SeenCount())
	}
	if !engine.admitDiscoveredURL(server.URL+"/linked", 1, seeds[0]) {
		t.Fatal("ordinary linked URL was not admitted")
	}

	in := make(chan *frontier.CrawlURL, 2)
	out := make(chan *fetcher.FetchResult, 2)
	in <- orphan
	in <- &frontier.CrawlURL{URL: blockedURL, Depth: 1}
	close(in)
	engine.fetchWorker(0, in, out)
	if len(out) != 1 {
		t.Fatalf("fetch worker results = %d, want only the allowed orphan", len(out))
	}
	if result := <-out; result.URL != orphan.URL || result.FoundOn != server.URL+"/sitemap.xml" || result.StatusCode != http.StatusOK {
		t.Fatalf("orphan fetch result = %#v", result)
	}
	mu.Lock()
	orphanRequests, blockedRequests, excludedRequests := pageRequests["/orphan"], pageRequests["/blocked"], pageRequests["/excluded"]
	mu.Unlock()
	if orphanRequests != 1 || blockedRequests != 0 || excludedRequests != 0 {
		t.Fatalf("page requests orphan/blocked/excluded = %d/%d/%d, want 1/0/0", orphanRequests, blockedRequests, excludedRequests)
	}
	if engine.pagesCrawled.Load() != 1 {
		t.Fatalf("pagesCrawled = %d, want only the fetched orphan", engine.pagesCrawled.Load())
	}
	if got := dispositionForURL(engine, blockedURL); got.State != storage.SitemapDispositionRobotsBlocked || got.ReasonCode != "robots_blocked" {
		t.Fatalf("robots disposition = %#v, want retained robots_blocked", got)
	}
}

func TestFullCrawlSitemapQueueHonorsPageAndDiscoveryLimits(t *testing.T) {
	tests := []struct {
		name            string
		maxPages        int
		discoveryBudget *int
		wantQueued      int
	}{
		{name: "max pages", maxPages: 2, wantQueued: 1},
		{name: "discovery budget", maxPages: 10, discoveryBudget: intPtr(1), wantQueued: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := e2eCrawlerConfig("host")
			cfg.Crawler.Delay = 0
			cfg.Crawler.MaxPages = tt.maxPages
			cfg.Crawler.MaxDepth = 1
			cfg.Crawler.DiscoveryBudget = tt.discoveryBudget
			cfg.Crawler.RespectRobots = false
			seed := "https://example.test/"
			engine := NewEngine(cfg, nil)
			t.Cleanup(engine.cancel)
			engine.session = NewSession([]string{seed}, cfg)
			engine.maxPages = int64(tt.maxPages)
			engine.scheduleSitemaps = true
			engine.buildScope()
			engine.seedFrontier([]string{seed})
			rows := []storage.SitemapURLRow{
				{SitemapURL: "https://example.test/sitemap.xml", Loc: "/relative"},
				{SitemapURL: "https://example.test/sitemap.xml", Loc: "https://example.test/orphan-a"},
				{SitemapURL: "https://example.test/sitemap.xml", Loc: "https://example.test/orphan-b"},
			}
			seedSitemapDispositionState(engine, []storage.SitemapURLEvidenceRow{
				{IdentityKey: "https://example.test/orphan-a", NormalizedURL: "https://example.test/orphan-a"},
				{IdentityKey: "https://example.test/orphan-b", NormalizedURL: "https://example.test/orphan-b"},
			})
			engine.scheduleFullCrawlSitemapURLs(rows)
			if got := engine.front.Len(); got != 1+tt.wantQueued {
				t.Fatalf("frontier size = %d, want seed plus %d sitemap URL(s)", got, tt.wantQueued)
			}
			if engine.discoveredPages != tt.wantQueued {
				t.Fatalf("discoveredPages = %d, want %d", engine.discoveredPages, tt.wantQueued)
			}
			second := dispositionForURL(engine, "https://example.test/orphan-b")
			if tt.name == "max pages" && (second.State != storage.SitemapDispositionLimitInterrupted || second.ReasonCode != "max_pages") {
				t.Fatalf("MaxPages disposition = %#v, want limit_interrupted/max_pages", second)
			}
			if tt.name == "discovery budget" && second.State != storage.SitemapDispositionNotScheduled {
				t.Fatalf("budget-deferred disposition = %#v, want not_scheduled", second)
			}
		})
	}
}

func TestFullCrawlMaxPagesDoesNotCountRobotsBlockedSeed(t *testing.T) {
	var mu sync.Mutex
	pageRequests := make(map[string]int)
	var server *httptest.Server
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "User-agent: *\nDisallow: /blocked-seed\nSitemap: %s/sitemap.xml\n", server.URL)
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<urlset><url><loc>%s/orphan</loc></url></urlset>`, server.URL)
		case "/sitemap_index.xml":
			http.NotFound(w, r)
		case "/blocked-seed", "/orphan":
			mu.Lock()
			pageRequests[r.URL.Path]++
			mu.Unlock()
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, testHTMLPage())
		default:
			http.NotFound(w, r)
		}
	})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on IPv4 loopback: %v", err)
	}
	server = httptest.NewUnstartedServer(handler)
	server.Listener = listener
	server.Start()
	defer server.Close()

	cfg := e2eCrawlerConfig("host")
	cfg.Crawler.Delay = 0
	cfg.Crawler.MaxPages = 1
	cfg.Crawler.MaxDepth = 1
	seed := server.URL + "/blocked-seed"
	engine := NewEngine(cfg, nil)
	t.Cleanup(engine.cancel)
	engine.session = NewSession([]string{seed}, cfg)
	engine.scheduleSitemaps = true
	engine.maxPages = 1
	engine.buildScope()
	engine.seedFrontier([]string{seed})
	if engine.robots.IsAllowed(seed) {
		t.Fatal("blocked seed was unexpectedly allowed by robots.txt")
	}
	roots := engine.robots.SitemapURLs()
	observation := fetcher.ObserveSitemaps(context.Background(), engine.fetch.Client(), cfg.Crawler.UserAgent, roots)
	rows := make([]storage.SitemapURLRow, 0)
	for _, entry := range observation.Entries {
		for _, item := range entry.URLs {
			rows = append(rows, storage.SitemapURLRow{SitemapURL: entry.URL, Loc: item.Loc})
		}
	}
	if len(rows) != 1 {
		t.Fatalf("observed sitemap URL rows = %d, want 1", len(rows))
	}
	engine.scheduleFullCrawlSitemapURLs(rows)
	if got := engine.front.Len(); got != 2 {
		t.Fatalf("frontier size = %d, want blocked seed plus allowed orphan", got)
	}

	in := make(chan *frontier.CrawlURL, 2)
	out := make(chan *fetcher.FetchResult, 2)
	for engine.front.Len() > 0 {
		queued := engine.front.Next()
		if queued == nil {
			t.Fatal("frontier returned nil before draining seed and orphan")
		}
		in <- queued
	}
	close(in)
	engine.fetchWorker(0, in, out)
	if len(out) != 1 {
		t.Fatalf("fetch worker results = %d, want the allowed orphan only", len(out))
	}
	if result := <-out; result.URL != server.URL+"/orphan" || result.StatusCode != http.StatusOK {
		t.Fatalf("orphan fetch result = %#v", result)
	}
	mu.Lock()
	blockedRequests, orphanRequests := pageRequests["/blocked-seed"], pageRequests["/orphan"]
	mu.Unlock()
	if blockedRequests != 0 || orphanRequests != 1 {
		t.Fatalf("page requests blocked-seed/orphan = %d/%d, want 0/1", blockedRequests, orphanRequests)
	}
	if engine.pagesCrawled.Load() != 1 {
		t.Fatalf("pagesCrawled = %d, want 1 allowed page", engine.pagesCrawled.Load())
	}
}

func TestFullCrawlSitemapDispositionFlushContextSurvivesCancellation(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	ctx, cancelFlush := fullCrawlSitemapDispositionFlushContext(parent)
	defer cancelFlush()
	cancelParent()

	if err := ctx.Err(); err != nil {
		t.Fatalf("flush context inherited parent cancellation: %v", err)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("flush context has no bounded deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > 30*time.Second {
		t.Fatalf("flush deadline remaining = %s, want within 30 seconds", remaining)
	}
}

func seedSitemapDispositionState(engine *Engine, evidence []storage.SitemapURLEvidenceRow) {
	engine.sitemapDispositions = make(map[string]storage.SitemapDispositionRow, len(evidence))
	engine.sitemapIdentityURLs = make(map[string][]string, len(evidence))
	for _, item := range evidence {
		engine.sitemapDispositions[item.IdentityKey] = storage.SitemapDispositionRow{
			CrawlSessionID: engine.session.ID, IdentityKey: item.IdentityKey, Revision: 1,
			State: storage.SitemapDispositionNotScheduled, SourceSessionID: engine.session.ID,
			ObservedAt: time.Now().UTC(), SchemaVersion: 1,
		}
		if item.NormalizedURL != "" {
			engine.sitemapIdentityURLs[item.NormalizedURL] = append(engine.sitemapIdentityURLs[item.NormalizedURL], item.IdentityKey)
		}
	}
}

func dispositionForURL(engine *Engine, rawURL string) storage.SitemapDispositionRow {
	for _, identityKey := range engine.sitemapIdentityURLs[rawURL] {
		if row, ok := engine.sitemapDispositions[identityKey]; ok {
			return row
		}
	}
	return storage.SitemapDispositionRow{}
}
