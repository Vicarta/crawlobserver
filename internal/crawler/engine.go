package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"net/http/cookiejar"

	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/cfsolve"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/extraction"
	"github.com/SEObserver/crawlobserver/internal/fetcher"
	"github.com/SEObserver/crawlobserver/internal/frontier"
	"github.com/SEObserver/crawlobserver/internal/normalizer"
	"github.com/SEObserver/crawlobserver/internal/parser"
	"github.com/SEObserver/crawlobserver/internal/renderer"
	"github.com/SEObserver/crawlobserver/internal/schema"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"golang.org/x/net/publicsuffix"
)

// Engine orchestrates the crawling pipeline.
type Engine struct {
	cfg      *config.Config
	store    *storage.Store
	bufferMu sync.RWMutex
	buffer   *storage.Buffer
	front    *frontier.Frontier
	fetch    *fetcher.Fetcher
	robots   *fetcher.RobotsCache
	session  *Session

	pagesCrawled    atomic.Int64
	lastProgressAt  atomic.Int64
	maxPages        int64
	seedCount       int
	sitemapSeedURLs []string
	discoveryMu     sync.Mutex
	discoveredPages int
	phase           atomic.Value // string: current phase ("fetching_sitemaps", "crawling", "")

	allowedHosts    map[string]bool
	allowedDomains  map[string]bool
	allowedPrefixes []string
	scopeMu         sync.RWMutex

	retryQueue       *RetryQueue
	hostHealth       *HostHealth
	retryPolicy      *RetryPolicy
	pendingRetries   atomic.Int64
	resultsProcessed atomic.Int64  // all results including retries, for circuit breaker
	baseDelay        time.Duration // original frontier delay, for adaptive throttle

	sitemapOnly      bool
	fetchSitemaps    bool
	scheduleSitemaps bool
	sitemapURLSet    map[string]bool // URLs found in sitemaps, for priority boost
	checkExternal    bool
	externalWorkers  int
	externalCh       chan string
	externalChecked  sync.Map
	externalCheckBuf []storage.ExternalLinkCheck
	externalCheckMu  sync.Mutex

	checkResources   bool
	resourceWorkers  int
	resourceCh       chan resourceCheckItem
	resourceChecked  sync.Map
	resourceCheckBuf []storage.PageResourceCheck
	resourceCheckMu  sync.Mutex
	resourceRefBuf   []storage.PageResourceRef
	resourceRefMu    sync.Mutex

	renderPool    *renderer.Pool
	renderMode    renderer.DetectionMode
	renderWorkers int
	renderCh      chan *renderItem
	followJSLinks bool
	measureCWV    bool

	extractors []extraction.Extractor

	cfResolver      cfsolve.ChallengeResolver
	cfHoldQueue     map[string][]*RetryItem // host → URLs parked during CF solve
	cfSolvingHosts  map[string]bool         // hosts currently being CF-solved
	cfFailedHosts   map[string]time.Time    // host → time when block expires
	cfHoldMu        sync.Mutex
	cookieJar       *cookiejar.Jar
	pendingCFSolves atomic.Int64

	excludePatterns []string // URL substrings: if URL contains any, skip fetching

	rescanOnly                   bool
	skipSessionWrites            bool
	rescanMeta                   map[string]rescanPageMeta
	includeFooterLinksInPageRank bool
	footerSelectorPatterns       []string
	initialSitemaps              []storage.SitemapRow
	initialSitemapURLs           []storage.SitemapURLRow
	initialSitemapAudit          *storage.SitemapObservationRow
	initialSitemapEvidence       []storage.SitemapURLEvidenceRow
	sitemapObservationCohortID   string
	eligibilityPolicyJSON        string
	eligibilityPolicyHash        string
	sitemapDispositionMu         sync.Mutex
	sitemapDispositions          map[string]storage.SitemapDispositionRow
	sitemapIdentityURLs          map[string][]string
	pendingSitemapDispositions   []storage.SitemapDispositionRow
	httpValidators               map[string]fetcher.RequestValidators

	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{} // closed after terminal finalization and status persistence
	doneOnce sync.Once
	stopped  atomic.Bool // true when Stop() was called (voluntary stop)
	stopMu   sync.Mutex
	stop     config.SessionStopMetadata
}

type rescanPageMeta struct {
	Depth    uint16
	FoundOn  string
	PageRank float64
}

// renderItem transports data from parseWorker to renderWorker.
type renderItem struct {
	result       *fetcher.FetchResult
	staticData   *parser.PageData
	pageRow      storage.PageRow
	linkRows     []storage.LinkRow
	resourceRefs map[string]struct{}
}

// resourceCheckItem wraps a resource URL with its metadata for the check worker.
type resourceCheckItem struct {
	URL          string
	ResourceType string
	IsInternal   bool
}

// NewEngine creates a new crawl engine.
func NewEngine(cfg *config.Config, store *storage.Store) *Engine {
	ctx, cancel := context.WithCancel(context.Background())
	dialOpts := fetcher.DialOptions{
		SourceIP:        cfg.Crawler.SourceIP,
		ForceIPv4:       cfg.Crawler.ForceIPv4,
		AllowPrivateIPs: cfg.Crawler.AllowPrivateIPs,
	}
	pressure := cfg.Crawler.PrimaryRequestPressure.WithDefaults()
	minimumStartInterval := pressure.MinimumStartInterval
	if cfg.Crawler.Delay > minimumStartInterval {
		minimumStartInterval = cfg.Crawler.Delay
	}
	cfg.Crawler.PrimaryRequestPressure = pressure
	return &Engine{
		cfg:   cfg,
		store: store,
		front: frontier.New(cfg.Crawler.Delay, cfg.Crawler.MaxFrontierSize),
		fetch: fetcher.New(cfg.Crawler.UserAgent, cfg.Crawler.Timeout, cfg.Crawler.MaxBodySize, dialOpts, fetcher.TLSProfile(cfg.Crawler.TLSProfile), fetcher.PressureConfig{
			MaxInFlightPerOrigin: pressure.MaxInFlightPerOrigin,
			MinimumStartInterval: minimumStartInterval,
			FailureWindow:        pressure.FailureWindow,
			FailureTrigger:       pressure.FailureTrigger,
			InitialCooldown:      pressure.InitialCooldown,
			MaximumCooldown:      pressure.MaximumCooldown,
			RecoverySuccesses:    pressure.RecoverySuccesses,
		}),
		robots:     fetcher.NewRobotsCache(cfg.Crawler.UserAgent, cfg.Crawler.Timeout, dialOpts, fetcher.TLSProfile(cfg.Crawler.TLSProfile)),
		retryQueue: NewRetryQueue(),
		hostHealth: NewHostHealth(),
		retryPolicy: &RetryPolicy{
			MaxRetries: cfg.Crawler.Retry.MaxRetries,
			BaseDelay:  cfg.Crawler.Retry.BaseDelay,
			MaxDelay:   cfg.Crawler.Retry.MaxDelay,
		},
		baseDelay:                    cfg.Crawler.Delay,
		ctx:                          ctx,
		cancel:                       cancel,
		done:                         make(chan struct{}),
		includeFooterLinksInPageRank: true,
	}
}

// SessionID creates the session and returns its ID without starting the crawl.
func (e *Engine) SessionID(seeds []string) string {
	e.session = NewSession(seeds, e.cfg)
	return e.session.ID
}

// SetSessionID sets a pre-existing session ID (for resume).
func (e *Engine) SetSessionID(id string) {
	if e.session != nil {
		e.session.ID = id
	}
}

// SetInitialSitemapObservation supplies sitemap rows already fetched by the
// Daily Delta planner. Engine initialization persists them after the session
// row is durable, so no second sitemap request is needed and preview remains
// side-effect free.
func (e *Engine) SetInitialSitemapObservation(sitemaps []storage.SitemapRow, sitemapURLs []storage.SitemapURLRow) {
	e.initialSitemaps = append([]storage.SitemapRow(nil), sitemaps...)
	e.initialSitemapURLs = append([]storage.SitemapURLRow(nil), sitemapURLs...)
}

// SetInitialSitemapAudit supplies the typed Delta observation separately from
// the legacy sitemap rows so zero-URL and partial outcomes remain durable.
func (e *Engine) SetInitialSitemapAudit(observation storage.SitemapObservationRow, evidence []storage.SitemapURLEvidenceRow) {
	e.initialSitemapAudit = &observation
	e.initialSitemapEvidence = append([]storage.SitemapURLEvidenceRow(nil), evidence...)
}

// SetHTTPValidators supplies retained baseline validators for an enabled
// Daily Delta. The map is omitted for ordinary and disabled crawls.
func (e *Engine) SetHTTPValidators(validators map[string]fetcher.RequestValidators) {
	if len(validators) == 0 {
		e.httpValidators = nil
		return
	}
	e.httpValidators = make(map[string]fetcher.RequestValidators, len(validators))
	for url, value := range validators {
		e.httpValidators[url] = value
	}
}

// ResumeSession prepares the engine to resume an existing session.
func (e *Engine) ResumeSession(id string, originalSeeds []string) {
	e.session = NewSession(originalSeeds, e.cfg)
	e.session.ID = id
}

// PagesCrawled returns the current number of pages crawled.
func (e *Engine) PagesCrawled() int64 {
	return e.pagesCrawled.Load()
}

// Phase returns the current engine phase (e.g. "fetching_sitemaps", "crawling").
func (e *Engine) Phase() string {
	if v := e.phase.Load(); v != nil {
		return v.(string)
	}
	return ""
}

// QueueLen returns the current frontier queue length.
func (e *Engine) QueueLen() int {
	return e.front.Len()
}

// MarkSeen marks a single URL as seen in the frontier dedup database.
func (e *Engine) MarkSeen(url string) {
	e.front.MarkSeen(url)
}

func (e *Engine) applyRescanMeta(page *storage.PageRow) {
	if !e.rescanOnly || page == nil || e.rescanMeta == nil {
		return
	}
	meta, ok := e.rescanMeta[page.URL]
	if !ok {
		return
	}
	page.Depth = meta.Depth
	page.FoundOn = meta.FoundOn
	page.PageRank = meta.PageRank
}

// buildScope extracts allowed hostnames/domains from the session's original seed URLs.
func (e *Engine) buildScope() {
	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()

	e.allowedHosts = make(map[string]bool)
	e.allowedDomains = make(map[string]bool)
	e.allowedPrefixes = nil

	seedURLs := e.session.SeedURLs
	for _, seed := range seedURLs {
		e.addScopeURLLocked(seed)
	}
}

func (e *Engine) registerFinalURLScope(result *fetcher.FetchResult) {
	if result == nil || result.FinalURL == "" || result.FinalURL == result.URL {
		return
	}
	if !e.isInScope(result.URL) {
		return
	}

	e.scopeMu.Lock()
	defer e.scopeMu.Unlock()
	e.addScopeURLLocked(result.FinalURL)
}

func (e *Engine) addScopeURLLocked(rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return
	}
	e.allowedHosts[host] = true
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err == nil {
		e.allowedDomains[strings.ToLower(domain)] = true
	}
	if e.cfg.Crawler.CrawlScope == "subdirectory" {
		prefix := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + subdirectoryScopeDir(u.Path)
		for _, existing := range e.allowedPrefixes {
			if existing == prefix {
				return
			}
		}
		e.allowedPrefixes = append(e.allowedPrefixes, prefix)
	}
}

func subdirectoryScopeDir(p string) string {
	if p == "" || p == "." {
		return "/"
	}
	dir := path.Dir(p)
	if strings.HasSuffix(p, "/") {
		dir = p
	}
	if dir == "." {
		dir = "/"
	}
	if !strings.HasPrefix(dir, "/") {
		dir = "/" + dir
	}
	if !strings.HasSuffix(dir, "/") {
		dir += "/"
	}
	return dir
}

