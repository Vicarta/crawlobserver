package storage

import (
	"context"
	"fmt"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/SEObserver/crawlobserver/internal/applog"
)

// Migration represents a schema migration step.
// Either DDL (a SQL string) or Fn (a function) must be set, not both.
type Migration struct {
	Name string
	DDL  string
	Fn   func(ctx context.Context, conn driver.Conn) error
}

// DDL statements for ClickHouse tables.

const CreateDatabase = `CREATE DATABASE IF NOT EXISTS crawlobserver`

const CreateCrawlSessions = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_sessions (
    id UUID,
    started_at DateTime64(3),
    finished_at DateTime64(3),
    status String,
    seed_urls Array(String),
    config String,
    pages_crawled UInt64,
    user_agent String
) ENGINE = ReplacingMergeTree()
ORDER BY (id)
`

const CreatePages = `
CREATE TABLE IF NOT EXISTS crawlobserver.pages (
    crawl_session_id UUID,
    url String,
    final_url String,
    status_code UInt16,
    content_type String,
    title String,
    title_length UInt16,
    canonical String,
    canonical_is_self Bool,
    is_indexable Bool,
    index_reason String,
    meta_robots String,
    meta_description String,
    meta_desc_length UInt16,
    meta_keywords String,
    h1 Array(String),
    h2 Array(String),
    h3 Array(String),
    h4 Array(String),
    h5 Array(String),
    h6 Array(String),
    word_count UInt32,
    internal_links_out UInt32,
    external_links_out UInt32,
    images_count UInt16,
    images_no_alt UInt16,
    hreflang Array(Tuple(lang String, url String)),
    lang String,
    og_title String,
    og_description String,
    og_image String,
    schema_types Array(String),
    page_created_at Nullable(DateTime64(3, 'UTC')),
    page_modified_at Nullable(DateTime64(3, 'UTC')),
    page_modified_source LowCardinality(String) DEFAULT 'unknown',
    page_modified_precision LowCardinality(String) DEFAULT 'unknown',
    page_modified_provenance String DEFAULT '',
    sitemap_eligibility_state LowCardinality(String) DEFAULT 'unknown',
    sitemap_eligibility_reason LowCardinality(String) DEFAULT 'legacy_unknown',
    sitemap_eligibility_source_session_id String DEFAULT '',
    sitemap_eligibility_policy_json String DEFAULT '',
    sitemap_eligibility_policy_hash String DEFAULT '',
    outcome_source_session_id String DEFAULT '',
    sitemap_observation_cohort_id String DEFAULT '',
    outcome_observed_at DateTime64(3, 'UTC') DEFAULT toDateTime64('1970-01-01 00:00:00', 3, 'UTC'),
    outcome_status_code UInt16 DEFAULT 0,
    outcome_final_status_code UInt16 DEFAULT 0,
    requested_url String DEFAULT '',
    headers Map(String, String),
    redirect_chain Array(Tuple(url String, status_code UInt16)),
    body_size UInt64,
    fetch_duration_ms UInt64,
    content_encoding String,
    x_robots_tag String,
    error String,
    depth UInt16,
    found_on String,
    body_html String CODEC(ZSTD(3)),
    crawled_at DateTime64(3)
) ENGINE = ReplacingMergeTree(crawled_at)
PARTITION BY toYYYYMM(crawled_at)
ORDER BY (crawl_session_id, url)
`

const CreateLinks = `
CREATE TABLE IF NOT EXISTS crawlobserver.links (
    crawl_session_id UUID,
    source_url String,
    target_url String,
    anchor_text String,
    rel String,
    is_internal Bool,
    tag String,
    link_location LowCardinality(String) DEFAULT 'body',
    crawled_at DateTime64(3)
) ENGINE = MergeTree()
ORDER BY (crawl_session_id, source_url, target_url)
`

const AlterLinksV2 = `
ALTER TABLE crawlobserver.links
    ADD COLUMN IF NOT EXISTS link_location LowCardinality(String) DEFAULT 'body' AFTER tag
`

const AlterLinksV3Position = `
ALTER TABLE crawlobserver.links
    ADD COLUMN IF NOT EXISTS landmark LowCardinality(String) DEFAULT '',
    ADD COLUMN IF NOT EXISTS xpath String DEFAULT '' CODEC(ZSTD(3)),
    ADD COLUMN IF NOT EXISTS depth UInt16 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS document_index UInt32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS block_signature UInt64 DEFAULT 0
`

// AlterPagesV2 adds new columns to existing pages table.
const AlterPagesV2 = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS title_length UInt16 AFTER title,
    ADD COLUMN IF NOT EXISTS canonical_is_self Bool AFTER canonical,
    ADD COLUMN IF NOT EXISTS is_indexable Bool AFTER canonical_is_self,
    ADD COLUMN IF NOT EXISTS index_reason String AFTER is_indexable,
    ADD COLUMN IF NOT EXISTS meta_desc_length UInt16 AFTER meta_description,
    ADD COLUMN IF NOT EXISTS meta_keywords String AFTER meta_desc_length,
    ADD COLUMN IF NOT EXISTS word_count UInt32 AFTER h6,
    ADD COLUMN IF NOT EXISTS internal_links_out UInt32 AFTER word_count,
    ADD COLUMN IF NOT EXISTS external_links_out UInt32 AFTER internal_links_out,
    ADD COLUMN IF NOT EXISTS images_count UInt16 AFTER external_links_out,
    ADD COLUMN IF NOT EXISTS images_no_alt UInt16 AFTER images_count,
    ADD COLUMN IF NOT EXISTS hreflang Array(Tuple(lang String, url String)) AFTER images_no_alt,
    ADD COLUMN IF NOT EXISTS lang String AFTER hreflang,
    ADD COLUMN IF NOT EXISTS og_title String AFTER lang,
    ADD COLUMN IF NOT EXISTS og_description String AFTER og_title,
    ADD COLUMN IF NOT EXISTS og_image String AFTER og_description,
    ADD COLUMN IF NOT EXISTS schema_types Array(String) AFTER og_image,
    ADD COLUMN IF NOT EXISTS content_encoding String AFTER fetch_duration_ms,
    ADD COLUMN IF NOT EXISTS x_robots_tag String AFTER content_encoding
`

const AlterPagesV3 = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS pagerank Float64 DEFAULT 0 AFTER found_on
`

const AlterPagesV4 = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS body_truncated Bool DEFAULT false AFTER body_html
`

const CreateRobotsTxt = `
CREATE TABLE IF NOT EXISTS crawlobserver.robots_txt (
    crawl_session_id UUID,
    host String,
    status_code UInt16,
    content String CODEC(ZSTD(3)),
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
ORDER BY (crawl_session_id, host)
`

