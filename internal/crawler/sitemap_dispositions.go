package crawler

import (
	"context"
	"time"

	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/normalizer"
	"github.com/SEObserver/crawlobserver/internal/storage"
)

func (e *Engine) initializeSitemapDispositions(ctx context.Context, evidence []storage.SitemapURLEvidenceRow) error {
	if len(evidence) == 0 {
		return nil
	}
	e.sitemapDispositionMu.Lock()
	e.sitemapDispositions = make(map[string]storage.SitemapDispositionRow, len(evidence))
	e.sitemapIdentityURLs = make(map[string][]string, len(evidence))
	rows := make([]storage.SitemapDispositionRow, 0, len(evidence))
	seedURLs := make(map[string]struct{}, len(e.session.SeedURLs))
	for _, seed := range e.session.SeedURLs {
		if normalized, err := normalizer.Normalize(seed); err == nil {
			seedURLs[normalized] = struct{}{}
		}
	}
	now := time.Now().UTC()
	for _, item := range evidence {
		if _, exists := e.sitemapDispositions[item.IdentityKey]; exists {
			continue
		}
		state, reason := storage.SitemapDispositionNotScheduled, "not_scheduled"
		if item.IdentityKind == storage.SitemapIdentityInvalid || item.NormalizedURL == "" {
			state, reason = storage.SitemapDispositionInvalid, "invalid_identity"
		} else {
			e.sitemapIdentityURLs[item.NormalizedURL] = append(e.sitemapIdentityURLs[item.NormalizedURL], item.IdentityKey)
			switch {
			case !e.isInScope(item.NormalizedURL):
				state, reason = storage.SitemapDispositionOutOfScope, "out_of_scope"
			case e.isExcluded(item.NormalizedURL):
				state, reason = storage.SitemapDispositionExcluded, "excluded_pattern"
			default:
				if e.sitemapOnly {
					state, reason = storage.SitemapDispositionQueued, "sitemap_only_scheduled"
				} else if _, seeded := seedURLs[item.NormalizedURL]; seeded {
					state, reason = storage.SitemapDispositionQueued, "seed_scheduled"
				}
			}
		}
		row := storage.SitemapDispositionRow{
			CrawlSessionID: e.session.ID, IdentityKey: item.IdentityKey, Revision: 1,
			State: state, ReasonCode: reason, SourceSessionID: e.session.ID,
			ObservedAt: now, SchemaVersion: 1,
		}
		e.sitemapDispositions[item.IdentityKey] = row
		rows = append(rows, row)
	}
	e.sitemapDispositionMu.Unlock()
	return e.store.InsertSitemapURLDispositions(ctx, rows)
}

func (e *Engine) recordSitemapDisposition(rawURL string, state storage.SitemapDispositionState, reason string, observedAt time.Time) {
	e.insertSitemapDispositionRows(e.ctx, e.advanceSitemapDisposition(rawURL, state, reason, observedAt))
}

func (e *Engine) advanceSitemapDisposition(rawURL string, state storage.SitemapDispositionState, reason string, observedAt time.Time) []storage.SitemapDispositionRow {
	normalized, err := normalizer.Normalize(rawURL)
	if err != nil {
		return nil
	}
	e.sitemapDispositionMu.Lock()
	identityKeys := append([]string(nil), e.sitemapIdentityURLs[normalized]...)
	rows := make([]storage.SitemapDispositionRow, 0, len(identityKeys))
	for _, identityKey := range identityKeys {
		previous := e.sitemapDispositions[identityKey]
		row := storage.SitemapDispositionRow{
			CrawlSessionID: e.session.ID, IdentityKey: identityKey, Revision: previous.Revision + 1,
			State: state, ReasonCode: reason, SourceSessionID: e.session.ID,
			ObservedAt: observedAt.UTC(), SchemaVersion: 1,
		}
		e.sitemapDispositions[identityKey] = row
		rows = append(rows, row)
	}
	e.sitemapDispositionMu.Unlock()
	return rows
}

