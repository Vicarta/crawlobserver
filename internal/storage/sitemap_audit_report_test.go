package storage

import (
	"testing"
	"time"
)

func TestSitemapAuditAvailability(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome sitemapAuditOutcome
		want    SitemapAvailability
		subtype string
	}{
		{"unattempted", sitemapAuditOutcome{}, SitemapAvailabilityNotCrawled, ""},
		{"html", sitemapAuditOutcome{attempted: true, status: 200, html: true}, SitemapAvailabilityPresent, ""},
		{"redirect with terminal 404", sitemapAuditOutcome{attempted: true, redirected: true, status: 404}, SitemapAvailabilityRedirect, ""},
		{"direct 404", sitemapAuditOutcome{attempted: true, status: 404}, SitemapAvailabilityMissing, ""},
		{"direct 410", sitemapAuditOutcome{attempted: true, status: 410}, SitemapAvailabilityMissing, ""},
		{"other http", sitemapAuditOutcome{attempted: true, status: 503}, SitemapAvailabilityError, "http_status"},
		{"non html", sitemapAuditOutcome{attempted: true, status: 200}, SitemapAvailabilityError, "non_html"},
		{"fetch error", sitemapAuditOutcome{attempted: true, errorSubtype: "timeout"}, SitemapAvailabilityError, "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, subtype := classifySitemapAvailability(tc.outcome)
			if got != tc.want || subtype != tc.subtype {
				t.Fatalf("got %s/%s, want %s/%s", got, subtype, tc.want, tc.subtype)
			}
		})
	}
}

func TestSitemapAuditCohortTrustAndEligibility(t *testing.T) {
	outcome := sitemapAuditOutcome{attempted: true, observedAt: time.Unix(1, 0), cohortID: "delta"}
	if classifySitemapLineage("delta", outcome) != sitemapAuditSameCohort || classifySitemapLineage("newer", outcome) != sitemapAuditPriorCohort || classifySitemapLineage("", outcome) != sitemapAuditUnknown {
		t.Fatal("invalid attempt lineage")
	}
	if classifySitemapCrawlOnly("eligible") != "actionable_missing" || classifySitemapCrawlOnly("ineligible") != "expected_exclusion" || classifySitemapCrawlOnly("") != "legacy_unknown" {
		t.Fatal("invalid crawl-only eligibility")
	}
}

func TestSitemapAuditLastModDatePrecision(t *testing.T) {
	parse := func(raw string) time.Time {
		if raw == "" {
			return time.Time{}
		}
		t.Helper()
		v, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	fetchedAt := parse("2026-12-08T10:00:00Z")
	for _, tc := range []struct {
		name, raw, modified, precision string
		availability                   SitemapAvailability
		classification                 SitemapLastModClassification
		verdict                        SitemapDateVerdict
		value                          int64
		unit                           string
	}{
		{"missing", "", "", "", SitemapAvailabilityPresent, SitemapLastModMissing, SitemapDateNotComparable, 0, ""},
		{"invalid", "2026-02-30", "", "", SitemapAvailabilityPresent, SitemapLastModInvalid, SitemapDateNotComparable, 0, ""},
		{"tomorrow takes precedence", "2026-12-09", "", "", SitemapAvailabilityError, SitemapLastModFuture, SitemapDateFuture, 0, ""},
		{"datetime beyond skew", "2026-12-08T10:05:00.001Z", "", "", SitemapAvailabilityNotCrawled, SitemapLastModFuture, SitemapDateFuture, 0, ""},
		{"future boundary", "2026-12-08T10:05:00Z", "2026-12-08T10:00:00Z", "datetime", SitemapAvailabilityPresent, SitemapLastModValidDateTime, SitemapDateAligned, -300000, "milliseconds"},
		{"two times stale", "2026-12-08T09:00:00Z", "2026-12-08T09:05:00.001Z", "datetime", SitemapAvailabilityPresent, SitemapLastModValidDateTime, SitemapDateStale, 300001, "milliseconds"},
		{"mixed utc dates", "2026-12-08", "2026-12-08T00:30:00+01:00", "datetime", SitemapAvailabilityPresent, SitemapLastModValidDate, SitemapDateAhead, -1, "days"},
		{"two dates stale", "2026-12-07", "2026-12-08T00:00:00Z", "date", SitemapAvailabilityPresent, SitemapLastModValidDate, SitemapDateStale, 1, "days"},
		{"unknown precision", "2026-12-08", "2026-12-08T00:00:00Z", "", SitemapAvailabilityPresent, SitemapLastModValidDate, SitemapDatePageSignalMissing, 0, ""},
		{"redirect not comparable", "2026-12-08", "2026-12-08T00:00:00Z", "date", SitemapAvailabilityRedirect, SitemapLastModValidDate, SitemapDateNotComparable, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifySitemapDate(tc.raw, fetchedAt, tc.availability, sitemapAuditOutcome{modifiedAt: parse(tc.modified), datePrecision: tc.precision})
			if got.Classification != tc.classification || got.Verdict != tc.verdict {
				t.Fatalf("got %s/%s, want %s/%s", got.Classification, got.Verdict, tc.classification, tc.verdict)
			}
			if tc.unit == "" {
				if got.DeltaUnit != nil || got.DeltaValue != nil {
					t.Fatal("non-comparable evidence has a delta")
				}
			} else if got.DeltaUnit == nil || got.DeltaValue == nil || *got.DeltaUnit != tc.unit || *got.DeltaValue != tc.value {
				t.Fatalf("wrong delta: %+v, want %d %s", got, tc.value, tc.unit)
			}
		})
	}
}