// isInScope checks if a URL falls within the configured crawl scope.
func (e *Engine) isInScope(targetURL string) bool {
	u, err := url.Parse(targetURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())

	e.scopeMu.RLock()
	defer e.scopeMu.RUnlock()

	switch e.cfg.Crawler.CrawlScope {
	case "domain":
		domain, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil {
			return e.allowedHosts[host]
		}
		return e.allowedDomains[strings.ToLower(domain)]
	case "subdirectory":
		targetLower := strings.ToLower(targetURL)
		for _, prefix := range e.allowedPrefixes {
			if strings.HasPrefix(targetLower, prefix) {
				return true
			}
		}
		return false
	default: // "host"
		return e.allowedHosts[host]
	}
}

// isExcluded checks if a URL matches any of the exclude patterns (substring match).
func (e *Engine) isExcluded(targetURL string) bool {
	for _, pat := range e.excludePatterns {
		if strings.Contains(targetURL, pat) {
			return true
		}
	}
	return false
}

// Run starts the crawl with the given seed URLs.
func (e *Engine) Run(seeds []string) error {
	if err := e.initCrawl(seeds); err != nil {
		e.signalDone()
		return err
	}
	e.seedFrontier(seeds)
	e.prefetchRobots()

	fetchCh, drainWorkers, finalize := e.startWorkers()

	// Dispatcher blocks until frontier is drained or context is cancelled
	e.dispatcher(fetchCh)

	drainWorkers()
	return e.runFinalization(finalize)
}

// runFinalization closes Done only after the terminal finalizer has returned.
// A terminal session must remain observable as active until PageRank evidence
// and its status row are durable.
func (e *Engine) runFinalization(finalizer func() error) error {
	defer e.signalDone()
	return finalizer()
}

func (e *Engine) signalDone() {
	e.doneOnce.Do(func() { close(e.done) })
}

// initCrawl prepares the session, buffer, and persists the session row.
func (e *Engine) initCrawl(seeds []string) error {
	if e.session == nil {
		e.session = NewSession(seeds, e.cfg)
	} else {
		// Don't overwrite SeedURLs — on resume/retry, seeds param contains
		// uncrawled/failed URLs, not the original seed URLs. Keep the originals
		// so RecomputeDepths assigns depth 0 only to the true seeds.
		if !e.skipSessionWrites {
			e.session.Status = "running"
		}
	}
	e.maxPages = int64(e.cfg.Crawler.MaxPages)
	e.buildScope()
	e.setSitemapEligibilityPolicy()
	buf := storage.NewBuffer(e.store, e.cfg.Storage.BatchSize, e.cfg.Storage.FlushInterval, e.session.ID)
	e.bufferMu.Lock()
	e.buffer = buf
	e.bufferMu.Unlock()
	e.buffer.SetOnDataLost(func(lostPages, lostLinks int64) {
		applog.Errorf("crawler", "%s DATA LOSS: %d pages, %d links dropped — stopping crawl (disk full?)", e.logTag(), lostPages, lostLinks)
		e.Stop()
	})

	if !e.skipSessionWrites {
		if err := e.store.InsertSession(e.ctx, e.session.ToStorageRow()); err != nil {
			return fmt.Errorf("inserting session: %w", err)
		}
		if err := e.persistInitialSitemapObservation(); err != nil {
			e.session.Status = "failed"
			e.session.FinishedAt = time.Now()
			_ = e.store.InsertSession(e.ctx, e.session.ToStorageRow())
			return err
		}
	}

	// Initialize shared cookie jar so cookies (e.g. cf_clearance) persist across requests
	jar, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	e.cookieJar = jar
	e.fetch.SetCookieJar(jar)
	e.cfHoldQueue = make(map[string][]*RetryItem)
	e.cfFailedHosts = make(map[string]time.Time)

	// CWV lab data requires a browser even when normal JS rendering is disabled.
	e.renderMode = renderer.ParseDetectionMode(e.cfg.Crawler.JSRender.Mode)
	if e.renderMode != renderer.ModeOff || e.measureCWV {
		poolOpts := renderer.PoolOptions{
			MaxPages:       e.cfg.Crawler.JSRender.MaxPages,
			PageTimeout:    e.cfg.Crawler.JSRender.PageTimeout,
			UserAgent:      e.cfg.Crawler.UserAgent,
			BlockResources: e.cfg.Crawler.JSRender.BlockResources,
			Headless:       true,
		}
		pool, err := renderer.NewPool(poolOpts)
		if err != nil {
			applog.Warnf("crawler", "Failed to initialize JS rendering pool: %v — rendering disabled", err)
			e.renderMode = renderer.ModeOff
		} else {
			e.renderPool = pool
			e.renderWorkers = poolOpts.MaxPages
			applog.Infof("crawler", "JS rendering enabled (mode=%s, CWV=%t, workers=%d)", e.renderMode, e.measureCWV, e.renderWorkers)
		}
	}

	applog.Infof("crawler", "%s Starting crawl with %d seed(s), %d workers",
		e.logTag(), len(seeds), e.cfg.Crawler.Workers)
	return nil
}

func (e *Engine) persistInitialSitemapObservation() error {
	if len(e.initialSitemaps) == 0 && len(e.initialSitemapURLs) == 0 && e.initialSitemapAudit == nil {
		return nil
	}
	if e.initialSitemapAudit != nil {
		e.initialSitemapAudit.CrawlSessionID = e.session.ID
		if e.initialSitemapAudit.SourceSessionID == "" {
			e.initialSitemapAudit.SourceSessionID = e.session.ID
		}
		if err := e.store.InsertSitemapObservation(e.ctx, *e.initialSitemapAudit); err != nil {
			return fmt.Errorf("persisting planned sitemap audit: %w", err)
		}
		e.sitemapObservationCohortID = e.session.ID
	}
	for i := range e.initialSitemaps {
		e.initialSitemaps[i].CrawlSessionID = e.session.ID
	}
	for i := range e.initialSitemapURLs {
		e.initialSitemapURLs[i].CrawlSessionID = e.session.ID
	}
	if err := e.store.InsertSitemaps(e.ctx, e.initialSitemaps); err != nil {
		return fmt.Errorf("persisting planned sitemap observation: %w", err)
	}
	if err := e.store.InsertSitemapURLs(e.ctx, e.initialSitemapURLs); err != nil {
		return fmt.Errorf("persisting planned sitemap URLs: %w", err)
	}
	for i := range e.initialSitemapEvidence {
		e.initialSitemapEvidence[i].CrawlSessionID = e.session.ID
		if e.initialSitemapEvidence[i].SourceSessionID == "" {
			e.initialSitemapEvidence[i].SourceSessionID = e.session.ID
		}
	}
	if err := e.store.InsertSitemapURLEvidence(e.ctx, e.initialSitemapEvidence); err != nil {
		e.recordSitemapPersistenceErrorDispositions(e.initialSitemapEvidence, time.Now().UTC())
		return fmt.Errorf("persisting planned sitemap URL evidence: %w", err)
	}
	if err := e.initializeSitemapDispositions(e.ctx, e.initialSitemapEvidence); err != nil {
		e.recordSitemapPersistenceErrorDispositions(e.initialSitemapEvidence, time.Now().UTC())
		return fmt.Errorf("persisting planned sitemap dispositions: %w", err)
	}
	applog.Infof("crawler", "%s persisted planned sitemap observation: %d sitemap(s), %d URL(s)", e.logTag(), len(e.initialSitemaps), len(e.initialSitemapURLs))
	return nil
}

// seedFrontier normalizes seed URLs and adds them to the frontier queue.
func (e *Engine) seedFrontier(seeds []string) {
	e.seedCount = len(seeds)
	for i, seed := range seeds {
		normalized, err := normalizer.Normalize(seed)
		if err != nil {
			applog.Warnf("crawler", "skipping invalid seed %q: %v", seed, err)
			continue
		}
		if e.front.Add(frontier.CrawlURL{
			URL:      normalized,
			Priority: i,
			Depth:    0,
		}) && e.scheduleSitemaps {
			e.sitemapSeedURLs = append(e.sitemapSeedURLs, normalized)
		}
	}
}

// admitDiscoveredURL adds one non-seed URL to the frontier when it passes all
// normal admission checks. The optional discovery budget and frontier add are
// deliberately guarded by the same mutex so static and rendered workers share
// one exact budget.
func (e *Engine) admitDiscoveredURL(targetURL string, depth int, foundOn string) bool {
	if e.rescanOnly || e.sitemapOnly || !e.isInScope(targetURL) || e.isExcluded(targetURL) {
		return false
	}
	if e.cfg.Crawler.MaxDepth > 0 && depth > e.cfg.Crawler.MaxDepth {
		return false
	}
	select {
	case <-e.ctx.Done():
		return false
	default:
	}

	priority := depth
	if e.sitemapURLSet[targetURL] && priority > 1 {
		priority = 1
	}

	e.discoveryMu.Lock()
	defer e.discoveryMu.Unlock()
	select {
	case <-e.ctx.Done():
		return false
	default:
	}
	if budget := e.cfg.Crawler.DiscoveryBudget; budget != nil && e.discoveredPages >= *budget {
		return false
	}
	if !e.front.Add(frontier.CrawlURL{
		URL:      targetURL,
		Priority: priority,
		Depth:    depth,
		FoundOn:  foundOn,
	}) {
		return false
	}
	e.recordSitemapDisposition(targetURL, storage.SitemapDispositionQueued, "discovered", time.Now().UTC())
	e.discoveredPages++
	return true
}

// prefetchRobots fetches robots.txt for all seed hosts and discovers sitemaps.
func (e *Engine) prefetchRobots() {
	for _, seed := range e.session.SeedURLs {
		e.robots.IsAllowed(seed) // triggers fetch + cache
	}
	if e.fetchSitemaps {
		e.phase.Store("fetching_sitemaps")
		e.discoverAndPersistSitemaps()
	}
	e.phase.Store("crawling")
}

