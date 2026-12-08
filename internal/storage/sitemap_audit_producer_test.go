package storage

import (
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/fetcher"
)

func TestSitemapAuditFromObservationPreservesPartialSourceEvidence(t *testing.T) {
	observedAt := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	observation := fetcher.SitemapObservation{
		StartedAt: observedAt.Add(-time.Minute), FetchedAt: observedAt, FinishedAt: observedAt.Add(time.Second),
		Trust: fetcher.SitemapTrustPartial, AttemptedURLs: []string{"https://example.com/sitemap.xml"},
		URLCount: 1,
		Failure:  &fetcher.SitemapFailure{Kind: fetcher.SitemapFailureChild, Message: "one child failed"},
		Entries: []fetcher.SitemapEntry{{
			URL: "https://example.com/sitemap.xml", Type: "urlset", Complete: true,
			URLs: []fetcher.SitemapURL{{
				Loc: "https://example.com/a?x=1&y=2", RawLoc: "https://example.com/a?x=1&y=2",
				DecodedLoc: "https://example.com/a?x=1&y=2", LexicalLoc: "https://example.com/a?x=1&amp;y=2",
				HasLocElement: true, LastMod: "2026-01-01", DecodedLastMod: "2026-01-01",
				LexicalLastMod: "2026-01-01", HasLastModElement: true,
			}},
		}},
	}

	row, evidence := SitemapAuditFromObservation("session-1", []string{"https://example.com/sitemap.xml"}, observation)
	if row.Trust != SitemapObservationPartial || row.ReasonCode != string(fetcher.SitemapFailureChild) || row.PersistenceStatus != "stored" {
		t.Fatalf("observation = %#v", row)
	}
	if row.SourceSessionID != "session-1" || row.ObservedEntries != 1 || row.ObservedIdentities != 1 || row.SucceededDocuments != 1 {
		t.Fatalf("observation lineage/counts = %#v", row)
	}
	if len(evidence) != 1 {
		t.Fatalf("evidence rows = %d, want 1", len(evidence))
	}
	item := evidence[0]
	if item.SourceSessionID != "session-1" || item.LexicalLoc != "https://example.com/a?x=1&amp;y=2" || item.DecodedLoc != "https://example.com/a?x=1&y=2" {
		t.Fatalf("raw evidence was lost: %#v", item)
	}
	if item.IdentityKind != SitemapIdentityValid || item.NormalizedURL == "" || item.MatchProvenance != SitemapMatchDecoded || item.LastModClassification != SitemapLastModValidDate {
		t.Fatalf("classified evidence = %#v", item)
	}
}

func TestSitemapAuditFromObservationDistinguishesNoRoots(t *testing.T) {
	now := time.Now().UTC()
	row, evidence := SitemapAuditFromObservation("session-2", nil, fetcher.SitemapObservation{FetchedAt: now})
	if row.Trust != SitemapObservationUnavailable || row.ReasonCode != string(fetcher.SitemapFailureNoRoots) || len(evidence) != 0 {
		t.Fatalf("empty observation = %#v, evidence=%d", row, len(evidence))
	}
}
