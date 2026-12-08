package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/SEObserver/crawlobserver/internal/normalizer"
)

type sitemapReportPage struct {
	url, finalURL, requested, contentType, fetchError, source, cohort string
	modifiedSource, modifiedPrecision, modifiedProvenance             string
	eligibility, eligibilityReason, eligibilitySource, policyHash     string
	pageType, canonicalURL                                            string
	indexable, canonicalIsSelf                                        bool
	statusCode, initialStatus, terminalStatus                         uint16
	modifiedAt                                                        *time.Time
	observedAt, crawledAt                                             time.Time
}

type sitemapAuditReport struct {
	summary   SitemapAuditSummary
	sitemap   []SitemapAuditRow
	crawlOnly []SitemapAuditRow
}

func (s *Store) GetSitemapAuditSummary(ctx context.Context, sessionID, sessionStatus string) (SitemapAuditSummary, error) {
	report, err := s.loadSitemapAudit(ctx, sessionID, sessionStatus)
	return report.summary, err
}

func (s *Store) ListSitemapAuditRows(ctx context.Context, sessionID, sessionStatus string, filter SitemapAuditFilter) (SitemapAuditRows, error) {
	report, err := s.loadSitemapAudit(ctx, sessionID, sessionStatus)
	if err != nil {
		return SitemapAuditRows{}, err
	}
	rows := report.sitemap
	if filter.Universe == "crawl_only" {
		rows = report.crawlOnly
	}
	return selectSitemapAuditRows(rows, filter), nil
}

func (s *Store) loadSitemapAudit(ctx context.Context, sessionID, sessionStatus string) (sitemapAuditReport, error) {
	summary := SitemapAuditSummary{ObservationTrust: SitemapObservationUnknown, Reason: "legacy_unknown"}
	var fetchedAt time.Time
	var trust, persistence string
	observation, err := s.conn.Query(ctx, `SELECT trust, reason_code, source_session_id, fetched_at, valid_empty,
		attempted_documents, succeeded_documents, failed_documents, observed_entries, persistence_status
		FROM crawlobserver.sitemap_observations FINAL WHERE crawl_session_id = ?`, sessionID)
	if err != nil {
		return sitemapAuditReport{}, fmt.Errorf("reading sitemap observation: %w", err)
	}
	if observation.Next() {
		err = observation.Scan(&trust, &summary.Reason, &summary.SourceSessionID, &fetchedAt, &summary.ValidEmpty,
			&summary.AttemptedDocuments, &summary.SucceededDocuments, &summary.FailedDocuments, &summary.ObservedEntries, &persistence)
		if err == nil {
			summary.ObservationTrust = SitemapObservationTrust(trust)
			summary.FetchedAt = &fetchedAt
		}
	}
	if err == nil {
		err = observation.Err()
	}
	observation.Close()
	if err != nil {
		return sitemapAuditReport{}, fmt.Errorf("scanning sitemap observation: %w", err)
	}
	evidence, err := s.readSitemapAuditEvidence(ctx, sessionID)
	if err != nil {
		return sitemapAuditReport{}, err
	}
	dispositions, err := s.readSitemapAuditDispositions(ctx, sessionID)
	if err != nil {
		return sitemapAuditReport{}, err
	}
	pages, err := s.readSitemapAuditPages(ctx, sessionID)
	if err != nil {
		return sitemapAuditReport{}, err
	}
	return buildSitemapAuditReport(summary, persistence, sessionStatus, evidence, dispositions, pages), nil
}

func (s *Store) readSitemapAuditEvidence(ctx context.Context, sessionID string) (map[string][]SitemapURLEvidenceRow, error) {
	rows, err := s.conn.Query(ctx, `SELECT identity_key, source_sitemap_url, lexical_loc, decoded_loc, normalized_url,
		match_provenance, normalization_error, lexical_lastmod, decoded_lastmod, comparison_lastmod
		FROM crawlobserver.sitemap_url_evidence WHERE crawl_session_id = ?
		ORDER BY identity_key, source_sitemap_url, entry_index`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading sitemap URL evidence: %w", err)
	}
	defer rows.Close()
	evidence := make(map[string][]SitemapURLEvidenceRow)
	for rows.Next() {
		var row SitemapURLEvidenceRow
		var provenance string
		if err := rows.Scan(&row.IdentityKey, &row.SourceSitemapURL, &row.LexicalLoc, &row.DecodedLoc, &row.NormalizedURL,
			&provenance, &row.NormalizationError, &row.LexicalLastMod, &row.DecodedLastMod, &row.ComparisonLastMod); err != nil {
			return nil, fmt.Errorf("scanning sitemap URL evidence: %w", err)
		}
		row.MatchProvenance = SitemapMatchProvenance(provenance)
		evidence[row.IdentityKey] = append(evidence[row.IdentityKey], row)
	}
	return evidence, rows.Err()
}

