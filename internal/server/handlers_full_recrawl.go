package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/crawler"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

const (
	fullRecrawlEnrollmentFile = ".enabled"
	fullRecrawlGuardFile      = ".guard"
	fullRecrawlMaxEventBytes  = 64 * 1024
	fullRecrawlMaxSeeds       = 1000
	fullRecrawlMaxAge         = 24 * time.Hour
	fullRecrawlFutureSkew     = 5 * time.Minute
)

var errFullRecrawlStaleBaseline = errors.New("full-recrawl baseline reference is stale")
var syncFullRecrawlReceiptDir = syncFullRecrawlDirectory

type fullRecrawlCollection struct {
	StoreHTML         *bool   `json:"store_html,omitempty"`
	StoreLinkPosition *bool   `json:"store_link_position,omitempty"`
	MeasureCWV        *bool   `json:"measure_cwv,omitempty"`
	FollowJSLinks     *bool   `json:"follow_js_links,omitempty"`
	JSRenderMode      string  `json:"js_render_mode,omitempty"`
	ExtractorSetID    *string `json:"extractor_set_id,omitempty"`
}

type fullRecrawlEvent struct {
	EventID                           string                 `json:"event_id"`
	ProjectID                         string                 `json:"project_id"`
	Reason                            string                 `json:"reason"`
	ObservedAt                        time.Time              `json:"observed_at"`
	EvidenceRef                       string                 `json:"evidence_ref"`
	ExpectedBaselineSessionID         string                 `json:"expected_baseline_session_id,omitempty"`
	ExpectedContentWatermarkSessionID string                 `json:"expected_content_watermark_session_id,omitempty"`
	Seeds                             []string               `json:"seeds,omitempty"`
	CrawlScope                        string                 `json:"crawl_scope,omitempty"`
	Profile                           string                 `json:"profile,omitempty"`
	Collection                        *fullRecrawlCollection `json:"collection,omitempty"`
}

type fullRecrawlReceipt struct {
	EventID                           string    `json:"event_id"`
	ProjectID                         string    `json:"project_id"`
	Reason                            string    `json:"reason,omitempty"`
	ObservedAt                        time.Time `json:"observed_at,omitempty"`
	EvidenceRef                       string    `json:"evidence_ref,omitempty"`
	ExpectedBaselineSessionID         string    `json:"expected_baseline_session_id,omitempty"`
	ExpectedContentWatermarkSessionID string    `json:"expected_content_watermark_session_id,omitempty"`
	CurrentSessionID                  string    `json:"current_session_id,omitempty"`
	SourceSessionID                   string    `json:"source_session_id,omitempty"`
	SessionID                         string    `json:"session_id,omitempty"`
	Status                            string    `json:"status"`
	Detail                            string    `json:"detail,omitempty"`
	UpdatedAt                         time.Time `json:"updated_at"`
}

func (s *Server) processFullRecrawlEvent(ctx context.Context, projectID string) (suppressDelta bool, err error) {
	dir, err := fullRecrawlProjectDir(s.cfg, projectID)
	if err != nil {
		return false, err
	}
	enabledAt, enabled, err := readFullRecrawlEnrollment(dir)
	if err != nil || !enabled {
		return false, err
	}
	if enabledAt.After(time.Now().UTC().Add(fullRecrawlFutureSkew)) {
		return false, fmt.Errorf("full-recrawl enrollment timestamp is in the future")
	}

	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("listing full-recrawl events: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".receipt.json") {
			continue
		}
		eventID := strings.TrimSuffix(name, ".json")
		parsedID, parseErr := uuid.Parse(eventID)
		if parseErr != nil || parsedID.String() != eventID {
			continue
		}
		path := filepath.Join(dir, name)
		receiptPath := fullRecrawlReceiptPath(dir, eventID)
		exists, err := fullRecrawlReceiptState(receiptPath)
		if err != nil {
			applog.Warnf("server", "full-recrawl receipt unavailable for event %s", eventID)
			continue
		}
		if exists {
			continue
		}
		event, err := readFullRecrawlEvent(path, eventID, projectID)
		if err != nil {
			if receiptErr := writeRejectedFullRecrawlReceipt(receiptPath, eventID, projectID, "rejected", "invalid event file"); receiptErr != nil {
				return false, receiptErr
			}
			continue
		}
		if err := validateFullRecrawlEvent(event); err != nil {
			if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "rejected", err.Error()); receiptErr != nil {
				return false, receiptErr
			}
			continue
		}
		if !event.ObservedAt.After(enabledAt) {
			if err := writeEventFullRecrawlReceipt(receiptPath, event, "ignored_before_enrollment", "event predates enrollment"); err != nil {
				return false, err
			}
			continue
		}
		now := time.Now().UTC()
		if event.ObservedAt.After(now.Add(fullRecrawlFutureSkew)) {
			if err := writeEventFullRecrawlReceipt(receiptPath, event, "rejected", "observation time is in the future"); err != nil {
				return false, err
			}
			continue
		}
		if now.Sub(event.ObservedAt) > fullRecrawlMaxAge {
			if err := writeEventFullRecrawlReceipt(receiptPath, event, "expired", "observation is older than 24 hours"); err != nil {
				return false, err
			}
			continue
		}
		suppress, launchErr := s.launchFullRecrawlEvent(ctx, dir, receiptPath, event, enabledAt)
		if launchErr != nil || suppress {
			return suppress, launchErr
		}
	}
	return false, nil
}