const AlterSessionsV2 = `
ALTER TABLE crawlobserver.crawl_sessions
    ADD COLUMN IF NOT EXISTS project_id Nullable(String) DEFAULT NULL
`

const CreateSitemaps = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemaps (
    crawl_session_id UUID,
    url String,
    type String,
    url_count UInt32,
    parent_url String,
    status_code UInt16,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
ORDER BY (crawl_session_id, url)
`

const CreateSitemapURLs = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemap_urls (
    crawl_session_id UUID,
    sitemap_url String,
    loc String,
    lastmod String,
    changefreq String,
    priority String
) ENGINE = ReplacingMergeTree()
ORDER BY (crawl_session_id, sitemap_url, loc)
`

// These audit tables are additive. Legacy sessions remain absent from the
// observation table and must be read as trust=unknown rather than backfilled.
const CreateSitemapObservations = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemap_observations (
    crawl_session_id UUID,
    source_session_id String DEFAULT '',
    trust LowCardinality(String) DEFAULT 'unknown',
    reason_code String DEFAULT 'legacy_unknown',
    reason_detail String DEFAULT '',
    valid_empty Bool DEFAULT false,
    root_sitemap_urls Array(String) DEFAULT [],
    attempted_documents UInt32 DEFAULT 0,
    succeeded_documents UInt32 DEFAULT 0,
    failed_documents UInt32 DEFAULT 0,
    observed_entries UInt64 DEFAULT 0,
    observed_identities UInt64 DEFAULT 0,
    started_at Nullable(DateTime64(3, 'UTC')),
    fetched_at DateTime64(3, 'UTC'),
    finished_at Nullable(DateTime64(3, 'UTC')),
    persistence_status LowCardinality(String) DEFAULT '',
    schema_version UInt16 DEFAULT 1
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id)
`

const CreateSitemapURLEvidence = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemap_url_evidence (
    crawl_session_id UUID,
    source_session_id String DEFAULT '',
    identity_key String,
    identity_kind LowCardinality(String),
    source_sitemap_url String,
    entry_index UInt32,
    has_loc_element Bool,
    lexical_loc String CODEC(ZSTD(3)),
    decoded_loc String CODEC(ZSTD(3)),
    comparison_loc String,
    normalized_url String,
    normalization_error String,
    match_provenance LowCardinality(String),
    has_lastmod_element Bool,
    lexical_lastmod String,
    decoded_lastmod String,
    comparison_lastmod String,
    lastmod_classification LowCardinality(String),
    changefreq String,
    priority String,
    recorded_at DateTime64(3, 'UTC'),
    schema_version UInt16 DEFAULT 1
) ENGINE = MergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, identity_key, source_sitemap_url, entry_index)
`

const CreateSitemapURLDispositions = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemap_url_dispositions (
    crawl_session_id UUID,
    identity_key String,
    revision UInt32,
    state LowCardinality(String),
    reason_code String,
    source_session_id String,
    observed_at DateTime64(3, 'UTC'),
    schema_version UInt16 DEFAULT 1
) ENGINE = ReplacingMergeTree(observed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, identity_key, revision)
`

// DDL for v2 tables partitioned by crawl_session_id.
const CreatePagesV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.pages_v2 (
    crawl_session_id UUID,
    url String,
    final_url String,
    status_code UInt16,
    content_type String,
    title String,
    title_length UInt16,
    canonical String,
    canonical_is_self Bool,
    is_indexable Bool,
    index_reason String,
    meta_robots String,
    meta_description String,
    meta_desc_length UInt16,
    meta_keywords String,
    h1 Array(String),
    h2 Array(String),
    h3 Array(String),
    h4 Array(String),
    h5 Array(String),
    h6 Array(String),
    word_count UInt32,
    internal_links_out UInt32,
    external_links_out UInt32,
    images_count UInt16,
    images_no_alt UInt16,
    hreflang Array(Tuple(lang String, url String)),
    lang String,
    og_title String,
    og_description String,
    og_image String,
    schema_types Array(String),
	page_created_at Nullable(DateTime64(3, 'UTC')),
	page_modified_at Nullable(DateTime64(3, 'UTC')),
    page_modified_source LowCardinality(String) DEFAULT 'unknown',
    page_modified_precision LowCardinality(String) DEFAULT 'unknown',
    page_modified_provenance String DEFAULT '',
    sitemap_eligibility_state LowCardinality(String) DEFAULT 'unknown',
    sitemap_eligibility_reason LowCardinality(String) DEFAULT 'legacy_unknown',
    sitemap_eligibility_source_session_id String DEFAULT '',
    sitemap_eligibility_policy_json String DEFAULT '',
    sitemap_eligibility_policy_hash String DEFAULT '',
    outcome_source_session_id String DEFAULT '',
    sitemap_observation_cohort_id String DEFAULT '',
    outcome_observed_at DateTime64(3, 'UTC') DEFAULT toDateTime64('1970-01-01 00:00:00', 3, 'UTC'),
    outcome_status_code UInt16 DEFAULT 0,
    outcome_final_status_code UInt16 DEFAULT 0,
    requested_url String DEFAULT '',
    headers Map(String, String),
    redirect_chain Array(Tuple(url String, status_code UInt16)),
    body_size UInt64,
    fetch_duration_ms UInt64,
    content_encoding String,
    x_robots_tag String,
    error String,
    depth UInt16,
    found_on String,
    pagerank Float64 DEFAULT 0,
    body_html String CODEC(ZSTD(3)),
    body_truncated Bool DEFAULT false,
    crawled_at DateTime64(3)
) ENGINE = ReplacingMergeTree(crawled_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)
`

const CreateLinksV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.links_v2 (
    crawl_session_id UUID,
    source_url String,
    target_url String,
    anchor_text String,
    rel String,
    is_internal Bool,
    tag String,
    link_location LowCardinality(String) DEFAULT 'body',
    crawled_at DateTime64(3)
) ENGINE = MergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, source_url, target_url)
`

const CreateRobotsTxtV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.robots_txt_v2 (
    crawl_session_id UUID,
    host String,
    status_code UInt16,
    content String CODEC(ZSTD(3)),
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, host)
`

const CreateSitemapsV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemaps_v2 (
    crawl_session_id UUID,
    url String,
    type String,
    url_count UInt32,
    parent_url String,
    status_code UInt16,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)
`

const CreateSitemapURLsV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.sitemap_urls_v2 (
    crawl_session_id UUID,
    sitemap_url String,
    loc String,
    lastmod String,
    changefreq String,
    priority String
) ENGINE = ReplacingMergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, sitemap_url, loc)
`

