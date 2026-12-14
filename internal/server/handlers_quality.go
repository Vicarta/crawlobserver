package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

const (
	qualityEvaluatorRevision           = "quality-evaluator-v2"
	qualityDeltaEvaluatorRevision      = "quality-evaluator-v3"
	qualityFullLinkedEvaluatorRevision = "quality-evaluator-v4"
	qualitySchedulerMemoryBackoff      = 5 * time.Minute
	qualityLinkMetricPublicationSource = storage.QualitySourceAdminLinkMetricOnly
)

var errLinkMetricPublicationConflict = errors.New("link-metric publication conflict")

type qualityStorage interface {
	UpsertCrawlQualityResult(ctx context.Context, result storage.CrawlQualityResult) error
	PublishCrawlQualityEvaluation(ctx context.Context, result storage.CrawlQualityResult, expectedCurrentRevision string) (bool, *storage.CrawlQualityResult, error)
	PublishCrawlQualityEvaluationWithLatestPageRankEvidence(ctx context.Context, result storage.CrawlQualityResult, expectedCurrentRevision string) (bool, *storage.CrawlQualityResult, error)
	EnsureLegacyQualityImported(ctx context.Context, sessionID string) (*storage.CrawlQualityResult, error)
	GetCrawlQualityResult(ctx context.Context, sessionID string) (*storage.CrawlQualityResult, error)
	GetPublishedCrawlQualityResult(ctx context.Context, sessionID string) (*storage.CrawlQualityResult, error)
	GetCrawlQualityEvaluation(ctx context.Context, sessionID, evaluationRevision string) (*storage.CrawlQualityResult, error)
	ListCrawlQualityHistory(ctx context.Context, sessionID string) ([]storage.CrawlQualityResult, error)
	CrawlQualityResultsForSessions(ctx context.Context, sessionIDs []string) (map[string]storage.CrawlQualityResult, error)
	LatestTrustedFullCrawlSession(ctx context.Context, projectID, excludeSessionID string) (*storage.CrawlSession, error)
	CrawlQualityMetrics(ctx context.Context, sessionID string, topN int) (*storage.CrawlQualityMetrics, error)
	DistinctSuccessfulLinkedHTMLDestinations(ctx context.Context, sessionID string) (uint64, error)
	TopPageRankURLs(ctx context.Context, sessionID string, limit int) ([]string, error)
	CanaryPageCheck(ctx context.Context, sessionID, canaryURL string) (*storage.CanaryPageCheck, error)
	CountMatchedPagesForURLs(ctx context.Context, sessionID string, urls []string) (int, error)
	LatestPageRankEvidence(ctx context.Context, sessionID string) (*storage.PageRankEvidence, error)
	LatestFinalizedPageRankEvidence(ctx context.Context, sessionID string) (*storage.PageRankEvidence, error)
	AdoptObservedPageRankEvidence(ctx context.Context, sessionID string, opts storage.PageRankOptions) (*storage.PageRankEvidence, error)
	RecordQualityPromotionEvent(ctx context.Context, event storage.CrawlQualityPromotionEvent) (bool, *storage.CrawlQualityPromotionEvent, error)
	LatestQualityPromotionEvent(ctx context.Context, projectID, sessionID string) (*storage.CrawlQualityPromotionEvent, error)
	RecordQualityActionEvent(ctx context.Context, event storage.CrawlQualityActionEvent) (*storage.CrawlQualityActionEvent, error)
}

func (s *Server) qualityStore() (qualityStorage, bool) {
	qs, ok := s.store.(qualityStorage)
	return qs, ok
}

type currentSnapshotStorage interface {
	GetProjectCurrentSnapshot(ctx context.Context, projectID string) (*storage.ProjectCurrentSnapshot, error)
	GetPublishedProjectCurrentSnapshot(ctx context.Context, projectID string) (*storage.ProjectCurrentSnapshot, error)
	GetProjectCurrentSnapshotRevision(ctx context.Context, projectID string, snapshotRevision uint64) (*storage.ProjectCurrentSnapshot, error)
	CanPromoteCurrentSnapshotSource(ctx context.Context, projectID, candidateSessionID string) (bool, *storage.ProjectCurrentSnapshot, error)
	ValidateProjectCurrentSnapshotBinding(ctx context.Context, snap storage.ProjectCurrentSnapshot) (*storage.CrawlQualityResult, *storage.PageRankEvidence, error)
	ValidateProjectCurrentSnapshotHistoricalBinding(ctx context.Context, snap storage.ProjectCurrentSnapshot) (*storage.CrawlQualityResult, *storage.PageRankEvidence, error)
	InitializeProjectCurrentSnapshot(ctx context.Context, projectID, baselineSessionID string, binding storage.CrawlQualityPromotionEvent) (*storage.ProjectCurrentSnapshot, error)
	PromoteDeltaToCurrentSnapshot(ctx context.Context, projectID, deltaSessionID, baselineSessionID string, maxDeltas, foldIntervalDays int, opts storage.PageRankOptions, binding storage.CrawlQualityPromotionEvent) (*storage.ProjectCurrentSnapshot, error)
}

type currentSnapshotCleanupStorage interface {
	DeleteProjectCurrentSnapshot(ctx context.Context, projectID string) error
}

func (s *Server) currentSnapshotStore() (currentSnapshotStorage, bool) {
	cs, ok := s.store.(currentSnapshotStorage)
	return cs, ok
}

func (s *Server) deleteProjectCurrentSnapshot(ctx context.Context, projectID string) error {
	cs, ok := s.store.(currentSnapshotCleanupStorage)
	if !ok {
		return nil
	}
	return cs.DeleteProjectCurrentSnapshot(ctx, projectID)
}

func (s *Server) handleProjectQualitySettings(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	settings, err := s.keyStore.GetProjectQualitySettings(projectID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, settings)
}

func (s *Server) handleUpdateProjectQualitySettings(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAccess(w, r) {
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	var body apikeys.ProjectQualitySettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.ServerErrorConfirmations != 0 && (body.ServerErrorConfirmations < 2 || body.ServerErrorConfirmations > 10) {
		writeError(w, http.StatusBadRequest, "server_error_confirmations must be between 2 and 10")
		return
	}
	lock := qualityPromotionLock(projectID)
	lock.Lock()
	defer lock.Unlock()
	if body.ServerErrorConfirmations == 0 {
		current, err := s.keyStore.GetProjectQualitySettings(projectID)
		if err != nil {
			internalError(w, r, err)
			return
		}
		body.ServerErrorConfirmations = current.ServerErrorConfirmations
	}
	body.ProjectID = projectID
	settings, err := s.keyStore.SaveProjectQualitySettings(body)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, settings)
}

func (s *Server) handleProjectCanaries(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	canaries, err := s.keyStore.ListProjectCanaries(projectID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, canaries)
}

func (s *Server) handleCreateProjectCanary(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAccess(w, r) {
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	var body apikeys.ProjectCanary
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.ProjectID = projectID
	lock := qualityPromotionLock(projectID)
	lock.Lock()
	defer lock.Unlock()
	canary, err := s.keyStore.SaveProjectCanary(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, canary)
}

func (s *Server) handleUpdateProjectCanary(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAccess(w, r) {
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	var body apikeys.ProjectCanary
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.ID = r.PathValue("canaryId")
	body.ProjectID = projectID
	lock := qualityPromotionLock(projectID)
	lock.Lock()
	defer lock.Unlock()
	canary, err := s.keyStore.SaveProjectCanary(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, canary)
}

func (s *Server) handleDeleteProjectCanary(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAccess(w, r) {
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	lock := qualityPromotionLock(projectID)
	lock.Lock()
	defer lock.Unlock()
	if err := s.keyStore.DeleteProjectCanary(projectID, r.PathValue("canaryId")); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, map[string]any{"deleted": true})
}

func (s *Server) handleSessionQuality(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if !s.requireSessionAccess(w, r, sessionID) {
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "quality storage unavailable")
		return
	}
	result, err := qs.GetCrawlQualityResult(r.Context(), sessionID)
	if err != nil {
		if isNotFoundErr(err) {
			writeError(w, http.StatusNotFound, "quality result not found")
			return
		}
		internalError(w, r, err)
		return
	}
	result = s.deriveCurrentQualityReadState(r.Context(), qs, result)
	if promotion, promotionErr := qs.LatestQualityPromotionEvent(r.Context(), result.ProjectID, sessionID); promotionErr == nil && promotion != nil && promotion.EvaluationRevision == result.EvaluationRevision {
		result.PromotionStatus = promotion.Status
	}
	writeJSON(w, result)
}

func deriveCurrentQualityReadState(ctx context.Context, qs qualityStorage, stored *storage.CrawlQualityResult) *storage.CrawlQualityResult {
	if stored == nil {
		return nil
	}
	result := *stored
	result.StaleReasons = append([]string(nil), stored.StaleReasons...)
	if !supportedQualityEvaluatorRevision(result.IsFullCrawl, result.EvaluatorRevision) {
		markQualityReadStale(&result, "evaluator_revision_changed")
	}
	if result.PageRankPredicateVersion != storage.PageRankEligiblePredicateVersion {
		markQualityReadStale(&result, "pagerank_predicate_version_changed")
	}
	evidence, err := qs.LatestPageRankEvidence(ctx, result.SessionID)
	switch {
	case err != nil:
		markQualityReadStale(&result, "pagerank_evidence_unavailable")
	case evidence.State != storage.PageRankEvidenceFinalized:
		markQualityReadStale(&result, "pagerank_evidence_not_finalized")
	case evidence.AttemptID != result.PageRankEvidenceRevision:
		markQualityReadStale(&result, "pagerank_evidence_revision_changed")
	case evidence.PredicateVersion != storage.PageRankEligiblePredicateVersion:
		markQualityReadStale(&result, "pagerank_predicate_version_changed")
	}
	return &result
}

func (s *Server) deriveCurrentQualityReadState(ctx context.Context, qs qualityStorage, stored *storage.CrawlQualityResult) *storage.CrawlQualityResult {
	result := deriveCurrentQualityReadState(ctx, qs, stored)
	if result == nil || s.keyStore == nil || result.ProjectID == "" {
		return result
	}
	rulesRevision, err := s.currentQualityRulesRevision(result.ProjectID)
	if err != nil {
		markQualityReadStale(result, "quality_rules_unavailable")
	} else if result.RulesRevision != rulesRevision {
		markQualityReadStale(result, "quality_rules_revision_changed")
	}
	return result
}

func markQualityReadStale(result *storage.CrawlQualityResult, reason string) {
	if result == nil {
		return
	}
	for _, existing := range result.StaleReasons {
		if existing == reason {
			return
		}
	}
	result.StaleReasons = append(result.StaleReasons, reason)
	result.Stale = true
	result.Trusted = false
	result.Status = "untrusted"
	result.Summary = "Crawl data is stale/untrusted because the published quality evaluation no longer matches current evidence."
}

func (s *Server) handleSessionQualityHistory(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if !s.requireSessionAccess(w, r, sessionID) {
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "quality storage unavailable")
		return
	}
	history, err := qs.ListCrawlQualityHistory(r.Context(), sessionID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if history == nil {
		history = []storage.CrawlQualityResult{}
	}
	if len(history) > 0 {
		if promotion, promotionErr := qs.LatestQualityPromotionEvent(r.Context(), history[0].ProjectID, sessionID); promotionErr == nil {
			for i := range history {
				if history[i].EvaluationRevision == promotion.EvaluationRevision {
					history[i].PromotionStatus = promotion.Status
				}
			}
		}
	}
	writeJSON(w, history)
}

func (s *Server) handleSessionPageRankEvidence(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if !s.requireSessionAccess(w, r, sessionID) {
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "quality storage unavailable")
		return
	}
	evidence, err := qs.LatestPageRankEvidence(r.Context(), sessionID)
	if err != nil {
		if errors.Is(err, storage.ErrNoFinalizedPageRankEvidence) || isNotFoundErr(err) {
			writeError(w, http.StatusNotFound, "pagerank evidence not found")
			return
		}
		internalError(w, r, err)
		return
	}
	evidence.Failure = storage.SanitizePageRankEvidenceFailure(evidence.Failure)
	writeJSON(w, evidence)
}

