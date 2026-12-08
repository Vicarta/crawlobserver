package storage

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
)

// Export JSONL record types.
const (
	RecordMeta               = "meta"
	RecordPage               = "page"
	RecordLink               = "link"
	RecordRobots             = "robots"
	RecordSitemap            = "sitemap"
	RecordSitemapURL         = "sitemap_url"
	RecordSitemapObservation = "sitemap_observation"
	RecordSitemapEvidence    = "sitemap_evidence"
	RecordSitemapDisposition = "sitemap_disposition"
)

// ExportFormatVersion is the current export format version.
const ExportFormatVersion = 2

// exportRecord is a typed JSONL line.
type exportRecord struct {
	Type    string          `json:"t"`
	Version int             `json:"v,omitempty"`
	Session *exportSession  `json:"session,omitempty"`
	Data    json.RawMessage `json:"d,omitempty"`
}

type exportSession struct {
	ID           string    `json:"id"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
	Status       string    `json:"status"`
	SeedURLs     []string  `json:"seed_urls"`
	Config       string    `json:"config"`
	PagesCrawled uint64    `json:"pages_crawled"`
	UserAgent    string    `json:"user_agent"`
	ProjectID    *string   `json:"project_id,omitempty"`
}

type exportPage struct {
	URL                               string            `json:"url"`
	FinalURL                          string            `json:"final_url"`
	StatusCode                        uint16            `json:"status_code"`
	ContentType                       string            `json:"content_type"`
	Title                             string            `json:"title"`
	TitleLength                       uint16            `json:"title_length"`
	Canonical                         string            `json:"canonical"`
	CanonicalIsSelf                   bool              `json:"canonical_is_self"`
	IsIndexable                       bool              `json:"is_indexable"`
	IndexReason                       string            `json:"index_reason"`
	MetaRobots                        string            `json:"meta_robots"`
	MetaDescription                   string            `json:"meta_description"`
	MetaDescLength                    uint16            `json:"meta_desc_length"`
	MetaKeywords                      string            `json:"meta_keywords"`
	H1                                []string          `json:"h1"`
	H2                                []string          `json:"h2"`
	H3                                []string          `json:"h3"`
	H4                                []string          `json:"h4"`
	H5                                []string          `json:"h5"`
	H6                                []string          `json:"h6"`
	WordCount                         uint32            `json:"word_count"`
	InternalLinksOut                  uint32            `json:"internal_links_out"`
	ExternalLinksOut                  uint32            `json:"external_links_out"`
	ImagesCount                       uint16            `json:"images_count"`
	ImagesNoAlt                       uint16            `json:"images_no_alt"`
	Hreflang                          []HreflangRow     `json:"hreflang,omitempty"`
	Lang                              string            `json:"lang"`
	OGTitle                           string            `json:"og_title"`
	OGDescription                     string            `json:"og_description"`
	OGImage                           string            `json:"og_image"`
	SchemaTypes                       []string          `json:"schema_types,omitempty"`
	PageCreatedAt                     *time.Time        `json:"page_created_at,omitempty"`
	PageModifiedAt                    *time.Time        `json:"page_modified_at,omitempty"`
	PageModifiedSource                string            `json:"page_modified_source,omitempty"`
	PageModifiedPrecision             string            `json:"page_modified_precision,omitempty"`
	PageModifiedProvenance            string            `json:"page_modified_provenance,omitempty"`
	SitemapEligibilityState           string            `json:"sitemap_eligibility_state,omitempty"`
	SitemapEligibilityReason          string            `json:"sitemap_eligibility_reason,omitempty"`
	SitemapEligibilitySourceSessionID string            `json:"sitemap_eligibility_source_session_id,omitempty"`
	SitemapEligibilityPolicyJSON      string            `json:"sitemap_eligibility_policy_json,omitempty"`
	SitemapEligibilityPolicyHash      string            `json:"sitemap_eligibility_policy_hash,omitempty"`
	OutcomeSourceSessionID            string            `json:"outcome_source_session_id,omitempty"`
	SitemapObservationCohortID        string            `json:"sitemap_observation_cohort_id,omitempty"`
	OutcomeObservedAt                 *time.Time        `json:"outcome_observed_at,omitempty"`
	OutcomeStatusCode                 uint16            `json:"outcome_status_code,omitempty"`
	OutcomeFinalStatusCode            uint16            `json:"outcome_final_status_code,omitempty"`
	RequestedURL                      string            `json:"requested_url,omitempty"`
	Headers                           map[string]string `json:"headers,omitempty"`
	RedirectChain                     []RedirectHopRow  `json:"redirect_chain,omitempty"`
	BodySize                          uint64            `json:"body_size"`
	FetchDurationMs                   uint64            `json:"fetch_duration_ms"`
	ContentEncoding                   string            `json:"content_encoding"`
	XRobotsTag                        string            `json:"x_robots_tag"`
	Error                             string            `json:"error"`
	Depth                             uint16            `json:"depth"`
	FoundOn                           string            `json:"found_on"`
	PageRank                          float64           `json:"pagerank"`
	BodyHTML                          string            `json:"body_html,omitempty"`
	BodyTruncated                     bool              `json:"body_truncated"`
	CrawledAt                         time.Time         `json:"crawled_at"`
}

type exportLink struct {
	SourceURL      string    `json:"source_url"`
	TargetURL      string    `json:"target_url"`
	AnchorText     string    `json:"anchor_text"`
	Rel            string    `json:"rel"`
	IsInternal     bool      `json:"is_internal"`
	Tag            string    `json:"tag"`
	LinkLocation   string    `json:"link_location,omitempty"`
	Landmark       string    `json:"landmark"`
	XPath          string    `json:"xpath"`
	Depth          uint16    `json:"depth"`
	DocumentIndex  uint32    `json:"document_index"`
	BlockSignature uint64    `json:"block_signature,string"`
	CrawledAt      time.Time `json:"crawled_at"`
}

type exportRobots struct {
	Host       string    `json:"host"`
	StatusCode uint16    `json:"status_code"`
	Content    string    `json:"content"`
	FetchedAt  time.Time `json:"fetched_at"`
}

type exportSitemap struct {
	URL        string    `json:"url"`
	Type       string    `json:"type"`
	URLCount   uint32    `json:"url_count"`
	ParentURL  string    `json:"parent_url"`
	StatusCode uint16    `json:"status_code"`
	FetchedAt  time.Time `json:"fetched_at"`
}

type exportSitemapURL struct {
	SitemapURL string `json:"sitemap_url"`
	Loc        string `json:"loc"`
	LastMod    string `json:"lastmod"`
	ChangeFreq string `json:"changefreq"`
	Priority   string `json:"priority"`
}

type exportSitemapObservation struct {
	SourceSessionID    string                  `json:"source_session_id,omitempty"`
	Trust              SitemapObservationTrust `json:"trust"`
	ReasonCode         string                  `json:"reason_code"`
	ReasonDetail       string                  `json:"reason_detail,omitempty"`
	ValidEmpty         bool                    `json:"valid_empty"`
	RootSitemapURLs    []string                `json:"root_sitemap_urls,omitempty"`
	AttemptedDocuments uint32                  `json:"attempted_documents"`
	SucceededDocuments uint32                  `json:"succeeded_documents"`
	FailedDocuments    uint32                  `json:"failed_documents"`
	ObservedEntries    uint64                  `json:"observed_entries"`
	ObservedIdentities uint64                  `json:"observed_identities"`
	StartedAt          *time.Time              `json:"started_at,omitempty"`
	FetchedAt          time.Time               `json:"fetched_at"`
	FinishedAt         *time.Time              `json:"finished_at,omitempty"`
	PersistenceStatus  string                  `json:"persistence_status,omitempty"`
	SchemaVersion      uint16                  `json:"schema_version"`
}

type exportSitemapEvidence struct {
	SourceSessionID       string                       `json:"source_session_id,omitempty"`
	IdentityKey           string                       `json:"identity_key"`
	IdentityKind          SitemapIdentityKind          `json:"identity_kind"`
	SourceSitemapURL      string                       `json:"source_sitemap_url"`
	EntryIndex            uint32                       `json:"entry_index"`
	HasLocElement         bool                         `json:"has_loc_element"`
	LexicalLoc            string                       `json:"lexical_loc"`
	DecodedLoc            string                       `json:"decoded_loc"`
	ComparisonLoc         string                       `json:"comparison_loc"`
	NormalizedURL         string                       `json:"normalized_url"`
	NormalizationError    string                       `json:"normalization_error,omitempty"`
	MatchProvenance       SitemapMatchProvenance       `json:"match_provenance"`
	HasLastModElement     bool                         `json:"has_lastmod_element"`
	LexicalLastMod        string                       `json:"lexical_lastmod"`
	DecodedLastMod        string                       `json:"decoded_lastmod"`
	ComparisonLastMod     string                       `json:"comparison_lastmod"`
	LastModClassification SitemapLastModClassification `json:"lastmod_classification"`
	ChangeFreq            string                       `json:"changefreq"`
	Priority              string                       `json:"priority"`
	RecordedAt            time.Time                    `json:"recorded_at"`
	SchemaVersion         uint16                       `json:"schema_version"`
}

type exportSitemapDisposition struct {
	IdentityKey     string                  `json:"identity_key"`
	Revision        uint32                  `json:"revision"`
	State           SitemapDispositionState `json:"state"`
	ReasonCode      string                  `json:"reason_code"`
	SourceSessionID string                  `json:"source_session_id,omitempty"`
	ObservedAt      time.Time               `json:"observed_at"`
	SchemaVersion   uint16                  `json:"schema_version"`
}

const exportPageBatch = 5000
const exportLinkBatch = 10000

// ExportSession streams a session's data as gzipped JSONL to w.
func (s *Store) ExportSession(ctx context.Context, sessionID string, w io.Writer, includeHTML bool) error {
	sess, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("getting session: %w", err)
	}

	gz := gzip.NewWriter(w)
	defer gz.Close()
	enc := json.NewEncoder(gz)

	// Meta line
	if err := enc.Encode(exportRecord{
		Type:    RecordMeta,
		Version: ExportFormatVersion,
		Session: &exportSession{
			ID:           sess.ID,
			StartedAt:    sess.StartedAt,
			FinishedAt:   sess.FinishedAt,
			Status:       sess.Status,
			SeedURLs:     sess.SeedURLs,
			Config:       config.RedactSensitiveConfigJSON(sess.Config),
			PagesCrawled: sess.PagesCrawled,
			UserAgent:    sess.UserAgent,
			ProjectID:    sess.ProjectID,
		},
	}); err != nil {
		return fmt.Errorf("writing meta: %w", err)
	}

	// Pages (batched direct query with optional body_html)
	if err := s.exportPages(ctx, enc, sessionID, includeHTML); err != nil {
		return fmt.Errorf("exporting pages: %w", err)
	}

	// Links (batched direct query)
	if err := s.exportLinks(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting links: %w", err)
	}

	// Robots
	if err := s.exportRobots(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting robots: %w", err)
	}

	// Sitemaps
	if err := s.exportSitemaps(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting sitemaps: %w", err)
	}

	// Sitemap URLs
	if err := s.exportSitemapURLs(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting sitemap urls: %w", err)
	}
	if err := s.exportSitemapObservations(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting sitemap observations: %w", err)
	}
	if err := s.exportSitemapEvidence(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting sitemap evidence: %w", err)
	}
	if err := s.exportSitemapDispositions(ctx, enc, sessionID); err != nil {
		return fmt.Errorf("exporting sitemap dispositions: %w", err)
	}

	return gz.Close()
}

func (s *Store) exportPages(ctx context.Context, enc *json.Encoder, sessionID string, includeHTML bool) error {
	htmlCol := "''"
	if includeHTML {
		htmlCol = "body_html"
	}

	query := fmt.Sprintf(`
		SELECT url, final_url, status_code, content_type,
			title, title_length, canonical, canonical_is_self, is_indexable, index_reason,
			meta_robots, meta_description, meta_desc_length, meta_keywords,
			h1, h2, h3, h4, h5, h6,
			word_count, internal_links_out, external_links_out,
			images_count, images_no_alt, hreflang,
			lang, og_title, og_description, og_image, schema_types,
			page_created_at, page_modified_at,
			page_modified_source, page_modified_precision, page_modified_provenance,
			sitemap_eligibility_state, sitemap_eligibility_reason, sitemap_eligibility_source_session_id,
			sitemap_eligibility_policy_json, sitemap_eligibility_policy_hash,
			outcome_source_session_id, sitemap_observation_cohort_id, outcome_observed_at,
			outcome_status_code, outcome_final_status_code, requested_url,
			headers, redirect_chain, body_size, fetch_duration_ms,
			content_encoding, x_robots_tag,
			error, depth, found_on, pagerank, %s, body_truncated, crawled_at
		FROM crawlobserver.pages FINAL
		WHERE crawl_session_id = ?
		ORDER BY url
		LIMIT ? OFFSET ?`, htmlCol)

	for offset := 0; ; offset += exportPageBatch {
		rows, err := s.conn.Query(ctx, query, sessionID, exportPageBatch, offset)
		if err != nil {
			return fmt.Errorf("querying pages at offset %d: %w", offset, err)
		}

		count := 0
		for rows.Next() {
			var p exportPage
			var hreflangRaw []map[string]interface{}
			var chainRaw []map[string]interface{}

			if err := rows.Scan(
				&p.URL, &p.FinalURL, &p.StatusCode, &p.ContentType,
				&p.Title, &p.TitleLength, &p.Canonical, &p.CanonicalIsSelf, &p.IsIndexable, &p.IndexReason,
				&p.MetaRobots, &p.MetaDescription, &p.MetaDescLength, &p.MetaKeywords,
				&p.H1, &p.H2, &p.H3, &p.H4, &p.H5, &p.H6,
				&p.WordCount, &p.InternalLinksOut, &p.ExternalLinksOut,
				&p.ImagesCount, &p.ImagesNoAlt, &hreflangRaw,
				&p.Lang, &p.OGTitle, &p.OGDescription, &p.OGImage, &p.SchemaTypes,
				&p.PageCreatedAt, &p.PageModifiedAt,
				&p.PageModifiedSource, &p.PageModifiedPrecision, &p.PageModifiedProvenance,
				&p.SitemapEligibilityState, &p.SitemapEligibilityReason, &p.SitemapEligibilitySourceSessionID,
				&p.SitemapEligibilityPolicyJSON, &p.SitemapEligibilityPolicyHash,
				&p.OutcomeSourceSessionID, &p.SitemapObservationCohortID, &p.OutcomeObservedAt,
				&p.OutcomeStatusCode, &p.OutcomeFinalStatusCode, &p.RequestedURL,
				&p.Headers, &chainRaw, &p.BodySize, &p.FetchDurationMs,
				&p.ContentEncoding, &p.XRobotsTag,
				&p.Error, &p.Depth, &p.FoundOn, &p.PageRank, &p.BodyHTML, &p.BodyTruncated, &p.CrawledAt,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scanning page: %w", err)
			}

			// Convert ClickHouse tuples to typed structs
			p.Hreflang = make([]HreflangRow, len(hreflangRaw))
			for i, m := range hreflangRaw {
				p.Hreflang[i] = HreflangRow{
					Lang: fmt.Sprint(m["lang"]),
					URL:  fmt.Sprint(m["url"]),
				}
			}
			p.RedirectChain = make([]RedirectHopRow, len(chainRaw))
			for i, m := range chainRaw {
				p.RedirectChain[i] = RedirectHopRow{
					URL: fmt.Sprint(m["url"]),
				}
				if sc, ok := m["status_code"]; ok {
					if v, ok := sc.(uint16); ok {
						p.RedirectChain[i].StatusCode = v
					}
				}
			}

			data, err := json.Marshal(p)
			if err != nil {
				rows.Close()
				return fmt.Errorf("marshaling page: %w", err)
			}
			if err := enc.Encode(exportRecord{Type: RecordPage, Data: data}); err != nil {
				rows.Close()
				return fmt.Errorf("writing page: %w", err)
			}
			count++
		}
		rows.Close()

		if count < exportPageBatch {
			break
		}
	}
	return nil
}

func (s *Store) exportLinks(ctx context.Context, enc *json.Encoder, sessionID string) error {
	query := `
		SELECT source_url, target_url, anchor_text, rel, is_internal, tag, link_location,
		       landmark, xpath, depth, document_index, block_signature, crawled_at
		FROM crawlobserver.links
		WHERE crawl_session_id = ?
		ORDER BY source_url, target_url
		LIMIT ? OFFSET ?`

	for offset := 0; ; offset += exportLinkBatch {
		rows, err := s.conn.Query(ctx, query, sessionID, exportLinkBatch, offset)
		if err != nil {
			return fmt.Errorf("querying links at offset %d: %w", offset, err)
		}

		count := 0
		for rows.Next() {
			var l exportLink
			if err := rows.Scan(&l.SourceURL, &l.TargetURL, &l.AnchorText, &l.Rel, &l.IsInternal, &l.Tag,
				&l.LinkLocation, &l.Landmark, &l.XPath, &l.Depth, &l.DocumentIndex, &l.BlockSignature, &l.CrawledAt); err != nil {
				rows.Close()
				return fmt.Errorf("scanning link: %w", err)
			}
			data, err := json.Marshal(l)
			if err != nil {
				rows.Close()
				return fmt.Errorf("marshaling link: %w", err)
			}
			if err := enc.Encode(exportRecord{Type: RecordLink, Data: data}); err != nil {
				rows.Close()
				return fmt.Errorf("writing link: %w", err)
			}
			count++
		}
		rows.Close()

		if count < exportLinkBatch {
			break
		}
	}
	return nil
}

func (s *Store) exportRobots(ctx context.Context, enc *json.Encoder, sessionID string) error {
	rows, err := s.conn.Query(ctx, `
		SELECT host, status_code, content, fetched_at
		FROM crawlobserver.robots_txt FINAL
		WHERE crawl_session_id = ?
		ORDER BY host`, sessionID)
	if err != nil {
		return fmt.Errorf("querying robots: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var r exportRobots
		if err := rows.Scan(&r.Host, &r.StatusCode, &r.Content, &r.FetchedAt); err != nil {
			return fmt.Errorf("scanning robots: %w", err)
		}
		data, err := json.Marshal(r)
		if err != nil {
			return fmt.Errorf("marshaling robots: %w", err)
		}
		if err := enc.Encode(exportRecord{Type: RecordRobots, Data: data}); err != nil {
			return fmt.Errorf("writing robots: %w", err)
		}
	}
	return nil
}

func (s *Store) exportSitemaps(ctx context.Context, enc *json.Encoder, sessionID string) error {
	rows, err := s.conn.Query(ctx, `
		SELECT url, type, url_count, parent_url, status_code, fetched_at
		FROM crawlobserver.sitemaps FINAL
		WHERE crawl_session_id = ?
		ORDER BY url`, sessionID)
	if err != nil {
		return fmt.Errorf("querying sitemaps: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var sm exportSitemap
		if err := rows.Scan(&sm.URL, &sm.Type, &sm.URLCount, &sm.ParentURL, &sm.StatusCode, &sm.FetchedAt); err != nil {
			return fmt.Errorf("scanning sitemap: %w", err)
		}
		data, err := json.Marshal(sm)
		if err != nil {
			return fmt.Errorf("marshaling sitemap: %w", err)
		}
		if err := enc.Encode(exportRecord{Type: RecordSitemap, Data: data}); err != nil {
			return fmt.Errorf("writing sitemap: %w", err)
		}
	}
	return nil
}

func (s *Store) exportSitemapURLs(ctx context.Context, enc *json.Encoder, sessionID string) error {
	query := `
		SELECT sitemap_url, loc, lastmod, changefreq, priority
		FROM crawlobserver.sitemap_urls FINAL
		WHERE crawl_session_id = ?
		ORDER BY sitemap_url, loc
		LIMIT ? OFFSET ?`

	for offset := 0; ; offset += exportLinkBatch {
		rows, err := s.conn.Query(ctx, query, sessionID, exportLinkBatch, offset)
		if err != nil {
			return fmt.Errorf("querying sitemap urls at offset %d: %w", offset, err)
		}

		count := 0
		for rows.Next() {
			var su exportSitemapURL
			if err := rows.Scan(&su.SitemapURL, &su.Loc, &su.LastMod, &su.ChangeFreq, &su.Priority); err != nil {
				rows.Close()
				return fmt.Errorf("scanning sitemap url: %w", err)
			}
			data, err := json.Marshal(su)
			if err != nil {
				rows.Close()
				return fmt.Errorf("marshaling sitemap url: %w", err)
			}
			if err := enc.Encode(exportRecord{Type: RecordSitemapURL, Data: data}); err != nil {
				rows.Close()
				return fmt.Errorf("writing sitemap url: %w", err)
			}
			count++
		}
		rows.Close()

		if count < exportLinkBatch {
			break
		}
	}
	return nil
}

func (s *Store) exportSitemapObservations(ctx context.Context, enc *json.Encoder, sessionID string) error {
	rows, err := s.conn.Query(ctx, `
		SELECT source_session_id, trust, reason_code, reason_detail, valid_empty,
			root_sitemap_urls, attempted_documents, succeeded_documents, failed_documents,
			observed_entries, observed_identities, started_at, fetched_at, finished_at,
			persistence_status, schema_version
		FROM crawlobserver.sitemap_observations FINAL
		WHERE crawl_session_id = ?
		ORDER BY source_session_id`, sessionID)
	if err != nil {
		return fmt.Errorf("querying sitemap observations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var observation exportSitemapObservation
		if err := rows.Scan(
			&observation.SourceSessionID, &observation.Trust, &observation.ReasonCode, &observation.ReasonDetail,
			&observation.ValidEmpty, &observation.RootSitemapURLs, &observation.AttemptedDocuments,
			&observation.SucceededDocuments, &observation.FailedDocuments, &observation.ObservedEntries,
			&observation.ObservedIdentities, &observation.StartedAt, &observation.FetchedAt, &observation.FinishedAt,
			&observation.PersistenceStatus, &observation.SchemaVersion,
		); err != nil {
			return fmt.Errorf("scanning sitemap observation: %w", err)
		}
		data, err := json.Marshal(observation)
		if err != nil {
			return fmt.Errorf("marshaling sitemap observation: %w", err)
		}
		if err := enc.Encode(exportRecord{Type: RecordSitemapObservation, Version: ExportFormatVersion, Data: data}); err != nil {
			return fmt.Errorf("writing sitemap observation: %w", err)
		}
	}
	return rows.Err()
}

func (s *Store) exportSitemapEvidence(ctx context.Context, enc *json.Encoder, sessionID string) error {
	for offset := 0; ; offset += exportLinkBatch {
		rows, err := s.conn.Query(ctx, `
			SELECT source_session_id, identity_key, identity_kind, source_sitemap_url, entry_index,
				has_loc_element, lexical_loc, decoded_loc, comparison_loc, normalized_url,
				normalization_error, match_provenance, has_lastmod_element, lexical_lastmod,
				decoded_lastmod, comparison_lastmod, lastmod_classification, changefreq, priority,
				recorded_at, schema_version
			FROM crawlobserver.sitemap_url_evidence
			WHERE crawl_session_id = ?
			ORDER BY identity_key, source_sitemap_url, entry_index
			LIMIT ? OFFSET ?`, sessionID, exportLinkBatch, offset)
		if err != nil {
			return fmt.Errorf("querying sitemap evidence at offset %d: %w", offset, err)
		}
		count := 0
		for rows.Next() {
			var evidence exportSitemapEvidence
			if err := rows.Scan(
				&evidence.SourceSessionID, &evidence.IdentityKey, &evidence.IdentityKind,
				&evidence.SourceSitemapURL, &evidence.EntryIndex, &evidence.HasLocElement,
				&evidence.LexicalLoc, &evidence.DecodedLoc, &evidence.ComparisonLoc, &evidence.NormalizedURL,
				&evidence.NormalizationError, &evidence.MatchProvenance, &evidence.HasLastModElement,
				&evidence.LexicalLastMod, &evidence.DecodedLastMod, &evidence.ComparisonLastMod,
				&evidence.LastModClassification, &evidence.ChangeFreq, &evidence.Priority,
				&evidence.RecordedAt, &evidence.SchemaVersion,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scanning sitemap evidence: %w", err)
			}
			data, err := json.Marshal(evidence)
			if err != nil {
				rows.Close()
				return fmt.Errorf("marshaling sitemap evidence: %w", err)
			}
			if err := enc.Encode(exportRecord{Type: RecordSitemapEvidence, Version: ExportFormatVersion, Data: data}); err != nil {
				rows.Close()
				return fmt.Errorf("writing sitemap evidence: %w", err)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("reading sitemap evidence: %w", err)
		}
		rows.Close()
		if count < exportLinkBatch {
			return nil
		}
	}
}

func (s *Store) exportSitemapDispositions(ctx context.Context, enc *json.Encoder, sessionID string) error {
	for offset := 0; ; offset += exportLinkBatch {
		rows, err := s.conn.Query(ctx, `
			SELECT identity_key, revision, state, reason_code, source_session_id, observed_at, schema_version
			FROM crawlobserver.sitemap_url_dispositions FINAL
			WHERE crawl_session_id = ?
			ORDER BY identity_key, revision
			LIMIT ? OFFSET ?`, sessionID, exportLinkBatch, offset)
		if err != nil {
			return fmt.Errorf("querying sitemap dispositions at offset %d: %w", offset, err)
		}
		count := 0
		for rows.Next() {
			var disposition exportSitemapDisposition
			if err := rows.Scan(
				&disposition.IdentityKey, &disposition.Revision, &disposition.State,
				&disposition.ReasonCode, &disposition.SourceSessionID, &disposition.ObservedAt,
				&disposition.SchemaVersion,
			); err != nil {
				rows.Close()
				return fmt.Errorf("scanning sitemap disposition: %w", err)
			}
			data, err := json.Marshal(disposition)
			if err != nil {
				rows.Close()
				return fmt.Errorf("marshaling sitemap disposition: %w", err)
			}
			if err := enc.Encode(exportRecord{Type: RecordSitemapDisposition, Version: ExportFormatVersion, Data: data}); err != nil {
				rows.Close()
				return fmt.Errorf("writing sitemap disposition: %w", err)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("reading sitemap dispositions: %w", err)
		}
		rows.Close()
		if count < exportLinkBatch {
			return nil
		}
	}
}
