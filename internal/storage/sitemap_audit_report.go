package storage

import (
	"strings"
	"time"

	"github.com/SEObserver/crawlobserver/internal/fetcher"
)

const SitemapDateTimeSkew = 5 * time.Minute

type sitemapAuditLineage string

const (
	sitemapAuditSameCohort  sitemapAuditLineage = "same_cohort"
	sitemapAuditPriorCohort sitemapAuditLineage = "prior_cohort"
	sitemapAuditUnknown     sitemapAuditLineage = "unknown"
)

type sitemapAuditOutcome struct {
	attempted     bool
	redirected    bool
	html          bool
	status        int
	errorSubtype  string
	cohortID      string
	observedAt    time.Time
	modifiedAt    time.Time
	datePrecision string
}

func classifySitemapAvailability(outcome sitemapAuditOutcome) (SitemapAvailability, string) {
	switch {
	case !outcome.attempted:
		return SitemapAvailabilityNotCrawled, ""
	case outcome.redirected:
		return SitemapAvailabilityRedirect, ""
	case outcome.status == 404 || outcome.status == 410:
		return SitemapAvailabilityMissing, ""
	case outcome.errorSubtype != "":
		return SitemapAvailabilityError, outcome.errorSubtype
	case outcome.status >= 200 && outcome.status < 300 && outcome.html:
		return SitemapAvailabilityPresent, ""
	case outcome.status >= 200 && outcome.status < 300:
		return SitemapAvailabilityError, "non_html"
	case outcome.status == 0:
		return SitemapAvailabilityError, "no_http_status"
	default:
		return SitemapAvailabilityError, "http_status"
	}
}

func classifySitemapCrawlOnly(eligibility string) string {
	switch eligibility {
	case "eligible":
		return "actionable_missing"
	case "excluded", "ineligible":
		return "expected_exclusion"
	default:
		return "legacy_unknown"
	}
}

type SitemapAuditRow struct {
	Identity               string              `json:"identity"`
	URL                    string              `json:"url"`
	Category               string              `json:"category"`
	Sources                []string            `json:"sitemap_sources,omitempty"`
	LexicalLoc             string              `json:"lexical_loc,omitempty"`
	DecodedLoc             string              `json:"decoded_loc,omitempty"`
	MatchProvenance        string              `json:"match_provenance,omitempty"`
	Status                 *uint16             `json:"status"`
	FinalStatus            *uint16             `json:"final_status"`
	FinalURL               string              `json:"final_url,omitempty"`
	Reason                 string              `json:"reason,omitempty"`
	Disposition            string              `json:"disposition,omitempty"`
	Lineage                sitemapAuditLineage `json:"lineage"`
	OutcomeSourceSessionID string              `json:"outcome_source_session_id,omitempty"`
	OutcomeObservedAt      *time.Time          `json:"outcome_observed_at"`
	EligibilitySourceID    string              `json:"eligibility_source_session_id,omitempty"`
	EligibilityPolicyHash  string              `json:"eligibility_policy_hash,omitempty"`
	PageType               string              `json:"page_type,omitempty"`
	Indexable              *bool               `json:"indexable"`
	CanonicalURL           string              `json:"canonical_url,omitempty"`
	CanonicalIsSelf        *bool               `json:"canonical_is_self"`
	LexicalLastMod         string              `json:"lexical_lastmod,omitempty"`
	DecodedLastMod         string              `json:"decoded_lastmod,omitempty"`
	LastMod                *sitemapAuditDate   `json:"lastmod"`
	PageModifiedAt         *time.Time          `json:"page_modified_at"`
	PageModifiedSource     string              `json:"page_modified_source,omitempty"`
	PageModifiedPrecision  string              `json:"page_modified_precision,omitempty"`
	PageModifiedProvenance string              `json:"page_modified_provenance,omitempty"`
}