func (s *Server) handleReevaluateSessionQuality(w http.ResponseWriter, r *http.Request) {
	if !requireAdminAccess(w, r) {
		return
	}
	sessionID := r.PathValue("id")
	if !s.requireSessionAccess(w, r, sessionID) {
		return
	}
	var body storage.QualityReevaluateRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.Reason = strings.Join(strings.Fields(body.Reason), " ")
	if !body.Confirm {
		writeError(w, http.StatusBadRequest, "confirm must be true")
		return
	}
	if len(body.Reason) < 3 || len(body.Reason) > 500 {
		writeError(w, http.StatusBadRequest, "reason must contain 3 to 500 characters")
		return
	}
	actionName := "quality_re_evaluate"
	if body.Preview {
		actionName = "quality_link_metric_preview"
	} else if body.PublishLinkMetricOnly {
		actionName = "quality_link_metric_publish"
	}
	if body.Preview && body.PublishLinkMetricOnly {
		writeError(w, http.StatusBadRequest, "preview and publish_link_metric_only are mutually exclusive")
		return
	}
	sess, err := s.store.GetSession(r.Context(), sessionID)
	if err != nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if !qualityEvaluableStatus(sess.Status) || s.manager.IsRunning(sessionID) || s.manager.IsQueued(sessionID) {
		writeError(w, http.StatusBadRequest, "quality can only be re-evaluated for a terminal, inactive session")
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "quality storage unavailable")
		return
	}
	var current *storage.CrawlQualityResult
	if body.Preview || body.PublishLinkMetricOnly {
		if body.PublishLinkMetricOnly && !isHistoricalLinkMetricSession(*sess) {
			writeError(w, http.StatusBadRequest, "link-metric publication is only available for historical unstamped Full crawls")
			return
		}
		if !isFullCrawlSession(*sess) {
			writeError(w, http.StatusBadRequest, "link-metric evaluation is only available for Full crawls")
			return
		}
		if body.ExpectedEvaluationRevision == "" || body.ExpectedPageRankEvidenceRevision == "" {
			writeError(w, http.StatusBadRequest, "link-metric evaluation requires expected evaluation and PageRank evidence revisions")
			return
		}
		current, err = qs.GetPublishedCrawlQualityResult(r.Context(), sessionID)
	} else {
		current, err = qs.EnsureLegacyQualityImported(r.Context(), sessionID)
	}
	if err != nil {
		if !isNotFoundErr(err) {
			internalError(w, r, err)
			return
		}
		if body.Preview || body.PublishLinkMetricOnly {
			current = nil
		}
	}
	currentRevision := ""
	if current != nil {
		currentRevision = current.EvaluationRevision
	}
	if body.ExpectedEvaluationRevision != "" && body.ExpectedEvaluationRevision != currentRevision {
		if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
			SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
			Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
			PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
			Status: "conflict", OccurredAt: time.Now().UTC(),
		}); auditErr != nil {
			internalError(w, r, auditErr)
			return
		}
		if body.PublishLinkMetricOnly {
			writeLinkMetricPublicationConflict(w)
		} else {
			writeQualityEvaluationConflict(w, body.ExpectedEvaluationRevision, current)
		}
		return
	}
	if !body.Preview && !body.PublishLinkMetricOnly && current != nil && current.Source == qualityLinkMetricPublicationSource &&
		current.EvaluatorRevision == qualityFullLinkedEvaluatorRevision {
		if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
			SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
			Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
			PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
			Status: "rejected", OccurredAt: time.Now().UTC(),
		}); auditErr != nil {
			internalError(w, r, auditErr)
			return
		}
		writeError(w, http.StatusConflict, "ordinary re-evaluation cannot replace an explicitly published v4 result")
		return
	}
	var previewBaseline *storage.CrawlSession
	var previewBaselineQuality *storage.CrawlQualityResult
	if body.Preview || body.PublishLinkMetricOnly {
		previewBaseline, previewBaselineQuality, err = s.pinnedQualityPreviewBaseline(r.Context(), *sess, current)
		if err != nil {
			if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
				SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
				Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
				PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
				Status: "conflict", OccurredAt: time.Now().UTC(),
			}); auditErr != nil {
				internalError(w, r, auditErr)
			} else if body.PublishLinkMetricOnly {
				writeLinkMetricPublicationConflict(w)
			} else {
				writeError(w, http.StatusConflict, "pinned Full baseline binding is unavailable")
			}
			return
		}
	}
	evidence, err := qs.LatestPageRankEvidence(r.Context(), sessionID)
	if !body.Preview && !body.PublishLinkMetricOnly && err != nil && (errors.Is(err, storage.ErrNoFinalizedPageRankEvidence) || isNotFoundErr(err)) {
		opts, optionsErr := s.pageRankOptionsForSession(r.Context(), sessionID)
		if optionsErr != nil {
			internalError(w, r, optionsErr)
			return
		}
		evidence, err = qs.AdoptObservedPageRankEvidence(r.Context(), sessionID, opts)
	}
	if err != nil {
		if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
			SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
			Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
			PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
			Status: "rejected", OccurredAt: time.Now().UTC(),
		}); auditErr != nil {
			internalError(w, r, auditErr)
			return
		}
		if body.PublishLinkMetricOnly {
			writeLinkMetricPublicationConflict(w)
		} else {
			writeError(w, http.StatusConflict, "finalized pagerank evidence is unavailable")
		}
		return
	}
	if evidence == nil || evidence.State != storage.PageRankEvidenceFinalized {
		evidenceRevision := ""
		if evidence != nil {
			evidenceRevision = evidence.AttemptID
		}
		if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
			SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
			Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
			PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
			PageRankEvidenceRevision: evidenceRevision, Status: "conflict", OccurredAt: time.Now().UTC(),
		}); auditErr != nil {
			internalError(w, r, auditErr)
			return
		}
		if body.PublishLinkMetricOnly {
			writeLinkMetricPublicationConflict(w)
		} else {
			writeQualityEvidenceConflict(w, "pagerank_evidence_not_finalized", body.ExpectedPageRankEvidenceRevision, evidence)
		}
		return
	}
	if body.ExpectedPageRankEvidenceRevision != "" && body.ExpectedPageRankEvidenceRevision != evidence.AttemptID {
		if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
			SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
			Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
			PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
			PageRankEvidenceRevision: evidence.AttemptID, Status: "conflict", OccurredAt: time.Now().UTC(),
		}); auditErr != nil {
			internalError(w, r, auditErr)
			return
		}
		if body.PublishLinkMetricOnly {
			writeLinkMetricPublicationConflict(w)
		} else {
			writeQualityEvidenceConflict(w, "pagerank_evidence_revision_conflict", body.ExpectedPageRankEvidenceRevision, evidence)
		}
		return
	}
	if body.Preview || body.PublishLinkMetricOnly {
		storedEvidenceRevision := ""
		if current != nil {
			storedEvidenceRevision = current.PageRankEvidenceRevision
		}
		if storedEvidenceRevision != evidence.AttemptID {
			if auditErr := s.recordQualityAction(r.Context(), qs, storage.CrawlQualityActionEvent{
				SessionID: sessionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
				Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
				PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
				PageRankEvidenceRevision: evidence.AttemptID, Status: "conflict", OccurredAt: time.Now().UTC(),
			}); auditErr != nil {
				internalError(w, r, auditErr)
				return
			}
			if body.PublishLinkMetricOnly {
				writeLinkMetricPublicationConflict(w)
			} else {
				writeQualityEvidenceConflict(w, "pagerank_evidence_revision_conflict", body.ExpectedPageRankEvidenceRevision, evidence)
			}
			return
		}
	}
	actionID := uuid.NewString()
	startedAction := storage.CrawlQualityActionEvent{
		SessionID: sessionID, ActionID: actionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r),
		Reason: body.Reason, ExpectedEvaluationRevision: body.ExpectedEvaluationRevision,
		PreviousEvaluationRevision: currentRevision, ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision,
		PageRankEvidenceRevision: evidence.AttemptID, Status: "started", OccurredAt: time.Now().UTC(),
	}
	if auditErr := s.recordQualityAction(r.Context(), qs, startedAction); auditErr != nil {
		internalError(w, r, auditErr)
		return
	}
	if body.Preview {
		result, evaluateErr := s.evaluateSessionQualityResultWithPinnedBaseline(
			r.Context(), *sess, evidence, "admin_link_metric_preview", previewBaseline, previewBaselineQuality,
		)
		terminalAction := startedAction
		terminalAction.Status = "previewed"
		if evaluateErr != nil {
			terminalAction.Status = "failed"
		}
		if result != nil {
			terminalAction.ResultEvaluationRevision = result.EvaluationRevision
		}
		if auditErr := s.recordQualityAction(r.Context(), qs, terminalAction); auditErr != nil {
			if evaluateErr != nil {
				evaluateErr = fmt.Errorf("quality preview failed: %v; terminal audit failed: %w", evaluateErr, auditErr)
			} else {
				evaluateErr = auditErr
			}
		}
		if evaluateErr != nil {
			internalError(w, r, evaluateErr)
			return
		}
		writeJSON(w, storage.QualityReevaluateResponse{Preview: true, Result: result, Evidence: evidence})
		return
	}
	if body.PublishLinkMetricOnly {
		result, changed, publishErr := s.publishHistoricalLinkMetricQuality(
			r.Context(), *sess, evidence, currentRevision,
		)
		terminalAction := startedAction
		terminalAction.Status = "applied"
		if publishErr != nil {
			terminalAction.Status = "failed"
			if isQualityConflict(publishErr) {
				terminalAction.Status = "conflict"
			}
		}
		if result != nil {
			terminalAction.ResultEvaluationRevision = result.EvaluationRevision
		}
		if auditErr := s.recordQualityAction(r.Context(), qs, terminalAction); auditErr != nil {
			if publishErr != nil {
				publishErr = fmt.Errorf("link-metric publication failed: %v; terminal audit failed: %w", publishErr, auditErr)
			} else {
				publishErr = auditErr
			}
		}
		if publishErr != nil {
			if isQualityConflict(publishErr) {
				writeLinkMetricPublicationConflict(w)
				return
			}
			internalError(w, r, publishErr)
			return
		}
		writeJSON(w, storage.QualityReevaluateResponse{
			PublishLinkMetricOnly: true, Changed: changed, Result: result, Evidence: evidence,
		})
		return
	}
	result, changed, promotionChanged, promotion, err := s.evaluateAndPublishSessionQuality(r.Context(), *sess, evidence, "admin_re_evaluate", currentRevision, body.Reason)
	action := storage.CrawlQualityActionEvent{
		SessionID: sessionID, ActionID: actionID, Action: actionName, Source: "admin_api", Actor: qualityAuditActor(r), Reason: body.Reason,
		ExpectedEvaluationRevision: body.ExpectedEvaluationRevision, PreviousEvaluationRevision: currentRevision,
		ExpectedPageRankEvidenceRevision: body.ExpectedPageRankEvidenceRevision, PageRankEvidenceRevision: evidence.AttemptID,
		Status: "applied", OccurredAt: time.Now().UTC(),
	}
	if result != nil {
		action.ResultEvaluationRevision = result.EvaluationRevision
	}
	if err != nil {
		action.Status = "failed"
	}
	action = sanitizeQualityActionEvent(action)
	if _, auditErr := qs.RecordQualityActionEvent(r.Context(), action); auditErr != nil {
		if err != nil {
			err = fmt.Errorf("quality re-evaluation failed: %v; terminal audit failed: %w", err, auditErr)
		} else {
			err = auditErr
		}
	}
	if err != nil {
		if isQualityConflict(err) {
			latest, _ := qs.GetCrawlQualityResult(r.Context(), sessionID)
			writeQualityEvaluationConflict(w, body.ExpectedEvaluationRevision, latest)
			return
		}
		internalError(w, r, err)
		return
	}
	writeJSON(w, storage.QualityReevaluateResponse{
		Changed: changed, PromotionChanged: promotionChanged, Result: result, Evidence: evidence, Promotion: promotion,
	})
}

func (s *Server) recordQualityAction(ctx context.Context, qs qualityStorage, event storage.CrawlQualityActionEvent) error {
	event = sanitizeQualityActionEvent(event)
	_, err := qs.RecordQualityActionEvent(ctx, event)
	return err
}

func (s *Server) pinnedQualityPreviewBaseline(ctx context.Context, session storage.CrawlSession, current *storage.CrawlQualityResult) (*storage.CrawlSession, *storage.CrawlQualityResult, error) {
	if session.ProjectID == nil || current == nil || current.SessionID != session.ID || current.ProjectID != *session.ProjectID ||
		!current.IsFullCrawl || current.BaselineSessionID == "" || current.BaselineSessionID == session.ID || current.BaselineEvaluationRevision == "" {
		return nil, nil, fmt.Errorf("published evaluation has no pinned Full baseline")
	}
	baseline, err := s.store.GetSession(ctx, current.BaselineSessionID)
	if err != nil {
		return nil, nil, fmt.Errorf("reading pinned baseline session: %w", err)
	}
	if baseline == nil || baseline.ID != current.BaselineSessionID || baseline.ProjectID == nil ||
		*baseline.ProjectID != *session.ProjectID || !isFullCrawlSession(*baseline) {
		return nil, nil, fmt.Errorf("pinned baseline session identity is not a trusted Full session")
	}
	qs, ok := s.qualityStore()
	if !ok {
		return nil, nil, fmt.Errorf("quality storage unavailable")
	}
	quality, err := qs.GetCrawlQualityEvaluation(ctx, current.BaselineSessionID, current.BaselineEvaluationRevision)
	if err != nil {
		return nil, nil, fmt.Errorf("reading pinned baseline evaluation: %w", err)
	}
	if quality == nil || quality.SessionID != baseline.ID || quality.ProjectID != *session.ProjectID ||
		quality.EvaluationRevision != current.BaselineEvaluationRevision || !quality.IsFullCrawl || !quality.Trusted || quality.Stale ||
		!supportedQualityEvaluatorRevision(true, quality.EvaluatorRevision) {
		return nil, nil, fmt.Errorf("pinned baseline evaluation identity is not a trusted Full revision")
	}
	return baseline, quality, nil
}