func TestSitemapAuditReportReconcilesBothUniverses(t *testing.T) {
	fetched := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	const site = "https://example.test"
	const crawlOnly = "https://example.test/crawl-only"
	const feed = "https://example.test/sitemap.xml"
	entry := func(url, source string) SitemapURLEvidenceRow {
		return SitemapURLEvidenceRow{NormalizedURL: url, SourceSitemapURL: source, ComparisonLastMod: "2026-12-07"}
	}
	evidence := map[string][]SitemapURLEvidenceRow{
		site + "/old":     {entry(site+"/old", feed), entry(site+"/old", site+"/sitemap2.xml")},
		site + "/missing": {entry(site+"/missing", feed)},
		site + "/unseen":  {entry(site+"/unseen", feed)},
	}
	page := func(url, final, cohort string, status, terminal uint16) sitemapReportPage {
		return sitemapReportPage{url: url, requested: url, finalURL: final, source: cohort, cohort: cohort,
			crawledAt: fetched, observedAt: fetched, initialStatus: status, terminalStatus: terminal,
			eligibility: "eligible", contentType: "text/html"}
	}
	pages := []sitemapReportPage{
		page(site+"/old", site+"/other", "fresh", 301, 404),
		page(site+"/missing", site+"/missing", "prior", 404, 404),
		page(crawlOnly, crawlOnly, "fresh", 200, 200),
	}
	summary := SitemapAuditSummary{ObservationTrust: SitemapObservationComplete, SourceSessionID: "fresh", FetchedAt: &fetched, ObservedEntries: 4}
	dispositions := map[string]SitemapDispositionRow{site + "/unseen": {State: SitemapDispositionRobotsBlocked, ReasonCode: "robots"}}
	report := buildSitemapAuditReport(summary, "stored", "completed", evidence, dispositions, pages)
	if report.summary.SitemapTotal != 3 || report.summary.NonPresent != 3 || report.summary.CrawlOnlyTotal != 1 ||
		report.summary.CrawlOnly["actionable_missing"] != 1 || report.summary.AttemptedCoverage != "partial" || report.summary.CoveragePercent != nil {
		t.Fatalf("wrong summary: %+v", report.summary)
	}
	rows := selectSitemapAuditRows(report.sitemap, SitemapAuditFilter{Category: "redirect", Source: site + "/sitemap2.xml", Limit: 10})
	if rows.Total != 1 || len(rows.Rows) != 1 || rows.Rows[0].Status == nil || *rows.Rows[0].Status != 301 ||
		rows.Rows[0].FinalStatus == nil || *rows.Rows[0].FinalStatus != 404 || len(rows.Rows[0].Sources) != 2 {
		t.Fatalf("wrong redirect evidence: %+v", rows)
	}
	rows = selectSitemapAuditRows(report.sitemap, SitemapAuditFilter{Category: "not_crawled", Limit: 10})
	if rows.Total != 1 || rows.Rows[0].Status != nil || rows.Rows[0].Disposition != "robots_blocked" {
		t.Fatalf("wrong not-crawled evidence: %+v", rows)
	}
	rows = selectSitemapAuditRows(report.sitemap, SitemapAuditFilter{Category: "missing_404_410", Lineage: "prior_cohort", Offset: 1, Limit: 10})
	if rows.Total != 1 || len(rows.Rows) != 0 {
		t.Fatalf("wrong page totals: %+v", rows)
	}
	summary.ObservedEntries++
	failed := buildSitemapAuditReport(summary, "stored", "completed", evidence, dispositions, pages)
	if failed.summary.ObservationTrust != SitemapObservationPartial || failed.summary.Reason != "incomplete_persistence" {
		t.Fatalf("incomplete persistence was trusted: %+v", failed.summary)
	}
}