// startWorkers launches all worker goroutines and returns the pipeline channels
// along with a shutdown function that must be called after the dispatcher returns.
func (e *Engine) startWorkers() (chan *frontier.CrawlURL, func(), func() error) {
	fetchCh := make(chan *frontier.CrawlURL, e.cfg.Crawler.Workers)
	parseCh := make(chan *fetcher.FetchResult, e.cfg.Crawler.Workers)

	var fetchWg sync.WaitGroup
	numFetchWorkers := e.cfg.Crawler.Workers
	for i := 0; i < numFetchWorkers; i++ {
		fetchWg.Add(1)
		go func(id int) {
			defer fetchWg.Done()
			defer func() {
				if r := recover(); r != nil {
					applog.Errorf("crawler", "panic in fetch worker %d: %v\n%s", id, r, debug.Stack())
				}
			}()
			e.fetchWorker(id, fetchCh, parseCh)
		}(i)
	}

	var parseWg sync.WaitGroup
	numParseWorkers := max(1, numFetchWorkers/2)
	for i := 0; i < numParseWorkers; i++ {
		parseWg.Add(1)
		go func(id int) {
			defer parseWg.Done()
			defer func() {
				if r := recover(); r != nil {
					applog.Errorf("crawler", "panic in parse worker %d: %v\n%s", id, r, debug.Stack())
				}
			}()
			e.parseWorker(id, parseCh)
		}(i)
	}

	var retryWg sync.WaitGroup
	retryCtx, retryCancel := context.WithCancel(e.ctx)
	retryWg.Add(1)
	go func() {
		defer retryWg.Done()
		defer func() {
			if r := recover(); r != nil {
				applog.Errorf("crawler", "panic in retry dispatcher: %v\n%s", r, debug.Stack())
			}
		}()
		e.retryDispatcher(retryCtx, fetchCh)
	}()

	var extWg sync.WaitGroup
	if e.checkExternal {
		e.externalCh = make(chan string, 1000)
		numExtWorkers := e.externalWorkers
		if numExtWorkers <= 0 {
			numExtWorkers = 3
		}
		for i := 0; i < numExtWorkers; i++ {
			extWg.Add(1)
			go func() {
				defer extWg.Done()
				defer func() {
					if r := recover(); r != nil {
						applog.Errorf("crawler", "panic in external check worker: %v\n%s", r, debug.Stack())
					}
				}()
				e.externalCheckWorker()
			}()
		}
		applog.Infof("crawler", "Started %d external link check workers", numExtWorkers)
	}

	var renderWg sync.WaitGroup
	if e.renderPool != nil {
		e.renderCh = make(chan *renderItem, e.renderWorkers*2)
		for i := 0; i < e.renderWorkers; i++ {
			renderWg.Add(1)
			go func(id int) {
				defer renderWg.Done()
				defer func() {
					if r := recover(); r != nil {
						applog.Errorf("crawler", "panic in render worker %d: %v\n%s", id, r, debug.Stack())
					}
				}()
				e.renderWorker(id, e.renderCh)
			}(i)
		}
		applog.Infof("crawler", "Started %d render workers", e.renderWorkers)
	}

	var resWg sync.WaitGroup
	if e.checkResources {
		e.resourceCh = make(chan resourceCheckItem, 1000)
		numResWorkers := e.resourceWorkers
		if numResWorkers <= 0 {
			numResWorkers = 3
		}
		for i := 0; i < numResWorkers; i++ {
			resWg.Add(1)
			go func() {
				defer resWg.Done()
				defer func() {
					if r := recover(); r != nil {
						applog.Errorf("crawler", "panic in resource check worker: %v\n%s", r, debug.Stack())
					}
				}()
				e.resourceCheckWorker()
			}()
		}
		applog.Infof("crawler", "Started %d resource check workers", numResWorkers)
	}

	// drainWorkers stops all workers and flushes buffers (fast).
	drainWorkers := func() {
		// Stop retry dispatcher, then close fetch channel
		retryCancel()
		retryWg.Wait()
		close(fetchCh)

		// Wait for pipeline to drain
		fetchWg.Wait()
		close(parseCh)
		parseWg.Wait()

		// Shutdown render workers
		if e.renderCh != nil {
			close(e.renderCh)
			renderWg.Wait()
		}
		if e.renderPool != nil {
			e.renderPool.Close()
		}

		// Cancel engine context to abort in-flight external/resource check HTTP requests.
		// Pages and links are already fully processed at this point.
		e.cancel()

		// Shutdown optional workers (they'll drain quickly now that context is cancelled)
		if e.checkExternal && e.externalCh != nil {
			close(e.externalCh)
			extWg.Wait()
			e.flushExternalChecks()
		}
		if e.checkResources && e.resourceCh != nil {
			close(e.resourceCh)
			resWg.Wait()
			e.flushResourceChecks()
			e.flushResourceRefs()
		}

		// Shutdown CF resolver
		if e.cfResolver != nil {
			e.cfResolver.Close()
		}

		// Final buffer flush
		e.buffer.Close()
		e.persistRobotsData()
	}

	// finalize runs heavy post-crawl computations (depths, PageRank, session update).
	finalize := func() error {
		bufState := e.buffer.ErrorState()
		if bufState.LostPages > 0 || bufState.LostLinks > 0 {
			applog.Warnf("crawler", "%s Crawl ended with data loss: %d pages, %d links dropped",
				e.logTag(), bufState.LostPages, bufState.LostLinks)
		}
		if e.skipSessionWrites {
			applog.Infof("crawler", "%s Rescan complete; skipped session finalization and analytics recomputation", e.logTag())
			return nil
		}
		return e.finalizeSession(bufState)
	}

	return fetchCh, drainWorkers, finalize
}

// BufferState returns the current buffer error state for monitoring.
func (e *Engine) BufferState() storage.BufferErrorState {
	e.bufferMu.RLock()
	buf := e.buffer
	e.bufferMu.RUnlock()
	if buf == nil {
		return storage.BufferErrorState{}
	}
	return buf.ErrorState()
}

// logTag returns a short prefix like "[abc123 example.com]" for log lines.
func (e *Engine) logTag() string {
	sid := ""
	domain := ""
	if e.session != nil {
		sid = e.session.ID
		if len(sid) > 8 {
			sid = sid[:8]
		}
		if len(e.session.SeedURLs) > 0 {
			if u, err := url.Parse(e.session.SeedURLs[0]); err == nil {
				domain = u.Hostname()
			}
		}
	}
	if domain != "" {
		return fmt.Sprintf("[%s %s]", sid, domain)
	}
	return fmt.Sprintf("[%s]", sid)
}

// Stop gracefully stops the engine.
func (e *Engine) Stop() {
	e.StopWithReason("manual", "Stopped by operator")
}

// StopWithReason gracefully stops the engine and records why it was stopped.
func (e *Engine) StopWithReason(reason, message string) {
	reason = strings.TrimSpace(reason)
	message = strings.TrimSpace(message)
	if reason == "" {
		reason = "manual"
	}
	if message == "" {
		message = "Stopped by operator"
	}
	e.stopMu.Lock()
	if e.stop.Reason == "" || reason == "shutdown" {
		e.stop = config.SessionStopMetadata{Reason: reason, Message: message, At: time.Now().UTC()}
	}
	e.stopMu.Unlock()
	applog.Infof("crawler", "%s Stopping crawl engine (%s)...", e.logTag(), reason)
	e.stopped.Store(true)
	e.cancel()
	e.front.Close()
}

func (e *Engine) stopMetadata() config.SessionStopMetadata {
	e.stopMu.Lock()
	defer e.stopMu.Unlock()
	return e.stop
}

// Done returns a channel that is closed after Run completes terminal
// finalization and persists its resulting status.
func (e *Engine) Done() <-chan struct{} {
	return e.done
}