type SitemapAuditSummary struct {
	ObservationTrust   SitemapObservationTrust `json:"observation_trust"`
	Reason             string                  `json:"reason"`
	SourceSessionID    string                  `json:"source_session_id,omitempty"`
	FetchedAt          *time.Time              `json:"fetched_at"`
	ValidEmpty         bool                    `json:"valid_empty"`
	AttemptedDocuments uint32                  `json:"attempted_documents"`
	SucceededDocuments uint32                  `json:"succeeded_documents"`
	FailedDocuments    uint32                  `json:"failed_documents"`
	ObservedEntries    uint64                  `json:"observed_entries"`
	SitemapTotal       int                     `json:"sitemap_total"`
	CrawlOnlyTotal     int                     `json:"crawl_only_total"`
	NonPresent         int                     `json:"non_present"`
	Sitemap            map[string]int          `json:"sitemap"`
	CrawlOnly          map[string]int          `json:"crawl_only"`
	LastMod            map[string]int          `json:"lastmod_verdicts"`
	LastModClasses     map[string]int          `json:"lastmod_classifications"`
	AttemptedCoverage  string                  `json:"attempted_coverage"`
	CoveragePercent    *float64                `json:"coverage_percent"`
}

type SitemapAuditRows struct {
	Rows   []SitemapAuditRow `json:"rows"`
	Total  int               `json:"total"`
	Limit  int               `json:"limit"`
	Offset int               `json:"offset"`
}

type SitemapAuditFilter struct {
	Universe, Category, Source, Query, Verdict, Classification, Sort, Direction, Lineage string
	Status                                                                               uint16
	Limit, Offset                                                                        int
}

func classifySitemapLineage(cohortID string, outcome sitemapAuditOutcome) sitemapAuditLineage {
	if !outcome.attempted || outcome.cohortID == "" || cohortID == "" || outcome.observedAt.IsZero() {
		return sitemapAuditUnknown
	}
	if cohortID == outcome.cohortID {
		return sitemapAuditSameCohort
	}
	return sitemapAuditPriorCohort
}

type sitemapAuditDate struct {
	Classification SitemapLastModClassification `json:"classification"`
	Verdict        SitemapDateVerdict           `json:"verdict"`
	DeltaValue     *int64                       `json:"delta_value"`
	DeltaUnit      *string                      `json:"delta_unit"`
}

func sitemapUTCDate(t time.Time) time.Time {
	year, month, day := t.UTC().Date()
	return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
}

func classifySitemapDate(raw string, fetchedAt time.Time, availability SitemapAvailability, outcome sitemapAuditOutcome) sitemapAuditDate {
	result := sitemapAuditDate{Verdict: SitemapDateNotComparable}
	if strings.TrimSpace(raw) == "" {
		result.Classification = SitemapLastModMissing
		return result
	}
	lastmod, err := fetcher.ParseSitemapLastMod(raw)
	if err != nil {
		result.Classification = SitemapLastModInvalid
		return result
	}
	result.Classification = SitemapLastModValidDateTime
	if lastmod.DateOnly {
		result.Classification = SitemapLastModValidDate
	}
	if fetchedAt.IsZero() {
		return result
	}
	if (lastmod.DateOnly && lastmod.Time.After(sitemapUTCDate(fetchedAt))) ||
		(!lastmod.DateOnly && lastmod.Time.After(fetchedAt.Add(SitemapDateTimeSkew))) {
		result.Classification = SitemapLastModFuture
		result.Verdict = SitemapDateFuture
		return result
	}
	if availability != SitemapAvailabilityPresent {
		return result
	}
	if outcome.modifiedAt.IsZero() || (outcome.datePrecision != "date" && outcome.datePrecision != "datetime") {
		result.Verdict = SitemapDatePageSignalMissing
		return result
	}
	var delta int64
	var tolerance int64
	unit := "milliseconds"
	if lastmod.DateOnly || outcome.datePrecision == "date" {
		unit = "days"
		delta = (sitemapUTCDate(outcome.modifiedAt).Unix() - sitemapUTCDate(lastmod.Time).Unix()) / 86400
	} else {
		delta = outcome.modifiedAt.UnixMilli() - lastmod.Time.UnixMilli()
		tolerance = SitemapDateTimeSkew.Milliseconds()
	}
	result.Verdict = SitemapDateAligned
	if delta > tolerance {
		result.Verdict = SitemapDateStale
	} else if delta < -tolerance {
		result.Verdict = SitemapDateAhead
	}
	result.DeltaValue, result.DeltaUnit = &delta, &unit
	return result
}