func (s *Server) publishHistoricalLinkMetricQuality(ctx context.Context, session storage.CrawlSession, evidence *storage.PageRankEvidence, expectedRevision string) (*storage.CrawlQualityResult, bool, error) {
	if session.ProjectID == nil || *session.ProjectID == "" || !isHistoricalLinkMetricSession(session) {
		return nil, false, fmt.Errorf("%w: only historical unstamped Full sessions can publish link-metric quality", errLinkMetricPublicationConflict)
	}
	lock := qualityPromotionLock(*session.ProjectID)
	lock.Lock()
	defer lock.Unlock()
	launchGate := manualProjectLaunchGate(*session.ProjectID)
	launchGate.Lock()
	defer launchGate.Unlock()
	lockedSession, eligible, err := s.lockedHistoricalLinkMetricSession(ctx, session.ID, *session.ProjectID)
	if err != nil {
		return nil, false, err
	}
	if !eligible {
		return nil, false, fmt.Errorf("%w: session is no longer terminal and inactive", errLinkMetricPublicationConflict)
	}
	session = lockedSession
	if err := s.validateHistoricalLinkMetricPublicationTarget(ctx, session); err != nil {
		return nil, false, err
	}
	settings, err := s.keyStore.GetProjectQualitySettings(*session.ProjectID)
	if err != nil {
		return nil, false, err
	}
	if settings == nil || !settings.Enabled {
		return nil, false, fmt.Errorf("%w: quality gate is disabled", errLinkMetricPublicationConflict)
	}
	qs, ok := s.qualityStore()
	if !ok {
		return nil, false, fmt.Errorf("quality storage unavailable")
	}
	current, err := qs.GetPublishedCrawlQualityResult(ctx, session.ID)
	if err != nil {
		if isNotFoundErr(err) {
			return nil, false, fmt.Errorf("%w: current quality evaluation is unavailable", errLinkMetricPublicationConflict)
		}
		return nil, false, err
	}
	if current == nil || current.EvaluationRevision != expectedRevision || current.PageRankEvidenceRevision != evidence.AttemptID {
		return nil, false, fmt.Errorf("%w: current quality or PageRank evidence changed", errLinkMetricPublicationConflict)
	}
	baseline, baselineQuality, err := s.pinnedQualityPreviewBaseline(ctx, session, current)
	if err != nil {
		return nil, false, fmt.Errorf("%w: pinned baseline binding is unavailable", errLinkMetricPublicationConflict)
	}
	result, err := s.evaluateSessionQualityResultWithPinnedBaseline(ctx, session, evidence, qualityLinkMetricPublicationSource, baseline, baselineQuality)
	if err != nil {
		return nil, false, err
	}
	if err := s.validateQualityPublicationRules(session, result); err != nil {
		return nil, false, err
	}
	changed, published, err := qs.PublishCrawlQualityEvaluationWithLatestPageRankEvidence(ctx, *result, expectedRevision)
	if err != nil {
		return nil, false, err
	}
	return published, changed, nil
}

func (s *Server) lockedHistoricalLinkMetricSession(ctx context.Context, sessionID, projectID string) (storage.CrawlSession, bool, error) {
	var empty storage.CrawlSession
	if s.manager == nil {
		return empty, false, fmt.Errorf("%w: crawl manager state is unavailable", errLinkMetricPublicationConflict)
	}
	session, err := s.store.GetSession(ctx, sessionID)
	if err != nil {
		if isNotFoundErr(err) {
			return empty, false, fmt.Errorf("%w: session no longer exists", errLinkMetricPublicationConflict)
		}
		return empty, false, err
	}
	if session == nil || session.ID != sessionID || session.ProjectID == nil || *session.ProjectID != projectID ||
		!isHistoricalLinkMetricSession(*session) || !qualityEvaluableStatus(session.Status) ||
		s.manager.IsRunning(sessionID) || s.manager.IsQueued(sessionID) {
		return empty, false, nil
	}
	activeIDs := append(s.manager.QueuedSessions(), s.manager.ActiveSessions()...)
	seen := make(map[string]struct{}, len(activeIDs))
	for _, activeID := range activeIDs {
		if _, exists := seen[activeID]; exists {
			continue
		}
		seen[activeID] = struct{}{}
		other, err := s.store.GetSession(ctx, activeID)
		if err != nil {
			if isNotFoundErr(err) {
				return empty, false, fmt.Errorf("%w: active crawl session cannot be resolved", errLinkMetricPublicationConflict)
			}
			return empty, false, err
		}
		if other == nil {
			return empty, false, fmt.Errorf("%w: active crawl session cannot be resolved", errLinkMetricPublicationConflict)
		}
		if other.ProjectID != nil && *other.ProjectID == projectID && isFullCrawlSession(*other) {
			return empty, false, nil
		}
	}
	return *session, true, nil
}

func (s *Server) validateHistoricalLinkMetricPublicationTarget(ctx context.Context, session storage.CrawlSession) error {
	if session.ProjectID == nil || *session.ProjectID == "" || !isHistoricalLinkMetricSession(session) {
		return fmt.Errorf("%w: session has no project", errLinkMetricPublicationConflict)
	}
	cs, ok := s.currentSnapshotStore()
	if !ok {
		return fmt.Errorf("%w: current snapshot authority is unavailable", errLinkMetricPublicationConflict)
	}
	snapshot, err := cs.GetPublishedProjectCurrentSnapshot(ctx, *session.ProjectID)
	if err != nil {
		if isNotFoundErr(err) {
			return fmt.Errorf("%w: no published current snapshot exists", errLinkMetricPublicationConflict)
		}
		if errors.Is(err, storage.ErrCurrentSnapshotBindingConflict) {
			return fmt.Errorf("%w: published current snapshot binding is malformed", errLinkMetricPublicationConflict)
		}
		return err
	}
	if snapshot == nil || snapshot.ProjectID != *session.ProjectID || snapshotReferencesQualitySession(*snapshot, session.ID) ||
		!completePublishedSnapshotBinding(*snapshot) || !qualitySessionPrecedesSnapshotWatermark(session, *snapshot) {
		return fmt.Errorf("%w: session is current snapshot authority or is not superseded", errLinkMetricPublicationConflict)
	}
	sessions, err := s.store.ListSessions(ctx, *session.ProjectID)
	if err != nil {
		return err
	}
	for _, other := range sessions {
		if other.ID == session.ID || other.ProjectID == nil || *other.ProjectID != *session.ProjectID || !isFullCrawlSession(other) {
			continue
		}
		if other.StartedAt.After(session.StartedAt) || (other.StartedAt.Equal(session.StartedAt) && other.ID > session.ID) {
			return fmt.Errorf("%w: a newer Full session exists", errLinkMetricPublicationConflict)
		}
	}
	return nil
}

func completePublishedSnapshotBinding(snapshot storage.ProjectCurrentSnapshot) bool {
	if snapshot.SourceStartedAt.IsZero() || snapshot.ContentWatermarkStartedAt.IsZero() || snapshot.QualityPromotionStatus != "applied" ||
		snapshot.QualityBaselineSessionID != snapshot.SourceSessionID ||
		snapshot.QualityEvaluatorRevision == "" || snapshot.QualityRulesRevision == "" {
		return false
	}
	for _, id := range []string{
		snapshot.SourceSessionID, snapshot.ContentWatermarkSessionID, snapshot.CurrentSessionID,
		snapshot.BaselineSessionID, snapshot.QualityBaselineSessionID,
		snapshot.QualityEvaluationRevision, snapshot.BaselineQualityEvaluationRevision, snapshot.PageRankEvidenceRevision,
	} {
		if _, err := uuid.Parse(id); err != nil {
			return false
		}
	}
	return true
}

func qualitySessionPrecedesSnapshotWatermark(session storage.CrawlSession, snapshot storage.ProjectCurrentSnapshot) bool {
	if session.StartedAt.IsZero() || snapshot.ContentWatermarkStartedAt.IsZero() || session.ID == "" || snapshot.ContentWatermarkSessionID == "" {
		return false
	}
	candidateID, candidateErr := uuid.Parse(session.ID)
	watermarkID, watermarkErr := uuid.Parse(snapshot.ContentWatermarkSessionID)
	if candidateErr != nil || watermarkErr != nil {
		return false
	}
	if session.StartedAt.Before(snapshot.ContentWatermarkStartedAt) {
		return true
	}
	return session.StartedAt.Equal(snapshot.ContentWatermarkStartedAt) && candidateID.String() < watermarkID.String()
}

func snapshotReferencesQualitySession(snapshot storage.ProjectCurrentSnapshot, sessionID string) bool {
	return snapshot.SourceSessionID == sessionID || snapshot.ContentWatermarkSessionID == sessionID ||
		snapshot.CurrentSessionID == sessionID || snapshot.BaselineSessionID == sessionID ||
		snapshot.QualityBaselineSessionID == sessionID || snapshot.LastDeltaSessionID == sessionID
}

func (s *Server) validateQualityPublicationRules(session storage.CrawlSession, result *storage.CrawlQualityResult) error {
	if result == nil || session.ProjectID == nil || *session.ProjectID == "" {
		return fmt.Errorf("%w: quality publication inputs are incomplete", errLinkMetricPublicationConflict)
	}
	rulesRevision, err := s.currentQualityRulesRevision(*session.ProjectID)
	if err != nil {
		return err
	}
	if rulesRevision != result.RulesRevision {
		return fmt.Errorf("%w: quality rules changed before publication", errLinkMetricPublicationConflict)
	}
	return nil
}

func isPublishedLinkMetricOnlyEvaluation(session storage.CrawlSession, result *storage.CrawlQualityResult) bool {
	return result != nil && result.SessionID == session.ID && session.ProjectID != nil && result.ProjectID == *session.ProjectID &&
		isHistoricalLinkMetricSession(session) && result.IsFullCrawl && result.Source == qualityLinkMetricPublicationSource &&
		result.EvaluatorRevision == qualityFullLinkedEvaluatorRevision
}

func (s *Server) currentSnapshotReferencesQualitySession(ctx context.Context, projectID, sessionID string) (bool, error) {
	cs, ok := s.currentSnapshotStore()
	if !ok {
		return true, nil
	}
	snapshot, err := cs.GetPublishedProjectCurrentSnapshot(ctx, projectID)
	if err != nil {
		if isNotFoundErr(err) {
			return true, nil
		}
		return false, err
	}
	if snapshot == nil {
		return true, nil
	}
	return snapshotReferencesQualitySession(*snapshot, sessionID), nil
}

func qualityAuditActor(r *http.Request) string {
	auth := apikeys.FromContext(r.Context())
	if auth == nil {
		return "local"
	}
	switch auth.Method {
	case "session":
		if auth.Username != "" {
			return sanitizeQualityAuditActor("session:" + auth.Username)
		}
		return "session"
	case "apikey":
		return sanitizeQualityAuditActor("apikey:" + auth.KeyType)
	case "basic":
		return "basic"
	default:
		return "authenticated"
	}
}

func writeQualityEvaluationConflict(w http.ResponseWriter, expected string, current *storage.CrawlQualityResult) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": "evaluation_revision_conflict", "expected_revision": expected, "current_quality": current,
	})
}

func writeQualityEvidenceConflict(w http.ResponseWriter, code, expected string, evidence *storage.PageRankEvidence) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": code, "expected_revision": expected, "current_evidence": evidence,
	})
}

func writeLinkMetricPublicationConflict(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, "link_metric_publication_conflict")
}

func isQualityConflict(err error) bool {
	var conflict *storage.QualityEvaluationConflictError
	var evidenceConflict *storage.QualityPageRankEvidenceConflictError
	return errors.As(err, &conflict) || errors.As(err, &evidenceConflict) || errors.Is(err, errLinkMetricPublicationConflict)
}

func (s *Server) handleProjectCurrentSnapshot(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	cs, ok := s.currentSnapshotStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "current snapshot storage unavailable")
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		writeError(w, http.StatusNotImplemented, "quality storage unavailable")
		return
	}
	snap, err := cs.GetProjectCurrentSnapshot(r.Context(), projectID)
	if err != nil {
		if errors.Is(err, storage.ErrCurrentSnapshotBindingConflict) {
			writeCurrentSnapshotBindingConflict(w, "current_snapshot_binding_incomplete", nil, nil, nil)
			return
		}
		if isNotFoundErr(err) {
			snap, err = s.initializeCurrentSnapshotFromTrustedBaseline(r.Context(), projectID, cs)
			if err != nil {
				writeError(w, http.StatusConflict, err.Error())
				return
			}
			writeJSON(w, snap)
			return
		}
		internalError(w, r, err)
		return
	}
	if _, err := s.store.GetSession(r.Context(), snap.CurrentSessionID); err != nil {
		snap, err = s.initializeCurrentSnapshotFromTrustedBaseline(r.Context(), projectID, cs)
		if err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeJSON(w, snap)
		return
	}
	if _, err := s.store.GetSession(r.Context(), snap.BaselineSessionID); err != nil {
		writeError(w, http.StatusConflict, "current snapshot baseline is missing; reconcile a trusted bound baseline")
		return
	}
	if snap.QualityEvaluationRevision == "" || snap.PageRankEvidenceRevision == "" || snap.QualityPromotionStatus != "applied" {
		writeCurrentSnapshotBindingConflict(w, "current_snapshot_binding_incomplete", snap, nil, nil)
		return
	}
	quality, evidence, err := cs.ValidateProjectCurrentSnapshotBinding(r.Context(), *snap)
	if err != nil {
		if errors.Is(err, storage.ErrCurrentSnapshotBindingConflict) {
			writeCurrentSnapshotBindingConflict(w, "current_snapshot_binding_stale", snap, quality, evidence)
			return
		}
		internalError(w, r, err)
		return
	}
	quality = s.deriveCurrentQualityReadState(r.Context(), qs, quality)
	if quality == nil || quality.Stale || !quality.Trusted {
		writeCurrentSnapshotBindingConflict(w, "current_snapshot_binding_stale", snap, quality, evidence)
		return
	}
	writeJSON(w, snap)
}

func writeCurrentSnapshotBindingConflict(w http.ResponseWriter, code string, snap *storage.ProjectCurrentSnapshot, quality *storage.CrawlQualityResult, evidence *storage.PageRankEvidence) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": code, "current_snapshot": snap, "current_quality": quality, "current_evidence": evidence,
	})
}