func (s *Store) readSitemapAuditDispositions(ctx context.Context, sessionID string) (map[string]SitemapDispositionRow, error) {
	rows, err := s.conn.Query(ctx, `SELECT identity_key, argMax(state, tuple(revision, observed_at)),
		argMax(reason_code, tuple(revision, observed_at)) FROM crawlobserver.sitemap_url_dispositions
		WHERE crawl_session_id = ? GROUP BY identity_key`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading sitemap dispositions: %w", err)
	}
	defer rows.Close()
	dispositions := make(map[string]SitemapDispositionRow)
	for rows.Next() {
		var row SitemapDispositionRow
		var state string
		if err := rows.Scan(&row.IdentityKey, &state, &row.ReasonCode); err != nil {
			return nil, fmt.Errorf("scanning sitemap disposition: %w", err)
		}
		row.State = SitemapDispositionState(state)
		dispositions[row.IdentityKey] = row
	}
	return dispositions, rows.Err()
}

func (s *Store) readSitemapAuditPages(ctx context.Context, sessionID string) ([]sitemapReportPage, error) {
	rows, err := s.conn.Query(ctx, `SELECT url, final_url, requested_url, content_type, error,
		outcome_source_session_id, sitemap_observation_cohort_id, outcome_observed_at, crawled_at,
		status_code, outcome_status_code, outcome_final_status_code,
		page_modified_at, page_modified_source, page_modified_precision, page_modified_provenance,
		sitemap_eligibility_state, sitemap_eligibility_reason, sitemap_eligibility_source_session_id, sitemap_eligibility_policy_hash,
		`+PageTypeSQLExpression+`, is_indexable, canonical, canonical_is_self
		FROM crawlobserver.pages AS p FINAL WHERE crawl_session_id = ? ORDER BY url`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("reading sitemap page evidence: %w", err)
	}
	defer rows.Close()
	var pages []sitemapReportPage
	for rows.Next() {
		var p sitemapReportPage
		if err := rows.Scan(&p.url, &p.finalURL, &p.requested, &p.contentType, &p.fetchError, &p.source, &p.cohort,
			&p.observedAt, &p.crawledAt, &p.statusCode, &p.initialStatus, &p.terminalStatus, &p.modifiedAt,
			&p.modifiedSource, &p.modifiedPrecision, &p.modifiedProvenance,
			&p.eligibility, &p.eligibilityReason, &p.eligibilitySource, &p.policyHash,
			&p.pageType, &p.indexable, &p.canonicalURL, &p.canonicalIsSelf); err != nil {
			return nil, fmt.Errorf("scanning sitemap page evidence: %w", err)
		}
		pages = append(pages, p)
	}
	return pages, rows.Err()
}