const CreateGSCAnalytics = `
CREATE TABLE IF NOT EXISTS crawlobserver.gsc_analytics (
    project_id String,
    date Date,
    query String,
    page String,
    country String,
    device String,
    clicks UInt32,
    impressions UInt32,
    ctr Float32,
    position Float32,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, date, query, page, country, device)
`

const CreateGSCInspection = `
CREATE TABLE IF NOT EXISTS crawlobserver.gsc_inspection (
    project_id String,
    url String,
    verdict String,
    coverage_state String,
    indexing_state String,
    robots_txt_state String,
    last_crawl_time DateTime64(3),
    crawled_as String,
    canonical_url String,
    is_google_canonical Bool,
    mobile_usability String,
    rich_results_items UInt16,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, url)
`

const CreateExternalLinkChecks = `
CREATE TABLE IF NOT EXISTS crawlobserver.external_link_checks (
    crawl_session_id UUID,
    url String,
    status_code UInt16,
    error String,
    content_type String,
    redirect_url String,
    response_time_ms UInt32,
    checked_at DateTime64(3)
) ENGINE = ReplacingMergeTree(checked_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)
`

const CreateProviderDomainMetrics = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_domain_metrics (
    project_id String,
    provider String,
    domain String,
    backlinks_total Int64,
    refdomains_total Int64,
    domain_rank Float64,
    organic_keywords Int64,
    organic_traffic Int64,
    organic_cost Float64,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain)
`

const CreateProviderBacklinks = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_backlinks (
    project_id String,
    provider String,
    domain String,
    source_url String,
    target_url String,
    anchor_text String,
    source_domain String,
    link_type String,
    domain_rank Float64,
    page_rank Float64,
    source_ttf_topic String DEFAULT '',
    nofollow Bool,
    first_seen Date,
    last_seen Date,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain, source_url, target_url)
`

const CreateProviderRefDomains = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_refdomains (
    project_id String,
    provider String,
    domain String,
    ref_domain String,
    backlink_count Int64,
    domain_rank Float64,
    first_seen Date,
    last_seen Date,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain, ref_domain)
`

const CreateProviderRankings = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_rankings (
    project_id String,
    provider String,
    domain String,
    keyword String,
    url String,
    search_base String,
    position UInt16,
    search_volume Int64,
    cpc Float64,
    traffic Float64,
    traffic_pct Float64,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain, search_base, keyword)
`

const CreateProviderVisibility = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_visibility (
    project_id String,
    provider String,
    domain String,
    search_base String,
    date Date,
    visibility Float64,
    keywords_count Int64,
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain, search_base, date)
`

const CreatePageResourceChecks = `
CREATE TABLE IF NOT EXISTS crawlobserver.page_resource_checks (
    crawl_session_id UUID,
    url String,
    resource_type LowCardinality(String),
    is_internal Bool,
    status_code UInt16,
    error String,
    content_type String,
    redirect_url String,
    response_time_ms UInt32,
    checked_at DateTime64(3)
) ENGINE = ReplacingMergeTree(checked_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)
`

const CreatePageResourceRefs = `
CREATE TABLE IF NOT EXISTS crawlobserver.page_resource_refs (
    crawl_session_id UUID,
    page_url String,
    resource_url String,
    resource_type LowCardinality(String),
    is_internal Bool
) ENGINE = MergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, resource_url, page_url)
`

const CreateApplicationLogs = `
CREATE TABLE IF NOT EXISTS crawlobserver.application_logs (
    timestamp DateTime64(3),
    level LowCardinality(String),
    component LowCardinality(String),
    message String,
    context String DEFAULT ''
) ENGINE = MergeTree()
PARTITION BY toYYYYMMDD(timestamp)
ORDER BY (timestamp, level, component)
TTL toDateTime(timestamp) + INTERVAL 5 DAY DELETE
`

// repartitionTable migrates a table to use PARTITION BY crawl_session_id.
// It checks the current partition key first and skips if already correct.
func repartitionTable(ctx context.Context, conn driver.Conn, table, createV2DDL string) error {
	// Check current partition expression
	var partitionKey string
	err := conn.QueryRow(ctx,
		`SELECT partition_key FROM system.tables WHERE database = 'crawlobserver' AND name = ?`, table,
	).Scan(&partitionKey)
	if err != nil {
		// Table might not exist yet — skip
		return nil
	}
	if partitionKey == "crawl_session_id" {
		applog.Infof("storage", "%s: already partitioned by crawl_session_id, skipping", table)
		return nil
	}

	applog.Infof("storage", "%s: repartitioning (current: %q) → crawl_session_id", table, partitionKey)

	// Create v2 table
	if err := conn.Exec(ctx, createV2DDL); err != nil {
		return fmt.Errorf("creating %s_v2: %w", table, err)
	}

	// Copy data
	copySQL := fmt.Sprintf("INSERT INTO crawlobserver.%s_v2 SELECT * FROM crawlobserver.%s", table, table)
	if err := conn.Exec(ctx, copySQL); err != nil {
		// Clean up v2 on failure
		conn.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS crawlobserver.%s_v2", table))
		return fmt.Errorf("copying data to %s_v2: %w", table, err)
	}

	// Atomic swap
	renameSQL := fmt.Sprintf(
		"RENAME TABLE crawlobserver.%s TO crawlobserver.%s_old, crawlobserver.%s_v2 TO crawlobserver.%s",
		table, table, table, table,
	)
	if err := conn.Exec(ctx, renameSQL); err != nil {
		conn.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS crawlobserver.%s_v2", table))
		return fmt.Errorf("swapping %s: %w", table, err)
	}

	// Drop old table
	if err := conn.Exec(ctx, fmt.Sprintf("DROP TABLE IF EXISTS crawlobserver.%s_old", table)); err != nil {
		applog.Warnf("storage", "failed to drop %s_old: %v", table, err)
	}

	applog.Infof("storage", "%s: repartitioned successfully", table)
	return nil
}

// migrateRepartitionBySession repartitions all data tables by crawl_session_id.
func migrateRepartitionBySession(ctx context.Context, conn driver.Conn) error {
	applog.Info("storage", "Running repartition migration...")

	tables := []struct {
		name      string
		createDDL string
	}{
		{"pages", CreatePagesV2},
		{"links", CreateLinksV2},
		{"robots_txt", CreateRobotsTxtV2},
		{"sitemaps", CreateSitemapsV2},
		{"sitemap_urls", CreateSitemapURLsV2},
	}

	for _, t := range tables {
		if err := repartitionTable(ctx, conn, t.name, t.createDDL); err != nil {
			return fmt.Errorf("repartitioning %s: %w", t.name, err)
		}
	}

	applog.Info("storage", "Repartition migration complete.")
	return nil
}

const AlterPagesV5 = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS js_rendered Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_render_duration_ms UInt64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS js_render_error String DEFAULT '',
    ADD COLUMN IF NOT EXISTS rendered_title String DEFAULT '',
    ADD COLUMN IF NOT EXISTS rendered_meta_description String DEFAULT '',
    ADD COLUMN IF NOT EXISTS rendered_h1 Array(String) DEFAULT [],
    ADD COLUMN IF NOT EXISTS rendered_word_count UInt32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS rendered_links_count UInt32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS rendered_images_count UInt16 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS rendered_canonical String DEFAULT '',
    ADD COLUMN IF NOT EXISTS rendered_meta_robots String DEFAULT '',
    ADD COLUMN IF NOT EXISTS rendered_schema_types Array(String) DEFAULT [],
    ADD COLUMN IF NOT EXISTS rendered_body_html String DEFAULT '' CODEC(ZSTD(3)),
    ADD COLUMN IF NOT EXISTS js_changed_title Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_changed_description Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_changed_h1 Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_changed_canonical Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_changed_content Bool DEFAULT false,
    ADD COLUMN IF NOT EXISTS js_added_links Int32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS js_added_images Int32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS js_added_schema Bool DEFAULT false
`

