package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/SEObserver/crawlobserver/internal/storage"
)

const externalV1PageRankAlgorithm = "pagerank-v1"

type externalV1EvidenceStorage interface {
	GetPublishedProjectCurrentSnapshot(ctx context.Context, projectID string) (*storage.ProjectCurrentSnapshot, error)
	ValidatePublishedProjectCurrentSnapshotBinding(ctx context.Context, snap storage.ProjectCurrentSnapshot) (*storage.CrawlQualityResult, *storage.PageRankEvidence, error)
	GetPublishedCrawlQualityResult(ctx context.Context, sessionID string) (*storage.CrawlQualityResult, error)
	LatestPageRankEvidence(ctx context.Context, sessionID string) (*storage.PageRankEvidence, error)
}

type externalV1SnapshotResponse struct {
	Status    string              `json:"status"`
	ProjectID string              `json:"project_id"`
	Reason    string              `json:"reason,omitempty"`
	Snapshot  *externalV1Snapshot `json:"snapshot,omitempty"`
}

type externalV1Snapshot struct {
	Revision                          uint64    `json:"revision"`
	SourceSessionID                   string    `json:"source_session_id"`
	SourceStartedAt                   time.Time `json:"source_started_at"`
	ContentWatermarkSessionID         string    `json:"content_watermark_session_id"`
	ContentWatermarkStartedAt         time.Time `json:"content_watermark_started_at"`
	CurrentSessionID                  string    `json:"current_session_id"`
	BaselineSessionID                 string    `json:"baseline_session_id"`
	QualityBaselineSessionID          string    `json:"quality_baseline_session_id"`
	QualityEvaluationRevision         string    `json:"quality_evaluation_revision"`
	BaselineQualityEvaluationRevision string    `json:"baseline_quality_evaluation_revision"`
	PageRankEvidenceRevision          string    `json:"pagerank_evidence_revision"`
	QualityPromotionStatus            string    `json:"quality_promotion_status"`
	BaselineCreatedAt                 time.Time `json:"baseline_created_at"`
	LastDeltaSessionID                string    `json:"last_delta_session_id,omitempty"`
	DeltaCount                        uint32    `json:"delta_count"`
	UpdatedAt                         time.Time `json:"updated_at"`
}

type externalV1QualityResponse struct {
	Status    string             `json:"status"`
	ProjectID string             `json:"project_id"`
	SessionID string             `json:"session_id"`
	Reason    string             `json:"reason,omitempty"`
	Quality   *externalV1Quality `json:"quality,omitempty"`
}

type externalV1Quality struct {
	EvaluationRevision         string    `json:"evaluation_revision"`
	BaselineSessionID          string    `json:"baseline_session_id"`
	BaselineEvaluationRevision string    `json:"baseline_evaluation_revision,omitempty"`
	PageRankEvidenceRevision   string    `json:"pagerank_evidence_revision"`
	Status                     string    `json:"status"`
	Score                      uint8     `json:"score"`
	Trusted                    bool      `json:"trusted"`
	Stale                      bool      `json:"stale"`
	IsFullCrawl                bool      `json:"is_full_crawl"`
	PageRankEligiblePages      uint64    `json:"pagerank_eligible_pages"`
	PageRankPositivePages      uint64    `json:"pagerank_positive_pages"`
	PageRankZeroPages          uint64    `json:"pagerank_zero_pages"`
	FindingCount               uint32    `json:"finding_count"`
	EvaluatedAt                time.Time `json:"evaluated_at"`
}

type externalV1PageRankResponse struct {
	Status    string              `json:"status"`
	ProjectID string              `json:"project_id"`
	SessionID string              `json:"session_id"`
	Reason    string              `json:"reason,omitempty"`
	Evidence  *externalV1PageRank `json:"evidence,omitempty"`
}

type externalV1PageRank struct {
	Revision         string    `json:"revision"`
	PredecessorID    string    `json:"predecessor_id,omitempty"`
	EventSequence    uint64    `json:"event_sequence"`
	State            string    `json:"state"`
	AlgorithmVersion string    `json:"algorithm_version"`
	GraphPageCount   uint64    `json:"graph_page_count"`
	EligiblePages    uint64    `json:"eligible_page_count"`
	PositivePages    uint64    `json:"positive_page_count"`
	ZeroPages        uint64    `json:"zero_page_count"`
	OccurredAt       time.Time `json:"occurred_at"`
}

