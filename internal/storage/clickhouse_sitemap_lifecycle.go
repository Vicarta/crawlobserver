package storage

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// CopySnapshotSitemapAudit rewrites only the owning session ID. Source session
// IDs on audit rows remain the original observation/outcome cohorts.
func (s *Store) CopySnapshotSitemapAudit(ctx context.Context, sourceSessionID, targetSessionID string) error {
	if !isValidUUID(sourceSessionID) || !isValidUUID(targetSessionID) {
		return fmt.Errorf("invalid sitemap audit copy session IDs")
	}
	if err := s.conn.Exec(ctx, `
		INSERT INTO crawlobserver.sitemap_observations (
			crawl_session_id, source_session_id, trust, reason_code, reason_detail, valid_empty,
			root_sitemap_urls, attempted_documents, succeeded_documents, failed_documents,
			observed_entries, observed_identities, started_at, fetched_at, finished_at,
			persistence_status, schema_version
		)
		SELECT toUUID(?), source_session_id, trust, reason_code, reason_detail, valid_empty,
			root_sitemap_urls, attempted_documents, succeeded_documents, failed_documents,
			observed_entries, observed_identities, started_at, fetched_at, finished_at,
			persistence_status, schema_version
		FROM crawlobserver.sitemap_observations
		WHERE crawl_session_id = ?`, targetSessionID, sourceSessionID); err != nil {
		return fmt.Errorf("copying sitemap observations: %w", err)
	}
	if err := s.conn.Exec(ctx, `
		INSERT INTO crawlobserver.sitemap_url_evidence (
			crawl_session_id, source_session_id, identity_key, identity_kind, source_sitemap_url, entry_index,
			has_loc_element, lexical_loc, decoded_loc, comparison_loc, normalized_url,
			normalization_error, match_provenance, has_lastmod_element, lexical_lastmod,
			decoded_lastmod, comparison_lastmod, lastmod_classification, changefreq, priority,
			recorded_at, schema_version
		)
		SELECT toUUID(?), source_session_id, identity_key, identity_kind, source_sitemap_url, entry_index,
			has_loc_element, lexical_loc, decoded_loc, comparison_loc, normalized_url,
			normalization_error, match_provenance, has_lastmod_element, lexical_lastmod,
			decoded_lastmod, comparison_lastmod, lastmod_classification, changefreq, priority,
			recorded_at, schema_version
		FROM crawlobserver.sitemap_url_evidence
		WHERE crawl_session_id = ?`, targetSessionID, sourceSessionID); err != nil {
		return fmt.Errorf("copying sitemap URL evidence: %w", err)
	}
	if err := s.conn.Exec(ctx, `
		INSERT INTO crawlobserver.sitemap_url_dispositions (
			crawl_session_id, identity_key, revision, state, reason_code,
			source_session_id, observed_at, schema_version
		)
		SELECT toUUID(?), identity_key, revision, state, reason_code,
			source_session_id, observed_at, schema_version
		FROM crawlobserver.sitemap_url_dispositions
		WHERE crawl_session_id = ?`, targetSessionID, sourceSessionID); err != nil {
		return fmt.Errorf("copying sitemap URL dispositions: %w", err)
	}
	return nil
}

// ReplaceSnapshotSitemapAudit replaces the current snapshot's raw audit only
// when the source has an observation. Membership publication policy remains a
// separate caller decision; this helper is intended for the fresh path.
func (s *Store) ReplaceSnapshotSitemapAudit(ctx context.Context, sourceSessionID, targetSessionID string) error {
	if !isValidUUID(sourceSessionID) || !isValidUUID(targetSessionID) {
		return fmt.Errorf("invalid sitemap audit replacement session IDs")
	}
	var observations uint64
	if err := s.conn.QueryRow(ctx, `
		SELECT count() FROM crawlobserver.sitemap_observations
		WHERE crawl_session_id = ?`, sourceSessionID).Scan(&observations); err != nil {
		return fmt.Errorf("checking source sitemap observation: %w", err)
	}
	if observations == 0 {
		return nil
	}
	backupSessionID := uuid.NewString()
	if err := s.CopySnapshotSitemapAudit(ctx, targetSessionID, backupSessionID); err != nil {
		return fmt.Errorf("backing up current sitemap audit: %w", err)
	}
	defer func() { _ = s.ClearSnapshotSitemapAudit(ctx, backupSessionID) }()
	if err := s.ClearSnapshotSitemapAudit(ctx, targetSessionID); err != nil {
		return err
	}
	if err := s.CopySnapshotSitemapAudit(ctx, sourceSessionID, targetSessionID); err != nil {
		_ = s.ClearSnapshotSitemapAudit(ctx, targetSessionID)
		if restoreErr := s.CopySnapshotSitemapAudit(ctx, backupSessionID, targetSessionID); restoreErr != nil {
			return fmt.Errorf("replacing sitemap audit: %v; restoring backup failed: %w", err, restoreErr)
		}
		return fmt.Errorf("replacing sitemap audit: %w (previous audit restored)", err)
	}
	return nil
}

// ClearSnapshotSitemapAudit removes all typed sitemap evidence owned by one
// synthetic or raw session.
func (s *Store) ClearSnapshotSitemapAudit(ctx context.Context, ownerSessionID string) error {
	if !isValidUUID(ownerSessionID) {
		return fmt.Errorf("invalid sitemap audit owner session ID")
	}
	for _, table := range []string{"sitemap_url_dispositions", "sitemap_url_evidence", "sitemap_observations"} {
		if err := s.conn.Exec(ctx, fmt.Sprintf(
			"ALTER TABLE crawlobserver.%s DROP PARTITION ?", table), ownerSessionID); err != nil {
			return fmt.Errorf("clearing %s: %w", table, err)
		}
	}
	return nil
}