const AlterPagesV6 = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS content_hash UInt64 DEFAULT 0 AFTER pagerank
`

const CreateProviderTopPages = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_top_pages (
    project_id String,
    provider String,
    domain String,
    url String,
    title String,
    trust_flow UInt8,
    citation_flow UInt8,
    ext_backlinks Int64,
    ref_domains Int64,
    topical_trust_flow Array(Tuple(String, UInt8)),
    language LowCardinality(String),
    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, domain, url)
`

const CreateProviderAPICalls = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_api_calls (
    project_id String,
    provider String,
    endpoint String,
    method LowCardinality(String),
    status_code UInt16,
    duration_ms UInt32,
    rows_returned UInt32,
    response_body String CODEC(ZSTD(3)),
    error String,
    called_at DateTime64(3)
) ENGINE = MergeTree()
PARTITION BY toYYYYMM(called_at)
ORDER BY (project_id, provider, called_at)
`

const CreateExtractions = `
CREATE TABLE IF NOT EXISTS crawlobserver.extractions (
    crawl_session_id UUID,
    url String,
    extractor_name LowCardinality(String),
    value String,
    crawled_at DateTime64(3)
) ENGINE = MergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url, extractor_name)
`

const CreateProviderData = `
CREATE TABLE IF NOT EXISTS crawlobserver.provider_data (
    project_id String,
    provider LowCardinality(String),
    data_type LowCardinality(String),
    domain String,
    item_url String DEFAULT '',

    trust_flow UInt8 DEFAULT 0,
    citation_flow UInt8 DEFAULT 0,
    domain_rank Float64 DEFAULT 0,
    ext_backlinks Int64 DEFAULT 0,
    ref_domains Int64 DEFAULT 0,

    str_data Map(String, String),
    num_data Map(String, Float64),

    fetched_at DateTime64(3)
) ENGINE = ReplacingMergeTree(fetched_at)
PARTITION BY project_id
ORDER BY (project_id, provider, data_type, domain, item_url)
`

const CreateNearDuplicatePairs = `
CREATE TABLE IF NOT EXISTS crawlobserver.near_duplicate_pairs (
    crawl_session_id UUID,
    url_a String,
    url_b String,
    title_a String,
    title_b String,
    canonical_a String,
    canonical_b String,
    word_count_a UInt32,
    word_count_b UInt32,
    hamming_distance UInt8,
    similarity Float64
) ENGINE = ReplacingMergeTree()
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url_a, url_b)
`

const CreateRetryAttempts = `
CREATE TABLE IF NOT EXISTS crawlobserver.retry_attempts (
    crawl_session_id String,
    attempted_at DateTime,
    status_code UInt16,
    url String
) ENGINE = MergeTree
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, attempted_at)
`

const AlterExternalLinkChecksNS = `
ALTER TABLE crawlobserver.external_link_checks
    ADD COLUMN IF NOT EXISTS ns_exists Bool DEFAULT true,
    ADD COLUMN IF NOT EXISTS ns_error String DEFAULT ''
