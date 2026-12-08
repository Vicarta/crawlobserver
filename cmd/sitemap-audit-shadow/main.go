package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

const (
	shadowSchemaVersion = 1
	defaultCHPort       = 19000
)

type stringList []string

func (s *stringList) String() string { return "" }

func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

type options struct {
	host, database, username, password string
	port                               int
	sessionIDs                         []string
}

type output struct {
	SchemaVersion int             `json:"schema_version"`
	ReadOnly      bool            `json:"read_only"`
	Status        string          `json:"status"`
	ErrorCode     string          `json:"error_code,omitempty"`
	Sessions      []sessionReport `json:"sessions"`
}

type legacyCounts struct {
	TotalSitemapURLs uint64 `json:"total_sitemap_urls"`
	InBoth           uint64 `json:"in_both"`
	CrawledOnly      uint64 `json:"crawled_only"`
	SitemapOnly      uint64 `json:"sitemap_only"`
}

type normalizedCounts struct {
	ObservationTrust   storage.SitemapObservationTrust `json:"observation_trust"`
	Reason             string                          `json:"reason"`
	SourceSessionID    string                          `json:"source_session_id,omitempty"`
	ObservationPresent bool                            `json:"observation_present"`
	ObservedEntries    uint64                          `json:"observed_entries"`
	ObservedIdentities uint64                          `json:"observed_identities"`
	SitemapTotal       int                             `json:"sitemap_total"`
	NonPresent         int                             `json:"non_present"`
	Sitemap            map[string]int                  `json:"sitemap_buckets"`
	CrawlOnlyTotal     int                             `json:"crawl_only_total"`
	CrawlOnly          map[string]int                  `json:"crawl_only_buckets"`
	AttemptedCoverage  string                          `json:"attempted_coverage"`
	CoveragePercent    *float64                        `json:"coverage_percent"`
}

type reconciliation struct {
	SitemapBucketTotal          int    `json:"sitemap_bucket_total"`
	SitemapBucketsMatch         bool   `json:"sitemap_buckets_match"`
	CrawlOnlyBucketTotal        int    `json:"crawl_only_bucket_total"`
	CrawlOnlyBucketsMatch       bool   `json:"crawl_only_buckets_match"`
	ObservationIdentitiesMatch  *bool  `json:"observation_identities_match,omitempty"`
	LegacyTotalDelta            int64  `json:"legacy_total_delta"`
	LegacySitemapOnlyDelta      int64  `json:"legacy_sitemap_only_delta"`
	LegacyDivergenceExplanation string `json:"legacy_divergence_explanation,omitempty"`
}

