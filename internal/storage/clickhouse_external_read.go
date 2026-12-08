package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// GetPublishedProjectCurrentSnapshot reads only the versioned publication
// journal. Unlike GetProjectCurrentSnapshot, it never imports a legacy row.
func (s *Store) GetPublishedProjectCurrentSnapshot(ctx context.Context, projectID string) (*ProjectCurrentSnapshot, error) {
	row := s.conn.QueryRow(ctx, `
		SELECT project_id, snapshot_revision, toString(source_session_id), source_started_at,
			toString(content_watermark_session_id), content_watermark_started_at,
			toString(current_session_id), baseline_session_id,
			quality_baseline_session_id,
			quality_evaluation_revision, baseline_quality_evaluation_revision,
			pagerank_evidence_revision, quality_evaluator_revision, quality_rules_revision,
			quality_promotion_status, baseline_created_at,
			last_delta_session_id, delta_count, updated_at
		FROM crawlobserver.project_current_snapshot_promotions_v2 FINAL
		WHERE project_id = ?
		ORDER BY content_watermark_started_at DESC, toString(content_watermark_session_id) DESC, snapshot_revision DESC, updated_at DESC
		LIMIT 1`, projectID)
	var snap ProjectCurrentSnapshot
	if err := row.Scan(
		&snap.ProjectID, &snap.SnapshotRevision, &snap.SourceSessionID, &snap.SourceStartedAt,
		&snap.ContentWatermarkSessionID, &snap.ContentWatermarkStartedAt,
		&snap.CurrentSessionID, &snap.BaselineSessionID,
		&snap.QualityBaselineSessionID,
		&snap.QualityEvaluationRevision, &snap.BaselineQualityEvaluationRevision,
		&snap.PageRankEvidenceRevision, &snap.QualityEvaluatorRevision, &snap.QualityRulesRevision,
		&snap.QualityPromotionStatus, &snap.BaselineCreatedAt,
		&snap.LastDeltaSessionID, &snap.DeltaCount, &snap.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if snap.ProjectID != projectID || !isValidUUID(snap.SourceSessionID) || snap.SourceStartedAt.IsZero() ||
		!isValidUUID(snap.ContentWatermarkSessionID) || snap.ContentWatermarkStartedAt.IsZero() {
		return nil, fmt.Errorf("%w: published snapshot lineage is incomplete", ErrCurrentSnapshotBindingConflict)
	}
	return &snap, nil
}

// GetPublishedCrawlQualityResult reads the current immutable evaluation only
// when a pointer has already been published. It never imports legacy quality.
func (s *Store) GetPublishedCrawlQualityResult(ctx context.Context, sessionID string) (*CrawlQualityResult, error) {
	pointer, err := s.getCrawlQualityCurrentPointer(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return s.getCrawlQualityEvaluationWithFindings(ctx, sessionID, pointer.EvaluationRevision)
}

// ValidatePublishedProjectCurrentSnapshotBinding checks current quality and
// PageRank pointers without invoking the legacy-importing quality getter.
func (s *Store) ValidatePublishedProjectCurrentSnapshotBinding(ctx context.Context, snap ProjectCurrentSnapshot) (*CrawlQualityResult, *PageRankEvidence, error) {
	fail := func(format string, args ...interface{}) (*CrawlQualityResult, *PageRankEvidence, error) {
		return nil, nil, fmt.Errorf("%w: "+format, append([]interface{}{ErrCurrentSnapshotBindingConflict}, args...)...)
	}
	if snap.ProjectID == "" || !isValidUUID(snap.QualityEvaluationRevision) || !isValidUUID(snap.PageRankEvidenceRevision) || snap.QualityPromotionStatus != "applied" {
		return fail("pointer provenance is incomplete")
	}
	sourceID, err := s.currentSnapshotQualitySourceSessionID(ctx, snap)
	if err != nil {
		return nil, nil, err
	}
	quality, err := s.GetPublishedCrawlQualityResult(ctx, sourceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fail("current published quality evaluation is missing")
		}
		return nil, nil, err
	}
	evidence, err := s.LatestPageRankEvidence(ctx, sourceID)
	if err != nil {
		if errors.Is(err, ErrNoFinalizedPageRankEvidence) || errors.Is(err, sql.ErrNoRows) {
			return quality, nil, fmt.Errorf("%w: current PageRank evidence is missing", ErrCurrentSnapshotBindingConflict)
		}
		return quality, nil, err
	}
	expectedBaselineSessionID := quality.BaselineSessionID
	expectedBaselineRevision := quality.BaselineEvaluationRevision
	if quality.IsFullCrawl {
		expectedBaselineSessionID = sourceID
		expectedBaselineRevision = quality.EvaluationRevision
	}
	if quality.SessionID != sourceID || quality.ProjectID != snap.ProjectID || !quality.Trusted || quality.Stale ||
		quality.EvaluationRevision != snap.QualityEvaluationRevision || quality.PageRankEvidenceRevision != snap.PageRankEvidenceRevision ||
		quality.PageRankPredicateVersion != PageRankEligiblePredicateVersion ||
		quality.EvaluatorRevision != snap.QualityEvaluatorRevision || quality.RulesRevision != snap.QualityRulesRevision ||
		snap.QualityBaselineSessionID != expectedBaselineSessionID ||
		snap.BaselineQualityEvaluationRevision != expectedBaselineRevision ||
		evidence.State != PageRankEvidenceFinalized || evidence.AttemptID != snap.PageRankEvidenceRevision ||
		evidence.PredicateVersion != PageRankEligiblePredicateVersion {
		return quality, evidence, fmt.Errorf("%w: current pointer no longer matches published quality and PageRank evidence", ErrCurrentSnapshotBindingConflict)
	}
	baselineQuality, err := s.GetPublishedCrawlQualityResult(ctx, snap.QualityBaselineSessionID)
	if err != nil || baselineQuality == nil || baselineQuality.ProjectID != snap.ProjectID || !baselineQuality.Trusted || baselineQuality.Stale ||
		baselineQuality.EvaluationRevision != snap.BaselineQualityEvaluationRevision ||
		baselineQuality.PageRankPredicateVersion != PageRankEligiblePredicateVersion {
		return quality, evidence, fmt.Errorf("%w: published quality baseline is missing or stale", ErrCurrentSnapshotBindingConflict)
	}
	baselineEvidence, err := s.LatestPageRankEvidence(ctx, snap.QualityBaselineSessionID)
	if err != nil || baselineEvidence == nil || baselineEvidence.State != PageRankEvidenceFinalized ||
		baselineEvidence.AttemptID != baselineQuality.PageRankEvidenceRevision ||
		baselineEvidence.PredicateVersion != PageRankEligiblePredicateVersion {
		return quality, evidence, fmt.Errorf("%w: published baseline PageRank evidence is missing or stale", ErrCurrentSnapshotBindingConflict)
	}
	return quality, evidence, nil
}