`

const CreateInterlinkingOpportunities = `
CREATE TABLE IF NOT EXISTS crawlobserver.interlinking_opportunities (
    crawl_session_id UUID,
    source_url String,
    target_url String,
    similarity Float64,
    method LowCardinality(String),
    source_title String,
    target_title String,
    source_pagerank Float64,
    target_pagerank Float64,
    source_word_count UInt32,
    target_word_count UInt32,
    computed_at DateTime64(3)
) ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, similarity, source_url, target_url)
`

const CreateInterlinkingSimulations = `
CREATE TABLE IF NOT EXISTS crawlobserver.interlinking_simulations (
    id UUID,
    crawl_session_id UUID,
    virtual_links_count UInt32,
    pages_improved UInt32,
    pages_declined UInt32,
    avg_diff Float64,
    max_diff Float64,
    computed_at DateTime64(3)
) ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, id)
`

const CreateInterlinkingSimulationResults = `
CREATE TABLE IF NOT EXISTS crawlobserver.interlinking_simulation_results (
    simulation_id UUID,
    crawl_session_id UUID,
    url String,
    pagerank_before Float64,
    pagerank_after Float64,
    pagerank_diff Float64,
    computed_at DateTime64(3)
) ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, simulation_id, pagerank_diff, url)
`

const CreatePageEmbeddings = `
CREATE TABLE IF NOT EXISTS crawlobserver.page_embeddings (
    crawl_session_id UUID,
    url String,
    embedding Array(Float32),
    model LowCardinality(String),
    computed_at DateTime64(3)
) ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)
`

// Migrations is the ordered list of migrations.
var Migrations = []Migration{
	{Name: "create database", DDL: CreateDatabase},
	{Name: "create crawl_sessions", DDL: CreateCrawlSessions},
	{Name: "create pages", DDL: CreatePages},
	{Name: "create links", DDL: CreateLinks},
	{Name: "alter links v2 link location", DDL: AlterLinksV2},
	{Name: "alter pages v2", DDL: AlterPagesV2},
	{Name: "alter pages v3", DDL: AlterPagesV3},
	{Name: "alter pages v4", DDL: AlterPagesV4},
	{Name: "create robots_txt", DDL: CreateRobotsTxt},
	{Name: "alter sessions v2", DDL: AlterSessionsV2},
	{Name: "create sitemaps", DDL: CreateSitemaps},
	{Name: "create sitemap_urls", DDL: CreateSitemapURLs},
	{Name: "alter pages v9 page dates", DDL: AlterPagesV9PageDates},
	{Name: "alter pages sitemap provenance", DDL: AlterPagesSitemapProvenance},
	{Name: "repartition by session_id", Fn: migrateRepartitionBySession},
	{Name: "create gsc_analytics", DDL: CreateGSCAnalytics},
	{Name: "create gsc_inspection", DDL: CreateGSCInspection},
	{Name: "create external_link_checks", DDL: CreateExternalLinkChecks},
	{Name: "create application_logs", DDL: CreateApplicationLogs},
	{Name: "create provider_domain_metrics", DDL: CreateProviderDomainMetrics},
	{Name: "create provider_backlinks", DDL: CreateProviderBacklinks},
	{Name: "create provider_refdomains", DDL: CreateProviderRefDomains},
	{Name: "create provider_rankings", DDL: CreateProviderRankings},
	{Name: "create provider_visibility", DDL: CreateProviderVisibility},
	{Name: "create page_resource_checks", DDL: CreatePageResourceChecks},
	{Name: "create page_resource_refs", DDL: CreatePageResourceRefs},
	{Name: "alter pages v5 js rendering", DDL: AlterPagesV5},
	{Name: "alter pages v6 content hash", DDL: AlterPagesV6},
	{Name: "create provider_top_pages", DDL: CreateProviderTopPages},
	{Name: "create provider_api_calls", DDL: CreateProviderAPICalls},
	{Name: "create extractions", DDL: CreateExtractions},
	{Name: "create provider_data", DDL: CreateProviderData},
	{Name: "alter provider_backlinks add ttf_topic", DDL: `ALTER TABLE crawlobserver.provider_backlinks ADD COLUMN IF NOT EXISTS source_ttf_topic String DEFAULT ''`},
	{Name: "create retry_attempts", DDL: CreateRetryAttempts},
	{Name: "create near_duplicate_pairs", DDL: CreateNearDuplicatePairs},
	{Name: "alter external_link_checks add ns columns", DDL: AlterExternalLinkChecksNS},
	{Name: "create interlinking_opportunities", DDL: CreateInterlinkingOpportunities},
	{Name: "create interlinking_simulations", DDL: CreateInterlinkingSimulations},
	{Name: "create interlinking_simulation_results", DDL: CreateInterlinkingSimulationResults},
	{Name: "create page_embeddings", DDL: CreatePageEmbeddings},
	{Name: "alter interlinking_opportunities v2", DDL: AlterInterlinkingOpportunitiesV2},
	{Name: "alter sessions v3 add label", DDL: AlterSessionsV3},
	{Name: "create structured_data_items", DDL: CreateStructuredDataItems},
	{Name: "alter pages v7 structured data", DDL: AlterPagesV7StructuredData},
	{Name: "alter pages technical structured data report", DDL: AlterPagesTechnicalStructuredDataReport},
	{Name: "alter pages v8 cwv", DDL: AlterPagesV8CWV},
	{Name: "create hreflang_issues", DDL: CreateHreflangIssues},
	{Name: "create crawl_quality_results", DDL: CreateCrawlQualityResults},
	{Name: "create crawl_quality_findings", DDL: CreateCrawlQualityFindings},
	{Name: "alter links v2 link location post-repartition", DDL: AlterLinksV2},
	{Name: "alter links v3 position", DDL: AlterLinksV3Position},
	{Name: "create project_current_snapshots", DDL: CreateProjectCurrentSnapshots},
	{Name: "create project_current_snapshot_deltas", DDL: CreateProjectCurrentSnapshotDeltas},
	{Name: "create current snapshot server error evidence", DDL: CreateCurrentSnapshotServerErrors},
	{Name: "create current snapshot server error observations", DDL: CreateCurrentSnapshotServerErrorObservations},
	{Name: "create current snapshot delta preparations", DDL: CreateCurrentSnapshotDeltaPreparations},
	{Name: "alter pages v10 static render diagnostics", DDL: AlterPagesV10StaticRenderDiagnostics},
	{Name: "alter pages v11 pagerank evidence", DDL: AlterPagesV11PageRankEvidence},
	{Name: "create pagerank evidence", DDL: CreatePageRankEvidence},
	{Name: "alter pagerank evidence v2 event sequence", DDL: AlterPageRankEvidenceV2EventSequence},
	{Name: "alter pagerank evidence v3 event order", DDL: AlterPageRankEvidenceV3EventOrder},
	{Name: "create crawl quality evaluations", DDL: CreateCrawlQualityEvaluations},
	{Name: "alter crawl quality evaluation finding count", DDL: AlterCrawlQualityEvaluationsV2},
	{Name: "create crawl quality evaluation findings", DDL: CreateCrawlQualityEvaluationFindings},
	{Name: "create crawl quality current pointers", DDL: CreateCrawlQualityCurrentPointers},
	{Name: "alter crawl quality current pointer sequence", DDL: AlterCrawlQualityCurrentPointersV2},
	{Name: "create crawl quality promotion events", DDL: CreateCrawlQualityPromotionEvents},
	{Name: "alter crawl quality promotion event identity", DDL: AlterCrawlQualityPromotionEventsV2},
	{Name: "alter crawl quality promotion event sequence", DDL: AlterCrawlQualityPromotionEventsV3},
	{Name: "create crawl quality action events", DDL: CreateCrawlQualityActionEvents},
	{Name: "alter crawl quality action event sequence", DDL: AlterCrawlQualityActionEventsV2},
	{Name: "alter project current snapshots quality provenance", DDL: AlterProjectCurrentSnapshotsQualityProvenance},
	{Name: "alter project current snapshots revision", DDL: AlterProjectCurrentSnapshotsRevision},
	{Name: "alter project current snapshots source lineage", DDL: AlterProjectCurrentSnapshotsSourceLineage},
	{Name: "create project current snapshot promotions", DDL: CreateProjectCurrentSnapshotPromotions},
	{Name: "create project current snapshot promotions v2", DDL: CreateProjectCurrentSnapshotPromotionsV2},
	{Name: "migrate project current snapshot promotions to v2", Fn: MigrateProjectCurrentSnapshotPromotionsV2},
	{Name: "create sitemap observations", DDL: CreateSitemapObservations},
	{Name: "add sitemap observation source session", DDL: AlterSitemapObservationSourceSession},
	{Name: "create sitemap URL evidence", DDL: CreateSitemapURLEvidence},
	{Name: "add sitemap URL evidence source session", DDL: AlterSitemapURLEvidenceSourceSession},
	{Name: "create sitemap URL dispositions", DDL: CreateSitemapURLDispositions},
}

const AlterSitemapObservationSourceSession = `
ALTER TABLE crawlobserver.sitemap_observations
    ADD COLUMN IF NOT EXISTS source_session_id String DEFAULT '' AFTER crawl_session_id
