package crawler

import (
	"net/http"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/fetcher"
	"github.com/SEObserver/crawlobserver/internal/storage"
)

func TestPageOutcomeKeepsRequestedAndFinalRedirectStatuses(t *testing.T) {
	e := &Engine{
		cfg:          &config.Config{Crawler: config.CrawlerConfig{CrawlScope: "host"}},
		allowedHosts: map[string]bool{"example.com": true},
		session:      &Session{ID: "session-1"}, sitemapObservationCohortID: "session-1",
	}
	result := &fetcher.FetchResult{
		URL: "https://example.com/old", FinalURL: "https://example.com/missing", StatusCode: http.StatusNotFound,
		ContentType: "text/html", RedirectChain: []fetcher.RedirectHop{{URL: "https://example.com/old", StatusCode: http.StatusMovedPermanently}},
	}
	row := storage.PageRow{URL: result.URL, FinalURL: result.FinalURL}
	e.stampPageOutcome(&row, result, true, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	e.setSitemapEligibility(&row, result, true, true)
	if row.RequestedURL != result.URL || row.FinalURL != result.FinalURL || row.OutcomeSourceSessionID != "session-1" || row.SitemapObservationCohortID != "session-1" {
		t.Fatalf("outcome lineage = %#v", row)
	}
	if row.OutcomeStatusCode != http.StatusMovedPermanently || row.OutcomeFinalStatusCode != http.StatusNotFound {
		t.Fatalf("outcome status pair = %d/%d, want 301/404", row.OutcomeStatusCode, row.OutcomeFinalStatusCode)
	}
	if row.SitemapEligibilityState != "ineligible" || row.SitemapEligibilityReason != "redirect" {
		t.Fatalf("redirect eligibility = %s/%s", row.SitemapEligibilityState, row.SitemapEligibilityReason)
	}
}

func TestSitemapEligibilityReasons(t *testing.T) {
	e := &Engine{
		cfg:          &config.Config{Crawler: config.CrawlerConfig{CrawlScope: "host"}},
		allowedHosts: map[string]bool{"example.com": true}, excludePatterns: []string{"/private"},
	}
	tests := []struct {
		name       string
		result     fetcher.FetchResult
		row        storage.PageRow
		redirect   bool
		parsed     bool
		wantState  string
		wantReason string
	}{
		{
			name:   "eligible self canonical HTML",
			result: fetcher.FetchResult{URL: "https://example.com/page", FinalURL: "https://example.com/page", StatusCode: 200, ContentType: "text/html"},
			row:    storage.PageRow{URL: "https://example.com/page", Canonical: "https://example.com/page", CanonicalIsSelf: true},
			parsed: true, wantState: "eligible", wantReason: "self_canonical_html_2xx",
		},
		{
			name:   "noindex",
			result: fetcher.FetchResult{URL: "https://example.com/page", FinalURL: "https://example.com/page", StatusCode: 200, ContentType: "text/html"},
			row:    storage.PageRow{URL: "https://example.com/page", MetaRobots: "noindex"},
			parsed: true, wantState: "ineligible", wantReason: "noindex",
		},
		{
			name:   "canonical away",
			result: fetcher.FetchResult{URL: "https://example.com/page", FinalURL: "https://example.com/page", StatusCode: 200, ContentType: "text/html"},
			row:    storage.PageRow{URL: "https://example.com/page", Canonical: "https://example.com/other"},
			parsed: true, wantState: "ineligible", wantReason: "canonical_away",
		},
		{
			name:   "excluded path",
			result: fetcher.FetchResult{URL: "https://example.com/private/page", FinalURL: "https://example.com/private/page", StatusCode: 200, ContentType: "text/html"},
			row:    storage.PageRow{URL: "https://example.com/private/page"},
			parsed: true, wantState: "excluded", wantReason: "excluded_pattern",
		},
		{
			name:   "out of scope",
			result: fetcher.FetchResult{URL: "https://other.test/page", FinalURL: "https://other.test/page", StatusCode: 200, ContentType: "text/html"},
			row:    storage.PageRow{URL: "https://other.test/page"},
			parsed: true, wantState: "excluded", wantReason: "out_of_scope",
		},
		{
			name:      "non HTML",
			result:    fetcher.FetchResult{URL: "https://example.com/file.pdf", FinalURL: "https://example.com/file.pdf", StatusCode: 200, ContentType: "application/pdf"},
			row:       storage.PageRow{URL: "https://example.com/file.pdf"},
			wantState: "ineligible", wantReason: "non_html",
		},
		{
			name:      "not modified",
			result:    fetcher.FetchResult{URL: "https://example.com/page", FinalURL: "https://example.com/page", StatusCode: http.StatusNotModified, ContentType: "text/html"},
			row:       storage.PageRow{URL: "https://example.com/page"},
			wantState: "unknown", wantReason: "not_modified",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e.setSitemapEligibility(&tt.row, &tt.result, tt.redirect, tt.parsed)
			if tt.row.SitemapEligibilityState != tt.wantState || tt.row.SitemapEligibilityReason != tt.wantReason {
				t.Fatalf("eligibility = %s/%s, want %s/%s", tt.row.SitemapEligibilityState, tt.row.SitemapEligibilityReason, tt.wantState, tt.wantReason)
			}
		})
	}
}