// Existing middleware validates configured API keys, sessions, or Basic Auth.
// The versioned integration contract never inherits an unauthenticated local server.
func (s *Server) requireExternalV1Auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.keyStore == nil && (s.cfg.Server.Username == "" || s.cfg.Server.Password == "") {
			writeError(w, http.StatusUnauthorized, "authentication is required for versioned evidence")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleExternalV1CurrentSnapshot(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectId")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	store, ok := s.store.(externalV1EvidenceStorage)
	if !ok {
		writeError(w, http.StatusNotImplemented, "external evidence storage unavailable")
		return
	}
	snap, err := store.GetPublishedProjectCurrentSnapshot(r.Context(), projectID)
	if externalV1IsMissing(err) {
		writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "missing"})
		return
	}
	if err != nil {
		if errors.Is(err, storage.ErrCurrentSnapshotBindingConflict) {
			writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "binding_invalid"})
			return
		}
		internalError(w, r, err)
		return
	}
	if snap == nil || snap.ProjectID != projectID {
		writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "binding_invalid"})
		return
	}
	quality, _, err := store.ValidatePublishedProjectCurrentSnapshotBinding(r.Context(), *snap)
	if err != nil {
		if errors.Is(err, storage.ErrCurrentSnapshotBindingConflict) || externalV1IsMissing(err) {
			writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "binding_invalid"})
			return
		}
		internalError(w, r, err)
		return
	}
	quality = s.deriveExternalV1QualityState(r.Context(), store, quality)
	if quality == nil || quality.ProjectID != projectID || quality.Stale || !quality.Trusted {
		writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "binding_invalid"})
		return
	}
	if !s.externalV1SnapshotLineageBelongsToProject(r.Context(), projectID, snap) {
		writeJSON(w, externalV1SnapshotResponse{Status: "not_ready", ProjectID: projectID, Reason: "binding_invalid"})
		return
	}
	writeJSON(w, externalV1SnapshotResponse{
		Status: "ready", ProjectID: projectID,
		Snapshot: &externalV1Snapshot{
			Revision: snap.SnapshotRevision, SourceSessionID: snap.SourceSessionID, SourceStartedAt: snap.SourceStartedAt,
			ContentWatermarkSessionID: snap.ContentWatermarkSessionID, ContentWatermarkStartedAt: snap.ContentWatermarkStartedAt,
			CurrentSessionID: snap.CurrentSessionID, BaselineSessionID: snap.BaselineSessionID,
			QualityBaselineSessionID: snap.QualityBaselineSessionID, QualityEvaluationRevision: snap.QualityEvaluationRevision,
			BaselineQualityEvaluationRevision: snap.BaselineQualityEvaluationRevision,
			PageRankEvidenceRevision:          snap.PageRankEvidenceRevision, QualityPromotionStatus: "applied",
			BaselineCreatedAt: snap.BaselineCreatedAt, LastDeltaSessionID: snap.LastDeltaSessionID,
			DeltaCount: snap.DeltaCount, UpdatedAt: snap.UpdatedAt,
		},
	})
}

func (s *Server) handleExternalV1Quality(w http.ResponseWriter, r *http.Request) {
	projectID, sessionID, ok := s.externalV1SessionScope(w, r)
	if !ok {
		return
	}
	store, ok := s.store.(externalV1EvidenceStorage)
	if !ok {
		writeError(w, http.StatusNotImplemented, "external evidence storage unavailable")
		return
	}
	quality, err := store.GetPublishedCrawlQualityResult(r.Context(), sessionID)
	if externalV1IsMissing(err) {
		writeJSON(w, externalV1QualityResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "missing"})
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	if quality == nil || quality.SessionID != sessionID || quality.ProjectID != projectID {
		writeJSON(w, externalV1QualityResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "binding_invalid"})
		return
	}
	quality = s.deriveExternalV1QualityState(r.Context(), store, quality)
	if quality == nil {
		writeJSON(w, externalV1QualityResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "missing"})
		return
	}
	if quality.BaselineSessionID != "" && !s.externalV1SessionBelongsToProject(r.Context(), projectID, quality.BaselineSessionID) {
		writeJSON(w, externalV1QualityResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "binding_invalid"})
		return
	}
	writeJSON(w, externalV1QualityResponse{
		Status: "ready", ProjectID: projectID, SessionID: sessionID,
		Quality: &externalV1Quality{
			EvaluationRevision: quality.EvaluationRevision, BaselineSessionID: quality.BaselineSessionID,
			BaselineEvaluationRevision: quality.BaselineEvaluationRevision,
			PageRankEvidenceRevision:   quality.PageRankEvidenceRevision, Status: externalV1QualityStatus(quality.Status),
			Score: quality.Score, Trusted: quality.Trusted, Stale: quality.Stale, IsFullCrawl: quality.IsFullCrawl,
			PageRankEligiblePages: quality.PageRankEligible, PageRankPositivePages: quality.PageRankPositive,
			PageRankZeroPages: quality.PageRankZero, FindingCount: quality.FindingCount, EvaluatedAt: quality.EvaluatedAt,
		},
	})
}