`

const AlterSitemapURLEvidenceSourceSession = `
ALTER TABLE crawlobserver.sitemap_url_evidence
    ADD COLUMN IF NOT EXISTS source_session_id String DEFAULT '' AFTER crawl_session_id
`

const AlterSessionsV3 = `
ALTER TABLE crawlobserver.crawl_sessions
    ADD COLUMN IF NOT EXISTS label String DEFAULT ''
`

const AlterInterlinkingOpportunitiesV2 = `
ALTER TABLE crawlobserver.interlinking_opportunities
    ADD COLUMN IF NOT EXISTS opportunity_score Float64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS category LowCardinality(String) DEFAULT 'opportunity'
`

const CreateStructuredDataItems = `
CREATE TABLE IF NOT EXISTS crawlobserver.structured_data_items (
    crawl_session_id UUID,
    url String,
    schema_type LowCardinality(String),
    json_ld String CODEC(ZSTD(3)),
    errors Array(String),
    warnings Array(String),
    is_valid Bool,
    source LowCardinality(String),
    crawled_at DateTime64(3)
) ENGINE = ReplacingMergeTree(crawled_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url, schema_type, source)
`

const AlterPagesV7StructuredData = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS schema_valid_count UInt16 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS schema_error_count UInt16 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS schema_warning_count UInt16 DEFAULT 0
`

const AlterPagesTechnicalStructuredDataReport = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS structured_data_status LowCardinality(String) DEFAULT 'not_checked',
    ADD COLUMN IF NOT EXISTS structured_data_formats Array(String) DEFAULT [],
    ADD COLUMN IF NOT EXISTS structured_data_types Array(String) DEFAULT [],
    ADD COLUMN IF NOT EXISTS structured_data_report String DEFAULT '{}' CODEC(ZSTD(3))
`

const AlterPagesV8CWV = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS cwv_lcp_ms Float64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cwv_cls Float64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cwv_ttfb_ms Float64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS cwv_measured Bool DEFAULT false
`

const AlterPagesV9PageDates = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS page_created_at Nullable(DateTime64(3, 'UTC')) AFTER schema_types,
    ADD COLUMN IF NOT EXISTS page_modified_at Nullable(DateTime64(3, 'UTC')) AFTER page_created_at
`

const AlterPagesSitemapProvenance = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS page_modified_source LowCardinality(String) DEFAULT 'unknown' AFTER page_modified_at,
    ADD COLUMN IF NOT EXISTS page_modified_precision LowCardinality(String) DEFAULT 'unknown' AFTER page_modified_source,
    ADD COLUMN IF NOT EXISTS page_modified_provenance String DEFAULT '' AFTER page_modified_precision,
    ADD COLUMN IF NOT EXISTS sitemap_eligibility_state LowCardinality(String) DEFAULT 'unknown' AFTER page_modified_provenance,
    ADD COLUMN IF NOT EXISTS sitemap_eligibility_reason LowCardinality(String) DEFAULT 'legacy_unknown' AFTER sitemap_eligibility_state,
    ADD COLUMN IF NOT EXISTS sitemap_eligibility_source_session_id String DEFAULT '' AFTER sitemap_eligibility_reason,
    ADD COLUMN IF NOT EXISTS sitemap_eligibility_policy_json String DEFAULT '' AFTER sitemap_eligibility_source_session_id,
    ADD COLUMN IF NOT EXISTS sitemap_eligibility_policy_hash String DEFAULT '' AFTER sitemap_eligibility_policy_json,
    ADD COLUMN IF NOT EXISTS outcome_source_session_id String DEFAULT '' AFTER sitemap_eligibility_policy_hash,
    ADD COLUMN IF NOT EXISTS sitemap_observation_cohort_id String DEFAULT '' AFTER outcome_source_session_id,
    ADD COLUMN IF NOT EXISTS outcome_observed_at DateTime64(3, 'UTC') DEFAULT toDateTime64('1970-01-01 00:00:00', 3, 'UTC') AFTER sitemap_observation_cohort_id,
    ADD COLUMN IF NOT EXISTS outcome_status_code UInt16 DEFAULT 0 AFTER outcome_observed_at,
    ADD COLUMN IF NOT EXISTS outcome_final_status_code UInt16 DEFAULT 0 AFTER outcome_status_code,
    ADD COLUMN IF NOT EXISTS requested_url String DEFAULT '' AFTER outcome_final_status_code
`

const AlterPagesV10StaticRenderDiagnostics = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS static_title String DEFAULT '',
    ADD COLUMN IF NOT EXISTS static_meta_description String DEFAULT '',
    ADD COLUMN IF NOT EXISTS static_h1 Array(String) DEFAULT [],
    ADD COLUMN IF NOT EXISTS static_word_count UInt32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS static_canonical String DEFAULT '',
    ADD COLUMN IF NOT EXISTS static_meta_robots String DEFAULT '',
    ADD COLUMN IF NOT EXISTS static_links_count UInt32 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS static_images_count UInt16 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS static_content_hash UInt64 DEFAULT 0,
    ADD COLUMN IF NOT EXISTS static_body_html String DEFAULT '' CODEC(ZSTD(3))
`

const AlterPagesV11PageRankEvidence = `
ALTER TABLE crawlobserver.pages
    ADD COLUMN IF NOT EXISTS pagerank_revision UUID DEFAULT toUUID('00000000-0000-0000-0000-000000000000') AFTER pagerank
`

const CreatePageRankEvidence = `
CREATE TABLE IF NOT EXISTS crawlobserver.pagerank_evidence (
    session_id UUID,
    attempt_id UUID,
    event_sequence UInt64 DEFAULT 0,
    predecessor_attempt_id String,
    state LowCardinality(String),
    source LowCardinality(String),
    algorithm_version LowCardinality(String),
    predicate_version LowCardinality(String),
    options_signature String,
    graph_fingerprint String,
    rank_fingerprint String,
    graph_page_count UInt64,
    eligible_page_count UInt64,
    positive_page_count UInt64,
    zero_page_count UInt64,
    query_identity String,
    occurred_at DateTime64(3, 'UTC'),
    failure String
) ENGINE = ReplacingMergeTree(occurred_at)
PARTITION BY session_id
ORDER BY (session_id, attempt_id, state, event_sequence)
`

const AlterPageRankEvidenceV2EventSequence = `
ALTER TABLE crawlobserver.pagerank_evidence
    ADD COLUMN IF NOT EXISTS event_sequence UInt64 DEFAULT 0 AFTER attempt_id