func (s *Server) initializeCurrentSnapshotFromTrustedBaseline(ctx context.Context, projectID string, cs currentSnapshotStorage) (*storage.ProjectCurrentSnapshot, error) {
	lock := qualityPromotionLock(projectID)
	lock.Lock()
	defer lock.Unlock()
	qs, ok := s.qualityStore()
	if !ok {
		return nil, fmt.Errorf("baseline_required: quality storage unavailable")
	}
	baseline, err := qs.LatestTrustedFullCrawlSession(ctx, projectID, "")
	if err != nil {
		return nil, fmt.Errorf("baseline_required: no trusted full-crawl baseline exists; run a full crawl before using current snapshot")
	}
	quality, err := qs.GetCrawlQualityResult(ctx, baseline.ID)
	quality = s.deriveCurrentQualityReadState(ctx, qs, quality)
	if err != nil || quality == nil || quality.Stale || !quality.Trusted || quality.EvaluationRevision == "" || quality.PageRankEvidenceRevision == "" {
		return nil, fmt.Errorf("baseline_required: trusted baseline has no bound quality and PageRank evidence")
	}
	binding := storage.CrawlQualityPromotionEvent{
		ProjectID: projectID, SessionID: baseline.ID, EvaluationRevision: quality.EvaluationRevision,
		PageRankEvidenceRevision: quality.PageRankEvidenceRevision, BaselineSessionID: baseline.ID,
		BaselineEvaluationRevision: quality.EvaluationRevision, EvaluatorRevision: quality.EvaluatorRevision,
		RulesRevision: quality.RulesRevision, Status: "started", Reason: "lazy current snapshot initialization",
	}
	if _, _, recordErr := recordQualityPromotion(ctx, qs, binding); recordErr != nil {
		return nil, fmt.Errorf("recording current snapshot initialization start: %w", recordErr)
	}
	snap, err := cs.InitializeProjectCurrentSnapshot(ctx, projectID, baseline.ID, binding)
	if err != nil {
		binding.Status = "failed"
		binding.Detail = sanitizeQualityAuditDetail(err.Error())
		binding.OccurredAt = time.Now().UTC()
		if _, _, recordErr := recordQualityPromotion(ctx, qs, binding); recordErr != nil {
			return nil, fmt.Errorf("current snapshot initialization failed: %v; recording failure: %w", err, recordErr)
		}
		return nil, err
	}
	binding.Status = "applied"
	binding.Detail = "current snapshot initialized from trusted bound baseline"
	binding.OccurredAt = time.Now().UTC()
	if _, _, recordErr := recordQualityPromotion(ctx, qs, binding); recordErr != nil {
		return nil, fmt.Errorf("recording current snapshot initialization result: %w", recordErr)
	}
	return snap, nil
}

func (s *Server) startQualityScheduler() {
	if s.keyStore == nil || s.store == nil {
		return
	}
	s.qualitySchedulerMu.Lock()
	if s.qualitySchedulerCancel != nil {
		s.qualitySchedulerMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.qualitySchedulerCancel = cancel
	s.qualitySchedulerMu.Unlock()
	go s.runQualityScheduler(ctx)
}

func (s *Server) stopQualityScheduler() {
	s.qualitySchedulerMu.Lock()
	defer s.qualitySchedulerMu.Unlock()
	if s.qualitySchedulerCancel != nil {
		s.qualitySchedulerCancel()
		s.qualitySchedulerCancel = nil
	}
}

func (s *Server) runQualityScheduler(ctx context.Context) {
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.evaluateMissingQuality(ctx, 20)
			timer.Reset(time.Minute)
		}
	}
}

func (s *Server) evaluateMissingQuality(ctx context.Context, limit int) {
	if limit <= 0 {
		return
	}
	now := s.qualitySchedulerTime()
	if s.qualitySchedulerBackoffActive(now) {
		return
	}
	// The manager retains an engine through PageRank finalization. Avoiding any
	// reconciliation while it is active keeps the heaviest ClickHouse reads apart.
	if s.manager != nil && len(s.manager.ActiveSessions()) > 0 {
		return
	}
	qs, ok := s.qualityStore()
	if !ok {
		return
	}
	sessions, err := s.store.ListSessions(ctx)
	if err != nil {
		s.backOffQualitySchedulerForMemoryError(err)
		return
	}
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].StartedAt.Equal(sessions[j].StartedAt) {
			return sessions[i].ID > sessions[j].ID
		}
		return sessions[i].StartedAt.After(sessions[j].StartedAt)
	})
	if len(sessions) == 0 {
		s.setQualitySchedulerCursor(0)
		return
	}
	start := s.qualitySchedulerStart(len(sessions))
	maxScanned := limit * 10
	if maxScanned < 20 {
		maxScanned = 20
	}
	if maxScanned > len(sessions) {
		maxScanned = len(sessions)
	}
	done := 0
	scanned := 0
	for scanned < maxScanned && done < limit && ctx.Err() == nil {
		sess := sessions[(start+scanned)%len(sessions)]
		scanned++
		if sess.ProjectID == nil || !qualityEvaluableStatus(sess.Status) {
			continue
		}
		previous, importErr := qs.EnsureLegacyQualityImported(ctx, sess.ID)
		if importErr != nil && !isNotFoundErr(importErr) {
			applog.Warnf("server", "quality legacy import failed for session %s: %v", sess.ID, importErr)
			if s.backOffQualitySchedulerForMemoryError(importErr) {
				return
			}
			continue
		}
		evidence, evidenceErr := qs.LatestPageRankEvidence(ctx, sess.ID)
		if evidenceErr != nil && (errors.Is(evidenceErr, storage.ErrNoFinalizedPageRankEvidence) || isNotFoundErr(evidenceErr)) {
			opts, optsErr := s.pageRankOptionsForSession(ctx, sess.ID)
			if optsErr != nil {
				if s.backOffQualitySchedulerForMemoryError(optsErr) {
					return
				}
			} else {
				evidence, evidenceErr = qs.AdoptObservedPageRankEvidence(ctx, sess.ID, opts)
			}
		}
		if evidenceErr != nil {
			applog.Warnf("server", "quality pagerank evidence unavailable for session %s: %v", sess.ID, evidenceErr)
			if s.backOffQualitySchedulerForMemoryError(evidenceErr) {
				return
			}
			continue
		}
		expectedRevision := ""
		if previous != nil {
			expectedRevision = previous.EvaluationRevision
		}
		_, changed, promotionChanged, _, err := s.evaluateAndPublishSessionQuality(ctx, sess, evidence, "scheduler", expectedRevision, "scheduler reconciliation")
		if err != nil {
			applog.Warnf("server", "quality evaluation failed for session %s: %v", sess.ID, err)
			if s.backOffQualitySchedulerForMemoryError(err) {
				return
			}
		}
		if changed || promotionChanged {
			done++
		}
	}
	s.setQualitySchedulerCursor((start + scanned) % len(sessions))
}

func (s *Server) qualitySchedulerTime() time.Time {
	if s.qualitySchedulerNow != nil {
		return s.qualitySchedulerNow().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) qualitySchedulerBackoffActive(now time.Time) bool {
	s.qualitySchedulerMu.Lock()
	defer s.qualitySchedulerMu.Unlock()
	if s.qualitySchedulerBackoffUntil.After(now) {
		return true
	}
	s.qualitySchedulerBackoffUntil = time.Time{}
	return false
}

func (s *Server) backOffQualitySchedulerForMemoryError(err error) bool {
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "code: 241") {
		return false
	}
	until := s.qualitySchedulerTime().Add(qualitySchedulerMemoryBackoff)
	s.qualitySchedulerMu.Lock()
	if until.After(s.qualitySchedulerBackoffUntil) {
		s.qualitySchedulerBackoffUntil = until
	}
	s.qualitySchedulerMu.Unlock()
	applog.Warnf("server", "quality scheduler paused until %s after ClickHouse memory limit: %v", until.Format(time.RFC3339), err)
	return true
}

func (s *Server) qualitySchedulerStart(total int) int {
	if total <= 0 {
		return 0
	}
	s.qualitySchedulerMu.Lock()
	defer s.qualitySchedulerMu.Unlock()
	if s.qualitySchedulerCursorInitialized {
		return s.qualitySchedulerCursor % total
	}
	now := s.qualitySchedulerTime()
	// A time-derived initial offset prevents a process restart from repeatedly
	// pinning bounded scans to the newest sessions. Subsequent passes use the
	// in-memory cursor, while independent restarts still advance each minute.
	minute := now.Unix() / int64(time.Minute/time.Second)
	if minute < 0 {
		minute = -minute
	}
	return int(minute % int64(total))
}

func (s *Server) setQualitySchedulerCursor(cursor int) {
	s.qualitySchedulerMu.Lock()
	s.qualitySchedulerCursor = cursor
	s.qualitySchedulerCursorInitialized = true
	s.qualitySchedulerMu.Unlock()
}

func qualityEvaluableStatus(status string) bool {
	return status == "completed" || status == "completed_with_errors"
}

func (s *Server) evaluateSessionQuality(ctx context.Context, sess storage.CrawlSession) (*storage.CrawlQualityResult, error) {
	qs, ok := s.qualityStore()
	if !ok {
		return nil, fmt.Errorf("quality storage unavailable")
	}
	evidence, err := qs.LatestPageRankEvidence(ctx, sess.ID)
	if err != nil && (errors.Is(err, storage.ErrNoFinalizedPageRankEvidence) || isNotFoundErr(err)) {
		opts, optsErr := s.pageRankOptionsForSession(ctx, sess.ID)
		if optsErr != nil {
			return nil, optsErr
		}
		evidence, err = qs.AdoptObservedPageRankEvidence(ctx, sess.ID, opts)
	}
	if err != nil {
		return nil, err
	}
	previous, _ := qs.EnsureLegacyQualityImported(ctx, sess.ID)
	expected := ""
	if previous != nil {
		expected = previous.EvaluationRevision
	}
	result, _, _, _, err := s.evaluateAndPublishSessionQuality(ctx, sess, evidence, "scheduler", expected, "scheduler reconciliation")
	return result, err
}

func (s *Server) evaluateSessionQualityResult(ctx context.Context, sess storage.CrawlSession, evidence *storage.PageRankEvidence, source string) (*storage.CrawlQualityResult, error) {
	return s.evaluateSessionQualityResultWithRevision(ctx, sess, evidence, source, "")
}

func (s *Server) evaluateSessionQualityResultWithRevision(ctx context.Context, sess storage.CrawlSession, evidence *storage.PageRankEvidence, source, evaluatorRevision string) (*storage.CrawlQualityResult, error) {
	return s.evaluateSessionQualityResultWithBaseline(ctx, sess, evidence, source, evaluatorRevision, nil, nil)
}

func (s *Server) evaluateSessionQualityResultWithPinnedBaseline(ctx context.Context, sess storage.CrawlSession, evidence *storage.PageRankEvidence, source string, baseline *storage.CrawlSession, baselineQuality *storage.CrawlQualityResult) (*storage.CrawlQualityResult, error) {
	return s.evaluateSessionQualityResultWithBaseline(ctx, sess, evidence, source, qualityFullLinkedEvaluatorRevision, baseline, baselineQuality)
}

