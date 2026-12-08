package storage

import (
	"context"
	"fmt"
	"time"
)

// InsertSitemapObservation stores a session-level audit record even when it
// represents no roots or a valid empty URL set.
func (s *Store) InsertSitemapObservation(ctx context.Context, row SitemapObservationRow) error {
	batch, err := s.conn.PrepareBatch(ctx, `
		INSERT INTO crawlobserver.sitemap_observations (
			crawl_session_id, source_session_id, trust, reason_code, reason_detail, valid_empty,
			root_sitemap_urls, attempted_documents, succeeded_documents, failed_documents,
			observed_entries, observed_identities, started_at, fetched_at, finished_at,
			persistence_status, schema_version
		)`)
	if err != nil {
		return fmt.Errorf("preparing sitemap observation batch: %w", err)
	}
	if err := batch.Append(
		row.CrawlSessionID, sitemapSourceSessionID(row.SourceSessionID, row.CrawlSessionID),
		string(row.Trust), row.ReasonCode, row.ReasonDetail, row.ValidEmpty,
		row.RootSitemapURLs, row.AttemptedDocuments, row.SucceededDocuments, row.FailedDocuments,
		row.ObservedEntries, row.ObservedIdentities, nullableSitemapTime(row.StartedAt), row.FetchedAt,
		nullableSitemapTime(row.FinishedAt), row.PersistenceStatus, sitemapSchemaVersion(row.SchemaVersion),
	); err != nil {
		return fmt.Errorf("appending sitemap observation row: %w", err)
	}
	return batch.Send()
}

// InsertSitemapURLEvidence appends immutable source-level URL and lastmod
// evidence. Duplicate identities remain separate when they came from
// different source documents or entry positions.
func (s *Store) InsertSitemapURLEvidence(ctx context.Context, rows []SitemapURLEvidenceRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, `
		INSERT INTO crawlobserver.sitemap_url_evidence (
			crawl_session_id, source_session_id, identity_key, identity_kind, source_sitemap_url, entry_index,
			has_loc_element, lexical_loc, decoded_loc, comparison_loc, normalized_url,
			normalization_error, match_provenance, has_lastmod_element, lexical_lastmod,
			decoded_lastmod, comparison_lastmod, lastmod_classification, changefreq, priority,
			recorded_at, schema_version
		)`)
	if err != nil {
		return fmt.Errorf("preparing sitemap URL evidence batch: %w", err)
	}
	for _, row := range rows {
		if err := batch.Append(
			row.CrawlSessionID, sitemapSourceSessionID(row.SourceSessionID, row.CrawlSessionID), row.IdentityKey,
			string(row.IdentityKind), row.SourceSitemapURL, row.EntryIndex,
			row.HasLocElement, row.LexicalLoc, row.DecodedLoc, row.ComparisonLoc, row.NormalizedURL,
			row.NormalizationError, string(row.MatchProvenance), row.HasLastModElement, row.LexicalLastMod,
			row.DecodedLastMod, row.ComparisonLastMod, string(row.LastModClassification), row.ChangeFreq,
			row.Priority, row.RecordedAt, sitemapSchemaVersion(row.SchemaVersion),
		); err != nil {
			return fmt.Errorf("appending sitemap URL evidence row: %w", err)
		}
	}
	return batch.Send()
}

func sitemapSourceSessionID(sourceSessionID, ownerSessionID string) string {
	if sourceSessionID != "" {
		return sourceSessionID
	}
	return ownerSessionID
}

// InsertSitemapURLDispositions appends versioned crawl disposition evidence.
func (s *Store) InsertSitemapURLDispositions(ctx context.Context, rows []SitemapDispositionRow) error {
	if len(rows) == 0 {
		return nil
	}
	batch, err := s.conn.PrepareBatch(ctx, `
		INSERT INTO crawlobserver.sitemap_url_dispositions (
			crawl_session_id, identity_key, revision, state, reason_code,
			source_session_id, observed_at, schema_version
		)`)
	if err != nil {
		return fmt.Errorf("preparing sitemap URL disposition batch: %w", err)
	}
	for _, row := range rows {
		if err := batch.Append(
			row.CrawlSessionID, row.IdentityKey, row.Revision, string(row.State), row.ReasonCode,
			row.SourceSessionID, row.ObservedAt, sitemapSchemaVersion(row.SchemaVersion),
		); err != nil {
			return fmt.Errorf("appending sitemap URL disposition row: %w", err)
		}
	}
	return batch.Send()
}

func nullableSitemapTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func sitemapSchemaVersion(value uint16) uint16 {
	if value == 0 {
		return 1
	}
	return value
}