`

const AlterPageRankEvidenceV3EventOrder = `
ALTER TABLE crawlobserver.pagerank_evidence
    MODIFY ORDER BY (session_id, attempt_id, state, event_sequence)
`

const CreateHreflangIssues = `
CREATE TABLE IF NOT EXISTS crawlobserver.hreflang_issues (
    crawl_session_id UUID,
    issue_type LowCardinality(String),
    source_url String,
    source_lang String,
    target_url String,
    target_lang String,
    detail String,
    computed_at DateTime64(3)
) ENGINE = ReplacingMergeTree(computed_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, issue_type, source_url, target_url)
`

const CreateCrawlQualityResults = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_results (
    session_id UUID,
    project_id String,
    baseline_session_id String,
    status LowCardinality(String),
    score UInt8,
    trusted Bool,
    is_full_crawl Bool,
    summary String,
    metrics String CODEC(ZSTD(3)),
    evaluated_at DateTime64(3)
) ENGINE = ReplacingMergeTree(evaluated_at)
ORDER BY (session_id)
`

const CreateCrawlQualityFindings = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_findings (
    session_id UUID,
    project_id String,
    severity LowCardinality(String),
    finding_type LowCardinality(String),
    message String,
    metric LowCardinality(String),
    current_value Float64,
    baseline_value Float64,
    threshold_value Float64,
    blocking Bool,
    created_at DateTime64(3)
) ENGINE = MergeTree()
PARTITION BY session_id
ORDER BY (session_id, severity, finding_type, created_at)
`

// CreateCrawlQualityEvaluations is append-only. The legacy
// crawl_quality_results table is intentionally retained for backward reads and
// migration; new quality decisions are never written there destructively.
const CreateCrawlQualityEvaluations = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_evaluations (
    session_id UUID,
    evaluation_revision UUID,
    project_id String,
    baseline_session_id String,
    baseline_evaluation_revision String,
    source LowCardinality(String),
    evaluator_revision String,
    rules_revision String,
    pagerank_evidence_revision String,
    pagerank_evidence_source LowCardinality(String),
    pagerank_evidence_status LowCardinality(String),
    pagerank_predicate_version String,
    pagerank_eligible UInt64,
    pagerank_positive UInt64,
    pagerank_zero UInt64,
    stale Bool,
    stale_reasons Array(String),
    finding_count UInt32,
    promotion_status LowCardinality(String),
    status LowCardinality(String),
    score UInt8,
    trusted Bool,
    is_full_crawl Bool,
    summary String,
    metrics String CODEC(ZSTD(3)),
    evaluated_at DateTime64(3, 'UTC')
) ENGINE = MergeTree()
PARTITION BY session_id
ORDER BY (session_id, evaluation_revision)
`

const AlterCrawlQualityEvaluationsV2 = `
ALTER TABLE crawlobserver.crawl_quality_evaluations
    ADD COLUMN IF NOT EXISTS finding_count UInt32 DEFAULT 0
`

// Findings are keyed by a stable index as well as evaluation revision so an
// evaluation and its explanation remain coherent forever.
const CreateCrawlQualityEvaluationFindings = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_evaluation_findings (
    session_id UUID,
    evaluation_revision UUID,
    finding_index UInt32,
    project_id String,
    severity LowCardinality(String),
    finding_type LowCardinality(String),
    message String,
    metric LowCardinality(String),
    current_value Float64,
    baseline_value Float64,
    threshold_value Float64,
    blocking Bool,
    created_at DateTime64(3, 'UTC')
) ENGINE = MergeTree()
PARTITION BY session_id
ORDER BY (session_id, evaluation_revision, finding_index)
`

// The pointer is a separate read model. Its ReplacingMergeTree version is
// published only after the immutable evaluation and findings have read back.
const CreateCrawlQualityCurrentPointers = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_current_pointers (
    session_id UUID,
    evaluation_revision UUID,
    pointer_sequence UInt64 DEFAULT 0,
    published_at DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(published_at)
ORDER BY (session_id)
`

const AlterCrawlQualityCurrentPointersV2 = `
ALTER TABLE crawlobserver.crawl_quality_current_pointers
    ADD COLUMN IF NOT EXISTS pointer_sequence UInt64 DEFAULT 0 AFTER evaluation_revision
`

const CreateCrawlQualityPromotionEvents = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_promotion_events (
    project_id String,
    session_id UUID,
    promotion_id UUID,
    event_sequence UInt64 DEFAULT 0,
    evaluation_revision UUID,
    pagerank_evidence_revision String,
    baseline_session_id String,
    baseline_evaluation_revision String,
    evaluator_revision String,
    rules_revision String,
    status LowCardinality(String),
    reason String,
    detail String,
    occurred_at DateTime64(3, 'UTC')
) ENGINE = MergeTree()
PARTITION BY session_id
ORDER BY (session_id, evaluation_revision, occurred_at, promotion_id)
`

const AlterCrawlQualityPromotionEventsV2 = `
ALTER TABLE crawlobserver.crawl_quality_promotion_events
    ADD COLUMN IF NOT EXISTS promotion_id UUID DEFAULT toUUID('00000000-0000-0000-0000-000000000000')
`

const AlterCrawlQualityPromotionEventsV3 = `
ALTER TABLE crawlobserver.crawl_quality_promotion_events
    ADD COLUMN IF NOT EXISTS event_sequence UInt64 DEFAULT 0 AFTER promotion_id
`

const CreateCrawlQualityActionEvents = `
CREATE TABLE IF NOT EXISTS crawlobserver.crawl_quality_action_events (
    session_id UUID,
    action_id UUID,
    event_sequence UInt64 DEFAULT 0,
    action LowCardinality(String),
    source LowCardinality(String),
    actor String,
    reason String,
    expected_evaluation_revision String,
    previous_evaluation_revision String,
    result_evaluation_revision String,
    expected_pagerank_evidence_revision String,
    pagerank_evidence_revision String,
    status LowCardinality(String),
    occurred_at DateTime64(3, 'UTC')
) ENGINE = MergeTree()
PARTITION BY session_id
ORDER BY (session_id, occurred_at, action_id)
`

const AlterCrawlQualityActionEventsV2 = `
ALTER TABLE crawlobserver.crawl_quality_action_events
    ADD COLUMN IF NOT EXISTS event_sequence UInt64 DEFAULT 0 AFTER action_id