func buildSitemapAuditReport(summary SitemapAuditSummary, persistence, sessionStatus string, evidence map[string][]SitemapURLEvidenceRow, dispositions map[string]SitemapDispositionRow, pages []sitemapReportPage) sitemapAuditReport {
	report := sitemapAuditReport{summary: summary}
	counts := &report.summary
	counts.Sitemap = map[string]int{"present": 0, "missing_404_410": 0, "redirect": 0, "error": 0, "not_crawled": 0}
	counts.CrawlOnly = map[string]int{"actionable_missing": 0, "expected_exclusion": 0, "legacy_unknown": 0}
	counts.LastMod = make(map[string]int)
	counts.LastModClasses = make(map[string]int)
	counts.AttemptedCoverage = "unknown"
	var entries uint64
	for _, sources := range evidence {
		entries += uint64(len(sources))
	}
	if summary.ObservationTrust == SitemapObservationComplete && (persistence != "stored" || entries != summary.ObservedEntries) {
		counts.ObservationTrust, counts.Reason = SitemapObservationPartial, "incomplete_persistence"
	}
	complete := summary.ObservationTrust == SitemapObservationComplete && summary.SourceSessionID != "" &&
		summary.FetchedAt != nil && counts.ObservationTrust == SitemapObservationComplete && sessionStatus == "completed"
	pageByRequest := make(map[string]sitemapReportPage, len(pages))
	for _, page := range pages {
		identity, err := normalizer.NormalizeAbsoluteHTTPURL(page.url)
		if err != nil {
			continue
		}
		requested := identity
		if page.requested != "" {
			if normalized, err := normalizer.NormalizeAbsoluteHTTPURL(page.requested); err == nil {
				requested = normalized
			}
		}
		if old, ok := pageByRequest[requested]; !ok || old.crawledAt.Before(page.crawledAt) ||
			(old.crawledAt.Equal(page.crawledAt) && page.url == page.requested) {
			pageByRequest[requested] = page
		}
		if _, inSitemap := evidence[identity]; !inSitemap {
			row, _ := sitemapPageEvidence(identity, summary.SourceSessionID, page)
			row.Category = classifySitemapCrawlOnly(page.eligibility)
			if counts.ObservationTrust != SitemapObservationComplete && row.Category == "actionable_missing" {
				row.Category = "legacy_unknown"
			}
			row.Reason, row.EligibilitySourceID, row.EligibilityPolicyHash = page.eligibilityReason, page.eligibilitySource, page.policyHash
			counts.CrawlOnly[row.Category]++
			report.crawlOnly = append(report.crawlOnly, row)
		}
	}
	for identity, sources := range evidence {
		first := sources[0]
		row, outcome := sitemapPageEvidence(identity, summary.SourceSessionID, pageByRequest[identity])
		category, subtype := classifySitemapAvailability(outcome)
		row.Category = string(category)
		if subtype != "" {
			row.Reason = subtype
		}
		row.URL = first.NormalizedURL
		if row.URL == "" {
			row.URL = first.DecodedLoc
		}
		row.LexicalLoc, row.DecodedLoc, row.MatchProvenance = first.LexicalLoc, first.DecodedLoc, string(first.MatchProvenance)
		row.LexicalLastMod, row.DecodedLastMod = first.LexicalLastMod, first.DecodedLastMod
		if disposition, ok := dispositions[identity]; ok {
			row.Disposition = string(disposition.State)
			if row.Reason == "" {
				row.Reason = disposition.ReasonCode
			}
		}
		if row.Reason == "" {
			row.Reason = first.NormalizationError
		}
		var fetchedAt time.Time
		if summary.FetchedAt != nil {
			fetchedAt = *summary.FetchedAt
		}
		date := classifySitemapDate(first.ComparisonLastMod, fetchedAt, category, outcome)
		conflictingDates := false
		for _, source := range sources {
			if len(row.Sources) == 0 || row.Sources[len(row.Sources)-1] != source.SourceSitemapURL {
				row.Sources = append(row.Sources, source.SourceSitemapURL)
			}
			conflictingDates = conflictingDates || source.ComparisonLastMod != first.ComparisonLastMod
		}
		if conflictingDates {
			date = sitemapAuditDate{Classification: "conflicting", Verdict: SitemapDateNotComparable}
		}
		row.LastMod = &date
		counts.Sitemap[row.Category]++
		counts.LastMod[string(row.LastMod.Verdict)]++
		counts.LastModClasses[string(row.LastMod.Classification)]++
		if row.Lineage != sitemapAuditSameCohort {
			complete = false
		}
		report.sitemap = append(report.sitemap, row)
	}
	counts.SitemapTotal = len(report.sitemap)
	counts.NonPresent = counts.SitemapTotal - counts.Sitemap[string(SitemapAvailabilityPresent)]
	counts.CrawlOnlyTotal = len(report.crawlOnly)
	if complete {
		counts.AttemptedCoverage = "complete"
		if counts.SitemapTotal > 0 {
			value := 100 * float64(counts.SitemapTotal-counts.Sitemap[string(SitemapAvailabilityNotCrawled)]) / float64(counts.SitemapTotal)
			counts.CoveragePercent = &value
		}
	} else if counts.ObservationTrust == SitemapObservationComplete || counts.ObservationTrust == SitemapObservationPartial {
		counts.AttemptedCoverage = "partial"
	}
	return report
}

