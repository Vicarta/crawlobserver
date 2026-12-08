package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SEObserver/crawlobserver/internal/storage"
)

func TestParseOptionsRequiresExplicitUniqueSessionIDs(t *testing.T) {
	if _, ok := parseOptions(nil); ok {
		t.Fatal("expected missing sessions to be rejected")
	}
	if _, ok := parseOptions([]string{"--session", "not-a-uuid"}); ok {
		t.Fatal("expected invalid session UUID to be rejected")
	}
	valid := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	if _, ok := parseOptions([]string{"--session", valid, "--session", valid}); ok {
		t.Fatal("expected duplicate sessions to be rejected")
	}
	got, ok := parseOptions([]string{"--session", valid})
	if !ok || len(got.sessionIDs) != 1 || got.sessionIDs[0] != valid {
		t.Fatalf("unexpected parsed options: %+v, ok=%v", got, ok)
	}
}

func TestReconcileSeparatesExpectedLegacyDivergenceFromInvariantFailure(t *testing.T) {
	legacy := legacyCounts{TotalSitemapURLs: 4, InBoth: 2, CrawledOnly: 1, SitemapOnly: 2}
	summary := storage.SitemapAuditSummary{
		SitemapTotal:   5,
		NonPresent:     3,
		Sitemap:        map[string]int{"present": 2, "missing_404_410": 1, "redirect": 1, "error": 0, "not_crawled": 1},
		CrawlOnlyTotal: 2,
		CrawlOnly:      map[string]int{"actionable_missing": 1, "expected_exclusion": 1, "legacy_unknown": 0},
	}
	got := reconcile(legacy, summary, 5, true)
	if !got.SitemapBucketsMatch || !got.CrawlOnlyBucketsMatch || got.ObservationIdentitiesMatch == nil || !*got.ObservationIdentitiesMatch {
		t.Fatalf("expected normalized invariants to reconcile: %+v", got)
	}
	if got.LegacyTotalDelta != 1 || got.LegacySitemapOnlyDelta != 1 || got.LegacyDivergenceExplanation == "" {
		t.Fatalf("expected explained legacy divergence: %+v", got)
	}

	summary.Sitemap["error"] = 1
	got = reconcile(legacy, summary, 5, true)
	if got.SitemapBucketsMatch {
		t.Fatalf("expected a bucket mismatch to fail reconciliation: %+v", got)
	}
}

func TestShadowOutputDoesNotContainConnectionSecrets(t *testing.T) {
	const secret = "shadow-test-password"
	var encoded strings.Builder
	if !writeOutput(&encoded, output{
		SchemaVersion: shadowSchemaVersion,
		ReadOnly:      true,
		Status:        "failed",
		Sessions: []sessionReport{{
			SessionID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			Status:    "failed",
			ErrorCode: "session_read_failed",
		}},
	}) {
		t.Fatal("encoding output failed")
	}
	if strings.Contains(encoded.String(), secret) || strings.Contains(encoded.String(), "password") {
		t.Fatalf("output included connection details: %s", encoded.String())
	}
	var decoded output
	if err := json.Unmarshal([]byte(encoded.String()), &decoded); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	if decoded.Sessions[0].ErrorCode != "session_read_failed" {
		t.Fatalf("unexpected error code: %+v", decoded.Sessions[0])
	}
}