`

const AlterProjectCurrentSnapshotsQualityProvenance = `
ALTER TABLE crawlobserver.project_current_snapshots
    ADD COLUMN IF NOT EXISTS quality_baseline_session_id String DEFAULT '',
    ADD COLUMN IF NOT EXISTS quality_evaluation_revision String DEFAULT '',
    ADD COLUMN IF NOT EXISTS baseline_quality_evaluation_revision String DEFAULT '',
    ADD COLUMN IF NOT EXISTS pagerank_evidence_revision String DEFAULT '',
    ADD COLUMN IF NOT EXISTS quality_evaluator_revision String DEFAULT '',
    ADD COLUMN IF NOT EXISTS quality_rules_revision String DEFAULT '',
    ADD COLUMN IF NOT EXISTS quality_promotion_status LowCardinality(String) DEFAULT ''
`

const AlterProjectCurrentSnapshotsRevision = `
ALTER TABLE crawlobserver.project_current_snapshots
    ADD COLUMN IF NOT EXISTS snapshot_revision UInt64 DEFAULT 0 AFTER project_id
`

// Legacy pointers do not retain one row per raw source and therefore cannot
// provide a durable cross-process monotonic promotion order. Keep their
// lineage for explicit migration, while new code uses the promotion journal.
const AlterProjectCurrentSnapshotsSourceLineage = `
ALTER TABLE crawlobserver.project_current_snapshots
    ADD COLUMN IF NOT EXISTS source_session_id String DEFAULT '',
    ADD COLUMN IF NOT EXISTS source_started_at DateTime64(3) DEFAULT toDateTime64(0, 3),
    ADD COLUMN IF NOT EXISTS content_watermark_session_id String DEFAULT '',
    ADD COLUMN IF NOT EXISTS content_watermark_started_at DateTime64(3) DEFAULT toDateTime64(0, 3)
`

const CreateProjectCurrentSnapshots = `
CREATE TABLE IF NOT EXISTS crawlobserver.project_current_snapshots (
    project_id String,
    snapshot_revision UInt64 DEFAULT 0,
    source_session_id String DEFAULT '',
    source_started_at DateTime64(3) DEFAULT toDateTime64(0, 3),
    content_watermark_session_id String DEFAULT '',
    content_watermark_started_at DateTime64(3) DEFAULT toDateTime64(0, 3),
    current_session_id UUID,
    baseline_session_id String,
    quality_baseline_session_id String DEFAULT '',
    baseline_created_at DateTime64(3),
    last_delta_session_id String,
    delta_count UInt32,
    updated_at DateTime64(3)
) ENGINE = ReplacingMergeTree(updated_at)
ORDER BY (project_id)
`

// One durable row per content watermark prevents a historical promotion from
// replacing a newer source during ReplacingMergeTree compaction. Canonical
// reads choose the greatest watermark tuple, rather
// than the most recently written row.
const CreateProjectCurrentSnapshotPromotions = `
CREATE TABLE IF NOT EXISTS crawlobserver.project_current_snapshot_promotions (
    project_id String,
    source_session_id UUID,
    source_started_at DateTime64(3),
	content_watermark_session_id UUID,
	content_watermark_started_at DateTime64(3),
    snapshot_revision UInt64 DEFAULT 0,
    current_session_id UUID,
    baseline_session_id String,
    quality_baseline_session_id String DEFAULT '',
    quality_evaluation_revision String DEFAULT '',
    baseline_quality_evaluation_revision String DEFAULT '',
    pagerank_evidence_revision String DEFAULT '',
    quality_evaluator_revision String DEFAULT '',
    quality_rules_revision String DEFAULT '',
    quality_promotion_status LowCardinality(String) DEFAULT '',
    baseline_created_at DateTime64(3),
    last_delta_session_id String,
    delta_count UInt32,
    updated_at DateTime64(3)
) ENGINE = ReplacingMergeTree(updated_at)
ORDER BY (project_id, content_watermark_session_id)
`

// v2 is the canonical immutable journal. The predecessor table remains in
// place as a migration source because its key can have compacted history.
const CreateProjectCurrentSnapshotPromotionsV2 = `
CREATE TABLE IF NOT EXISTS crawlobserver.project_current_snapshot_promotions_v2 (
    project_id String,
    source_session_id UUID,
    source_started_at DateTime64(3),
    content_watermark_session_id UUID,
    content_watermark_started_at DateTime64(3),
    snapshot_revision UInt64 DEFAULT 0,
    current_session_id UUID,
    baseline_session_id String,
    quality_baseline_session_id String DEFAULT '',
    quality_evaluation_revision String DEFAULT '',
    baseline_quality_evaluation_revision String DEFAULT '',
    pagerank_evidence_revision String DEFAULT '',
    quality_evaluator_revision String DEFAULT '',
    quality_rules_revision String DEFAULT '',
    quality_promotion_status LowCardinality(String) DEFAULT '',
    baseline_created_at DateTime64(3),
    last_delta_session_id String,
    delta_count UInt32,
    updated_at DateTime64(3)
) ENGINE = ReplacingMergeTree(updated_at)
ORDER BY (project_id, content_watermark_session_id, snapshot_revision)
`

func MigrateProjectCurrentSnapshotPromotionsV2(ctx context.Context, conn driver.Conn) error {
	if err := conn.Exec(ctx, `
		INSERT INTO crawlobserver.project_current_snapshot_promotions_v2
		SELECT project_id, source_session_id, source_started_at, content_watermark_session_id, content_watermark_started_at,
			snapshot_revision, current_session_id, baseline_session_id, quality_baseline_session_id,
			quality_evaluation_revision, baseline_quality_evaluation_revision, pagerank_evidence_revision,
			quality_evaluator_revision, quality_rules_revision, quality_promotion_status, baseline_created_at,
			last_delta_session_id, delta_count, updated_at
		FROM crawlobserver.project_current_snapshot_promotions
		WHERE (project_id, content_watermark_session_id, snapshot_revision) NOT IN (
			SELECT project_id, content_watermark_session_id, snapshot_revision
			FROM crawlobserver.project_current_snapshot_promotions_v2
		)`); err != nil {
		return fmt.Errorf("copying current snapshot promotions to v2: %w", err)
	}
	return nil
}

const CreateProjectCurrentSnapshotDeltas = `
CREATE TABLE IF NOT EXISTS crawlobserver.project_current_snapshot_deltas (
    project_id String,
    delta_session_id UUID,
    current_session_id UUID,
    applied_at DateTime64(3)
) ENGINE = ReplacingMergeTree(applied_at)
ORDER BY (project_id, delta_session_id)
`