type sessionReport struct {
	SessionID      string           `json:"session_id"`
	SessionStatus  string           `json:"session_status,omitempty"`
	Status         string           `json:"status"`
	ErrorCode      string           `json:"error_code,omitempty"`
	Legacy         legacyCounts     `json:"legacy"`
	Normalized     normalizedCounts `json:"normalized"`
	Reconciliation reconciliation   `json:"reconciliation"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout))
}

func run(args []string, stdout io.Writer) int {
	opts, ok := parseOptions(args)
	if !ok {
		writeOutput(stdout, output{SchemaVersion: shadowSchemaVersion, ReadOnly: true, Status: "failed", ErrorCode: "invalid_arguments"})
		return 2
	}

	store, err := storage.NewReadOnlyStore(opts.host, opts.port, opts.database, opts.username, opts.password)
	if err != nil {
		writeOutput(stdout, output{SchemaVersion: shadowSchemaVersion, ReadOnly: true, Status: "failed", ErrorCode: "connection_failed"})
		return 1
	}
	defer store.Close()

	result := output{SchemaVersion: shadowSchemaVersion, ReadOnly: true, Status: "passed", Sessions: make([]sessionReport, 0, len(opts.sessionIDs))}
	for _, id := range opts.sessionIDs {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		report := inspectSession(ctx, store, id)
		cancel()
		result.Sessions = append(result.Sessions, report)
		switch report.Status {
		case "failed":
			result.Status = "failed"
		case "review":
			if result.Status == "passed" {
				result.Status = "review"
			}
		}
	}
	if !writeOutput(stdout, result) || result.Status == "failed" {
		return 1
	}
	return 0
}

func parseOptions(args []string) (options, bool) {
	fs := flag.NewFlagSet("sitemap-audit-shadow", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts options
	var sessions stringList
	fs.Var(&sessions, "session", "explicit crawl session UUID; repeat for multiple sessions")
	fs.StringVar(&opts.host, "host", envFirst("CH_HOST", "CLICKHOUSE_HOST", "localhost"), "ClickHouse host")
	fs.IntVar(&opts.port, "port", envPort(), "ClickHouse native port")
	fs.StringVar(&opts.database, "database", envFirst("CH_DATABASE", "CLICKHOUSE_DATABASE", "crawlobserver"), "ClickHouse database")
	fs.StringVar(&opts.username, "user", envFirst("CH_USER", "CLICKHOUSE_USER", "default"), "ClickHouse username")
	if fs.Parse(args) != nil || len(fs.Args()) != 0 || len(sessions) == 0 || opts.port < 1 || opts.port > 65535 {
		return options{}, false
	}
	seen := make(map[string]struct{}, len(sessions))
	for _, id := range sessions {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return options{}, false
		}
		canonical := parsed.String()
		if _, exists := seen[canonical]; exists {
			return options{}, false
		}
		seen[canonical] = struct{}{}
		opts.sessionIDs = append(opts.sessionIDs, canonical)
	}
	opts.password = envFirst("CH_PASSWORD", "CLICKHOUSE_PASSWORD", "")
	return opts, true
}

func envPort() int {
	value := envFirst("CH_PORT", "CLICKHOUSE_PORT", strconv.Itoa(defaultCHPort))
	port, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return port
}

func envFirst(primary, fallback, defaultValue string) string {
	if value := os.Getenv(primary); value != "" {
		return value
	}
	if value := os.Getenv(fallback); value != "" {
		return value
	}
	return defaultValue
}

func writeOutput(w io.Writer, value output) bool {
	return json.NewEncoder(w).Encode(value) == nil
}

func inspectSession(ctx context.Context, store *storage.Store, sessionID string) sessionReport {
	report := sessionReport{SessionID: sessionID, Status: "failed"}
	session, err := store.GetSession(ctx, sessionID)
	if err != nil {
		report.ErrorCode = "session_read_failed"
		return report
	}
	report.SessionStatus = session.Status

	summary, err := store.GetSitemapAuditSummary(ctx, sessionID, session.Status)
	if err != nil {
		report.ErrorCode = "normalized_report_failed"
		return report
	}
	legacy, err := readLegacyCounts(ctx, store, sessionID)
	if err != nil {
		report.ErrorCode = "legacy_report_failed"
		return report
	}
	observedIdentities, observationFound, err := readObservedIdentities(ctx, store, sessionID)
	if err != nil {
		report.ErrorCode = "observation_read_failed"
		return report
	}

	report.Legacy = legacy
	report.Normalized = normalizedCounts{
		ObservationTrust:   summary.ObservationTrust,
		Reason:             summary.Reason,
		SourceSessionID:    summary.SourceSessionID,
		ObservationPresent: observationFound,
		ObservedEntries:    summary.ObservedEntries,
		ObservedIdentities: observedIdentities,
		SitemapTotal:       summary.SitemapTotal,
		NonPresent:         summary.NonPresent,
		Sitemap:            summary.Sitemap,
		CrawlOnlyTotal:     summary.CrawlOnlyTotal,
		CrawlOnly:          summary.CrawlOnly,
		AttemptedCoverage:  summary.AttemptedCoverage,
		CoveragePercent:    summary.CoveragePercent,
	}
	report.Reconciliation = reconcile(legacy, summary, observedIdentities, observationFound)
	if !report.Reconciliation.SitemapBucketsMatch || !report.Reconciliation.CrawlOnlyBucketsMatch ||
		(report.Reconciliation.ObservationIdentitiesMatch != nil && !*report.Reconciliation.ObservationIdentitiesMatch) ||
		!knownTrust(summary.ObservationTrust) {
		report.Status = "failed"
		return report
	}
	if summary.ObservationTrust != storage.SitemapObservationComplete || summary.AttemptedCoverage != "complete" ||
		report.Reconciliation.LegacyTotalDelta != 0 ||
		report.Reconciliation.LegacySitemapOnlyDelta != 0 {
		report.Status = "review"
		return report
	}
	report.Status = "passed"
	return report
}

func readLegacyCounts(ctx context.Context, store *storage.Store, sessionID string) (legacyCounts, error) {
	const query = `SELECT
		(SELECT count(DISTINCT loc) FROM crawlobserver.sitemap_urls WHERE crawl_session_id = ?) AS total_sitemap_urls,
		(SELECT count() FROM (
			SELECT DISTINCT loc FROM crawlobserver.sitemap_urls WHERE crawl_session_id = ?
		) AS sm WHERE sm.loc IN (
			SELECT url FROM crawlobserver.pages FINAL
			WHERE crawl_session_id = ? AND content_type LIKE '%html%'
			AND status_code >= 200 AND status_code < 300
			AND (final_url = '' OR final_url = url)
		)) AS in_both,
		(SELECT count() FROM crawlobserver.pages FINAL
			WHERE crawl_session_id = ? AND content_type LIKE '%html%'
			AND status_code >= 200 AND status_code < 300
			AND (final_url = '' OR final_url = url)
		) AS total_crawled`
	var result legacyCounts
	var totalCrawled uint64
	if err := store.Conn().QueryRow(ctx, query, sessionID, sessionID, sessionID, sessionID).Scan(
		&result.TotalSitemapURLs, &result.InBoth, &totalCrawled,
	); err != nil {
		return legacyCounts{}, err
	}
	if result.InBoth > result.TotalSitemapURLs || result.InBoth > totalCrawled {
		return legacyCounts{}, errLegacyCountInvariant
	}
	result.SitemapOnly = result.TotalSitemapURLs - result.InBoth
	result.CrawledOnly = totalCrawled - result.InBoth
	return result, nil
}

func readObservedIdentities(ctx context.Context, store *storage.Store, sessionID string) (uint64, bool, error) {
	rows, err := store.Conn().Query(ctx, `SELECT observed_identities FROM crawlobserver.sitemap_observations FINAL WHERE crawl_session_id = ?`, sessionID)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, false, rows.Err()
	}
	var count uint64
	if err := rows.Scan(&count); err != nil {
		return 0, false, err
	}
	return count, true, rows.Err()
}

func reconcile(legacy legacyCounts, summary storage.SitemapAuditSummary, observedIdentities uint64, observationFound bool) reconciliation {
	result := reconciliation{}
	for _, category := range []string{"present", "missing_404_410", "redirect", "error", "not_crawled"} {
		result.SitemapBucketTotal += summary.Sitemap[category]
	}
	result.SitemapBucketsMatch = result.SitemapBucketTotal == summary.SitemapTotal &&
		summary.NonPresent == summary.SitemapTotal-summary.Sitemap["present"]
	for _, category := range []string{"actionable_missing", "expected_exclusion", "legacy_unknown"} {
		result.CrawlOnlyBucketTotal += summary.CrawlOnly[category]
	}
	result.CrawlOnlyBucketsMatch = result.CrawlOnlyBucketTotal == summary.CrawlOnlyTotal
	if observationFound {
		matches := int64(observedIdentities) == int64(summary.SitemapTotal)
		result.ObservationIdentitiesMatch = &matches
	}
	result.LegacyTotalDelta = int64(summary.SitemapTotal) - int64(legacy.TotalSitemapURLs)
	result.LegacySitemapOnlyDelta = int64(summary.NonPresent) - int64(legacy.SitemapOnly)
	if result.LegacyTotalDelta != 0 || result.LegacySitemapOnlyDelta != 0 {
		result.LegacyDivergenceExplanation = "legacy counts use distinct raw loc values and unmatched HTML 2xx pages; normalized counts use crawler identities and five availability buckets, so divergence is diagnostic rather than a failure"
	}
	return result
}

func knownTrust(trust storage.SitemapObservationTrust) bool {
	switch trust {
	case storage.SitemapObservationUnknown, storage.SitemapObservationComplete, storage.SitemapObservationPartial, storage.SitemapObservationUnavailable:
		return true
	default:
		return false
	}
}

var errLegacyCountInvariant = errors.New("legacy sitemap count invariant failed")