func (s *Server) evaluateSessionQualityResultWithBaseline(ctx context.Context, sess storage.CrawlSession, evidence *storage.PageRankEvidence, source, evaluatorRevision string, pinnedBaseline *storage.CrawlSession, pinnedBaselineQuality *storage.CrawlQualityResult) (*storage.CrawlQualityResult, error) {
	qs, ok := s.qualityStore()
	if !ok {
		return nil, fmt.Errorf("quality storage unavailable")
	}
	if sess.ProjectID == nil || *sess.ProjectID == "" {
		return nil, fmt.Errorf("session has no project")
	}
	projectID := *sess.ProjectID
	settings, err := s.keyStore.GetProjectQualitySettings(projectID)
	if err != nil {
		return nil, err
	}
	canaries, err := s.keyStore.ListProjectCanaries(projectID)
	if err != nil {
		return nil, err
	}
	isFull := isFullCrawlSession(sess)
	if evaluatorRevision == "" {
		evaluatorRevision = expectedQualityEvaluatorRevisionForSession(isFull, sess.Config)
	}
	now := time.Now().UTC()
	result := storage.CrawlQualityResult{
		SessionID:   sess.ID,
		ProjectID:   projectID,
		Status:      "trusted",
		Score:       100,
		Trusted:     true,
		IsFullCrawl: isFull,
		Summary:     "Crawl data is trusted.",
		EvaluatedAt: now,
		Metrics:     map[string]interface{}{},
		Source:      source, EvaluatorRevision: evaluatorRevision,
	}
	if pinnedBaseline != nil {
		result.BaselineSessionID = pinnedBaseline.ID
		if pinnedBaselineQuality != nil {
			result.BaselineEvaluationRevision = pinnedBaselineQuality.EvaluationRevision
		}
	}
	applyPageRankEvidence(&result, evidence)
	if evidence == nil || evidence.State != storage.PageRankEvidenceFinalized || evidence.PredicateVersion != storage.PageRankEligiblePredicateVersion {
		result.Status = "untrusted"
		result.Score = 0
		result.Trusted = false
		result.Stale = true
		staleReason := "pagerank_evidence_not_finalized"
		if evidence != nil && evidence.State == storage.PageRankEvidenceFinalized {
			staleReason = "pagerank_predicate_version_changed"
		}
		result.StaleReasons = []string{staleReason}
		result.Summary = "Crawl data is untrusted because current finalized PageRank evidence is unavailable."
		result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "error", staleReason, result.Summary, "pagerank_evidence", 0, 1, 1, true, now))
		return finalizeQualityRevision(sess, *settings, canaries, &result)
	}
	var current *storage.CrawlQualityMetrics
	if isFull {
		current, err = qs.CrawlQualityMetrics(ctx, sess.ID, settings.PageRankTopN)
		if err != nil || current == nil {
			return rejectFullCrawlWithMissingMetrics(sess, *settings, canaries, result, "full_metrics_unavailable", now)
		}
		if current.SuccessfulHTMLPages == 0 {
			return rejectFullCrawlWithNoSuccessfulHTMLPages(sess, *settings, canaries, result, current, now)
		}
	}
	if !settings.Enabled {
		result.Status = "warning"
		result.Score = 100
		result.Trusted = true
		result.Summary = "Quality gate is disabled for this project."
		result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "info", "quality_disabled", "Quality gate is disabled for this project.", "", 0, 0, 0, false, now))
		return finalizeQualityRevision(sess, *settings, canaries, &result)
	}
	if !isFull {
		if sess.Status == "completed_with_errors" {
			result.Status = "untrusted"
			result.Score = 50
			result.Trusted = false
			result.Summary = "Daily Delta completed with storage errors and was not promoted to current snapshot."
			result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "error", "partial_crawl_errors", result.Summary, "", 0, 0, 0, true, now))
			return finalizeQualityRevision(sess, *settings, canaries, &result)
		}
		result.IsFullCrawl = false
		result.Metrics["pages_crawled"] = sess.PagesCrawled
		result.Metrics["planned_pages"] = crawlConfigDeltaPlannedPages(sess.Config)
		plan := crawlConfigDeltaPlan(sess.Config)
		if plan != nil {
			addDeltaPlanMetrics(result.Metrics, plan)
		}
		result.Findings = append(result.Findings, s.bindDeltaQualityBaseline(ctx, qs, sess, projectID, plan, &result, now)...)
		current, err := qs.CrawlQualityMetrics(ctx, sess.ID, settings.PageRankTopN)
		if err != nil || current == nil {
			result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "error", "delta_metrics_unavailable", "Daily Delta quality metrics could not be loaded.", "delta_metrics", 0, 1, 1, true, now))
		} else {
			result.Metrics["status_5xx"] = current.Status5xx
			result.Metrics["status_404"] = current.Status404
			addFinal5xxMetrics(result.Metrics, current, settings.DeltaStatus5xxPercent, settings.DeltaStatus5xxMinPages)
		}
		result.Findings = append(result.Findings, s.evaluateDeltaPromotionGate(ctx, qs, sess, projectID, *settings, current, now)...)
		score := 90
		blocking := false
		for _, finding := range result.Findings {
			switch finding.Severity {
			case "error":
				score -= 30
			case "warning":
				score -= 10
			}
			if finding.Blocking {
				blocking = true
			}
		}
		if score < 0 {
			score = 0
		}
		result.Score = uint8(score)
		if blocking || score < settings.UntrustedScoreBelow {
			result.Status = "untrusted"
			result.Trusted = false
			result.Summary = "Daily Delta was not promoted: delta quality gate failed."
		} else {
			result.Status = "warning"
			result.Trusted = true
			result.Summary = "Daily Delta passed promotion gates and is eligible for current snapshot promotion, but not as a full-crawl baseline."
		}
		result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "warning", "partial_crawl", "Daily Delta is not eligible as a full-crawl baseline.", "", 0, 0, 0, false, now))
		return finalizeQualityRevision(sess, *settings, canaries, &result)
	}

	result.Metrics["html_pages"] = current.HTMLPages
	result.Metrics["internal_links"] = current.InternalLinks
	linkMetricName := "internal_links"
	currentLinkCount := current.InternalLinks
	if result.EvaluatorRevision == qualityFullLinkedEvaluatorRevision {
		linkedDestinations, linkErr := qs.DistinctSuccessfulLinkedHTMLDestinations(ctx, sess.ID)
		if linkErr != nil {
			return nil, fmt.Errorf("counting current linked HTML destinations: %w", linkErr)
		}
		linkMetricName, currentLinkCount = "linked_html_destinations", linkedDestinations
		result.Metrics[linkMetricName] = linkedDestinations
	}
	result.Metrics["status_404"] = current.Status404
	result.Metrics["status_5xx"] = current.Status5xx
	addFinal5xxMetrics(result.Metrics, current, settings.Status5xxPercent, settings.Status5xxMinDelta)
	result.Findings = append(result.Findings, final5xxFindings(sess, projectID, current, settings.Status5xxPercent, settings.Status5xxMinDelta, false, now)...)
	result.Metrics["noindex"] = current.Noindex
	result.Metrics["redirects"] = current.Redirects
	result.Metrics["canonical_mismatch"] = current.CanonicalMismatch
	result.Metrics["pagerank_zero_top_pages"] = current.PageRankZeroTopPages
	if evidence != nil && evidence.State == storage.PageRankEvidenceFinalized {
		result.Metrics["pagerank_eligible_pages"] = evidence.EligiblePageCount
		result.Metrics["pagerank_positive_pages"] = evidence.PositivePageCount
		result.Metrics["pagerank_zero_pages"] = evidence.ZeroPageCount
	}

	result.Findings = append(result.Findings, s.evaluateCanaries(ctx, qs, sess.ID, projectID, canaries, now)...)

	baseline := pinnedBaseline
	if baseline == nil {
		baseline, err = qs.LatestTrustedFullCrawlSession(ctx, projectID, sess.ID)
	}
	if err != nil {
		if !isNotFoundErr(err) {
			return nil, err
		}
		result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "info", "no_trusted_baseline", "No trusted full-crawl baseline exists yet; this session can become the initial baseline if canaries pass.", "", 0, 0, 0, false, now))
	} else {
		result.BaselineSessionID = baseline.ID
		if pinnedBaselineQuality != nil {
			result.BaselineEvaluationRevision = pinnedBaselineQuality.EvaluationRevision
		} else if baselineQuality, qualityErr := qs.GetCrawlQualityResult(ctx, baseline.ID); qualityErr == nil {
			result.BaselineEvaluationRevision = baselineQuality.EvaluationRevision
		}
		baselineMetrics, err := qs.CrawlQualityMetrics(ctx, baseline.ID, settings.PageRankTopN)
		if err != nil || baselineMetrics == nil {
			return rejectFullCrawlWithMissingMetrics(sess, *settings, canaries, result, "baseline_metrics_unavailable", now)
		}
		baselineLinkCount := baselineMetrics.InternalLinks
		if result.EvaluatorRevision == qualityFullLinkedEvaluatorRevision {
			baselineLinkCount, err = qs.DistinctSuccessfulLinkedHTMLDestinations(ctx, baseline.ID)
			if err != nil {
				return nil, fmt.Errorf("counting baseline linked HTML destinations: %w", err)
			}
			result.Metrics["baseline_linked_html_destinations"] = baselineLinkCount
		}
		result.Findings = append(result.Findings, compareQualityMetricsWithLinkMetric(
			sess.ID, projectID, current, baselineMetrics, linkMetricName,
			currentLinkCount, baselineLinkCount, *settings, now,
		)...)
		result.Findings = append(result.Findings, s.evaluatePageRankOverlap(ctx, qs, sess.ID, projectID, baseline.ID, *settings, now)...)
		if crawlConfigSignature(sess.Config) != crawlConfigSignature(baseline.Config) {
			result.Findings = append(result.Findings, qualityFinding(sess.ID, projectID, "warning", "crawl_config_changed", "Crawl configuration differs from the trusted baseline; compare coverage with caution.", "", 0, 0, 0, false, now))
		}
	}

	score := 100
	blocking := false
	for _, finding := range result.Findings {
		switch finding.Severity {
		case "error":
			score -= 25
		case "warning":
			score -= 10
		}
		if finding.Blocking {
			blocking = true
		}
	}
	if score < 0 {
		score = 0
	}
	result.Score = uint8(score)
	switch {
	case blocking || score < settings.UntrustedScoreBelow:
		result.Status = "untrusted"
		result.Trusted = false
		result.Summary = "Crawl Observer data stale/untrusted: blocking data-quality findings were detected."
	case score < settings.MinTrustedScore:
		result.Status = "warning"
		result.Trusted = true
		result.Summary = "Crawl data is usable with warnings."
	default:
		result.Status = "trusted"
		result.Trusted = true
		result.Summary = "Crawl data is trusted."
	}
	return finalizeQualityRevision(sess, *settings, canaries, &result)
}

func rejectFullCrawlWithMissingMetrics(sess storage.CrawlSession, settings apikeys.ProjectQualitySettings, canaries []apikeys.ProjectCanary, result storage.CrawlQualityResult, code string, now time.Time) (*storage.CrawlQualityResult, error) {
	result.Trusted, result.Status, result.Score = false, "untrusted", 0
	result.Summary = "Full crawl is not eligible for promotion: required final quality metrics could not be read."
	result.Findings = append(result.Findings, qualityFinding(sess.ID, result.ProjectID, "error", code, result.Summary, "", 0, 0, 0, true, now))
	return finalizeQualityRevision(sess, settings, canaries, &result)
}

func rejectFullCrawlWithNoSuccessfulHTMLPages(sess storage.CrawlSession, settings apikeys.ProjectQualitySettings, canaries []apikeys.ProjectCanary, result storage.CrawlQualityResult, metrics *storage.CrawlQualityMetrics, now time.Time) (*storage.CrawlQualityResult, error) {
	result.Trusted, result.Status, result.Score = false, "untrusted", 0
	result.Metrics["html_pages"] = metrics.HTMLPages
	result.Metrics["successful_html_pages"] = metrics.SuccessfulHTMLPages
	result.Summary = "Full crawl is not eligible for promotion: no successfully fetched HTML pages were found."
	result.Findings = append(result.Findings, qualityFinding(sess.ID, result.ProjectID, "error", "no_successful_html_pages", result.Summary, "successful_html_pages", float64(metrics.SuccessfulHTMLPages), 0, 1, true, now))
	return finalizeQualityRevision(sess, settings, canaries, &result)
}

func applyPageRankEvidence(result *storage.CrawlQualityResult, evidence *storage.PageRankEvidence) {
	if result == nil || evidence == nil {
		return
	}
	result.PageRankEvidenceRevision = evidence.AttemptID
	result.PageRankEvidenceSource = evidence.Source
	result.PageRankEvidenceStatus = evidence.State
	result.PageRankPredicateVersion = evidence.PredicateVersion
	result.PageRankEligible = evidence.EligiblePageCount
	result.PageRankPositive = evidence.PositivePageCount
	result.PageRankZero = evidence.ZeroPageCount
}

func finalizeQualityRevision(sess storage.CrawlSession, settings apikeys.ProjectQualitySettings, canaries []apikeys.ProjectCanary, result *storage.CrawlQualityResult) (*storage.CrawlQualityResult, error) {
	var err error
	result.RulesRevision, err = canonicalQualityRulesRevision(settings, canaries)
	if err != nil {
		return nil, err
	}
	revisionParts := []string{
		result.EvaluatorRevision, sess.ID, result.PageRankEvidenceRevision,
		result.RulesRevision, result.BaselineEvaluationRevision,
	}
	if result.Source == qualityLinkMetricPublicationSource {
		revisionParts = append(revisionParts, result.Source)
	}
	for _, finding := range result.Findings {
		if finding.FindingType == "no_successful_html_pages" || finding.FindingType == "full_metrics_unavailable" {
			revisionParts = append(revisionParts, "full-successful-html-check-v1", finding.FindingType)
			break
		}
	}
	revisionPayload := strings.Join(revisionParts, "\x00")
	result.EvaluationRevision = uuid.NewSHA1(uuid.NameSpaceOID, []byte(revisionPayload)).String()
	for i := range result.Findings {
		result.Findings[i].EvaluationRevision = result.EvaluationRevision
		result.Findings[i].FindingIndex = uint32(i)
	}
	return result, nil
}

func expectedQualityEvaluatorRevision(isFullCrawl bool) string {
	if isFullCrawl {
		return qualityEvaluatorRevision
	}
	return qualityDeltaEvaluatorRevision
}

func expectedQualityEvaluatorRevisionForSession(isFullCrawl bool, sessionConfig string) string {
	if !isFullCrawl {
		return qualityDeltaEvaluatorRevision
	}
	var saved struct {
		Crawler struct {
			QualityLinkMetricRevision string `json:"quality_link_metric_revision"`
		} `json:"Crawler"`
	}
	if json.Unmarshal([]byte(sessionConfig), &saved) == nil && saved.Crawler.QualityLinkMetricRevision == config.QualityLinkMetricRevisionDistinctDestinations {
		return qualityFullLinkedEvaluatorRevision
	}
	return qualityEvaluatorRevision
}

func supportedQualityEvaluatorRevision(isFullCrawl bool, revision string) bool {
	if isFullCrawl {
		return revision == qualityEvaluatorRevision || revision == qualityFullLinkedEvaluatorRevision
	}
	return revision == qualityDeltaEvaluatorRevision
}

func (s *Server) currentQualityRulesRevision(projectID string) (string, error) {
	settings, err := s.keyStore.GetProjectQualitySettings(projectID)
	if err != nil {
		return "", err
	}
	canaries, err := s.keyStore.ListProjectCanaries(projectID)
	if err != nil {
		return "", err
	}
	return canonicalQualityRulesRevision(*settings, canaries)
}

