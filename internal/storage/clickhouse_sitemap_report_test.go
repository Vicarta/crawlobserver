//go:build integration

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestClickHouseSitemapAuditRowsAndFinalQualityMetrics(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	id := uuid.NewString()
	fetchedAt := time.Now().UTC().Truncate(time.Second)
	const url = "https://example.test/about"
	const sitemap = "https://example.test/sitemap.xml"
	if err := s.InsertSitemapObservation(ctx, SitemapObservationRow{
		CrawlSessionID: id, SourceSessionID: id, Trust: SitemapObservationComplete, FetchedAt: fetchedAt,
		ObservedEntries: 1, ObservedIdentities: 1, PersistenceStatus: "stored",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertSitemapURLEvidence(ctx, []SitemapURLEvidenceRow{{
		CrawlSessionID: id, SourceSessionID: id, IdentityKey: url, IdentityKind: SitemapIdentityValid,
		SourceSitemapURL: sitemap, NormalizedURL: url, DecodedLoc: url, MatchProvenance: SitemapMatchExact,
		RecordedAt: fetchedAt,
	}}); err != nil {
		t.Fatal(err)
	}
	// Explicit SQL keeps this focused on the persisted reader contract, including FINAL.
	for i, code := range []uint16{503, 200, 599, 600} {
		pageURL := url
		if i == 2 {
			pageURL = "https://example.test/other"
		} else if i == 3 {
			pageURL = "https://example.test/non-http-status"
		}
		if err := s.conn.Exec(ctx, `INSERT INTO crawlobserver.pages
			(crawl_session_id, url, final_url, requested_url, status_code, content_type, is_indexable, crawled_at,
			outcome_source_session_id, sitemap_observation_cohort_id, outcome_observed_at, outcome_status_code, outcome_final_status_code,
			sitemap_eligibility_state)
			VALUES (?, ?, ?, ?, ?, 'text/html', true, ?, ?, ?, ?, ?, ?, 'eligible')`,
			id, pageURL, pageURL, pageURL, code, fetchedAt.Add(time.Duration(i)*time.Second),
			id, id, fetchedAt, code, code); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.conn.Exec(ctx, `INSERT INTO crawlobserver.pages
		(crawl_session_id, url, final_url, requested_url, status_code, outcome_source_session_id, outcome_final_status_code, crawled_at)
		VALUES (?, ?, ?, ?, 301, ?, 599, ?)`, id, "https://example.test/alias", "https://example.test/other",
		"https://example.test/other", id, fetchedAt); err != nil {
		t.Fatal(err)
	}
	summary, err := s.GetSitemapAuditSummary(ctx, id, "completed")
	if err != nil {
		t.Fatal(err)
	}
	if summary.Sitemap["present"] != 1 || summary.AttemptedCoverage != "complete" || summary.CoveragePercent == nil || *summary.CoveragePercent != 100 {
		t.Fatalf("unexpected sitemap summary: %+v", summary)
	}
	rows, err := s.ListSitemapAuditRows(ctx, id, "completed", SitemapAuditFilter{Classification: "missing", Limit: 10})
	if err != nil || rows.Total != 1 || rows.Rows[0].Status == nil || *rows.Rows[0].Status != 200 || rows.Rows[0].Lineage != sitemapAuditSameCohort {
		t.Fatalf("unexpected sitemap rows: %+v (%v)", rows, err)
	}
	metrics, err := s.CrawlQualityMetrics(ctx, id, 20)
	if err != nil || metrics.FinalPages != 3 || metrics.Status5xx != 1 {
		t.Fatalf("incorrect final-row metrics: %+v (%v)", metrics, err)
	}
}