func (e *Engine) dispatcher(fetchCh chan<- *frontier.CrawlURL) {
	backoff := 10 * time.Millisecond
	maxBackoff := 500 * time.Millisecond
	emptyCount := 0

	for {
		select {
		case <-e.ctx.Done():
			return
		default:
		}

		// Check max pages limit
		if e.maxPages > 0 && e.pagesCrawled.Load() >= e.maxPages {
			applog.Infof("crawler", "%s Reached max pages limit (%d)", e.logTag(), e.maxPages)
			return
		}

		next := e.front.Next()
		if next == nil {
			emptyCount++
			// If frontier is empty and idle long enough, we're done
			if e.front.Len() == 0 && emptyCount > 50 {
				if e.pendingRetries.Load() == 0 && e.pendingCFSolves.Load() == 0 {
					return
				}
				// Force exit if no progress for 30 seconds (but not while CF solves are in flight)
				lastProgress := e.lastProgressAt.Load()
				if lastProgress > 0 && time.Now().Unix()-lastProgress > 30 && e.pendingCFSolves.Load() == 0 && !e.fetch.WaitingForOrigin() {
					applog.Infof("crawler", "%s No progress for 30s with empty frontier, finishing (pending retries: %d)", e.logTag(), e.pendingRetries.Load())
					return
				}
			}
			// Backoff when nothing is ready
			wait := backoff * time.Duration(min(emptyCount, 10))
			if wait > maxBackoff {
				wait = maxBackoff
			}
			select {
			case <-time.After(wait):
			case <-e.ctx.Done():
				return
			}
			continue
		}

		emptyCount = 0

		select {
		case fetchCh <- next:
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *Engine) fetchWorker(id int, in <-chan *frontier.CrawlURL, out chan<- *fetcher.FetchResult) {
	for crawlURL := range in {
		select {
		case <-e.ctx.Done():
			return
		default:
		}

		// If this host is permanently blocked by CF, skip it.
		host := extractHost(crawlURL.URL)
		if e.isHostCFBlocked(host) {
			e.recordSitemapDisposition(crawlURL.URL, storage.SitemapDispositionInterrupted, "challenge_blocked", time.Now().UTC())
			continue
		}

		// If this host is being CF-solved, park the URL directly without fetching.
		if e.isHostCFSolving(host) {
			e.holdURLForCF(host, crawlURL)
			continue
		}

		// Always fetch robots.txt for storage; only block if configured
		allowed := e.robots.IsAllowed(crawlURL.URL)
		if e.cfg.Crawler.RespectRobots && !allowed {
			applog.Infof("crawler", "%s Blocked by robots.txt: %s", e.logTag(), crawlURL.URL)
			e.recordSitemapDisposition(crawlURL.URL, storage.SitemapDispositionRobotsBlocked, "robots_blocked", time.Now().UTC())
			continue
		}

		result := e.fetch.FetchWithContextValidators(e.ctx, crawlURL.URL, crawlURL.Depth, crawlURL.FoundOn, e.httpValidators[crawlURL.URL])
		result.Attempt = crawlURL.Attempt

		// Only count first attempts for progress
		if crawlURL.Attempt == 0 {
			e.pagesCrawled.Add(1)
			e.lastProgressAt.Store(time.Now().Unix())
		}

		count := e.pagesCrawled.Load()
		if count%100 == 0 {
			applog.Infof("crawler", "%s Progress: %d pages, %d queued, %d retries",
				e.logTag(), count, e.front.Len(), e.pendingRetries.Load())
		}

		select {
		case out <- result:
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *Engine) parseWorker(id int, in <-chan *fetcher.FetchResult) {
	for result := range in {
		select {
		case <-e.ctx.Done():
			return
		default:
		}

		host := extractHost(result.URL)

		// Skip hosts permanently blocked after CF solve failure
		if e.isHostCFBlocked(host) {
			continue
		}

		// Cloudflare challenge detection — intercept before health tracking
		isCF := e.cfg.Crawler.Cloudflare.Enabled &&
			cfsolve.IsCFChallenge(result.StatusCode, result.Headers, result.Body)

		if isCF {
			e.lastProgressAt.Store(time.Now().Unix())
			firstForHost := e.holdForCFSolve(result)
			if firstForHost {
				applog.Infof("crawler", "%s Cloudflare challenge detected for %s, solving…", e.logTag(), host)
				go e.solveCFChallenge(host, result.URL)
			}
			continue // skip health tracking, retry, and storage
		}

		// Host health tracking BEFORE retry — 403/429 must be recorded even when retried
		switch {
		case result.StatusCode == 403 || result.StatusCode == 429:
			e.hostHealth.RecordRateLimit(host)
		case result.Error != "" || result.StatusCode >= 500:
			e.hostHealth.RecordFailure(host)
		default:
			e.hostHealth.RecordSuccess(host)
		}
		rp := e.resultsProcessed.Add(1)

		// Circuit breaker + adaptive throttle: check every 10 results (including retries)
		if rp > 0 && rp%10 == 0 {
			if rate := e.hostHealth.GlobalErrorRate(); rate > e.cfg.Crawler.Retry.MaxGlobalErrorRate {
				applog.Errorf("crawler", "%s STOPPING: global error rate %.2f exceeds threshold %.2f",
					e.logTag(), rate, e.cfg.Crawler.Retry.MaxGlobalErrorRate)
				e.Stop()
			}

			// Adaptive throttle on rate-limit responses (403/429)
			rlRate := e.hostHealth.RateLimitRate()
			currentDelay := e.front.Delay()
			switch {
			case rlRate > 0.20:
				// >20% rate-limited: aggressive slowdown
				newDelay := currentDelay * 2
				if newDelay < 2*time.Second {
					newDelay = 2 * time.Second
				}
				if newDelay > 30*time.Second {
					newDelay = 30 * time.Second
				}
				if newDelay != currentDelay {
					applog.Warnf("crawler", "%s Rate-limit throttle: %.0f%% rate-limited, delay %v -> %v",
						e.logTag(), rlRate*100, currentDelay, newDelay)
					e.front.SetDelay(newDelay)
				}
			case rlRate > 0.05:
				// 5-20% rate-limited: moderate slowdown
				newDelay := currentDelay
				if newDelay < 1*time.Second {
					newDelay = 1 * time.Second
				}
				if newDelay != currentDelay {
					applog.Warnf("crawler", "%s Rate-limit throttle: %.0f%% rate-limited, delay %v -> %v",
						e.logTag(), rlRate*100, currentDelay, newDelay)
					e.front.SetDelay(newDelay)
				}
			case rlRate < 0.02 && currentDelay > e.baseDelay:
				// <2% rate-limited: ease off, restore toward original delay
				newDelay := currentDelay / 2
				if newDelay < e.baseDelay {
					newDelay = e.baseDelay
				}
				applog.Infof("crawler", "%s Rate-limit easing: %.0f%% rate-limited, delay %v -> %v",
					e.logTag(), rlRate*100, currentDelay, newDelay)
				e.front.SetDelay(newDelay)
			}
		}

		// Retry decision (after health tracking so retries are counted)
		if e.shouldRetryResult(result) {
			e.enqueueRetry(result)
			if e.store != nil {
				if err := e.store.InsertRetryAttempt(e.ctx, e.session.ID, time.Now(), result.StatusCode, result.URL); err != nil {
					applog.Warnf("crawler", "failed to record retry attempt: %v", err)
				}
			}
			continue // skip storage
		}
		// Decrement pending retries if this was a retry attempt (success or final failure)
		if result.Attempt > 0 {
			e.pendingRetries.Add(-1)
		}

		now := time.Now()
		e.recordSitemapPageOutcome(result.URL, result.Attempt > 0, now)

		// Detect redirects: if the URL changed, we followed a redirect.
		// Store the original redirect status code instead of the final 200,
		// and skip content parsing (the body belongs to the final URL).
		isRedirect := len(result.RedirectChain) > 0 && result.URL != result.FinalURL
		if isRedirect {
			e.registerFinalURLScope(result)
		}

		// Build page row
		pageRow := storage.PageRow{
			CrawlSessionID:  e.session.ID,
			URL:             result.URL,
			FinalURL:        result.FinalURL,
			StatusCode:      uint16(result.StatusCode),
			ContentType:     result.ContentType,
			BodySize:        uint64(result.BodySize),
			BodyTruncated:   result.BodyTruncated,
			FetchDurationMs: uint64(result.Duration.Milliseconds()),
			Error:           result.Error,
			Depth:           uint16(result.Depth),
			FoundOn:         result.FoundOn,
			CrawledAt:       now,
			Headers:         result.Headers,
		}
		e.applyRescanMeta(&pageRow)

		// For redirects, store the first hop's status code (e.g. 301)
		// instead of the final response code (e.g. 200).
		if isRedirect {
			pageRow.StatusCode = uint16(result.RedirectChain[0].StatusCode)
			pageRow.BodySize = 0
		}
		e.stampPageOutcome(&pageRow, result, isRedirect, now)

		// Extract response headers info
		if enc, ok := result.Headers["Content-Encoding"]; ok {
			pageRow.ContentEncoding = enc
		}
		if xrt, ok := result.Headers["X-Robots-Tag"]; ok {
			pageRow.XRobotsTag = xrt
		}

		// Convert redirect chain
		for _, hop := range result.RedirectChain {
			pageRow.RedirectChain = append(pageRow.RedirectChain, storage.RedirectHopRow{
				URL:        hop.URL,
				StatusCode: uint16(hop.StatusCode),
			})
		}

		// For redirects: store the redirect row immediately, then create
		// a second page row for the final URL that gets the parsed content.
		if isRedirect {
			e.setSitemapEligibility(&pageRow, result, true, false)
			ensureNonNilArrays(&pageRow)
			e.buffer.AddPage(pageRow)

			// Create a new page row for the final URL with the actual content
			pageRow = storage.PageRow{
				CrawlSessionID:  e.session.ID,
				URL:             result.FinalURL,
				FinalURL:        result.FinalURL,
				StatusCode:      uint16(result.StatusCode),
				ContentType:     result.ContentType,
				BodySize:        uint64(result.BodySize),
				BodyTruncated:   result.BodyTruncated,
				FetchDurationMs: uint64(result.Duration.Milliseconds()),
				Error:           result.Error,
				Depth:           uint16(result.Depth),
				FoundOn:         result.URL,
				CrawledAt:       now,
				Headers:         result.Headers,
			}
			e.applyRescanMeta(&pageRow)
			e.stampPageOutcome(&pageRow, result, isRedirect, now)
			if enc, ok := result.Headers["Content-Encoding"]; ok {
				pageRow.ContentEncoding = enc
			}
			if xrt, ok := result.Headers["X-Robots-Tag"]; ok {
				pageRow.XRobotsTag = xrt
			}
		}

		// A 304 is durable Delta audit evidence, but has no body or graph
		// mutation to parse, extract, render, resource-check, or discover.
		if result.StatusCode == http.StatusNotModified {
			e.setSitemapEligibility(&pageRow, result, isRedirect, false)
			ensureNonNilArrays(&pageRow)
			e.buffer.AddPage(pageRow)
			continue
		}

		// Store raw HTML if enabled
		if e.cfg.Crawler.StoreHTML && result.IsHTML() && len(result.Body) > 0 {
			pageRow.BodyHTML = string(result.Body)
		}

		// Run extractors if configured
		if len(e.extractors) > 0 && result.IsHTML() && len(result.Body) > 0 {
			rows := extraction.RunExtractors(result.Body, pageRow.URL, e.session.ID, e.extractors, now)
			if len(rows) > 0 {
				e.bufferMu.RLock()
				buf := e.buffer
				e.bufferMu.RUnlock()
				if buf != nil {
					buf.AddExtractions(rows)
				}
			}
		}

		// Parse HTML if applicable
		pageParsed := false
		if result.IsHTML() && len(result.Body) > 0 && result.Error == "" {
			pageData, err := parser.ParseWithOptions(result.Body, result.FinalURL, parser.ParseOptions{
				FooterSelectors: e.footerSelectorPatterns,
				LinkPosition:    e.cfg.Crawler.StoreLinkPosition,
			})
			if err != nil {
				applog.Warnf("crawler", "Parse error for %s: %v", result.URL, err)
			} else {
				pageParsed = true
				pageRow.Title = pageData.Title
				pageRow.TitleLength = seoTextLength(pageData.Title)
				pageRow.Canonical = pageData.Canonical
				pageRow.MetaRobots = pageData.MetaRobots
				pageRow.MetaDescription = pageData.MetaDescription
				pageRow.MetaDescLength = seoTextLength(pageData.MetaDescription)
				pageRow.MetaKeywords = pageData.MetaKeywords
				pageRow.H1 = pageData.H1
				pageRow.H2 = pageData.H2
				pageRow.H3 = pageData.H3
				pageRow.H4 = pageData.H4
				pageRow.H5 = pageData.H5
				pageRow.H6 = pageData.H6
				pageRow.WordCount = uint32(pageData.WordCount)
				pageRow.ContentHash = pageData.ContentHash
				pageRow.Lang = pageData.Lang
				pageRow.OGTitle = pageData.OGTitle
				pageRow.OGDescription = pageData.OGDescription
				pageRow.OGImage = pageData.OGImage
				pageRow.SchemaTypes = pageData.SchemaTypes
				technicalReport := schema.ObserveTechnicalStructuredData(
					pageData.JSONLDBlocks, pageData.StructuredDataFormats, pageData.MicrodataTypes, "static",
				)
				if result.BodyTruncated {
					technicalReport = schema.MarkStructuredDataInputTruncated(technicalReport, "static")
				}
				pageRow.StructuredDataReport = technicalReport
				pageRow.StructuredDataStatus = technicalReport.Status
				pageRow.StructuredDataFormats = technicalReport.Formats
				pageRow.StructuredDataTypes = technicalReport.Types
				pageRow.PageCreatedAt = pageData.PublishedAt
				pageRow.PageModifiedAt = pageData.ModifiedAt
				pageRow.PageModifiedSource = pageData.ModifiedAtSource
				pageRow.PageModifiedPrecision = pageData.ModifiedAtPrecision
				pageRow.PageModifiedProvenance = "static." + pageData.ModifiedAtProvenance
				if pageRow.PageModifiedAt == nil {
					pageRow.PageModifiedAt = lastModifiedFromHeaders(result.Headers)
					if pageRow.PageModifiedAt != nil {
						pageRow.PageModifiedSource = "http_last_modified"
						pageRow.PageModifiedPrecision = "datetime"
						pageRow.PageModifiedProvenance = "http.last-modified"
					}
				}

				// Structured data validation
				if len(pageData.JSONLDBlocks) > 0 {
					sdItems := schema.ValidateAllBlocks(pageData.JSONLDBlocks, e.session.ID, pageRow.URL, now, "static")
					if len(sdItems) > 0 {
						e.bufferMu.RLock()
						buf := e.buffer
						e.bufferMu.RUnlock()
						if buf != nil {
							buf.AddStructuredData(sdItems)
						}
						v, errs, warns := schema.CountSummary(sdItems)
						pageRow.SchemaValidCount = v
						pageRow.SchemaErrorCount = errs
						pageRow.SchemaWarningCount = warns
					}
				}

				// Images
				pageRow.ImagesCount = uint16(len(pageData.Images))
				noAlt := 0
				for _, img := range pageData.Images {
					if img.Alt == "" {
						noAlt++
					}
				}
				pageRow.ImagesNoAlt = uint16(noAlt)

				// Hreflang
				for _, h := range pageData.Hreflang {
					pageRow.Hreflang = append(pageRow.Hreflang, storage.HreflangRow{
						Lang: h.Lang,
						URL:  h.URL,
					})
				}

				// Canonical self-referencing check
				if pageData.Canonical != "" {
					pageRow.CanonicalIsSelf = (pageData.Canonical == pageRow.URL)
				}

				// Indexability
				pageRow.IsIndexable, pageRow.IndexReason = computeIndexability(
					pageRow.StatusCode, pageData.MetaRobots, pageRow.XRobotsTag,
					pageData.Canonical, pageRow.URL, pageRow.URL,
				)

				// Process links
				var linkRows []storage.LinkRow
				var internalOut, externalOut uint32
				for _, link := range pageData.Links {
					linkRows = append(linkRows, storage.LinkRow{
						CrawlSessionID: e.session.ID,
						SourceURL:      pageRow.URL,
						TargetURL:      link.TargetURL,
						AnchorText:     link.AnchorText,
						Rel:            link.Rel,
						IsInternal:     link.IsInternal,
						Tag:            link.Tag,
						LinkLocation:   link.Location,
						Landmark:       link.Landmark,
						XPath:          link.XPath,
						Depth:          link.Depth,
						DocumentIndex:  link.DocumentIndex,
						BlockSignature: link.BlockSignature,
						CrawledAt:      now,
					})

					if link.IsInternal {
						internalOut++
						_ = e.admitDiscoveredURL(link.TargetURL, result.Depth+1, result.URL)
					} else {
						externalOut++
						if e.checkExternal && e.externalCh != nil {
							if _, loaded := e.externalChecked.LoadOrStore(link.TargetURL, struct{}{}); !loaded {
								select {
								case e.externalCh <- link.TargetURL:
								default:
								}
							}
						}
					}
				}
				pageRow.InternalLinksOut = internalOut
				pageRow.ExternalLinksOut = externalOut

				resourceRefs := e.processPageResources(pageRow.URL, pageData.Resources, nil)

				// JS rendering: check if this page needs rendering
				if e.renderPool != nil && needsBrowserRender(e.measureCWV, e.renderMode, result.Body, pageData) {
					e.stampPageOutcome(&pageRow, result, isRedirect, now)
					e.setSitemapEligibility(&pageRow, result, isRedirect, pageParsed)
					ensureNonNilArrays(&pageRow)
					select {
					case e.renderCh <- &renderItem{
						result:       result,
						staticData:   pageData,
						pageRow:      pageRow,
						linkRows:     linkRows,
						resourceRefs: resourceRefs,
					}:
						continue // renderWorker will handle buffer.AddPage
					case <-e.ctx.Done():
						// Context cancelled, fall through to store static data
					}
				}

				if len(linkRows) > 0 {
					e.buffer.AddLinks(linkRows)
				}
			}
		}

		e.stampPageOutcome(&pageRow, result, isRedirect, now)
		e.setSitemapEligibility(&pageRow, result, isRedirect, pageParsed)
		ensureNonNilArrays(&pageRow)
		e.buffer.AddPage(pageRow)
	}
}

func needsBrowserRender(measureCWV bool, mode renderer.DetectionMode, body []byte, pageData *parser.PageData) bool {
	return measureCWV || renderer.NeedsRendering(mode, body, pageData)
}

func lastModifiedFromHeaders(headers map[string]string) *time.Time {
	for key, value := range headers {
		if !strings.EqualFold(key, "Last-Modified") {
			continue
		}
		parsed, err := http.ParseTime(strings.TrimSpace(value))
		if err != nil {
			return nil
		}
		utc := parsed.UTC()
		return &utc
	}
	return nil
}

func (e *Engine) setSitemapEligibilityPolicy() {
	patterns := append([]string(nil), e.excludePatterns...)
	sort.Strings(patterns)
	policy, err := json.Marshal(struct {
		Revision        string   `json:"revision"`
		CrawlScope      string   `json:"crawl_scope"`
		RespectRobots   bool     `json:"respect_robots"`
		ExcludePatterns []string `json:"exclude_patterns"`
	}{
		Revision: "sitemap-eligibility-v1", CrawlScope: e.cfg.Crawler.CrawlScope,
		RespectRobots: e.cfg.Crawler.RespectRobots, ExcludePatterns: patterns,
	})
	if err != nil {
		e.eligibilityPolicyJSON = "{}"
	} else {
		e.eligibilityPolicyJSON = string(policy)
	}
	digest := sha256.Sum256([]byte(e.eligibilityPolicyJSON))
	e.eligibilityPolicyHash = hex.EncodeToString(digest[:])
}

func (e *Engine) stampPageOutcome(row *storage.PageRow, result *fetcher.FetchResult, requestedRedirect bool, observedAt time.Time) {
	if row == nil || result == nil {
		return
	}
	row.RequestedURL = result.URL
	row.OutcomeSourceSessionID = e.session.ID
	row.SitemapObservationCohortID = e.sitemapObservationCohortID
	row.OutcomeObservedAt = observedAt
	row.OutcomeStatusCode = uint16(result.StatusCode)
	if requestedRedirect && len(result.RedirectChain) > 0 {
		row.OutcomeStatusCode = uint16(result.RedirectChain[0].StatusCode)
	}
	row.OutcomeFinalStatusCode = uint16(result.StatusCode)
	row.SitemapEligibilitySourceSessionID = e.session.ID
	row.SitemapEligibilityPolicyJSON = e.eligibilityPolicyJSON
	row.SitemapEligibilityPolicyHash = e.eligibilityPolicyHash
}

func (e *Engine) setSitemapEligibility(row *storage.PageRow, result *fetcher.FetchResult, requestedRedirect, parsed bool) {
	if row == nil || result == nil {
		return
	}
	state, reason := "ineligible", "technical"
	switch {
	case result.StatusCode == http.StatusNotModified:
		state, reason = "unknown", "not_modified"
	case !e.isInScope(result.URL):
		state, reason = "excluded", "out_of_scope"
	case e.isExcluded(result.URL):
		state, reason = "excluded", "excluded_pattern"
	case requestedRedirect:
		state, reason = "ineligible", "redirect"
	case result.Error != "" || result.StatusCode < 200 || result.StatusCode >= 300:
		state, reason = "ineligible", "technical"
	case !result.IsHTML():
		state, reason = "ineligible", "non_html"
	case !parsed:
		state, reason = "ineligible", "parse_unavailable"
	case strings.Contains(strings.ToLower(row.MetaRobots), "noindex") || strings.Contains(strings.ToLower(row.XRobotsTag), "noindex"):
		state, reason = "ineligible", "noindex"
	case row.Canonical != "" && !row.CanonicalIsSelf && row.Canonical != result.URL && row.Canonical != result.FinalURL:
		state, reason = "ineligible", "canonical_away"
	default:
		state, reason = "eligible", "self_canonical_html_2xx"
	}
	row.SitemapEligibilityState = state
	row.SitemapEligibilityReason = reason
}

// retryDispatcher polls the retry queue and sends ready items to fetchCh.
func (e *Engine) retryDispatcher(ctx context.Context, fetchCh chan<- *frontier.CrawlURL) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for {
				item := e.retryQueue.PopReady()
				if item == nil {
					break
				}
				crawlURL := &frontier.CrawlURL{
					URL:     item.URL,
					Depth:   item.Depth,
					FoundOn: item.FoundOn,
					Attempt: item.Attempt,
				}
				select {
				case fetchCh <- crawlURL:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

// shouldRetryResult checks if a failed result should be retried.
func (e *Engine) shouldRetryResult(result *fetcher.FetchResult) bool {
	if !e.retryPolicy.ShouldRetry(result.StatusCode, result.Error, result.Attempt) {
		return false
	}
	host := extractHost(result.URL)
	return e.hostHealth.ShouldRetry(host, e.cfg.Crawler.Retry.MaxConsecutiveFails)
}

// enqueueRetry adds a failed result to the retry queue with computed delay.
func (e *Engine) enqueueRetry(result *fetcher.FetchResult) {
	nextAttempt := result.Attempt + 1
	retryAfter := result.Headers["Retry-After"]
	delay := e.retryPolicy.ComputeDelay(result.Attempt, retryAfter)

	host := extractHost(result.URL)
	applog.Infof("crawler", "%s Retry #%d for %s (status=%d, err=%q) in %v",
		e.logTag(), nextAttempt, result.URL, result.StatusCode, result.Error, delay)

	// Track pending retries (first enqueue only)
	if result.Attempt == 0 {
		e.pendingRetries.Add(1)
	}

	e.retryQueue.Push(&RetryItem{
		URL:      result.URL,
		Host:     host,
		Depth:    result.Depth,
		FoundOn:  result.FoundOn,
		Attempt:  nextAttempt,
		ReadyAt:  time.Now().Add(delay),
		LastCode: result.StatusCode,
		LastErr:  result.Error,
	})
}

// holdForCFSolve parks a URL in the CF hold queue while the challenge is being solved.
// Returns true if this is the first URL held for this host (caller should launch solver).
func (e *Engine) holdForCFSolve(result *fetcher.FetchResult) bool {
	host := extractHost(result.URL)
	e.cfHoldMu.Lock()
	defer e.cfHoldMu.Unlock()

	firstForHost := !e.cfSolvingHosts[host]
	if firstForHost {
		if e.cfSolvingHosts == nil {
			e.cfSolvingHosts = make(map[string]bool)
		}
		e.cfSolvingHosts[host] = true
	}

	held := e.cfHoldQueue[host]
	maxHold := e.cfg.Crawler.Cloudflare.MaxHoldURLs
	if maxHold <= 0 {
		maxHold = 1000
	}
	if len(held) >= maxHold {
		// Only warn once per overflow batch (every 100 drops)
		return firstForHost
	}
	e.cfHoldQueue[host] = append(held, &RetryItem{
		URL:     result.URL,
		Host:    host,
		Depth:   result.Depth,
		FoundOn: result.FoundOn,
	})
	return firstForHost
}

// isHostCFSolving returns true if a CF challenge is being solved for this host.
func (e *Engine) isHostCFSolving(host string) bool {
	e.cfHoldMu.Lock()
	defer e.cfHoldMu.Unlock()
	return e.cfSolvingHosts[host]
}

// holdURLForCF parks a CrawlURL in the CF hold queue without fetching it.
func (e *Engine) holdURLForCF(host string, cu *frontier.CrawlURL) {
	e.cfHoldMu.Lock()
	defer e.cfHoldMu.Unlock()

	held := e.cfHoldQueue[host]
	maxHold := e.cfg.Crawler.Cloudflare.MaxHoldURLs
	if maxHold <= 0 {
		maxHold = 1000
	}
	if len(held) >= maxHold {
		return
	}
	e.cfHoldQueue[host] = append(held, &RetryItem{
		URL:     cu.URL,
		Host:    host,
		Depth:   cu.Depth,
		FoundOn: cu.FoundOn,
	})
}

// solveCFChallenge resolves the Cloudflare challenge for a host and releases held URLs.
func (e *Engine) solveCFChallenge(host, challengeURL string) {
	e.pendingCFSolves.Add(1)
	defer e.pendingCFSolves.Add(-1)
	defer func() {
		if r := recover(); r != nil {
			applog.Errorf("crawler", "%s panic in CF solve for %s: %v", e.logTag(), host, r)
			e.releaseCFHold(host, false)
		}
	}()

	resolver := e.ensureCFResolver()
	result, err := resolver.Solve(e.ctx, challengeURL)
	if err != nil {
		applog.Warnf("crawler", "%s CF resolve error for %s: %v", e.logTag(), host, err)
		e.releaseCFHold(host, false)
		return
	}

	if result.Solved {
		// Inject cookies into the shared jar
		if u, parseErr := url.Parse(challengeURL); parseErr == nil && len(result.Cookies) > 0 {
			e.cookieJar.SetCookies(u, result.Cookies)
		}
		applog.Infof("crawler", "%s CF challenge solved for %s, got %d cookies", e.logTag(), host, len(result.Cookies))
		e.releaseCFHold(host, true)
	} else {
		applog.Warnf("crawler", "%s CF challenge failed for %s", e.logTag(), host)
		e.releaseCFHold(host, false)
	}
}

// ensureCFResolver lazily creates the shared ChallengeResolver instance.
func (e *Engine) ensureCFResolver() cfsolve.ChallengeResolver {
	e.cfHoldMu.Lock()
	defer e.cfHoldMu.Unlock()
	if e.cfResolver == nil {
		switch e.cfg.Crawler.Cloudflare.Resolver {
		case "api":
			e.cfResolver = cfsolve.NewAPIResolver(
				e.cfg.Crawler.Cloudflare.APIURL,
				e.cfg.Crawler.Cloudflare.APIKey,
				e.cfg.Crawler.Cloudflare.SolveTimeout,
			)
		default:
			e.cfResolver = &cfsolve.NullResolver{}
		}
	}
	return e.cfResolver
}

// cfBlockDuration is the cooldown period after a failed CF solve before retrying.
const cfBlockDuration = 10 * time.Minute

// isHostCFBlocked returns true if a host is temporarily blocked after a failed CF solve.
func (e *Engine) isHostCFBlocked(host string) bool {
	e.cfHoldMu.Lock()
	defer e.cfHoldMu.Unlock()
	expiry, ok := e.cfFailedHosts[host]
	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		delete(e.cfFailedHosts, host)
		return false
	}
	return true
}

// releaseCFHold re-enqueues URLs held during CF challenge resolution.
// If solved=true, URLs are retried with attempt=0 (fresh start with cookies).
// If solved=false, the host is blocked for cfBlockDuration and held URLs are dropped.
func (e *Engine) releaseCFHold(host string, solved bool) {
	e.cfHoldMu.Lock()
	items := e.cfHoldQueue[host]
	delete(e.cfHoldQueue, host)
	delete(e.cfSolvingHosts, host)
	if !solved {
		e.cfFailedHosts[host] = time.Now().Add(cfBlockDuration)
	}
	e.cfHoldMu.Unlock()

	if !solved {
		applog.Warnf("crawler", "%s CF-blocked %s for %v (%d URLs dropped)", e.logTag(), host, cfBlockDuration, len(items))
		return
	}

	if len(items) == 0 {
		return
	}

	for _, item := range items {
		e.retryQueue.Push(&RetryItem{
			URL:     item.URL,
			Host:    item.Host,
			Depth:   item.Depth,
			FoundOn: item.FoundOn,
			Attempt: 0,
			ReadyAt: time.Now(),
		})
	}
	applog.Infof("crawler", "%s Released %d CF-held URLs for %s", e.logTag(), len(items), host)
}

// extractHost returns the host portion of a URL.
func extractHost(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	return u.Host
}

// computeIndexability determines if a page is indexable and why not.
func computeIndexability(statusCode uint16, metaRobots, xRobotsTag, canonical, finalURL, originalURL string) (bool, string) {
	// Non-2xx status codes are not indexable
	if statusCode < 200 || statusCode >= 300 {
		if statusCode >= 300 && statusCode < 400 {
			return false, "redirect"
		}
		return false, fmt.Sprintf("status_%d", statusCode)
	}

	// Check meta robots
	lower := strings.ToLower(metaRobots)
	if strings.Contains(lower, "noindex") {
		return false, "meta_noindex"
	}

	// Check X-Robots-Tag header
	if strings.Contains(strings.ToLower(xRobotsTag), "noindex") {
		return false, "x_robots_noindex"
	}

	// Check canonical pointing elsewhere
	if canonical != "" && canonical != finalURL && canonical != originalURL {
		return false, "canonical_mismatch"
	}

	return true, ""
}

// externalCheckWorker checks external URLs and buffers the results.
func (e *Engine) externalCheckWorker() {
	client := e.newCheckClient()
	for rawURL := range e.externalCh {
		if e.ctx.Err() != nil {
			continue // Skip remaining items during shutdown
		}
		start := time.Now()
		check := storage.ExternalLinkCheck{
			CrawlSessionID: e.session.ID,
			URL:            rawURL,
			CheckedAt:      time.Now(),
			NSExists:       true,
		}
		req, err := http.NewRequestWithContext(e.ctx, "GET", rawURL, nil)
		if err != nil {
			check.Error = fetcher.CategorizeError(err)
			check.ResponseTimeMs = uint32(time.Since(start).Milliseconds())
			e.bufferExternalCheck(check)
			continue
		}
		req.Header.Set("User-Agent", e.cfg.Crawler.UserAgent)
		resp, err := client.Do(req)
		check.ResponseTimeMs = uint32(time.Since(start).Milliseconds())
		if err != nil {
			check.Error = fetcher.CategorizeError(err)
		} else {
			resp.Body.Close()
			check.StatusCode = uint16(resp.StatusCode)
			check.ContentType = resp.Header.Get("Content-Type")
			if resp.Request.URL.String() != rawURL {
				check.RedirectURL = resp.Request.URL.String()
			}
		}

		// NS check for DNS failures: verify if nameservers exist (expired domain detection)
		if check.Error == "dns_not_found" {
			host := extractHost(rawURL)
			if domain, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
				if _, nsErr := net.LookupNS(domain); nsErr != nil {
					check.NSExists = false
					check.NSError = nsErr.Error()
				}
			}
		}

		e.bufferExternalCheck(check)
	}
}

func (e *Engine) bufferExternalCheck(check storage.ExternalLinkCheck) {
	e.externalCheckMu.Lock()
	e.externalCheckBuf = append(e.externalCheckBuf, check)
	if len(e.externalCheckBuf) >= 50 {
		batch := e.externalCheckBuf
		e.externalCheckBuf = nil
		e.externalCheckMu.Unlock()
		if err := e.store.InsertExternalLinkChecks(e.ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to insert external link checks: %v", err)
		}
		return
	}
	e.externalCheckMu.Unlock()
}

func (e *Engine) flushExternalChecks() {
	e.externalCheckMu.Lock()
	batch := e.externalCheckBuf
	e.externalCheckBuf = nil
	e.externalCheckMu.Unlock()
	if len(batch) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.store.InsertExternalLinkChecks(ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to flush external link checks: %v", err)
		} else {
			applog.Infof("crawler", "%s Flushed %d external link checks", e.logTag(), len(batch))
		}
	}
}

func (e *Engine) processPageResources(pageURL string, resources []parser.PageResource, refs map[string]struct{}) map[string]struct{} {
	if !e.checkResources || e.resourceCh == nil {
		return refs
	}
	if refs == nil {
		refs = make(map[string]struct{}, len(resources))
	}
	for _, res := range resources {
		key := res.URL + "|" + res.ResourceType
		if _, exists := refs[key]; exists {
			continue
		}
		refs[key] = struct{}{}

		e.bufferResourceRef(storage.PageResourceRef{
			CrawlSessionID: e.session.ID,
			PageURL:        pageURL,
			ResourceURL:    res.URL,
			ResourceType:   res.ResourceType,
			IsInternal:     res.IsInternal,
		})

		// Check each unique resource URL only once per crawl session.
		if _, loaded := e.resourceChecked.LoadOrStore(res.URL, struct{}{}); !loaded {
			select {
			case e.resourceCh <- resourceCheckItem{
				URL:          res.URL,
				ResourceType: res.ResourceType,
				IsInternal:   res.IsInternal,
			}:
			default:
			}
		}
	}
	return refs
}

// resourceCheckWorker checks resource URLs and buffers the results.
func (e *Engine) resourceCheckWorker() {
	client := e.newCheckClient()
	for item := range e.resourceCh {
		if e.ctx.Err() != nil {
			continue // Skip remaining items during shutdown
		}
		start := time.Now()
		check := storage.PageResourceCheck{
			CrawlSessionID: e.session.ID,
			URL:            item.URL,
			ResourceType:   item.ResourceType,
			IsInternal:     item.IsInternal,
			CheckedAt:      time.Now(),
		}
		req, err := http.NewRequestWithContext(e.ctx, "GET", item.URL, nil)
		if err != nil {
			check.Error = err.Error()
			check.ResponseTimeMs = uint32(time.Since(start).Milliseconds())
			e.bufferResourceCheck(check)
			continue
		}
		req.Header.Set("User-Agent", e.cfg.Crawler.UserAgent)
		resp, err := client.Do(req)
		check.ResponseTimeMs = uint32(time.Since(start).Milliseconds())
		if err != nil {
			check.Error = err.Error()
		} else {
			resp.Body.Close()
			check.StatusCode = uint16(resp.StatusCode)
			check.ContentType = resp.Header.Get("Content-Type")
			if resp.Request.URL.String() != item.URL {
				check.RedirectURL = resp.Request.URL.String()
			}
		}
		e.bufferResourceCheck(check)
	}
}

func (e *Engine) bufferResourceCheck(check storage.PageResourceCheck) {
	e.resourceCheckMu.Lock()
	e.resourceCheckBuf = append(e.resourceCheckBuf, check)
	if len(e.resourceCheckBuf) >= 50 {
		batch := e.resourceCheckBuf
		e.resourceCheckBuf = nil
		e.resourceCheckMu.Unlock()
		if err := e.store.InsertPageResourceChecks(e.ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to insert page resource checks: %v", err)
		}
		return
	}
	e.resourceCheckMu.Unlock()
}

func (e *Engine) flushResourceChecks() {
	e.resourceCheckMu.Lock()
	batch := e.resourceCheckBuf
	e.resourceCheckBuf = nil
	e.resourceCheckMu.Unlock()
	if len(batch) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.store.InsertPageResourceChecks(ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to flush page resource checks: %v", err)
		} else {
			applog.Infof("crawler", "Flushed %d page resource checks", len(batch))
		}
	}
}

func (e *Engine) bufferResourceRef(ref storage.PageResourceRef) {
	e.resourceRefMu.Lock()
	e.resourceRefBuf = append(e.resourceRefBuf, ref)
	if len(e.resourceRefBuf) >= 200 {
		batch := e.resourceRefBuf
		e.resourceRefBuf = nil
		e.resourceRefMu.Unlock()
		if err := e.store.InsertPageResourceRefs(e.ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to insert page resource refs: %v", err)
		}
		return
	}
	e.resourceRefMu.Unlock()
}

func (e *Engine) flushResourceRefs() {
	e.resourceRefMu.Lock()
	batch := e.resourceRefBuf
	e.resourceRefBuf = nil
	e.resourceRefMu.Unlock()
	if len(batch) > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := e.store.InsertPageResourceRefs(ctx, batch); err != nil {
			applog.Warnf("crawler", "failed to flush page resource refs: %v", err)
		} else {
			applog.Infof("crawler", "Flushed %d page resource refs", len(batch))
		}
	}
}

// discoverAndPersistSitemaps fetches sitemaps from robots.txt directives and persists them.
func (e *Engine) discoverAndPersistSitemaps() {
	sitemapURLs := e.robots.SitemapURLs()
	var observation fetcher.SitemapObservation
	if len(sitemapURLs) == 0 {
		now := time.Now().UTC()
		observation = fetcher.SitemapObservation{
			StartedAt: now, FetchedAt: now, FinishedAt: now,
			Trust:   fetcher.SitemapTrustUnavailable,
			Failure: &fetcher.SitemapFailure{Kind: fetcher.SitemapFailureNoRoots, Message: "no sitemap URLs were available"},
		}
	} else {
		observation = fetcher.ObserveSitemaps(e.ctx, e.fetch.Client(), e.cfg.Crawler.UserAgent, sitemapURLs)
	}
	observationRow, evidence := storage.SitemapAuditFromObservation(e.session.ID, sitemapURLs, observation)
	if err := e.store.InsertSitemapObservation(e.ctx, observationRow); err != nil {
		applog.Warnf("crawler", "%s failed to persist sitemap observation: %v", e.logTag(), err)
		e.recordSitemapPersistenceErrorDispositions(evidence, time.Now().UTC())
		return
	}
	e.sitemapObservationCohortID = e.session.ID

	sitemapEntries := observation.Entries

	parentMap := make(map[string]string)
	for _, entry := range sitemapEntries {
		if entry.Type == "index" {
			for _, child := range entry.Sitemaps {
				parentMap[child] = entry.URL
			}
		}
	}

	var sitemapRows []storage.SitemapRow
	var sitemapURLRows []storage.SitemapURLRow

	for _, entry := range sitemapEntries {
		sitemapRows = append(sitemapRows, storage.SitemapRow{
			CrawlSessionID: e.session.ID,
			URL:            entry.URL,
			Type:           entry.Type,
			URLCount:       uint32(len(entry.URLs)),
			ParentURL:      parentMap[entry.URL],
			StatusCode:     uint16(entry.StatusCode),
			FetchedAt:      observation.FetchedAt,
		})
		for _, u := range entry.URLs {
			sitemapURLRows = append(sitemapURLRows, storage.SitemapURLRow{
				CrawlSessionID: e.session.ID,
				SitemapURL:     entry.URL,
				Loc:            u.Loc,
				LastMod:        u.LastMod,
				ChangeFreq:     u.ChangeFreq,
				Priority:       u.Priority,
			})
		}
	}

	if err := e.store.InsertSitemaps(e.ctx, sitemapRows); err != nil {
		applog.Warnf("crawler", "failed to persist sitemaps: %v", err)
	}
	if err := e.store.InsertSitemapURLs(e.ctx, sitemapURLRows); err != nil {
		applog.Warnf("crawler", "failed to persist sitemap URLs: %v", err)
	}
	if err := e.store.InsertSitemapURLEvidence(e.ctx, evidence); err != nil {
		applog.Warnf("crawler", "%s failed to persist sitemap URL evidence: %v", e.logTag(), err)
		e.recordSitemapPersistenceErrorDispositions(evidence, time.Now().UTC())
	} else if err := e.initializeSitemapDispositions(e.ctx, evidence); err != nil {
		applog.Warnf("crawler", "%s failed to persist sitemap dispositions: %v", e.logTag(), err)
		e.recordSitemapPersistenceErrorDispositions(evidence, time.Now().UTC())
	}
	if len(sitemapRows) > 0 {
		applog.Infof("crawler", "Persisted %d sitemaps (%d URLs total)", len(sitemapRows), len(sitemapURLRows))
	}

	// Build sitemap URL set for priority boosting (used in both modes)
	if len(sitemapURLRows) > 0 {
		e.sitemapURLSet = make(map[string]bool, len(sitemapURLRows))
		for _, su := range sitemapURLRows {
			norm, err := normalizer.Normalize(su.Loc)
			if err != nil {
				continue
			}
			e.sitemapURLSet[norm] = true
		}
		applog.Infof("crawler", "Built sitemap URL set: %d URLs for priority boosting", len(e.sitemapURLSet))
	}

	if e.sitemapOnly && len(sitemapURLRows) > 0 {
		added := 0
		for _, su := range sitemapURLRows {
			norm, err := normalizer.Normalize(su.Loc)
			if err != nil {
				continue
			}
			if e.isInScope(norm) {
				e.front.Add(frontier.CrawlURL{URL: norm, Priority: 1, Depth: 1})
				added++
			}
		}
		applog.Infof("crawler", "Sitemap-only mode: enqueued %d URLs from sitemaps", added)
	} else if e.scheduleSitemaps && len(sitemapURLRows) > 0 {
		e.scheduleFullCrawlSitemapURLs(sitemapURLRows)
	}
}

func (e *Engine) scheduleFullCrawlSitemapURLs(sitemapURLRows []storage.SitemapURLRow) {
	var dispositionRows []storage.SitemapDispositionRow
	seedURLs := make(map[string]struct{}, len(e.sitemapSeedURLs))
	for _, seedURL := range e.sitemapSeedURLs {
		seedURLs[seedURL] = struct{}{}
	}
	processedURLs := make(map[string]struct{})
	eligibleSeedCount := e.fullCrawlSitemapSeedCount()
	scheduledSitemapCount := int64(0)
	for _, row := range sitemapURLRows {
		if e.ctx.Err() != nil {
			break
		}
		normalized, err := normalizer.NormalizeAbsoluteHTTPURL(row.Loc)
		if err != nil || !e.isInScope(normalized) || e.isExcluded(normalized) {
			continue
		}
		if _, isSeed := seedURLs[normalized]; isSeed {
			continue
		}
		if _, alreadyProcessed := processedURLs[normalized]; alreadyProcessed {
			continue
		}
		processedURLs[normalized] = struct{}{}
		if budget := e.cfg.Crawler.DiscoveryBudget; budget != nil && e.discoveredPages >= *budget {
			continue
		}
		pageLimitReached := e.maxPages > 0 && e.pagesCrawled.Load()+int64(eligibleSeedCount)+scheduledSitemapCount >= e.maxPages
		if pageLimitReached {
			dispositionRows = append(dispositionRows, e.advanceSitemapDisposition(normalized, storage.SitemapDispositionLimitInterrupted, "max_pages", time.Now().UTC())...)
			continue
		}
		if e.cfg.Crawler.RespectRobots && !e.robots.IsAllowed(normalized) {
			dispositionRows = append(dispositionRows, e.advanceSitemapDisposition(normalized, storage.SitemapDispositionRobotsBlocked, "robots_blocked", time.Now().UTC())...)
			continue
		}
		if e.ctx.Err() != nil {
			break
		}

		// Sitemap scheduling runs during prefetch before worker discovery starts.
		added := e.front.Add(frontier.CrawlURL{
			URL: normalized, Priority: e.seedCount, Depth: 1, FoundOn: row.SitemapURL,
		})
		if added {
			e.discoveredPages++
			scheduledSitemapCount++
			dispositionRows = append(dispositionRows, e.advanceSitemapDisposition(normalized, storage.SitemapDispositionQueued, "full_crawl_sitemap_scheduled", time.Now().UTC())...)
		}
	}
	if len(dispositionRows) > 0 {
		ctx, cancel := fullCrawlSitemapDispositionFlushContext(e.ctx)
		defer cancel()
		e.insertSitemapDispositionRows(ctx, dispositionRows)
	}
}

func fullCrawlSitemapDispositionFlushContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
}