func canonicalQualityRulesRevision(settings apikeys.ProjectQualitySettings, canaries []apikeys.ProjectCanary) (string, error) {
	settings.UpdatedAt = time.Time{}
	settings.ServerErrorConfirmations = 0 // Publication policy, not a session evaluation rule.
	canaries = append([]apikeys.ProjectCanary(nil), canaries...)
	sort.Slice(canaries, func(i, j int) bool { return canaries[i].ID < canaries[j].ID })
	for i := range canaries {
		canaries[i].CreatedAt = time.Time{}
		canaries[i].UpdatedAt = time.Time{}
	}
	rulesPayload, err := json.Marshal(struct {
		Settings apikeys.ProjectQualitySettings `json:"settings"`
		Canaries []apikeys.ProjectCanary        `json:"canaries"`
	}{settings, canaries})
	if err != nil {
		return "", err
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, rulesPayload).String(), nil
}

func (s *Server) evaluateAndPublishSessionQuality(ctx context.Context, sess storage.CrawlSession, evidence *storage.PageRankEvidence, source, expectedRevision, reason string) (*storage.CrawlQualityResult, bool, bool, *storage.CrawlQualityPromotionEvent, error) {
	qs, ok := s.qualityStore()
	if !ok {
		return nil, false, false, nil, fmt.Errorf("quality storage unavailable")
	}
	if sess.ProjectID == nil || *sess.ProjectID == "" {
		return nil, false, false, nil, fmt.Errorf("session has no project")
	}
	lock := qualityPromotionLock(*sess.ProjectID)
	lock.Lock()
	defer lock.Unlock()
	previous, previousErr := qs.GetCrawlQualityResult(ctx, sess.ID)
	if previousErr != nil && !isNotFoundErr(previousErr) {
		return nil, false, false, nil, previousErr
	}
	if isPublishedLinkMetricOnlyEvaluation(sess, previous) {
		launchGate := manualProjectLaunchGate(*sess.ProjectID)
		launchGate.Lock()
		defer launchGate.Unlock()
		lockedSession, eligible, err := s.lockedHistoricalLinkMetricSession(ctx, sess.ID, *sess.ProjectID)
		if err != nil {
			return nil, false, false, nil, err
		}
		if !eligible {
			return previous, false, false, nil, nil
		}
		sess = lockedSession
		previous, previousErr = qs.GetCrawlQualityResult(ctx, sess.ID)
		if previousErr != nil {
			if isNotFoundErr(previousErr) {
				return nil, false, false, nil, nil
			}
			return nil, false, false, nil, previousErr
		}
		if !isPublishedLinkMetricOnlyEvaluation(sess, previous) {
			return previous, false, false, nil, nil
		}
		if err := s.validateHistoricalLinkMetricPublicationTarget(ctx, sess); err != nil {
			return previous, false, false, nil, err
		}
		settings, err := s.keyStore.GetProjectQualitySettings(*sess.ProjectID)
		if err != nil {
			return nil, false, false, nil, err
		}
		if settings == nil || !settings.Enabled {
			return previous, false, false, nil, nil
		}
		baseline, baselineQuality, err := s.pinnedQualityPreviewBaseline(ctx, sess, previous)
		if err != nil {
			return nil, false, false, nil, err
		}
		result, err := s.evaluateSessionQualityResultWithPinnedBaseline(ctx, sess, evidence, qualityLinkMetricPublicationSource, baseline, baselineQuality)
		if err != nil {
			return nil, false, false, nil, err
		}
		if err := s.validateQualityPublicationRules(sess, result); err != nil {
			return previous, false, false, nil, err
		}
		changed, current, err := qs.PublishCrawlQualityEvaluationWithLatestPageRankEvidence(ctx, *result, expectedRevision)
		return current, changed, false, nil, err
	}
	result, err := s.evaluateSessionQualityResult(ctx, sess, evidence, source)
	if err != nil {
		return nil, false, false, nil, err
	}
	changed, current, err := qs.PublishCrawlQualityEvaluation(ctx, *result, expectedRevision)
	if err != nil {
		return nil, false, false, nil, err
	}
	promotionChanged, promotion, promotionErr := s.reconcileCurrentSnapshotPromotion(ctx, qs, sess, current, evidence, reason)
	if promotionErr != nil {
		return current, changed, promotionChanged, promotion, promotionErr
	}
	if current != nil && promotion != nil && promotion.EvaluationRevision == current.EvaluationRevision {
		current.PromotionStatus = promotion.Status
	}
	return current, changed, promotionChanged, promotion, nil
}

func (s *Server) reconcileCurrentSnapshotPromotion(ctx context.Context, qs qualityStorage, sess storage.CrawlSession, result *storage.CrawlQualityResult, evidence *storage.PageRankEvidence, reason string) (bool, *storage.CrawlQualityPromotionEvent, error) {
	if result == nil || sess.ProjectID == nil || *sess.ProjectID == "" {
		return false, nil, nil
	}
	projectID := *sess.ProjectID
	event := storage.CrawlQualityPromotionEvent{
		ProjectID: projectID, SessionID: sess.ID, EvaluationRevision: result.EvaluationRevision,
		PromotionID:              uuid.NewString(),
		PageRankEvidenceRevision: result.PageRankEvidenceRevision, BaselineSessionID: result.BaselineSessionID,
		BaselineEvaluationRevision: result.BaselineEvaluationRevision,
		EvaluatorRevision:          result.EvaluatorRevision, RulesRevision: result.RulesRevision,
		Reason: reason, OccurredAt: time.Now().UTC(),
	}
	if result.IsFullCrawl {
		event.BaselineSessionID = sess.ID
		event.BaselineEvaluationRevision = result.EvaluationRevision
	}
	if !result.Trusted || evidence == nil || evidence.State != storage.PageRankEvidenceFinalized || evidence.PredicateVersion != storage.PageRankEligiblePredicateVersion {
		event.Status = "rejected"
		event.Detail = "quality evaluation is not trusted or PageRank evidence is not finalized"
		return recordQualityPromotion(ctx, qs, event)
	}
	cs, ok := s.currentSnapshotStore()
	if !ok {
		return false, nil, nil
	}
	current, err := qs.GetCrawlQualityResult(ctx, sess.ID)
	if err != nil || current.EvaluationRevision != result.EvaluationRevision {
		event.Status = "conflict"
		event.Detail = "quality current pointer changed before promotion"
		return recordQualityPromotion(ctx, qs, event)
	}
	latestEvidence, err := qs.LatestPageRankEvidence(ctx, sess.ID)
	if err != nil || latestEvidence.State != storage.PageRankEvidenceFinalized || latestEvidence.AttemptID != evidence.AttemptID || latestEvidence.PredicateVersion != storage.PageRankEligiblePredicateVersion {
		event.Status = "conflict"
		event.Detail = "PageRank evidence changed before promotion"
		return recordQualityPromotion(ctx, qs, event)
	}
	canPromote, _, promotionGuardErr := cs.CanPromoteCurrentSnapshotSource(ctx, projectID, sess.ID)
	legacyFullRecovery := result.IsFullCrawl && errors.Is(promotionGuardErr, storage.ErrCurrentSnapshotBindingConflict)
	if (promotionGuardErr != nil && !legacyFullRecovery) || (!canPromote && !legacyFullRecovery) {
		event.Status = "conflict"
		event.Detail = "current snapshot authority could not be verified"
		if errors.Is(promotionGuardErr, storage.ErrCurrentSnapshotSourceSuperseded) || (promotionGuardErr == nil && !canPromote) {
			event.Status = "superseded"
			event.Detail = "newer crawl content is already authoritative for the project current snapshot"
		}
		return recordQualityPromotion(ctx, qs, event)
	}
	if latest, latestErr := qs.LatestQualityPromotionEvent(ctx, projectID, sess.ID); latestErr == nil && latest != nil &&
		latest.EvaluationRevision == result.EvaluationRevision && latest.PageRankEvidenceRevision == evidence.AttemptID {
		if latest.Status == "applied" {
			return false, latest, nil
		}
		if latest.Status == "started" && latest.PromotionID != "" {
			event.PromotionID = latest.PromotionID
		}
	}
	event.Status = "started"
	event.OccurredAt = time.Now().UTC()
	if _, _, recordErr := recordQualityPromotion(ctx, qs, event); recordErr != nil {
		return false, nil, fmt.Errorf("recording quality promotion start: %w", recordErr)
	}

	if result.IsFullCrawl {
		_, err = cs.InitializeProjectCurrentSnapshot(ctx, projectID, sess.ID, event)
	} else {
		baselineID := result.BaselineSessionID
		settings, settingsErr := s.keyStore.GetProjectDeltaSettings(projectID)
		qualitySettings, qualitySettingsErr := s.keyStore.GetProjectQualitySettings(projectID)
		if settingsErr != nil {
			err = settingsErr
		} else if qualitySettingsErr != nil {
			err = qualitySettingsErr
		} else if baselineID == "" {
			err = fmt.Errorf("trusted baseline is unavailable")
		} else {
			opts := storage.PageRankOptions{IncludeFooterLinks: settings.IncludeFooterLinksInPageRank, FooterSelectors: append([]string(nil), settings.FooterSelectorPatterns...)}
			event.ServerErrorConfirmations = qualitySettings.ServerErrorConfirmations
			_, err = cs.PromoteDeltaToCurrentSnapshot(ctx, projectID, sess.ID, baselineID, settings.CurrentSnapshotMaxDeltas, settings.CurrentSnapshotBaselineIntervalDays, opts, event)
		}
	}
	if err != nil {
		event.Status = "failed"
		if errors.Is(err, storage.ErrCurrentSnapshotSourceSuperseded) {
			event.Status = "superseded"
		}
		event.OccurredAt = time.Now().UTC()
		event.Detail = sanitizeQualityAuditDetail(err.Error())
		changed, failed, recordErr := recordQualityPromotion(ctx, qs, event)
		if recordErr != nil {
			return false, failed, recordErr
		}
		if event.Status == "failed" {
			applog.Warnf("server", "quality promotion failed for session %s: %v", sess.ID, err)
		}
		return changed, failed, nil
	}
	if !result.IsFullCrawl {
		event.Status = "applied"
		event.OccurredAt = time.Now().UTC()
		event.Detail = "current snapshot promotion applied"
		changed, recorded, writeErr := recordQualityPromotion(ctx, qs, event)
		if writeErr != nil {
			applog.Warnf("server", "current snapshot published for %s; promotion audit write failed: %v", sess.ID, writeErr)
			return true, &event, nil
		}
		return changed, recorded, nil
	}
	current, qualityErr := qs.GetCrawlQualityResult(ctx, sess.ID)
	latestEvidence, evidenceErr := qs.LatestPageRankEvidence(ctx, sess.ID)
	if qualityErr != nil || evidenceErr != nil || current.EvaluationRevision != result.EvaluationRevision || latestEvidence.AttemptID != evidence.AttemptID || latestEvidence.State != storage.PageRankEvidenceFinalized || latestEvidence.PredicateVersion != storage.PageRankEligiblePredicateVersion {
		event.Status = "conflict"
		event.OccurredAt = time.Now().UTC()
		event.Detail = "quality or PageRank evidence changed during promotion"
		return recordQualityPromotion(ctx, qs, event)
	}
	event.Status = "applied"
	event.OccurredAt = time.Now().UTC()
	event.Detail = "current snapshot promotion applied"
	return recordQualityPromotion(ctx, qs, event)
}

func (s *Server) bindDeltaQualityBaseline(ctx context.Context, qs qualityStorage, sess storage.CrawlSession, projectID string, plan *config.DeltaPlanConfig, result *storage.CrawlQualityResult, now time.Time) []storage.CrawlQualityFinding {
	stale := func(detail string) []storage.CrawlQualityFinding {
		result.Metrics["delta_baseline_lineage_error"] = detail
		return []storage.CrawlQualityFinding{qualityFinding(
			sess.ID, projectID, "error", "stale_delta_baseline",
			"Daily Delta baseline lineage changed after planning; create a new Delta plan before promotion.",
			"delta_baseline_lineage", 0, 1, 1, true, now,
		)}
	}
	if plan == nil || plan.BaselineSessionID == "" || plan.BaselineSourceSessionID == "" ||
		plan.BaselineEvaluationRevision == "" || plan.BaselineSourceEvaluationRevision == "" || plan.BaselineSnapshotRevision == 0 ||
		plan.BaselineContentWatermarkSessionID == "" {
		return stale("delta plan lineage is incomplete")
	}
	cs, ok := s.currentSnapshotStore()
	if !ok {
		return stale("current snapshot storage unavailable")
	}
	snap, err := cs.GetProjectCurrentSnapshotRevision(ctx, projectID, plan.BaselineSnapshotRevision)
	if err != nil || snap.CurrentSessionID != plan.BaselineSessionID ||
		snap.SourceSessionID != plan.BaselineSourceSessionID ||
		snap.SnapshotRevision != plan.BaselineSnapshotRevision ||
		snap.ContentWatermarkSessionID != plan.BaselineContentWatermarkSessionID {
		return stale("current snapshot lineage no longer matches delta plan")
	}
	historicalQuality, _, err := cs.ValidateProjectCurrentSnapshotHistoricalBinding(ctx, *snap)
	if err != nil || historicalQuality == nil || historicalQuality.EvaluationRevision != plan.BaselineEvaluationRevision ||
		historicalQuality.EvaluationRevision != snap.QualityEvaluationRevision ||
		snap.QualityBaselineSessionID != plan.BaselineSourceSessionID ||
		snap.BaselineQualityEvaluationRevision != plan.BaselineSourceEvaluationRevision {
		return stale("immutable current snapshot binding is unavailable")
	}
	source, err := s.store.GetSession(ctx, plan.BaselineSourceSessionID)
	if err != nil || source.ProjectID == nil || *source.ProjectID != projectID || !isFullCrawlSession(*source) {
		return stale("raw full-crawl source is unavailable")
	}
	result.BaselineSessionID = plan.BaselineSourceSessionID
	result.BaselineEvaluationRevision = plan.BaselineSourceEvaluationRevision
	return nil
}