func (s *Server) handleExternalV1PageRankEvidence(w http.ResponseWriter, r *http.Request) {
	projectID, sessionID, ok := s.externalV1SessionScope(w, r)
	if !ok {
		return
	}
	store, ok := s.store.(externalV1EvidenceStorage)
	if !ok {
		writeError(w, http.StatusNotImplemented, "external evidence storage unavailable")
		return
	}
	evidence, err := store.LatestPageRankEvidence(r.Context(), sessionID)
	if errors.Is(err, storage.ErrNoFinalizedPageRankEvidence) || externalV1IsMissing(err) {
		writeJSON(w, externalV1PageRankResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "missing"})
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	if evidence == nil || evidence.State != storage.PageRankEvidenceFinalized {
		writeJSON(w, externalV1PageRankResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "not_finalized"})
		return
	}
	if evidence.AlgorithmVersion != externalV1PageRankAlgorithm {
		writeJSON(w, externalV1PageRankResponse{Status: "not_ready", ProjectID: projectID, SessionID: sessionID, Reason: "unsupported_version"})
		return
	}
	writeJSON(w, externalV1PageRankResponse{
		Status: "ready", ProjectID: projectID, SessionID: sessionID,
		Evidence: &externalV1PageRank{
			Revision: evidence.AttemptID, PredecessorID: evidence.PredecessorAttemptID,
			EventSequence: evidence.EventSequence, State: "finalized", AlgorithmVersion: externalV1PageRankAlgorithm,
			GraphPageCount: evidence.GraphPageCount, EligiblePages: evidence.EligiblePageCount,
			PositivePages: evidence.PositivePageCount, ZeroPages: evidence.ZeroPageCount, OccurredAt: evidence.OccurredAt,
		},
	})
}

func (s *Server) externalV1SessionScope(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	projectID := r.PathValue("projectId")
	sessionID := r.PathValue("sessionId")
	if !requireProjectAccess(w, r, projectID) {
		return "", "", false
	}
	if !s.externalV1SessionBelongsToProject(r.Context(), projectID, sessionID) {
		writeError(w, http.StatusNotFound, "session not found")
		return "", "", false
	}
	return projectID, sessionID, true
}

func (s *Server) externalV1SessionBelongsToProject(ctx context.Context, projectID, sessionID string) bool {
	session, err := s.store.GetSession(ctx, sessionID)
	return err == nil && session != nil && session.ProjectID != nil && *session.ProjectID == projectID
}

func (s *Server) externalV1SnapshotLineageBelongsToProject(ctx context.Context, projectID string, snap *storage.ProjectCurrentSnapshot) bool {
	if snap == nil || snap.ProjectID != projectID {
		return false
	}
	ids := []string{
		snap.SourceSessionID, snap.ContentWatermarkSessionID, snap.CurrentSessionID,
		snap.BaselineSessionID, snap.QualityBaselineSessionID, snap.LastDeltaSessionID,
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		if !s.externalV1SessionBelongsToProject(ctx, projectID, id) {
			return false
		}
	}
	return true
}

func (s *Server) deriveExternalV1QualityState(ctx context.Context, store externalV1EvidenceStorage, stored *storage.CrawlQualityResult) *storage.CrawlQualityResult {
	if stored == nil {
		return nil
	}
	result := *stored
	result.StaleReasons = append([]string(nil), stored.StaleReasons...)
	if result.EvaluatorRevision != expectedQualityEvaluatorRevision(result.IsFullCrawl) {
		markQualityReadStale(&result, "evaluator_revision_changed")
	}
	if result.PageRankPredicateVersion != storage.PageRankEligiblePredicateVersion {
		markQualityReadStale(&result, "pagerank_predicate_version_changed")
	}
	evidence, err := store.LatestPageRankEvidence(ctx, result.SessionID)
	switch {
	case err != nil || evidence == nil:
		markQualityReadStale(&result, "pagerank_evidence_unavailable")
	case evidence.State != storage.PageRankEvidenceFinalized:
		markQualityReadStale(&result, "pagerank_evidence_not_finalized")
	case evidence.AttemptID != result.PageRankEvidenceRevision:
		markQualityReadStale(&result, "pagerank_evidence_revision_changed")
	case evidence.PredicateVersion != storage.PageRankEligiblePredicateVersion:
		markQualityReadStale(&result, "pagerank_predicate_version_changed")
	}
	if s.keyStore != nil && result.ProjectID != "" {
		rulesRevision, err := s.currentQualityRulesRevision(result.ProjectID)
		if err != nil {
			markQualityReadStale(&result, "quality_rules_unavailable")
		} else if result.RulesRevision != rulesRevision {
			markQualityReadStale(&result, "quality_rules_revision_changed")
		}
	}
	return &result
}

func externalV1QualityStatus(status string) string {
	switch status {
	case "trusted", "warning", "untrusted":
		return status
	default:
		return "untrusted"
	}
}

func externalV1IsMissing(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || (err != nil && isNotFoundErr(err))
}