func (e *Engine) recordSitemapPersistenceErrorDispositions(evidence []storage.SitemapURLEvidenceRow, observedAt time.Time) {
	e.sitemapDispositionMu.Lock()
	if e.sitemapDispositions == nil {
		e.sitemapDispositions = make(map[string]storage.SitemapDispositionRow, len(evidence))
	}
	rows := make([]storage.SitemapDispositionRow, 0, len(evidence))
	seen := make(map[string]struct{}, len(evidence))
	for _, item := range evidence {
		if _, exists := seen[item.IdentityKey]; exists {
			continue
		}
		seen[item.IdentityKey] = struct{}{}
		previous := e.sitemapDispositions[item.IdentityKey]
		row := storage.SitemapDispositionRow{
			CrawlSessionID: e.session.ID, IdentityKey: item.IdentityKey, Revision: previous.Revision + 1,
			State: storage.SitemapDispositionPersistenceError, ReasonCode: "evidence_persistence_failed",
			SourceSessionID: e.session.ID, ObservedAt: observedAt.UTC(), SchemaVersion: 1,
		}
		e.sitemapDispositions[item.IdentityKey] = row
		rows = append(rows, row)
	}
	e.sitemapDispositionMu.Unlock()
	e.insertSitemapDispositionRows(e.ctx, rows)
}

func (e *Engine) recordSitemapPageOutcome(requestedURL string, retried bool, observedAt time.Time) {
	state, reason := storage.SitemapDispositionAttempted, "attempted"
	if retried {
		state, reason = storage.SitemapDispositionRetryFinal, "retry_final"
	}
	e.recordSitemapDisposition(requestedURL, state, reason, observedAt)
}

func (e *Engine) finalizeSitemapDispositions(ctx context.Context) error {
	e.sitemapDispositionMu.Lock()
	if len(e.sitemapDispositions) == 0 {
		e.sitemapDispositionMu.Unlock()
		return nil
	}
	e.sitemapDispositionMu.Unlock()
	state, reason := storage.SitemapDispositionNotScheduled, "not_scheduled"
	switch {
	case e.stopped.Load():
		stop := e.stopMetadata()
		switch stop.Reason {
		case "manual":
			state, reason = storage.SitemapDispositionManualStop, "manual_stop"
		case "shutdown":
			state, reason = storage.SitemapDispositionShutdown, "shutdown"
		default:
			state, reason = storage.SitemapDispositionInterrupted, "interrupted"
		}
	case e.maxPages > 0 && e.pagesCrawled.Load() >= e.maxPages && e.front != nil && e.front.Len() > 0:
		state, reason = storage.SitemapDispositionLimitInterrupted, "max_pages"
	}
	e.sitemapDispositionMu.Lock()
	rows := make([]storage.SitemapDispositionRow, 0, len(e.sitemapDispositions))
	for identityKey, previous := range e.sitemapDispositions {
		if previous.State != storage.SitemapDispositionQueued && previous.State != storage.SitemapDispositionNotScheduled {
			continue
		}
		if previous.State == state && reason == "not_scheduled" {
			continue
		}
		row := storage.SitemapDispositionRow{
			CrawlSessionID: e.session.ID, IdentityKey: identityKey, Revision: previous.Revision + 1,
			State: state, ReasonCode: reason, SourceSessionID: e.session.ID,
			ObservedAt: time.Now().UTC(), SchemaVersion: 1,
		}
		e.sitemapDispositions[identityKey] = row
		rows = append(rows, row)
	}
	e.sitemapDispositionMu.Unlock()
	return e.insertSitemapDispositionRows(ctx, rows)
}

func (e *Engine) insertSitemapDispositionRows(ctx context.Context, rows []storage.SitemapDispositionRow) error {
	if len(rows) == 0 || e.store == nil {
		return nil
	}
	if err := e.store.InsertSitemapURLDispositions(ctx, rows); err != nil {
		applog.Warnf("crawler", "%s failed to persist sitemap dispositions: %v", e.logTag(), err)
		return err
	}
	return nil
}