func recordQualityPromotion(ctx context.Context, qs qualityStorage, event storage.CrawlQualityPromotionEvent) (bool, *storage.CrawlQualityPromotionEvent, error) {
	return qs.RecordQualityPromotionEvent(ctx, sanitizeQualityPromotionEvent(event))
}

var qualityPromotionLocks sync.Map
var manualProjectLaunchGates sync.Map

func qualityPromotionLock(projectID string) *sync.Mutex {
	lock, _ := qualityPromotionLocks.LoadOrStore(projectID, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func manualProjectLaunchGate(projectID string) *sync.RWMutex {
	gate, _ := manualProjectLaunchGates.LoadOrStore(projectID, &sync.RWMutex{})
	return gate.(*sync.RWMutex)
}

func sanitizeQualityAuditDetail(value string) string {
	value = qualityBearerSecretPattern.ReplaceAllString(value, "$1[REDACTED]")
	value = qualityAssignedSecretPattern.ReplaceAllString(value, "$1=[REDACTED]")
	value = qualityTokenLikePattern.ReplaceAllString(value, "[REDACTED]")
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 500 {
		return value[:500]
	}
	return value
}

var (
	qualityBearerSecretPattern        = regexp.MustCompile(`(?i)\b(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	qualityAssignedSecretPattern      = regexp.MustCompile(`(?i)\b(api[_-]?key|token|secret|password|authorization)\b\s*[:=]\s*[^\s,;]+`)
	qualityActorAssignedSecretPattern = regexp.MustCompile(`(?i)\b(token|secret|password|authorization)\b\s*[:=]\s*[^\s,;]+`)
	qualityTokenLikePattern           = regexp.MustCompile(`\b(?:sk|co|cobs)[-_][A-Za-z0-9_-]{12,}\b`)
)

func sanitizeQualityActionEvent(event storage.CrawlQualityActionEvent) storage.CrawlQualityActionEvent {
	event.Actor = sanitizeQualityAuditActor(event.Actor)
	event.Reason = sanitizeQualityAuditDetail(event.Reason)
	return event
}

func sanitizeQualityAuditActor(value string) string {
	value = qualityBearerSecretPattern.ReplaceAllString(value, "$1[REDACTED]")
	value = qualityActorAssignedSecretPattern.ReplaceAllString(value, "$1=[REDACTED]")
	value = qualityTokenLikePattern.ReplaceAllString(value, "[REDACTED]")
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > 500 {
		return value[:500]
	}
	return value
}

func sanitizeQualityPromotionEvent(event storage.CrawlQualityPromotionEvent) storage.CrawlQualityPromotionEvent {
	event.Reason = sanitizeQualityAuditDetail(event.Reason)
	event.Detail = sanitizeQualityAuditDetail(event.Detail)
	return event
}

func isFullCrawlSession(sess storage.CrawlSession) bool {
	label := strings.ToLower(strings.TrimSpace(sess.Label))
	return !strings.Contains(label, "daily delta")
}

func isHistoricalLinkMetricSession(sess storage.CrawlSession) bool {
	label := strings.TrimSpace(sess.Label)
	_, idErr := uuid.Parse(sess.ID)
	return idErr == nil && isFullCrawlSession(sess) &&
		expectedQualityEvaluatorRevisionForSession(true, sess.Config) == qualityEvaluatorRevision &&
		!strings.EqualFold(label, storage.CurrentSnapshotLabel) && !strings.EqualFold(label, storage.CurrentBaselineSnapshotLabel)
}

func (s *Server) evaluateDeltaPromotionGate(ctx context.Context, qs qualityStorage, sess storage.CrawlSession, projectID string, settings apikeys.ProjectQualitySettings, current *storage.CrawlQualityMetrics, now time.Time) []storage.CrawlQualityFinding {
	var findings []storage.CrawlQualityFinding
	pages := float64(sess.PagesCrawled)
	plan := crawlConfigDeltaPlan(sess.Config)
	if plan != nil {
		findings = append(findings, s.evaluateDeltaPlanGate(ctx, qs, sess.ID, projectID, plan, settings, now)...)
	}
	if settings.DeltaMinCrawledPages > 0 && int(sess.PagesCrawled) < settings.DeltaMinCrawledPages {
		findings = append(findings, qualityFinding(sess.ID, projectID, "error", "delta_too_few_pages", "Daily Delta crawled too few pages to safely promote into current snapshot.", "pages_crawled", pages, 0, float64(settings.DeltaMinCrawledPages), true, now))
	}
	planned := crawlConfigDeltaPlannedPages(sess.Config)
	if planned > 0 && settings.DeltaMinCrawledPercent > 0 {
		percent := pages / float64(planned) * 100
		if percent < settings.DeltaMinCrawledPercent {
			findings = append(findings, qualityFinding(sess.ID, projectID, "error", "delta_crawled_ratio_low", "Daily Delta crawled too small a share of the planned run to safely promote.", "delta_crawled_percent", percent, float64(planned), settings.DeltaMinCrawledPercent, true, now))
		}
	}
	findings = append(findings, final5xxFindings(sess, projectID, current, settings.DeltaStatus5xxPercent, settings.DeltaStatus5xxMinPages, true, now)...)
	if settings.DeltaRequireCanaries {
		canaries, err := s.keyStore.ListProjectCanaries(projectID)
		if err != nil {
			findings = append(findings, qualityFinding(sess.ID, projectID, "error", "delta_canaries_unavailable", "Daily Delta requires canaries but canary configuration could not be loaded.", "canary", 0, 1, 1, true, now))
		} else {
			findings = append(findings, s.evaluateCanaries(ctx, qs, sess.ID, projectID, canaries, now)...)
		}
	}
	return findings
}

func addFinal5xxMetrics(dst map[string]any, metrics *storage.CrawlQualityMetrics, threshold float64, minimum int) {
	dst["status_5xx_final_pages"] = metrics.FinalPages
	dst["status_5xx_percent_threshold"] = threshold
	dst["status_5xx_minimum_count"] = minimum
	if metrics.FinalPages > 0 && metrics.Status5xx <= metrics.FinalPages {
		dst["status_5xx_percent"] = 100 * float64(metrics.Status5xx) / float64(metrics.FinalPages)
	}
}

func final5xxFindings(sess storage.CrawlSession, projectID string, metrics *storage.CrawlQualityMetrics, threshold float64, minimum int, delta bool, now time.Time) []storage.CrawlQualityFinding {
	if metrics == nil {
		return nil // The caller handles a failed metrics read.
	}
	if metrics.Status5xx > metrics.FinalPages || (metrics.FinalPages == 0 && sess.PagesCrawled > 0) {
		return []storage.CrawlQualityFinding{qualityFinding(sess.ID, projectID, "error", "status_5xx_metrics_inconsistent", "Final HTTP status coverage is incomplete; this crawl cannot update the current snapshot.", "status_5xx_final_pages", float64(metrics.FinalPages), float64(sess.PagesCrawled), 0, true, now)}
	}
	if metrics.FinalPages == 0 || threshold <= 0 || metrics.Status5xx < uint64(max(minimum, 1)) {
		return nil
	}
	percent := 100 * float64(metrics.Status5xx) / float64(metrics.FinalPages)
	if percent < threshold {
		return nil
	}
	code, message := "full_status_5xx_high", "Full crawl returned too many final 5xx pages to update the current snapshot."
	if delta {
		code, message = "delta_status_5xx_high", "Daily Delta returned too many 5xx pages to safely update the current snapshot."
	}
	return []storage.CrawlQualityFinding{qualityFinding(sess.ID, projectID, "error", code, message, "status_5xx_percent", percent, float64(metrics.Status5xx), threshold, true, now)}
}

func (s *Server) evaluateDeltaPlanGate(ctx context.Context, qs qualityStorage, sessionID, projectID string, plan *config.DeltaPlanConfig, settings apikeys.ProjectQualitySettings, now time.Time) []storage.CrawlQualityFinding {
	var findings []storage.CrawlQualityFinding
	launched := float64(plan.LaunchedCandidates)
	total := float64(plan.TotalCandidates)
	if settings.DeltaMinLaunchedCandidates > 0 && plan.LaunchedCandidates < settings.DeltaMinLaunchedCandidates {
		findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_launched_candidates_low", "Daily Delta launched too few planned candidates to safely update the current snapshot.", "launched_candidates", launched, total, float64(settings.DeltaMinLaunchedCandidates), true, now))
	}
	if plan.TotalCandidates > 0 && settings.DeltaMinLaunchedPercent > 0 {
		percent := launched / total * 100
		if percent < settings.DeltaMinLaunchedPercent {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_launched_candidate_ratio_low", "Daily Delta launched too small a share of candidate URLs to safely update the current snapshot.", "launched_candidate_percent", percent, total, settings.DeltaMinLaunchedPercent, true, now))
		}
	}
	if plan.SitemapRefresh != nil {
		findings = append(findings, evaluateDeltaSitemapRefreshGate(sessionID, projectID, plan, settings, now)...)
	} else if sitemapCandidates, ok := plan.SourceCounts["sitemap"]; ok && plan.BaselineSitemapURLCount > 0 {
		current := float64(sitemapCandidates)
		baseline := float64(plan.BaselineSitemapURLCount)
		if settings.DeltaMinSitemapCandidates > 0 && sitemapCandidates < settings.DeltaMinSitemapCandidates {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_sitemap_candidates_low", "Daily Delta sitemap candidate set is unexpectedly small.", "sitemap_candidates", current, baseline, float64(settings.DeltaMinSitemapCandidates), true, now))
		}
		if settings.DeltaMinSitemapPercent > 0 {
			percent := current / baseline * 100
			if percent < settings.DeltaMinSitemapPercent {
				findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_sitemap_candidate_ratio_low", "Daily Delta sitemap candidate set dropped sharply compared with the baseline sitemap universe.", "sitemap_candidate_percent", percent, baseline, settings.DeltaMinSitemapPercent, true, now))
			}
		}
	}
	if selection := plan.SitemapSelection; selection != nil && selection.EventDeferred > 0 {
		findings = append(findings, qualityFinding(
			sessionID, projectID, "warning", "delta_sitemap_events_deferred",
			"Daily Delta deferred sitemap events that remain unpublished; the published sitemap safety term was held.",
			"sitemap_events_deferred", float64(selection.EventDeferred), float64(selection.EventTotal), 0, false, now,
		))
	}
	if settings.DeltaCandidateCoveragePercent > 0 && len(plan.LaunchedURLs) > 0 {
		launchedURLs := uniqueStrings(plan.LaunchedURLs)
		if len(launchedURLs) == 0 {
			return findings
		}
		matched, err := qs.CountMatchedPagesForURLs(ctx, sessionID, launchedURLs)
		if err != nil {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_candidate_coverage_unavailable", "Daily Delta planned candidate coverage could not be verified.", "candidate_coverage_percent", 0, float64(len(launchedURLs)), settings.DeltaCandidateCoveragePercent, true, now))
		} else {
			percent := float64(matched) / float64(len(launchedURLs)) * 100
			if percent < settings.DeltaCandidateCoveragePercent {
				findings = append(findings, qualityFinding(sessionID, projectID, "error", "delta_candidate_coverage_low", "Daily Delta did not produce results for enough launched candidate URLs.", "candidate_coverage_percent", percent, float64(len(launchedURLs)), settings.DeltaCandidateCoveragePercent, true, now))
			}
		}
	}
	return findings
}

func crawlConfigMaxPages(configJSON string) int {
	crawler := crawlConfigCrawler(configJSON)
	switch v := crawler["MaxPages"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return 0
	}
}

func crawlConfigDeltaPlannedPages(configJSON string) int {
	if plan := crawlConfigDeltaPlan(configJSON); plan != nil && plan.LaunchedCandidates > 0 {
		return plan.LaunchedCandidates
	}
	crawler := crawlConfigCrawler(configJSON)
	switch v := crawler["DeltaPlannedPages"].(type) {
	case float64:
		if v > 0 {
			return int(v)
		}
	case int:
		if v > 0 {
			return v
		}
	}
	return crawlConfigMaxPages(configJSON)
}

func crawlConfigDeltaPlan(configJSON string) *config.DeltaPlanConfig {
	crawler := crawlConfigCrawler(configJSON)
	if crawler == nil {
		return nil
	}
	raw, ok := crawler["DeltaPlan"]
	if !ok {
		raw, ok = crawler["delta_plan"]
	}
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var plan config.DeltaPlanConfig
	if err := json.Unmarshal(b, &plan); err != nil {
		return nil
	}
	if plan.SourceCounts == nil {
		plan.SourceCounts = map[string]int{}
	}
	return &plan
}

func addDeltaPlanMetrics(metrics map[string]interface{}, plan *config.DeltaPlanConfig) {
	metrics["baseline_session_id"] = plan.BaselineSessionID
	metrics["baseline_source_session_id"] = plan.BaselineSourceSessionID
	metrics["baseline_evaluation_revision"] = plan.BaselineEvaluationRevision
	metrics["baseline_source_evaluation_revision"] = plan.BaselineSourceEvaluationRevision
	metrics["baseline_snapshot_revision"] = plan.BaselineSnapshotRevision
	metrics["baseline_content_watermark_session_id"] = plan.BaselineContentWatermarkSessionID
	metrics["candidate_total"] = plan.TotalCandidates
	metrics["launched_candidates"] = plan.LaunchedCandidates
	metrics["deferred_candidates"] = plan.DeferredCandidates
	metrics["launch_limit"] = plan.LaunchLimit
	metrics["baseline_sitemap_urls"] = plan.BaselineSitemapURLCount
	for source, count := range plan.SourceCounts {
		metrics["source_"+source] = count
	}
	if refresh := plan.SitemapRefresh; refresh != nil {
		metrics["sitemap_refresh_mode"] = refresh.Mode
		metrics["sitemap_refresh_fresh_urls"] = refresh.FreshURLCount
		metrics["sitemap_refresh_snapshot_urls"] = refresh.SnapshotURLCount
		metrics["sitemap_refresh_added"] = refresh.AddedCount
		metrics["sitemap_refresh_removed"] = refresh.RemovedCount
		metrics["sitemap_refresh_invalid"] = refresh.InvalidEntryCount
	}
	if selection := plan.SitemapSelection; selection != nil {
		metrics["sitemap_selector_revision"] = selection.SelectorRevision
		metrics["sitemap_event_total"] = selection.EventTotal
		metrics["sitemap_event_selected"] = selection.EventSelected
		metrics["sitemap_event_deferred"] = selection.EventDeferred
		metrics["sitemap_published_difference_total"] = selection.PublishedDifferenceTotal
		metrics["sitemap_actionable_total"] = selection.ActionableTotal
		metrics["sitemap_stable_acknowledged_total"] = selection.StableAcknowledgedTotal
		metrics["sitemap_canary_selected"] = selection.CanarySelected
		metrics["sitemap_selection_complete"] = selection.SelectionComplete
		metrics["sitemap_publication_held"] = selection.PublicationHeld
		metrics["sitemap_stability_older_session_id"] = selection.StabilityOlderSessionID
		metrics["sitemap_stability_newer_session_id"] = selection.StabilityNewerSessionID
		metrics["sitemap_stability_proof_digest"] = selection.StabilityProofDigest
		metrics["sitemap_pending_unpublished"] = sitemapSelectionPendingCount(selection)
	}
}

func evaluateDeltaSitemapRefreshGate(sessionID, projectID string, plan *config.DeltaPlanConfig, settings apikeys.ProjectQualitySettings, now time.Time) []storage.CrawlQualityFinding {
	refresh := plan.SitemapRefresh
	if refresh == nil {
		return nil
	}
	mode := strings.TrimSpace(refresh.Mode)
	switch mode {
	case deltaSitemapRefreshFresh:
		current := float64(refresh.FreshURLCount)
		baseline := float64(refresh.SnapshotURLCount)
		if settings.DeltaMinSitemapCandidates > 0 && refresh.FreshURLCount < settings.DeltaMinSitemapCandidates {
			return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "error", "delta_sitemap_candidates_low", "Daily Delta fresh sitemap candidate set is unexpectedly small.", "sitemap_candidates", current, baseline, float64(settings.DeltaMinSitemapCandidates), true, now)}
		}
		if baseline > 0 && settings.DeltaMinSitemapPercent > 0 {
			percent := current / baseline * 100
			if percent < settings.DeltaMinSitemapPercent {
				return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "error", "delta_sitemap_candidate_ratio_low", "Daily Delta fresh sitemap candidate set dropped sharply compared with the published sitemap universe.", "sitemap_candidate_percent", percent, baseline, settings.DeltaMinSitemapPercent, true, now)}
			}
		}
		return nil
	case deltaSitemapRefreshSkipped:
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "warning", "delta_sitemap_refresh_skipped", "Daily Delta skipped the sitemap source because the sitemap refresh was incomplete or unavailable.", "sitemap_refresh", 0, float64(refresh.SnapshotURLCount), 0, false, now)}
	case deltaSitemapRefreshSnapshotFallback:
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "warning", "delta_sitemap_snapshot_fallback", "Daily Delta used the explicit snapshot sitemap fallback; this source is not fresh.", "sitemap_refresh", float64(refresh.SnapshotURLCount), float64(refresh.SnapshotURLCount), 0, false, now)}
	default:
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "error", "delta_sitemap_refresh_invalid", "Daily Delta sitemap refresh metadata is malformed and cannot be trusted.", "sitemap_refresh", 0, 0, 0, true, now)}
	}
}

func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func crawlConfigCrawler(configJSON string) map[string]any {
	var raw map[string]any
	if err := json.Unmarshal([]byte(configJSON), &raw); err != nil {
		return nil
	}
	crawler, _ := raw["Crawler"].(map[string]any)
	return crawler
}

func compareQualityMetrics(sessionID, projectID string, current, baseline *storage.CrawlQualityMetrics, settings apikeys.ProjectQualitySettings, now time.Time) []storage.CrawlQualityFinding {
	return compareQualityMetricsWithLinkMetric(sessionID, projectID, current, baseline, "internal_links", current.InternalLinks, baseline.InternalLinks, settings, now)
}

func compareQualityMetricsWithLinkMetric(sessionID, projectID string, current, baseline *storage.CrawlQualityMetrics, linkMetric string, currentLinks, baselineLinks uint64, settings apikeys.ProjectQualitySettings, now time.Time) []storage.CrawlQualityFinding {
	var findings []storage.CrawlQualityFinding
	findings = append(findings, dropFinding(sessionID, projectID, "coverage_drop", "HTML page coverage dropped sharply.", "html_pages", float64(current.HTMLPages), float64(baseline.HTMLPages), settings.CoverageDropPercent, float64(settings.CoverageMinPagesDelta), true, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "coverage_growth", "HTML page coverage grew sharply.", "html_pages", float64(current.HTMLPages), float64(baseline.HTMLPages), settings.CoverageGrowthPercent, float64(settings.CoverageMinPagesDelta), false, now)...)
	message := "Internal link count dropped sharply."
	if linkMetric == "linked_html_destinations" {
		message = "Distinct linked HTML destinations dropped sharply."
	}
	findings = append(findings, dropFinding(sessionID, projectID, "internal_links_drop", message, linkMetric, float64(currentLinks), float64(baselineLinks), settings.InternalLinksDropPercent, float64(settings.InternalLinksMinDelta), true, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "status_404_growth", "404 pages increased sharply.", "status_404", float64(current.Status404), float64(baseline.Status404), settings.Status404Percent, float64(settings.Status404MinDelta), false, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "status_5xx_growth", "5xx pages increased sharply.", "status_5xx", float64(current.Status5xx), float64(baseline.Status5xx), settings.Status5xxPercent, float64(settings.Status5xxMinDelta), true, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "noindex_growth", "Noindex pages increased sharply.", "noindex", float64(current.Noindex), float64(baseline.Noindex), settings.NoindexPercent, float64(settings.NoindexMinDelta), false, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "redirect_growth", "Redirect pages increased sharply.", "redirects", float64(current.Redirects), float64(baseline.Redirects), settings.RedirectPercent, float64(settings.RedirectMinDelta), false, now)...)
	findings = append(findings, growthFinding(sessionID, projectID, "canonical_mismatch_growth", "Canonical mismatch pages increased sharply.", "canonical_mismatch", float64(current.CanonicalMismatch), float64(baseline.CanonicalMismatch), settings.CanonicalMismatchPercent, float64(settings.CanonicalMismatchMinDelta), false, now)...)
	if int(current.PageRankZeroTopPages) > settings.PageRankZeroTopPagesMax {
		findings = append(findings, qualityFinding(sessionID, projectID, "error", "pagerank_zero_top_pages", "Too many top PageRank pages have zero PageRank.", "pagerank_zero_top_pages", float64(current.PageRankZeroTopPages), 0, float64(settings.PageRankZeroTopPagesMax), true, now))
	}
	return findings
}

func dropFinding(sessionID, projectID, typ, msg, metric string, current, baseline, percent, minDelta float64, blocking bool, now time.Time) []storage.CrawlQualityFinding {
	if baseline <= 0 {
		return nil
	}
	delta := baseline - current
	if delta < minDelta {
		return nil
	}
	dropPercent := delta / baseline * 100
	if dropPercent >= percent {
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "error", typ, msg, metric, current, baseline, percent, blocking, now)}
	}
	return nil
}

func growthFinding(sessionID, projectID, typ, msg, metric string, current, baseline, percent, minDelta float64, blocking bool, now time.Time) []storage.CrawlQualityFinding {
	delta := current - baseline
	if delta < minDelta {
		return nil
	}
	base := math.Max(baseline, 1)
	growthPercent := delta / base * 100
	if growthPercent >= percent {
		severity := "warning"
		if blocking {
			severity = "error"
		}
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, severity, typ, msg, metric, current, baseline, percent, blocking, now)}
	}
	return nil
}

func (s *Server) evaluatePageRankOverlap(ctx context.Context, qs qualityStorage, sessionID, projectID, baselineID string, settings apikeys.ProjectQualitySettings, now time.Time) []storage.CrawlQualityFinding {
	current, err := qs.TopPageRankURLs(ctx, sessionID, settings.PageRankTopN)
	if err != nil || len(current) == 0 {
		return nil
	}
	baseline, err := qs.TopPageRankURLs(ctx, baselineID, settings.PageRankTopN)
	if err != nil || len(baseline) == 0 {
		return nil
	}
	set := map[string]struct{}{}
	for _, u := range baseline {
		set[u] = struct{}{}
	}
	overlap := 0
	for _, u := range current {
		if _, ok := set[u]; ok {
			overlap++
		}
	}
	overlapPercent := float64(overlap) / float64(min(len(current), len(baseline))) * 100
	if overlapPercent < settings.PageRankTopOverlapMinPercent {
		return []storage.CrawlQualityFinding{qualityFinding(sessionID, projectID, "warning", "pagerank_top_overlap_low", "Top PageRank pages changed sharply compared with the trusted baseline.", "pagerank_top_overlap_percent", overlapPercent, 100, settings.PageRankTopOverlapMinPercent, false, now)}
	}
	return nil
}

func (s *Server) evaluateCanaries(ctx context.Context, qs qualityStorage, sessionID, projectID string, canaries []apikeys.ProjectCanary, now time.Time) []storage.CrawlQualityFinding {
	var findings []storage.CrawlQualityFinding
	for _, canary := range canaries {
		if !canary.Active {
			continue
		}
		check, err := qs.CanaryPageCheck(ctx, sessionID, canary.URL)
		if err != nil || check == nil || !check.Found {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_missing", "Canary page is missing from this crawl: "+canary.URL, "canary", 0, 1, 1, true, now))
			continue
		}
		if canary.ExpectedStatus > 0 && int(check.StatusCode) != canary.ExpectedStatus {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_status_mismatch", "Canary page returned unexpected status: "+canary.URL, "status_code", float64(check.StatusCode), float64(canary.ExpectedStatus), float64(canary.ExpectedStatus), true, now))
		}
		if canary.ExpectedFinalURL != "" && check.FinalURL != canary.ExpectedFinalURL {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_final_url_mismatch", "Canary final URL changed: "+canary.URL, "final_url", 0, 0, 0, true, now))
		}
		if canary.ExpectedCanonical != "" && check.Canonical != canary.ExpectedCanonical {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_canonical_mismatch", "Canary canonical changed: "+canary.URL, "canonical", 0, 0, 0, true, now))
		}
		if canary.TitleContains != "" && !strings.Contains(strings.ToLower(check.Title), strings.ToLower(canary.TitleContains)) {
			findings = append(findings, qualityFinding(sessionID, projectID, "warning", "canary_title_changed", "Canary title does not contain expected text: "+canary.URL, "title", 0, 0, 0, false, now))
		}
		if int(check.InternalLinksOut) < canary.MinInternalLinks {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_internal_links_low", "Canary has too few outgoing internal links: "+canary.URL, "internal_links_out", float64(check.InternalLinksOut), 0, float64(canary.MinInternalLinks), true, now))
		}
		if canary.ExpectIndexable && !check.IsIndexable {
			findings = append(findings, qualityFinding(sessionID, projectID, "error", "canary_not_indexable", "Canary is not indexable: "+canary.URL, "is_indexable", 0, 1, 1, true, now))
		}
	}
	return findings
}

func qualityFinding(sessionID, projectID, severity, typ, message, metric string, current, baseline, threshold float64, blocking bool, now time.Time) storage.CrawlQualityFinding {
	return storage.CrawlQualityFinding{
		SessionID:      sessionID,
		ProjectID:      projectID,
		Severity:       severity,
		FindingType:    typ,
		Message:        message,
		Metric:         metric,
		CurrentValue:   current,
		BaselineValue:  baseline,
		ThresholdValue: threshold,
		Blocking:       blocking,
		CreatedAt:      now,
	}
}

func crawlConfigSignature(configJSON string) string {
	var raw map[string]any
	if err := json.Unmarshal([]byte(configJSON), &raw); err != nil {
		return ""
	}
	crawler, _ := raw["Crawler"].(map[string]any)
	keys := []string{"CrawlScope", "MaxPages", "MaxDepth", "StoreHTML", "UserAgent", "CrawlSitemapOnly", "FetchSitemaps", "IgnoreRobots"}
	var b strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&b, "%s=%v;", key, crawler[key])
	}
	return b.String()
}

func isNotFoundErr(err error) bool {
	return errors.Is(err, sql.ErrNoRows) || strings.Contains(strings.ToLower(err.Error()), "no rows")
}