func (e *Engine) fullCrawlSitemapSeedCount() int {
	count := 0
	for _, seedURL := range e.sitemapSeedURLs {
		if !e.cfg.Crawler.RespectRobots || e.robots.IsAllowed(seedURL) {
			count++
		}
	}
	return count
}

// persistRobotsData saves cached robots.txt data to storage.
func (e *Engine) persistRobotsData() {
	entries := e.robots.Entries()
	if len(entries) == 0 {
		return
	}
	var robotsRows []storage.RobotsRow
	for host, entry := range entries {
		robotsRows = append(robotsRows, storage.RobotsRow{
			CrawlSessionID: e.session.ID,
			Host:           host,
			StatusCode:     uint16(entry.StatusCode),
			Content:        entry.Content,
			FetchedAt:      entry.FetchedAt,
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := e.store.InsertRobotsData(ctx, robotsRows); err != nil {
		applog.Warnf("crawler", "failed to persist robots.txt data: %v", err)
	} else {
		applog.Infof("crawler", "%s Persisted robots.txt for %d hosts", e.logTag(), len(robotsRows))
	}
}

// finalizeSession recomputes derived analytics before publishing a terminal status.
// Uses a dedicated context because the crawl context (e.ctx) may already be cancelled.
func (e *Engine) finalizeSession(bufState storage.BufferErrorState) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	if total, err := e.store.CountPages(ctx, e.session.ID); err == nil {
		e.session.Pages = total
	} else {
		e.session.Pages = uint64(e.pagesCrawled.Load())
	}
	applog.Infof("crawler", "%s Finalizing %d pages before publishing terminal status...", e.logTag(), e.session.Pages)

	if err := e.store.RecomputeDepths(ctx, e.session.ID, e.session.SeedURLs); err != nil {
		applog.Warnf("crawler", "%s depth recomputation failed: %v", e.logTag(), err)
	}
	cancel()
	pageRankErr := withFreshPageRankFinalizationContext(func(pageRankCtx context.Context) error {
		return e.store.ComputePageRankWithOptions(pageRankCtx, e.session.ID, storage.PageRankOptions{
			IncludeFooterLinks: e.includeFooterLinksInPageRank,
			FooterSelectors:    append([]string(nil), e.footerSelectorPatterns...),
		})
	})
	if pageRankErr != nil {
		applog.Warnf("crawler", "%s PageRank computation failed: %v", e.logTag(), pageRankErr)
	}
	e.recordFinalizationMetadata(bufState, pageRankErr)
	e.session.PrimaryRequestPressure = e.fetch.PressureSummary()
	nearDuplicatesCtx, nearDuplicatesCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer nearDuplicatesCancel()
	if err := e.store.ComputeNearDuplicates(nearDuplicatesCtx, e.session.ID); err != nil {
		applog.Warnf("crawler", "%s near-duplicate computation failed: %v", e.logTag(), err)
	}

	// Quality evaluation only considers terminal sessions, so publish the status
	// after PageRank and the other derived fields are ready. Stop state is checked
	// again here because an operator can stop an engine during finalization.
	finalStatus := finalizationStatus(e.stopped.Load(), bufState, pageRankErr)
	if finalStatus == "stopped" {
		e.session.Stop = e.stopMetadata()
	}
	dispositionCtx, dispositionCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err := e.finalizeSitemapDispositions(dispositionCtx); err != nil {
		applog.Warnf("crawler", "%s failed to finalize sitemap dispositions: %v", e.logTag(), err)
	}
	dispositionCancel()
	e.session.Status = finalStatus
	e.session.FinishedAt = time.Now()
	row := e.session.ToStorageRow()
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer statusCancel()
	if err := e.store.InsertSession(statusCtx, row); err != nil {
		applog.Errorf("crawler", "updating finalized session: %v", err)
		return fmt.Errorf("persisting finalized session: %w", err)
	}

	applog.Infof("crawler", "%s Finalization complete; session marked %s", e.logTag(), finalStatus)
	if pageRankErr != nil && finalStatus != "stopped" {
		return fmt.Errorf("computing PageRank: %w", pageRankErr)
	}
	return nil
}

func withFreshPageRankFinalizationContext(compute func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	return compute(ctx)
}

func (e *Engine) recordFinalizationMetadata(bufState storage.BufferErrorState, pageRankErr error) {
	e.session.Finalization = config.SessionFinalizationMetadata{
		LostPages: bufState.LostPages,
		LostLinks: bufState.LostLinks,
	}
	if pageRankErr != nil {
		e.session.Finalization.PageRankFailure = storage.SanitizeOperationalEmailReason(pageRankErr.Error())
	}
	if (bufState.LostPages > 0 || bufState.LostLinks > 0) && bufState.LastError != nil {
		e.session.Finalization.BufferFailure = storage.SanitizeOperationalEmailReason(bufState.LastError.Error())
	}
}

func finalizationStatus(stopped bool, bufState storage.BufferErrorState, pageRankErr error) string {
	if stopped {
		return "stopped"
	}
	if bufState.LostPages > 0 || bufState.LostLinks > 0 || pageRankErr != nil {
		return "completed_with_errors"
	}
	return "completed"
}

// newCheckClient creates an HTTP client for external/resource check workers.
func (e *Engine) newCheckClient() *http.Client {
	dialOpts := fetcher.DialOptions{
		SourceIP:        e.cfg.Crawler.SourceIP,
		ForceIPv4:       e.cfg.Crawler.ForceIPv4,
		AllowPrivateIPs: e.cfg.Crawler.AllowPrivateIPs,
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			DialContext: fetcher.SafeDialContextWithOpts(dialOpts),
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}
}

// renderWorker receives pages that need JS rendering, renders them, computes diffs, and stores results.
func (e *Engine) renderWorker(id int, in <-chan *renderItem) {
	for item := range in {
		select {
		case <-e.ctx.Done():
			// Store static data on cancellation
			e.buffer.AddPage(item.pageRow)
			if len(item.linkRows) > 0 {
				e.buffer.AddLinks(item.linkRows)
			}
			continue
		default:
		}

		finalURL := item.result.FinalURL
		if finalURL == "" {
			finalURL = item.result.URL
		}
		renderedParsed := false

		var renderResult *renderer.RenderResult
		if e.measureCWV {
			renderResult = e.renderPool.RenderWithCWV(e.ctx, finalURL)
		} else {
			renderResult = e.renderPool.Render(e.ctx, finalURL)
		}

		item.pageRow.JSRendered = true
		item.pageRow.JSRenderDurationMs = uint64(renderResult.RenderDuration.Milliseconds())

		// Copy CWV data if measured
		if renderResult.CWVMeasured {
			item.pageRow.CWVMeasured = true
			item.pageRow.CWVLCP = renderResult.CWVLCP
			item.pageRow.CWVCLS = renderResult.CWVCLS
			item.pageRow.CWVTTFB = renderResult.CWVTTFB
		} else if e.measureCWV {
			applog.Warnf("crawler", "CWV measurement unavailable for %s: %s", finalURL, renderResult.CWVError)
		}

		if renderResult.Error != nil {
			item.pageRow.JSRenderError = renderResult.Error.Error()
			applog.Warnf("crawler", "Render error for %s: %v", finalURL, renderResult.Error)
		} else {
			// Re-parse rendered HTML
			renderedData, err := parser.ParseWithOptions([]byte(renderResult.RenderedHTML), finalURL, parser.ParseOptions{
				FooterSelectors: e.footerSelectorPatterns,
				LinkPosition:    e.cfg.Crawler.StoreLinkPosition,
			})
			if err != nil {
				item.pageRow.JSRenderError = fmt.Sprintf("parse rendered: %v", err)
			} else {
				renderedParsed = true
				// Populate rendered fields
				item.pageRow.RenderedTitle = renderedData.Title
				item.pageRow.RenderedMetaDescription = renderedData.MetaDescription
				item.pageRow.RenderedH1 = renderedData.H1
				item.pageRow.RenderedWordCount = uint32(renderedData.WordCount)
				item.pageRow.RenderedCanonical = renderedData.Canonical
				item.pageRow.RenderedMetaRobots = renderedData.MetaRobots
				item.pageRow.RenderedSchemaTypes = renderedData.SchemaTypes
				renderedObservation := schema.ObserveTechnicalStructuredData(
					renderedData.JSONLDBlocks, renderedData.StructuredDataFormats, renderedData.MicrodataTypes, "rendered",
				)
				item.pageRow.StructuredDataReport = schema.AggregateTechnicalStructuredData(
					item.pageRow.StructuredDataReport, renderedObservation,
				)
				item.pageRow.StructuredDataStatus = item.pageRow.StructuredDataReport.Status
				item.pageRow.StructuredDataFormats = item.pageRow.StructuredDataReport.Formats
				item.pageRow.StructuredDataTypes = item.pageRow.StructuredDataReport.Types
				if item.pageRow.PageCreatedAt == nil {
					item.pageRow.PageCreatedAt = renderedData.PublishedAt
				}
				if item.staticData.ModifiedAt == nil && renderedData.ModifiedAt != nil {
					item.pageRow.PageModifiedAt = renderedData.ModifiedAt
					item.pageRow.PageModifiedSource = renderedData.ModifiedAtSource
					item.pageRow.PageModifiedPrecision = renderedData.ModifiedAtPrecision
					item.pageRow.PageModifiedProvenance = "rendered." + renderedData.ModifiedAtProvenance
				}

				// Count rendered links and images
				item.pageRow.RenderedLinksCount = uint32(len(renderedData.Links))
				item.pageRow.RenderedImagesCount = uint16(len(renderedData.Images))
				item.resourceRefs = e.processPageResources(item.pageRow.URL, renderedData.Resources, item.resourceRefs)

				// Store rendered HTML if store_html is enabled
				if e.cfg.Crawler.StoreHTML {
					item.pageRow.RenderedBodyHTML = renderResult.RenderedHTML
				}

				// Validate rendered structured data
				if len(renderedData.JSONLDBlocks) > 0 {
					sdItems := schema.ValidateAllBlocks(renderedData.JSONLDBlocks, e.session.ID, item.result.URL, time.Now(), "rendered")
					if len(sdItems) > 0 {
						e.bufferMu.RLock()
						buf := e.buffer
						e.bufferMu.RUnlock()
						if buf != nil {
							buf.AddStructuredData(sdItems)
						}
						// Update summary counters: merge rendered into static
						// (take the totals from rendered if it found more items)
						v, errs, warns := schema.CountSummary(sdItems)
						if v > item.pageRow.SchemaValidCount {
							item.pageRow.SchemaValidCount = v
						}
						if errs > item.pageRow.SchemaErrorCount {
							item.pageRow.SchemaErrorCount = errs
						}
						if warns > item.pageRow.SchemaWarningCount {
							item.pageRow.SchemaWarningCount = warns
						}
					}
				}

				// Compute diffs
				computeJSDiffs(&item.pageRow, item.staticData, renderedData)

				// The rendered DOM is the effective document for SEO analysis.
				// Keep the original response fields separately for diagnostics.
				promoteRenderedData(&item.pageRow, item.staticData, renderedData, renderResult.RenderedHTML, finalURL)
				item.linkRows, item.pageRow.InternalLinksOut, item.pageRow.ExternalLinksOut =
					buildLinkRows(e.session.ID, item.pageRow.URL, renderedData.Links, time.Now())

				// Discover new links from rendered content and check rendered
				// external destinations. Persistence is independent of whether
				// JS-only URLs are followed.
				for _, link := range renderedData.Links {
					if link.IsInternal {
						if e.followJSLinks {
							_ = e.admitDiscoveredURL(link.TargetURL, item.result.Depth+1, item.result.URL)
						}
					} else if e.checkExternal && e.externalCh != nil {
						if _, loaded := e.externalChecked.LoadOrStore(link.TargetURL, struct{}{}); !loaded {
							select {
							case e.externalCh <- link.TargetURL:
							default:
							}
						}
					}
				}
			}
		}

		isRedirect := len(item.result.RedirectChain) > 0 && item.result.URL != item.result.FinalURL
		e.setSitemapEligibility(&item.pageRow, item.result, isRedirect, item.staticData != nil || renderedParsed)
		ensureNonNilArrays(&item.pageRow)
		e.buffer.AddPage(item.pageRow)
		if len(item.linkRows) > 0 {
			e.buffer.AddLinks(item.linkRows)
		}
	}
}

func buildLinkRows(sessionID, sourceURL string, links []parser.Link, crawledAt time.Time) ([]storage.LinkRow, uint32, uint32) {
	rows := make([]storage.LinkRow, 0, len(links))
	var internalOut, externalOut uint32
	for _, link := range links {
		rows = append(rows, storage.LinkRow{
			CrawlSessionID: sessionID,
			SourceURL:      sourceURL,
			TargetURL:      link.TargetURL,
			AnchorText:     link.AnchorText,
			Rel:            link.Rel,
			IsInternal:     link.IsInternal,
			Tag:            link.Tag,
			LinkLocation:   link.Location,
			Landmark:       link.Landmark,
			XPath:          link.XPath,
			Depth:          link.Depth,
			DocumentIndex:  link.DocumentIndex,
			BlockSignature: link.BlockSignature,
			CrawledAt:      crawledAt,
		})
		if link.IsInternal {
			internalOut++
		} else {
			externalOut++
		}
	}
	return rows, internalOut, externalOut
}

func promoteRenderedData(row *storage.PageRow, static, rendered *parser.PageData, renderedHTML, finalURL string) {
	row.StaticTitle = static.Title
	row.StaticMetaDescription = static.MetaDescription
	row.StaticH1 = append([]string(nil), static.H1...)
	row.StaticWordCount = uint32(static.WordCount)
	row.StaticCanonical = static.Canonical
	row.StaticMetaRobots = static.MetaRobots
	row.StaticLinksCount = uint32(len(static.Links))
	row.StaticImagesCount = uint16(len(static.Images))
	row.StaticContentHash = static.ContentHash
	if row.BodyHTML != "" {
		row.StaticBodyHTML = row.BodyHTML
		row.BodyHTML = renderedHTML
	}

	row.Title = rendered.Title
	row.TitleLength = seoTextLength(rendered.Title)
	row.Canonical = rendered.Canonical
	row.CanonicalIsSelf = rendered.Canonical != "" &&
		(rendered.Canonical == row.URL || rendered.Canonical == finalURL)
	row.MetaRobots = rendered.MetaRobots
	row.MetaDescription = rendered.MetaDescription
	row.MetaDescLength = seoTextLength(rendered.MetaDescription)
	row.MetaKeywords = rendered.MetaKeywords
	row.H1 = append([]string(nil), rendered.H1...)
	row.H2 = append([]string(nil), rendered.H2...)
	row.H3 = append([]string(nil), rendered.H3...)
	row.H4 = append([]string(nil), rendered.H4...)
	row.H5 = append([]string(nil), rendered.H5...)
	row.H6 = append([]string(nil), rendered.H6...)
	row.WordCount = uint32(rendered.WordCount)
	row.ContentHash = rendered.ContentHash
	row.Lang = rendered.Lang
	row.OGTitle = rendered.OGTitle
	row.OGDescription = rendered.OGDescription
	row.OGImage = rendered.OGImage
	row.SchemaTypes = append([]string(nil), rendered.SchemaTypes...)
	if rendered.PublishedAt != nil {
		row.PageCreatedAt = rendered.PublishedAt
	}
	if rendered.ModifiedAt != nil {
		row.PageModifiedAt = rendered.ModifiedAt
	}

	row.ImagesCount = uint16(len(rendered.Images))
	row.ImagesNoAlt = 0
	for _, image := range rendered.Images {
		if image.Alt == "" {
			row.ImagesNoAlt++
		}
	}

	row.Hreflang = row.Hreflang[:0]
	for _, entry := range rendered.Hreflang {
		row.Hreflang = append(row.Hreflang, storage.HreflangRow{
			Lang: entry.Lang,
			URL:  entry.URL,
		})
	}

	row.IsIndexable, row.IndexReason = computeIndexability(
		row.StatusCode,
		rendered.MetaRobots,
		row.XRobotsTag,
		rendered.Canonical,
		finalURL,
		row.URL,
	)
}

func seoTextLength(value string) uint16 {
	return uint16(utf8.RuneCountInString(value))
}

// computeJSDiffs compares static and rendered page data and sets diff flags.
func computeJSDiffs(row *storage.PageRow, static, rendered *parser.PageData) {
	// Title
	row.JSChangedTitle = strings.TrimSpace(static.Title) != strings.TrimSpace(rendered.Title)

	// Description
	row.JSChangedDescription = strings.TrimSpace(static.MetaDescription) != strings.TrimSpace(rendered.MetaDescription)

	// H1
	row.JSChangedH1 = !stringSlicesEqual(static.H1, rendered.H1)

	// Canonical
	row.JSChangedCanonical = strings.TrimSpace(static.Canonical) != strings.TrimSpace(rendered.Canonical)

	// Content: word count changed by >20%
	if static.WordCount > 0 {
		delta := float64(rendered.WordCount-static.WordCount) / float64(static.WordCount)
		if delta < 0 {
			delta = -delta
		}
		row.JSChangedContent = delta > 0.2
	} else {
		row.JSChangedContent = rendered.WordCount > 50
	}

	// Links delta
	row.JSAddedLinks = int32(len(rendered.Links)) - int32(len(static.Links))

	// Images delta
	row.JSAddedImages = int32(len(rendered.Images)) - int32(len(static.Images))

	// Schema: check if rendered has types not in static
	staticSchemaSet := make(map[string]bool)
	for _, t := range static.SchemaTypes {
		staticSchemaSet[t] = true
	}
	for _, t := range rendered.SchemaTypes {
		if !staticSchemaSet[t] {
			row.JSAddedSchema = true
			break
		}
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ensureNonNilArrays replaces nil slices/maps with empty values for ClickHouse compatibility.
func ensureNonNilArrays(row *storage.PageRow) {
	if row.H1 == nil {
		row.H1 = []string{}
	}
	if row.H2 == nil {
		row.H2 = []string{}
	}
	if row.H3 == nil {
		row.H3 = []string{}
	}
	if row.H4 == nil {
		row.H4 = []string{}
	}
	if row.H5 == nil {
		row.H5 = []string{}
	}
	if row.H6 == nil {
		row.H6 = []string{}
	}
	if row.Headers == nil {
		row.Headers = map[string]string{}
	}
	if row.RedirectChain == nil {
		row.RedirectChain = []storage.RedirectHopRow{}
	}
	if row.Hreflang == nil {
		row.Hreflang = []storage.HreflangRow{}
	}
	if row.SchemaTypes == nil {
		row.SchemaTypes = []string{}
	}
	if row.RenderedH1 == nil {
		row.RenderedH1 = []string{}
	}
	if row.RenderedSchemaTypes == nil {
		row.RenderedSchemaTypes = []string{}
	}
}