func (s *Server) launchFullRecrawlEvent(ctx context.Context, dir, receiptPath string, event fullRecrawlEvent, enabledAt time.Time) (bool, error) {
	qualityLock := qualityPromotionLock(event.ProjectID)
	if !qualityLock.TryLock() {
		return false, nil
	}
	gate := manualProjectLaunchGate(event.ProjectID)
	if !gate.TryLock() {
		qualityLock.Unlock()
		return false, nil
	}
	defer gate.Unlock()
	defer qualityLock.Unlock()

	exists, err := fullRecrawlReceiptState(receiptPath)
	if err != nil {
		return false, nil
	}
	if exists {
		return false, nil
	}
	settings, err := s.keyStore.GetProjectDeltaSettings(event.ProjectID)
	if err != nil {
		return false, fmt.Errorf("loading project crawl settings: %w", err)
	}
	if settings == nil || !settings.Enabled {
		return false, nil
	}
	claimEnabledAt, enabled, err := readFullRecrawlEnrollment(dir)
	if err != nil {
		return false, fmt.Errorf("rechecking full-recrawl enrollment: %w", err)
	}
	if !enabled {
		return false, nil
	}
	if !claimEnabledAt.Equal(enabledAt) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "ignored_before_enrollment", "enrollment changed before event claim"); receiptErr != nil {
			return false, receiptErr
		}
		return false, nil
	}
	if !event.ObservedAt.After(claimEnabledAt) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "ignored_before_enrollment", "event predates current enrollment"); receiptErr != nil {
			return false, receiptErr
		}
		return false, nil
	}
	now := time.Now().UTC()
	if event.ObservedAt.After(now.Add(fullRecrawlFutureSkew)) {
		if err := writeEventFullRecrawlReceipt(receiptPath, event, "rejected", "observation time is in the future"); err != nil {
			return false, err
		}
		return false, nil
	}
	if now.Sub(event.ObservedAt) > fullRecrawlMaxAge {
		if err := writeEventFullRecrawlReceipt(receiptPath, event, "expired", "observation is older than 24 hours"); err != nil {
			return false, err
		}
		return false, nil
	}
	guardPath := filepath.Join(dir, fullRecrawlGuardFile)
	guard, err := os.OpenFile(guardPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("creating full-recrawl launch guard: %w", err)
	}
	if _, writeErr := io.WriteString(guard, event.EventID+"\n"); writeErr != nil {
		_ = guard.Close()
		_ = os.Remove(guardPath)
		return true, fmt.Errorf("writing full-recrawl launch guard: %w", writeErr)
	}
	if err := guard.Sync(); err != nil {
		_ = guard.Close()
		return true, fmt.Errorf("syncing full-recrawl launch guard: %w", err)
	}
	if err := guard.Close(); err != nil {
		return true, fmt.Errorf("closing full-recrawl launch guard: %w", err)
	}
	guardReleased := false
	defer func() {
		if !guardReleased {
			_ = os.Remove(guardPath)
		}
	}()

	current, source, err := s.fullRecrawlBaseline(ctx, event)
	if errors.Is(err, errFullRecrawlStaleBaseline) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "stale_baseline", "expected trusted baseline is no longer current"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	if err != nil {
		return true, fmt.Errorf("validating full-recrawl baseline: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	active, err := s.projectHasActiveSessionFailClosed(ctx, event.ProjectID)
	if err != nil {
		return true, fmt.Errorf("checking active project sessions: %w", err)
	}
	if active {
		return true, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}

	crawlerConfig, err := s.fullRecrawlCrawlerConfig(event, source)
	if err != nil {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "rejected", "baseline crawl configuration is unavailable"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	seeds := append([]string(nil), event.Seeds...)
	if len(seeds) == 0 && source != nil {
		seeds = append(seeds, source.SeedURLs...)
	}
	if event.CrawlScope != "" {
		crawlerConfig.CrawlScope = event.CrawlScope
	}
	if event.Collection != nil {
		applyFullRecrawlCollection(crawlerConfig, event.Collection)
	}
	// A full recrawl always refreshes sitemap evidence and clears Delta-only limits.
	crawlerConfig.CrawlSitemapOnly = false
	crawlerConfig.FetchSitemaps = boolPtr(true)
	crawlerConfig.DeltaPlannedPages = 0
	crawlerConfig.DeltaPlan = nil
	crawlerConfig.DiscoveryBudget = nil
	projectID := event.ProjectID
	reservedSessionID := uuid.NewString()
	pressureSettings, err := s.projectPrimaryRequestPressureSettings(projectID)
	if err != nil {
		return true, fmt.Errorf("loading project primary request pressure: %w", err)
	}
	pressure := pressureSettings.ToConfig()
	// Revalidate the exact trusted lineage after all other reads, immediately
	// before the durable one-shot claim.
	claimCurrent, claimSource, err := s.fullRecrawlBaseline(ctx, event)
	if errors.Is(err, errFullRecrawlStaleBaseline) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "stale_baseline", "expected trusted baseline changed before event claim"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	if err != nil {
		return true, fmt.Errorf("rechecking full-recrawl baseline before claim: %w", err)
	}
	if fullRecrawlSessionID(claimCurrent) != fullRecrawlSessionID(current) ||
		fullRecrawlSessionID(claimSource) != fullRecrawlSessionID(source) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "stale_baseline", "trusted baseline lineage changed before event claim"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	claimSettings, err := s.keyStore.GetProjectDeltaSettings(event.ProjectID)
	if err != nil {
		return true, fmt.Errorf("rechecking project crawl settings before claim: %w", err)
	}
	if claimSettings == nil || !claimSettings.Enabled {
		return false, nil
	}
	claimEnabledAt, enabled, err = readFullRecrawlEnrollment(dir)
	if err != nil {
		return true, fmt.Errorf("rechecking full-recrawl enrollment before claim: %w", err)
	}
	if !enabled {
		return false, nil
	}
	if !claimEnabledAt.Equal(enabledAt) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "ignored_before_enrollment", "enrollment changed before event claim"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	if !event.ObservedAt.After(claimEnabledAt) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "ignored_before_enrollment", "event predates current enrollment"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	claimNow := time.Now().UTC()
	if event.ObservedAt.After(claimNow.Add(fullRecrawlFutureSkew)) {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "rejected", "observation time is in the future"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	if claimNow.Sub(event.ObservedAt) > fullRecrawlMaxAge {
		if receiptErr := writeEventFullRecrawlReceipt(receiptPath, event, "expired", "observation is older than 24 hours"); receiptErr != nil {
			return false, receiptErr
		}
		return false, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	current, source = claimCurrent, claimSource
	receipt := fullRecrawlReceipt{
		EventID: event.EventID, ProjectID: event.ProjectID, Reason: event.Reason,
		ObservedAt: event.ObservedAt.UTC(), EvidenceRef: event.EvidenceRef,
		ExpectedBaselineSessionID:         event.ExpectedBaselineSessionID,
		ExpectedContentWatermarkSessionID: event.ExpectedContentWatermarkSessionID,
		Status:                            "starting", SessionID: reservedSessionID, UpdatedAt: time.Now().UTC(),
	}
	if current != nil {
		receipt.CurrentSessionID = current.ID
	}
	if source != nil {
		receipt.SourceSessionID = source.ID
	}
	if err := writeFullRecrawlReceipt(receiptPath, receipt, true); err != nil {
		return true, fmt.Errorf("persisting full-recrawl one-shot claim: %w", err)
	}
	if ctx.Err() != nil {
		receipt.Status = "cancelled_before_start"
		receipt.Detail = "scheduler context ended after claim"
		receipt.UpdatedAt = time.Now().UTC()
		if err := writeFullRecrawlReceipt(receiptPath, receipt, false); err != nil {
			return true, fmt.Errorf("recording cancelled full-recrawl claim: %w", err)
		}
		return true, releaseFullRecrawlGuard(guardPath, &guardReleased)
	}
	req := crawler.CrawlRequest{
		Seeds: seeds, SessionSeedURLs: append([]string(nil), seeds...),
		ProjectID: &projectID, Label: "Automatic Full Crawl",
		ReservedSessionID: reservedSessionID, PreservedCfg: crawlerConfig,
		FetchSitemaps:          boolPtr(true),
		PrimaryRequestPressure: &pressure,
	}
	req.IncludeFooterLinksInPageRank = &settings.IncludeFooterLinksInPageRank
	req.FooterSelectorPatterns = append([]string(nil), settings.FooterSelectorPatterns...)
	sessionID, startErr := s.manager.StartCrawl(req)
	if startErr != nil {
		receipt.Status = "start_failed"
		receipt.Detail = "StartCrawl returned an error"
	} else if sessionID != reservedSessionID {
		receipt.Status = "start_id_mismatch"
		receipt.SessionID = sessionID
		receipt.Detail = "StartCrawl returned a different session ID"
	} else if s.manager.IsQueued(sessionID) {
		receipt.Status = "queued"
	} else {
		receipt.Status = "started"
	}
	receipt.UpdatedAt = time.Now().UTC()
	if err := writeFullRecrawlReceipt(receiptPath, receipt, false); err != nil {
		applog.Warnf("server", "full-recrawl event %s started with receipt state unresolved", event.EventID)
		return true, fmt.Errorf("updating full-recrawl receipt: %w", err)
	}
	if err := releaseFullRecrawlGuard(guardPath, &guardReleased); err != nil {
		return true, err
	}
	if startErr != nil {
		applog.Warnf("server", "full-recrawl event %s ended with start_failed", event.EventID)
		return true, nil
	}
	if sessionID != reservedSessionID {
		return true, nil
	}
	return true, nil
}

func (s *Server) fullRecrawlBaseline(ctx context.Context, event fullRecrawlEvent) (*storage.CrawlSession, *storage.CrawlSession, error) {
	currentStore, ok := s.currentSnapshotStore()
	if !ok {
		return nil, nil, errors.New("current snapshot storage unavailable")
	}
	quality, ok := s.qualityStore()
	if !ok {
		return nil, nil, errors.New("quality storage unavailable")
	}
	snapshot, err := currentStore.GetProjectCurrentSnapshot(ctx, event.ProjectID)
	if event.Reason == "missing_trusted_baseline" {
		if !errors.Is(err, sql.ErrNoRows) || snapshot != nil {
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, nil, err
			}
			return nil, nil, errFullRecrawlStaleBaseline
		}
		trusted, trustedErr := quality.LatestTrustedFullCrawlSession(ctx, event.ProjectID, "")
		if errors.Is(trustedErr, sql.ErrNoRows) {
			return nil, nil, nil
		}
		if trustedErr != nil {
			return nil, nil, trustedErr
		}
		if trusted == nil {
			return nil, nil, errors.New("trusted baseline lookup returned no result")
		}
		if trusted.ProjectID == nil || *trusted.ProjectID != event.ProjectID {
			return nil, nil, errors.New("trusted baseline lookup returned a different project")
		}
		return nil, trusted, errFullRecrawlStaleBaseline
	}
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, errFullRecrawlStaleBaseline
		}
		return nil, nil, err
	}
	if snapshot == nil || snapshot.CurrentSessionID == "" || snapshot.CurrentSessionID != event.ExpectedBaselineSessionID ||
		snapshot.ContentWatermarkSessionID == "" || snapshot.ContentWatermarkSessionID != event.ExpectedContentWatermarkSessionID {
		return nil, nil, errFullRecrawlStaleBaseline
	}
	if snapshot.ContentWatermarkStartedAt.IsZero() || !event.ObservedAt.After(snapshot.ContentWatermarkStartedAt) {
		return nil, nil, errFullRecrawlStaleBaseline
	}
	current, err := s.deltaBaselineSessionReadOnly(ctx, event.ProjectID)
	if err != nil {
		return nil, nil, err
	}
	lineage, err := s.deltaPlanLineage(ctx, event.ProjectID, current.ID)
	if err != nil {
		return nil, nil, err
	}
	if lineage.CurrentSessionID != event.ExpectedBaselineSessionID {
		return nil, nil, errFullRecrawlStaleBaseline
	}
	if lineage.ContentWatermarkSessionID != event.ExpectedContentWatermarkSessionID ||
		lineage.ContentWatermarkStartedAt.IsZero() ||
		!lineage.ContentWatermarkStartedAt.Equal(snapshot.ContentWatermarkStartedAt) ||
		!event.ObservedAt.After(lineage.ContentWatermarkStartedAt) {
		return nil, nil, errFullRecrawlStaleBaseline
	}
	source, err := s.store.GetSession(ctx, lineage.SourceSessionID)
	if err != nil {
		return nil, nil, err
	}
	if source.ProjectID == nil || *source.ProjectID != event.ProjectID || source.Status != "completed" ||
		source.PagesCrawled == 0 || !isFullCrawlSession(*source) ||
		source.Label == storage.CurrentSnapshotLabel || source.Label == storage.CurrentBaselineSnapshotLabel || len(source.SeedURLs) == 0 {
		return nil, nil, errFullRecrawlStaleBaseline
	}
	return current, source, nil
}

func fullRecrawlSessionID(session *storage.CrawlSession) string {
	if session == nil {
		return ""
	}
	return session.ID
}

func (s *Server) projectHasActiveSessionFailClosed(ctx context.Context, projectID string) (bool, error) {
	if s.manager == nil {
		return false, errors.New("crawl manager unavailable")
	}
	sessions, err := s.store.ListSessions(ctx, projectID)
	if err != nil {
		return false, err
	}
	for _, session := range sessions {
		if session.Status == "running" || session.Status == "queued" || s.manager.IsRunning(session.ID) || s.manager.IsQueued(session.ID) {
			return true, nil
		}
	}
	// A just-enqueued session may not be in storage yet. Resolve all manager IDs;
	// an unresolved ID blocks launch rather than being treated as another project.
	activeIDs := append(s.manager.QueuedSessions(), s.manager.ActiveSessions()...)
	for _, sessionID := range activeIDs {
		session, err := s.store.GetSession(ctx, sessionID)
		if errors.Is(err, sql.ErrNoRows) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if session.ProjectID != nil && *session.ProjectID == projectID &&
			(s.manager.IsRunning(sessionID) || s.manager.IsQueued(sessionID)) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) fullRecrawlCrawlerConfig(event fullRecrawlEvent, source *storage.CrawlSession) (*config.CrawlerConfig, error) {
	var crawlerConfig config.CrawlerConfig
	if event.Reason == "missing_trusted_baseline" {
		if s.cfg == nil || event.Profile != "server_default" {
			return nil, errors.New("explicit server-default profile unavailable")
		}
		crawlerConfig = s.cfg.Crawler
	} else {
		if source == nil || strings.TrimSpace(source.Config) == "" {
			return nil, errors.New("trusted baseline config unavailable")
		}
		var saved map[string]json.RawMessage
		if err := json.Unmarshal([]byte(source.Config), &saved); err != nil || len(saved["Crawler"]) == 0 || string(saved["Crawler"]) == "null" {
			return nil, errors.New("trusted baseline config is malformed")
		}
		decoder := json.NewDecoder(bytes.NewReader(saved["Crawler"]))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&crawlerConfig); err != nil {
			return nil, err
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			return nil, errors.New("trusted baseline crawler config has trailing data")
		}
		if crawlerConfig.Workers < 1 || crawlerConfig.Timeout <= 0 || crawlerConfig.MaxBodySize <= 0 || crawlerConfig.UserAgent == "" {
			return nil, errors.New("trusted baseline crawler config is incomplete")
		}
	}
	return &crawlerConfig, nil
}

func applyFullRecrawlCollection(cfg *config.CrawlerConfig, collection *fullRecrawlCollection) {
	if collection.StoreHTML != nil {
		cfg.StoreHTML = *collection.StoreHTML
	}
	if collection.StoreLinkPosition != nil {
		cfg.StoreLinkPosition = *collection.StoreLinkPosition
	}
	if collection.MeasureCWV != nil {
		cfg.MeasureCWV = *collection.MeasureCWV
	}
	if collection.FollowJSLinks != nil {
		cfg.FollowJSLinks = *collection.FollowJSLinks
	}
	if collection.JSRenderMode != "" {
		cfg.JSRender.Mode = collection.JSRenderMode
	}
	if collection.ExtractorSetID != nil {
		cfg.ExtractorSetID = *collection.ExtractorSetID
	}
}

func fullRecrawlProjectDir(cfg *config.Config, projectID string) (string, error) {
	base, err := deltaXPathMarkerBase(cfg, projectID)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(base), "full-recrawl", projectID), nil
}