func sitemapPageEvidence(identity, cohort string, page sitemapReportPage) (SitemapAuditRow, sitemapAuditOutcome) {
	row := SitemapAuditRow{Identity: identity, URL: page.url, Lineage: sitemapAuditUnknown}
	if page.url == "" {
		return row, sitemapAuditOutcome{}
	}
	initial, terminal := page.initialStatus, page.terminalStatus
	if page.source == "" {
		initial, terminal = page.statusCode, page.statusCode
	}
	redirected := initial >= 300 && initial < 400 && initial != 304
	if normalized, err := normalizer.NormalizeAbsoluteHTTPURL(page.finalURL); err == nil && normalized != identity {
		redirected = true
	}
	if initial != 0 {
		row.Status = &initial
	}
	if terminal != 0 && (page.source != "" || !redirected) {
		row.FinalStatus = &terminal
	}
	row.FinalURL, row.OutcomeSourceSessionID = page.finalURL, page.source
	// A 304 is proof of a conditional probe, not a new terminal page observation.
	if initial == 304 {
		row.Reason = "conditional_304"
		return row, sitemapAuditOutcome{}
	}
	row.PageType, row.Indexable = page.pageType, &page.indexable
	row.CanonicalURL, row.CanonicalIsSelf = page.canonicalURL, &page.canonicalIsSelf
	mediaType, _, _ := strings.Cut(strings.ToLower(page.contentType), ";")
	outcome := sitemapAuditOutcome{attempted: true, redirected: redirected, status: int(terminal),
		html: mediaType == "text/html" || mediaType == "application/xhtml+xml", cohortID: page.cohort,
		observedAt: page.observedAt, datePrecision: page.modifiedPrecision}
	if page.fetchError != "" && !redirected && terminal == 0 {
		outcome.errorSubtype = "fetch_error"
	}
	if !page.observedAt.IsZero() && page.observedAt.Unix() > 0 {
		row.OutcomeObservedAt = &page.observedAt
	} else {
		outcome.observedAt = time.Time{}
	}
	row.Lineage = classifySitemapLineage(cohort, outcome)
	if page.modifiedAt != nil {
		outcome.modifiedAt = *page.modifiedAt
		row.PageModifiedAt, row.PageModifiedSource = page.modifiedAt, page.modifiedSource
		row.PageModifiedPrecision, row.PageModifiedProvenance = page.modifiedPrecision, page.modifiedProvenance
	}
	return row, outcome
}

func selectSitemapAuditRows(rows []SitemapAuditRow, filter SitemapAuditFilter) SitemapAuditRows {
	filtered := make([]SitemapAuditRow, 0, len(rows))
	query := strings.ToLower(filter.Query)
	for _, row := range rows {
		if (filter.Category != "" && row.Category != filter.Category) ||
			(filter.Source != "" && !slices.Contains(row.Sources, filter.Source)) ||
			(filter.Status != 0 && (row.Status == nil || *row.Status != filter.Status)) ||
			(filter.Lineage != "" && string(row.Lineage) != filter.Lineage) ||
			(filter.Classification != "" && (row.LastMod == nil || string(row.LastMod.Classification) != filter.Classification)) ||
			(filter.Verdict != "" && (row.LastMod == nil || string(row.LastMod.Verdict) != filter.Verdict)) ||
			(query != "" && !strings.Contains(strings.ToLower(row.URL), query) && !strings.Contains(strings.ToLower(row.DecodedLoc), query)) {
			continue
		}
		filtered = append(filtered, row)
	}
	slices.SortFunc(filtered, func(a, b SitemapAuditRow) int {
		order := 0
		if filter.Sort == "category" {
			order = strings.Compare(a.Category, b.Category)
		}
		if order == 0 {
			order = strings.Compare(a.URL, b.URL)
		}
		if order == 0 {
			order = strings.Compare(a.Identity, b.Identity)
		}
		if filter.Direction == "desc" {
			return -order
		}
		return order
	})
	offset := min(filter.Offset, len(filtered))
	end := offset + min(filter.Limit, len(filtered)-offset)
	return SitemapAuditRows{Rows: filtered[offset:end], Total: len(filtered), Offset: filter.Offset, Limit: filter.Limit}
}
