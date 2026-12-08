package storage

import "time"

// SitemapObservationTrust is the audit completeness state independent of URL
// row count. Legacy sessions without an observation are explicitly unknown.
type SitemapObservationTrust string

const (
	SitemapObservationUnknown     SitemapObservationTrust = "unknown"
	SitemapObservationComplete    SitemapObservationTrust = "complete"
	SitemapObservationPartial     SitemapObservationTrust = "partial"
	SitemapObservationUnavailable SitemapObservationTrust = "unavailable"
)

type SitemapIdentityKind string

const (
	SitemapIdentityValid   SitemapIdentityKind = "url"
	SitemapIdentityInvalid SitemapIdentityKind = "invalid"
)

// SitemapMatchProvenance records how raw sitemap evidence produced a
// comparison identity. It does not rewrite or replace the stored source text.
type SitemapMatchProvenance string

const (
	SitemapMatchExact      SitemapMatchProvenance = "exact"
	SitemapMatchDecoded    SitemapMatchProvenance = "decoded"
	SitemapMatchNormalized SitemapMatchProvenance = "normalized"
	SitemapMatchInvalid    SitemapMatchProvenance = "invalid"
	SitemapMatchLegacy     SitemapMatchProvenance = "legacy_unknown"
)

type SitemapLastModClassification string

const (
	SitemapLastModMissing       SitemapLastModClassification = "missing"
	SitemapLastModValidDate     SitemapLastModClassification = "valid_date"
	SitemapLastModValidDateTime SitemapLastModClassification = "valid_datetime"
	SitemapLastModInvalid       SitemapLastModClassification = "invalid"
	SitemapLastModFuture        SitemapLastModClassification = "future"
)

type SitemapDateVerdict string

const (
	SitemapDateAligned           SitemapDateVerdict = "aligned"
	SitemapDateStale             SitemapDateVerdict = "sitemap_stale"
	SitemapDateAhead             SitemapDateVerdict = "sitemap_ahead"
	SitemapDateNotComparable     SitemapDateVerdict = "not_comparable"
	SitemapDatePageSignalMissing SitemapDateVerdict = "page_signal_missing"
	SitemapDateFuture            SitemapDateVerdict = "future"
)

type SitemapAvailability string

const (
	SitemapAvailabilityPresent    SitemapAvailability = "present"
	SitemapAvailabilityMissing    SitemapAvailability = "missing_404_410"
	SitemapAvailabilityRedirect   SitemapAvailability = "redirect"
	SitemapAvailabilityError      SitemapAvailability = "error"
	SitemapAvailabilityNotCrawled SitemapAvailability = "not_crawled"
)

type SitemapDispositionState string

const (
	SitemapDispositionInvalid          SitemapDispositionState = "invalid"
	SitemapDispositionExcluded         SitemapDispositionState = "excluded"
	SitemapDispositionOutOfScope       SitemapDispositionState = "out_of_scope"
	SitemapDispositionNotScheduled     SitemapDispositionState = "not_scheduled"
	SitemapDispositionQueued           SitemapDispositionState = "queued"
	SitemapDispositionRobotsBlocked    SitemapDispositionState = "robots_blocked"
	SitemapDispositionAttempted        SitemapDispositionState = "attempted"
	SitemapDispositionRetryFinal       SitemapDispositionState = "retry_final"
	SitemapDispositionLimitInterrupted SitemapDispositionState = "limit_interrupted"
	SitemapDispositionManualStop       SitemapDispositionState = "manual_stop"
	SitemapDispositionShutdown         SitemapDispositionState = "shutdown"
	SitemapDispositionInterrupted      SitemapDispositionState = "interrupted"
	SitemapDispositionPersistenceError SitemapDispositionState = "persistence_error"
)

// SitemapObservationRow is the one-per-session trust record. A zero-URL
// success still has a row; no roots or a failed attempt do not disappear just
// because there are no sitemap URL evidence rows.
type SitemapObservationRow struct {
	CrawlSessionID     string
	SourceSessionID    string
	Trust              SitemapObservationTrust
	ReasonCode         string
	ReasonDetail       string
	ValidEmpty         bool
	RootSitemapURLs    []string
	AttemptedDocuments uint32
	SucceededDocuments uint32
	FailedDocuments    uint32
	ObservedEntries    uint64
	ObservedIdentities uint64
	StartedAt          *time.Time
	FetchedAt          time.Time
	FinishedAt         *time.Time
	PersistenceStatus  string
	SchemaVersion      uint16
}

// SitemapURLEvidenceRow is append-only source evidence for one URL element in
// one sitemap document. IdentityKey deduplicates comparisons; source text and
// per-entry position remain intact for audit.
type SitemapURLEvidenceRow struct {
	CrawlSessionID        string
	SourceSessionID       string
	IdentityKey           string
	IdentityKind          SitemapIdentityKind
	SourceSitemapURL      string
	EntryIndex            uint32
	HasLocElement         bool
	LexicalLoc            string
	DecodedLoc            string
	ComparisonLoc         string
	NormalizedURL         string
	NormalizationError    string
	MatchProvenance       SitemapMatchProvenance
	HasLastModElement     bool
	LexicalLastMod        string
	DecodedLastMod        string
	ComparisonLastMod     string
	LastModClassification SitemapLastModClassification
	ChangeFreq            string
	Priority              string
	RecordedAt            time.Time
	SchemaVersion         uint16
}

// SitemapDispositionRow is a versioned classification of how a sitemap URL
// progressed through the crawl. Later outcomes supersede earlier revisions.
type SitemapDispositionRow struct {
	CrawlSessionID  string
	IdentityKey     string
	Revision        uint32
	State           SitemapDispositionState
	ReasonCode      string
	SourceSessionID string
	ObservedAt      time.Time
	SchemaVersion   uint16
}