func readFullRecrawlEnrollment(dir string) (time.Time, bool, error) {
	root := filepath.Dir(dir)
	if info, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		return time.Time{}, false, nil
	} else if err != nil {
		return time.Time{}, false, err
	} else if !info.IsDir() {
		return time.Time{}, false, errors.New("full-recrawl root is not a directory")
	}
	if info, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return time.Time{}, false, nil
	} else if err != nil {
		return time.Time{}, false, err
	} else if !info.IsDir() {
		return time.Time{}, false, errors.New("full-recrawl project path is not a directory")
	}
	path := filepath.Join(dir, fullRecrawlEnrollmentFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if !info.Mode().IsRegular() || info.Size() > 128 {
		return time.Time{}, true, errors.New("full-recrawl enrollment marker is not a small regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, true, err
	}
	enabledAt, err := time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
	if err != nil {
		return time.Time{}, true, errors.New("full-recrawl enrollment marker must contain an RFC3339 timestamp")
	}
	return enabledAt.UTC(), true, nil
}

func readFullRecrawlEvent(path, eventID, projectID string) (fullRecrawlEvent, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fullRecrawlEvent{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > fullRecrawlMaxEventBytes {
		return fullRecrawlEvent{}, errors.New("event must be a regular file no larger than 64 KiB")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fullRecrawlEvent{}, err
	}
	if len(raw) > fullRecrawlMaxEventBytes {
		return fullRecrawlEvent{}, errors.New("event exceeds 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var event fullRecrawlEvent
	if err := decoder.Decode(&event); err != nil {
		return fullRecrawlEvent{}, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fullRecrawlEvent{}, errors.New("event contains trailing JSON")
	}
	if event.EventID != eventID || event.ProjectID != projectID {
		return fullRecrawlEvent{}, errors.New("event or project ID does not match its path")
	}
	return event, nil
}

func validateFullRecrawlEvent(event fullRecrawlEvent) error {
	for value, name := range map[string]string{event.EventID: "event ID", event.ProjectID: "project ID"} {
		parsed, err := uuid.Parse(value)
		if err != nil || parsed.String() != value {
			return fmt.Errorf("%s must be a canonical UUID", name)
		}
	}
	switch event.Reason {
	case "missing_trusted_baseline", "scope_changed", "structure_changed", "url_migration", "sitewide_collection_change", "delta_coverage_gap":
	default:
		return errors.New("reason is not an accepted Full Crawl trigger")
	}
	if event.ObservedAt.IsZero() {
		return errors.New("observed_at is required")
	}
	if strings.TrimSpace(event.EvidenceRef) == "" || len(event.EvidenceRef) > 2048 {
		return errors.New("evidence_ref must contain 1-2048 characters")
	}
	if strings.ContainsAny(event.EvidenceRef, "\r\n\x00") {
		return errors.New("evidence_ref contains control characters")
	}
	if event.Reason == "missing_trusted_baseline" {
		if event.Profile != "server_default" || event.ExpectedBaselineSessionID != "" || event.ExpectedContentWatermarkSessionID != "" || len(event.Seeds) == 0 || event.CrawlScope == "" {
			return errors.New("missing_trusted_baseline requires profile=server_default, seeds, and crawl_scope, and must not name a baseline or content watermark")
		}
	} else {
		parsed, err := uuid.Parse(event.ExpectedBaselineSessionID)
		if err != nil || parsed.String() != event.ExpectedBaselineSessionID {
			return errors.New("expected_baseline_session_id must be a canonical UUID")
		}
		watermarkID, err := uuid.Parse(event.ExpectedContentWatermarkSessionID)
		if err != nil || watermarkID.String() != event.ExpectedContentWatermarkSessionID {
			return errors.New("expected_content_watermark_session_id must be a canonical UUID")
		}
		if event.Profile != "" {
			return errors.New("profile is only valid for missing_trusted_baseline")
		}
	}
	if event.Reason == "scope_changed" && (len(event.Seeds) == 0 || event.CrawlScope == "") {
		return errors.New("scope_changed requires explicit seeds and crawl_scope")
	}
	if event.Reason == "url_migration" && len(event.Seeds) == 0 {
		return errors.New("url_migration requires explicit new seeds")
	}
	if event.CrawlScope != "" && event.CrawlScope != "host" && event.CrawlScope != "domain" && event.CrawlScope != "subdirectory" {
		return errors.New("crawl_scope must be host, domain, or subdirectory")
	}
	if len(event.Seeds) > fullRecrawlMaxSeeds {
		return errors.New("seeds exceeds the 1000 URL limit")
	}
	seenSeeds := make(map[string]struct{}, len(event.Seeds))
	for _, seed := range event.Seeds {
		if err := validateFullRecrawlSeed(seed); err != nil {
			return err
		}
		if _, exists := seenSeeds[seed]; exists {
			return errors.New("seeds must not contain duplicates")
		}
		seenSeeds[seed] = struct{}{}
	}
	if event.Collection != nil {
		c := event.Collection
		if c.StoreHTML == nil && c.StoreLinkPosition == nil && c.MeasureCWV == nil && c.FollowJSLinks == nil && c.JSRenderMode == "" && c.ExtractorSetID == nil {
			return errors.New("collection must include at least one explicit setting")
		}
		if c.JSRenderMode != "" && c.JSRenderMode != "off" && c.JSRenderMode != "auto" && c.JSRenderMode != "always" {
			return errors.New("collection.js_render_mode must be off, auto, or always")
		}
		if c.ExtractorSetID != nil && len(*c.ExtractorSetID) > 200 {
			return errors.New("collection.extractor_set_id exceeds 200 characters")
		}
	}
	if event.Reason == "sitewide_collection_change" && event.Collection == nil {
		return errors.New("sitewide_collection_change requires explicit collection settings")
	}
	return nil
}

func validateFullRecrawlSeed(raw string) error {
	if raw == "" || len(raw) > 4096 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\r\n\x00") {
		return errors.New("each seed must be a trimmed absolute HTTP(S) URL no longer than 4096 characters")
	}
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Opaque != "" || parsed.User != nil || parsed.Hostname() == "" || parsed.Fragment != "" ||
		(!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) {
		return errors.New("each seed must be a safe absolute HTTP(S) URL without userinfo or fragment")
	}
	return nil
}

func fullRecrawlReceiptPath(dir, eventID string) string {
	return filepath.Join(dir, eventID+".receipt.json")
}

func fullRecrawlReceiptState(path string) (exists bool, err error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() > fullRecrawlMaxEventBytes {
		return true, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true, err
	}
	var receipt fullRecrawlReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return true, nil
	}
	return true, nil
}

func writeRejectedFullRecrawlReceipt(path, eventID, projectID, status, detail string) error {
	return writeFullRecrawlReceipt(path, fullRecrawlReceipt{
		EventID: eventID, ProjectID: projectID, Status: status, Detail: detail, UpdatedAt: time.Now().UTC(),
	}, true)
}

func writeEventFullRecrawlReceipt(path string, event fullRecrawlEvent, status, detail string) error {
	return writeFullRecrawlReceipt(path, fullRecrawlReceipt{
		EventID: event.EventID, ProjectID: event.ProjectID, Reason: event.Reason,
		ObservedAt: event.ObservedAt.UTC(), EvidenceRef: event.EvidenceRef,
		ExpectedBaselineSessionID:         event.ExpectedBaselineSessionID,
		ExpectedContentWatermarkSessionID: event.ExpectedContentWatermarkSessionID,
		Status:                            status, Detail: detail, UpdatedAt: time.Now().UTC(),
	}, true)
}

func writeFullRecrawlReceipt(path string, receipt fullRecrawlReceipt, createOnly bool) error {
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	tmp := path + ".tmp-" + uuid.NewString()
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if createOnly {
		err = os.Link(tmp, path)
	} else {
		err = os.Rename(tmp, path)
	}
	_ = os.Remove(tmp)
	if err != nil {
		return err
	}
	return syncFullRecrawlReceiptDir(filepath.Dir(path))
}

func syncFullRecrawlDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}

func releaseFullRecrawlGuard(path string, released *bool) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("releasing full-recrawl launch guard: %w", err)
	}
	*released = true
	return nil
}
