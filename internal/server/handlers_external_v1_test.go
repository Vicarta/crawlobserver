package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

type externalV1FixtureStore struct {
	StorageService
	projectID           string
	sessions            map[string]*storage.CrawlSession
	snapshot            *storage.ProjectCurrentSnapshot
	quality             *storage.CrawlQualityResult
	evidence            *storage.PageRankEvidence
	snapshotErr         error
	qualityErr          error
	evidenceErr         error
	snapshotReads       int
	snapshotValidations int
	qualityReads        int
	evidenceReads       int
	legacySnapshotReads int
	legacyQualityReads  int
}

func (s *externalV1FixtureStore) GetSession(_ context.Context, sessionID string) (*storage.CrawlSession, error) {
	if session, ok := s.sessions[sessionID]; ok {
		return session, nil
	}
	return nil, sql.ErrNoRows
}

func (s *externalV1FixtureStore) GetPublishedProjectCurrentSnapshot(_ context.Context, projectID string) (*storage.ProjectCurrentSnapshot, error) {
	s.snapshotReads++
	if s.snapshotErr != nil {
		return nil, s.snapshotErr
	}
	if s.snapshot == nil || s.snapshot.ProjectID != projectID {
		return nil, sql.ErrNoRows
	}
	return s.snapshot, nil
}

func (s *externalV1FixtureStore) ValidatePublishedProjectCurrentSnapshotBinding(_ context.Context, snap storage.ProjectCurrentSnapshot) (*storage.CrawlQualityResult, *storage.PageRankEvidence, error) {
	s.snapshotValidations++
	if s.snapshot == nil || snap.ProjectID != s.projectID {
		return nil, nil, storage.ErrCurrentSnapshotBindingConflict
	}
	return s.quality, s.evidence, nil
}

func (s *externalV1FixtureStore) GetPublishedCrawlQualityResult(_ context.Context, sessionID string) (*storage.CrawlQualityResult, error) {
	s.qualityReads++
	if s.qualityErr != nil {
		return nil, s.qualityErr
	}
	if s.quality == nil || s.quality.SessionID != sessionID {
		return nil, sql.ErrNoRows
	}
	return s.quality, nil
}

func (s *externalV1FixtureStore) LatestPageRankEvidence(_ context.Context, sessionID string) (*storage.PageRankEvidence, error) {
	s.evidenceReads++
	if s.evidenceErr != nil {
		return nil, s.evidenceErr
	}
	if s.evidence == nil || s.evidence.SessionID != sessionID {
		return nil, storage.ErrNoFinalizedPageRankEvidence
	}
	return s.evidence, nil
}

func (s *externalV1FixtureStore) GetProjectCurrentSnapshot(context.Context, string) (*storage.ProjectCurrentSnapshot, error) {
	s.legacySnapshotReads++
	return nil, sql.ErrNoRows
}

func (s *externalV1FixtureStore) GetCrawlQualityResult(context.Context, string) (*storage.CrawlQualityResult, error) {
	s.legacyQualityReads++
	return nil, sql.ErrNoRows
}

func TestExternalV1EvidenceRoutesAreScopedReadOnlyAndSchemaBound(t *testing.T) {
	srv, _, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("external-v1-project")
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := keyStore.CreateProject("external-v1-other-project")
	if err != nil {
		t.Fatal(err)
	}
	rulesRevision, err := srv.currentQualityRulesRevision(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := keyStore.CreateAPIKey("external-v1-reader", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	foreignReader, err := keyStore.CreateAPIKey("external-v1-foreign-reader", "project", &otherProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := uuid.NewString()
	baselineID := uuid.NewString()
	currentID := uuid.NewString()
	evaluationID := uuid.NewString()
	baselineEvaluationID := uuid.NewString()
	pagerankID := uuid.NewString()
	started := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	fixture := &externalV1FixtureStore{
		StorageService: srv.store,
		projectID:      project.ID,
		sessions:       map[string]*storage.CrawlSession{},
		snapshot: &storage.ProjectCurrentSnapshot{
			ProjectID: project.ID, SnapshotRevision: 12, SourceSessionID: sessionID, SourceStartedAt: started,
			ContentWatermarkSessionID: sessionID, ContentWatermarkStartedAt: started,
			CurrentSessionID: currentID, BaselineSessionID: baselineID,
			QualityBaselineSessionID: baselineID, QualityEvaluationRevision: evaluationID,
			BaselineQualityEvaluationRevision: baselineEvaluationID, PageRankEvidenceRevision: pagerankID,
			QualityEvaluatorRevision: "internal-evaluator", QualityRulesRevision: "internal-rules",
			QualityPromotionStatus: "applied", BaselineCreatedAt: started, DeltaCount: 2, UpdatedAt: started,
		},
		quality: &storage.CrawlQualityResult{
			SessionID: sessionID, ProjectID: project.ID, BaselineSessionID: baselineID,
			EvaluationRevision: evaluationID, BaselineEvaluationRevision: baselineEvaluationID,
			PageRankEvidenceRevision: pagerankID, EvaluatorRevision: qualityEvaluatorRevision,
			RulesRevision: rulesRevision, PageRankPredicateVersion: storage.PageRankEligiblePredicateVersion,
			PageRankEligible: 8, PageRankPositive: 8, PageRankZero: 0, FindingCount: 1,
			Status: "trusted", Score: 94, Trusted: true, IsFullCrawl: true, EvaluatedAt: started,
			Summary: "LEAK_SUMMARY_SENTINEL", Metrics: map[string]interface{}{"secret": "LEAK_METRICS_SENTINEL"},
			Findings: []storage.CrawlQualityFinding{{Message: "LEAK_FINDING_SENTINEL", Metric: "LEAK_METRIC_NAME_SENTINEL"}},
		},
		evidence: &storage.PageRankEvidence{
			SessionID: sessionID, AttemptID: pagerankID, PredecessorAttemptID: uuid.NewString(), EventSequence: 4,
			State: storage.PageRankEvidenceFinalized, Source: "LEAK_SOURCE_SENTINEL", AlgorithmVersion: externalV1PageRankAlgorithm,
			PredicateVersion: storage.PageRankEligiblePredicateVersion, OptionsSignature: "LEAK_OPTIONS_SENTINEL",
			GraphFingerprint: "LEAK_GRAPH_SENTINEL", RankFingerprint: "LEAK_RANK_SENTINEL", QueryIdentity: "LEAK_QUERY_SENTINEL",
			GraphPageCount: 9, EligiblePageCount: 8, PositivePageCount: 8, ZeroPageCount: 0,
			OccurredAt: started, Failure: "LEAK_FAILURE_SENTINEL",
		},
	}
	for _, id := range []string{sessionID, baselineID, currentID} {
		fixture.sessions[id] = &storage.CrawlSession{ID: id, ProjectID: &project.ID}
	}
	foreignSessionID := uuid.NewString()
	fixture.sessions[foreignSessionID] = &storage.CrawlSession{ID: foreignSessionID, ProjectID: &otherProject.ID}
	srv.store = fixture
	handler, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	schemas := loadExternalV1Schemas(t)

	paths := []struct {
		path       string
		schemaName string
	}{
		{path: "/api/v1/projects/" + project.ID + "/current-snapshot", schemaName: "CurrentSnapshotResponse"},
		{path: "/api/v1/projects/" + project.ID + "/sessions/" + sessionID + "/quality", schemaName: "QualityResponse"},
		{path: "/api/v1/projects/" + project.ID + "/sessions/" + sessionID + "/pagerank/evidence", schemaName: "PageRankResponse"},
	}
	for _, test := range paths {
		recorder := performExternalV1Request(handler, test.path, reader.FullKey)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200: %s", test.path, recorder.Code, recorder.Body.String())
		}
		if problems := validateExternalV1Schema(schemas, test.schemaName, recorder.Body.Bytes()); len(problems) != 0 {
			t.Errorf("GET %s does not match schema %s: %v\n%s", test.path, test.schemaName, problems, recorder.Body.String())
		}
	}
	for _, sentinel := range []string{
		"LEAK_SUMMARY_SENTINEL", "LEAK_METRICS_SENTINEL", "LEAK_FINDING_SENTINEL", "LEAK_METRIC_NAME_SENTINEL",
		"LEAK_SOURCE_SENTINEL", "LEAK_OPTIONS_SENTINEL", "LEAK_GRAPH_SENTINEL", "LEAK_RANK_SENTINEL",
		"LEAK_QUERY_SENTINEL", "LEAK_FAILURE_SENTINEL", "internal-evaluator", "internal-rules",
	} {
		for _, test := range paths {
			recorder := performExternalV1Request(handler, test.path, reader.FullKey)
			if strings.Contains(recorder.Body.String(), sentinel) {
				t.Errorf("GET %s leaked %q", test.path, sentinel)
			}
		}
	}
	if fixture.snapshotReads == 0 || fixture.snapshotValidations == 0 || fixture.qualityReads == 0 || fixture.evidenceReads == 0 {
		t.Fatalf("read methods not exercised: snapshot=%d validation=%d quality=%d pagerank=%d", fixture.snapshotReads, fixture.snapshotValidations, fixture.qualityReads, fixture.evidenceReads)
	}
	if fixture.legacySnapshotReads != 0 || fixture.legacyQualityReads != 0 {
		t.Fatalf("versioned handlers used legacy read paths: snapshot=%d quality=%d", fixture.legacySnapshotReads, fixture.legacyQualityReads)
	}
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, paths[0].path, nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated snapshot status = %d, want 401", unauthorized.Code)
	}
	denied := performExternalV1Request(handler, paths[0].path, foreignReader.FullKey)
	if denied.Code != http.StatusForbidden {
		t.Fatalf("foreign project snapshot status = %d, want 403", denied.Code)
	}
	crossProject := performExternalV1Request(handler, "/api/v1/projects/"+project.ID+"/sessions/"+foreignSessionID+"/quality", reader.FullKey)
	if crossProject.Code != http.StatusNotFound || strings.Contains(crossProject.Body.String(), foreignSessionID) {
		t.Fatalf("cross-project session response = %d %s", crossProject.Code, crossProject.Body.String())
	}
	for _, failed := range []*httptest.ResponseRecorder{unauthorized, denied, crossProject} {
		if problems := validateExternalV1Schema(schemas, "Error", failed.Body.Bytes()); len(problems) != 0 {
			t.Fatalf("HTTP %d error schema: %v", failed.Code, problems)
		}
	}
	fixture.evidence.AlgorithmVersion = "pagerank-v2"
	unsupported := performExternalV1Request(handler, paths[2].path, reader.FullKey)
	if unsupported.Code != http.StatusOK || !strings.Contains(unsupported.Body.String(), `"reason":"unsupported_version"`) ||
		len(validateExternalV1Schema(schemas, "PageRankResponse", unsupported.Body.Bytes())) != 0 {
		t.Fatalf("unsupported algorithm response: %d %s", unsupported.Code, unsupported.Body.String())
	}
}

func TestExternalV1RejectsUnconfiguredAuthentication(t *testing.T) {
	srv, _, _ := newTestServer(t)
	srv.keyStore = nil
	srv.cfg.Server.Username, srv.cfg.Server.Password = "", ""
	handler, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"/current-snapshot", "/sessions/session/quality", "/sessions/session/pagerank/evidence"} {
		resp := performExternalV1Request(handler, "/api/v1/projects/project"+suffix, "")
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s: %d %s", suffix, resp.Code, resp.Body.String())
		}
	}
}

func TestExternalV1EvidenceMissingAndUnfinalizedStatesAreSafe(t *testing.T) {
	srv, _, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("external-v1-not-ready")
	if err != nil {
		t.Fatal(err)
	}
	reader, err := keyStore.CreateAPIKey("external-v1-not-ready-reader", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := uuid.NewString()
	fixture := &externalV1FixtureStore{
		StorageService: srv.store,
		projectID:      project.ID,
		sessions:       map[string]*storage.CrawlSession{sessionID: {ID: sessionID, ProjectID: &project.ID}},
		evidence: &storage.PageRankEvidence{
			SessionID: sessionID, State: storage.PageRankEvidenceFailed,
			Failure: "LEAK_FAILED_REASON_SENTINEL", OptionsSignature: "LEAK_FAILED_OPTIONS_SENTINEL",
		},
	}
	srv.store = fixture
	handler, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	schemas := loadExternalV1Schemas(t)
	missing := performExternalV1Request(handler, "/api/v1/projects/"+project.ID+"/current-snapshot", reader.FullKey)
	if missing.Code != http.StatusOK || !strings.Contains(missing.Body.String(), `"reason":"missing"`) {
		t.Fatalf("missing snapshot response = %d %s", missing.Code, missing.Body.String())
	}
	if problems := validateExternalV1Schema(schemas, "CurrentSnapshotResponse", missing.Body.Bytes()); len(problems) != 0 {
		t.Fatalf("missing snapshot schema errors: %v", problems)
	}
	qualityMissing := performExternalV1Request(handler, "/api/v1/projects/"+project.ID+"/sessions/"+sessionID+"/quality", reader.FullKey)
	if qualityMissing.Code != http.StatusOK || !strings.Contains(qualityMissing.Body.String(), `"reason":"missing"`) {
		t.Fatalf("missing quality response = %d %s", qualityMissing.Code, qualityMissing.Body.String())
	}
	if problems := validateExternalV1Schema(schemas, "QualityResponse", qualityMissing.Body.Bytes()); len(problems) != 0 {
		t.Fatalf("missing quality schema errors: %v", problems)
	}
	pageRank := performExternalV1Request(handler, "/api/v1/projects/"+project.ID+"/sessions/"+sessionID+"/pagerank/evidence", reader.FullKey)
	if pageRank.Code != http.StatusOK || !strings.Contains(pageRank.Body.String(), `"reason":"not_finalized"`) {
		t.Fatalf("unfinalized PageRank response = %d %s", pageRank.Code, pageRank.Body.String())
	}
	if problems := validateExternalV1Schema(schemas, "PageRankResponse", pageRank.Body.Bytes()); len(problems) != 0 {
		t.Fatalf("unfinalized PageRank schema errors: %v", problems)
	}
	for _, sentinel := range []string{"LEAK_FAILED_REASON_SENTINEL", "LEAK_FAILED_OPTIONS_SENTINEL"} {
		if strings.Contains(pageRank.Body.String(), sentinel) {
			t.Fatalf("not-ready response exposed %q", sentinel)
		}
	}
	if fixture.snapshotValidations != 0 || fixture.legacySnapshotReads != 0 || fixture.legacyQualityReads != 0 {
		t.Fatalf("missing evidence triggered validation/import paths: validation=%d legacy snapshot=%d legacy quality=%d", fixture.snapshotValidations, fixture.legacySnapshotReads, fixture.legacyQualityReads)
	}
}

func performExternalV1Request(handler http.Handler, path, apiKey string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-API-Key", apiKey)
	handler.ServeHTTP(recorder, request)
	return recorder
}

func loadExternalV1Schemas(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("../../docs/openapi/crawlobserver-v1.json")
	if err != nil {
		t.Fatalf("reading external API schema: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatalf("decoding external API schema: %v", err)
	}
	if document["openapi"] != "3.1.0" || document["jsonSchemaDialect"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("OpenAPI version/dialect = %v / %v", document["openapi"], document["jsonSchemaDialect"])
	}
	return document
}

func validateExternalV1Schema(document map[string]any, schemaName string, body []byte) []string {
	var instance any
	if err := json.Unmarshal(body, &instance); err != nil {
		return []string{"invalid JSON: " + err.Error()}
	}
	schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
	return validateExternalV1SchemaValue(document, schemas[schemaName], instance, "$")
}

func validateExternalV1SchemaValue(document map[string]any, schema any, value any, path string) []string {
	node, ok := schema.(map[string]any)
	if !ok {
		return []string{path + ": schema is not an object"}
	}
	if ref, ok := node["$ref"].(string); ok {
		const prefix = "#/components/schemas/"
		if !strings.HasPrefix(ref, prefix) {
			return []string{path + ": unsupported schema reference " + ref}
		}
		schemas := document["components"].(map[string]any)["schemas"].(map[string]any)
		return validateExternalV1SchemaValue(document, schemas[strings.TrimPrefix(ref, prefix)], value, path)
	}
	if branches, ok := node["oneOf"].([]any); ok {
		matched := 0
		var branchProblems [][]string
		for _, branch := range branches {
			problems := validateExternalV1SchemaValue(document, branch, value, path)
			if len(problems) == 0 {
				matched++
			} else {
				branchProblems = append(branchProblems, problems)
			}
		}
		if matched != 1 {
			return []string{fmt.Sprintf("%s: matched %d oneOf branches (problems: %v)", path, matched, branchProblems)}
		}
		return nil
	}
	if expected, ok := node["const"]; ok && !reflect.DeepEqual(expected, value) {
		return []string{fmt.Sprintf("%s: value %v does not equal const %v", path, value, expected)}
	}
	if values, ok := node["enum"].([]any); ok {
		found := false
		for _, candidate := range values {
			if reflect.DeepEqual(candidate, value) {
				found = true
				break
			}
		}
		if !found {
			return []string{fmt.Sprintf("%s: value %v is not in enum %v", path, value, values)}
		}
	}
	switch node["type"] {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return []string{path + ": expected object"}
		}
		properties := node["properties"].(map[string]any)
		var problems []string
		for _, required := range node["required"].([]any) {
			name := required.(string)
			if _, exists := object[name]; !exists {
				problems = append(problems, path+"."+name+": required property is missing")
			}
		}
		for name, property := range object {
			propertySchema, exists := properties[name]
			if !exists {
				if node["additionalProperties"] == false {
					problems = append(problems, path+"."+name+": additional property is not allowed")
				}
				continue
			}
			problems = append(problems, validateExternalV1SchemaValue(document, propertySchema, property, path+"."+name)...)
		}
		return problems
	case "string":
		str, ok := value.(string)
		if !ok {
			return []string{path + ": expected string"}
		}
		if node["format"] == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, str); err != nil {
				return []string{path + ": expected RFC3339 date-time"}
			}
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return []string{path + ": expected boolean"}
		}
	case "integer":
		number, ok := value.(float64)
		if !ok || math.Trunc(number) != number {
			return []string{path + ": expected integer"}
		}
		if minimum, ok := node["minimum"].(float64); ok && number < minimum {
			return []string{path + ": number is below minimum"}
		}
		if maximum, ok := node["maximum"].(float64); ok && number > maximum {
			return []string{path + ": number is above maximum"}
		}
	case "number":
		if _, ok := value.(float64); !ok {
			return []string{path + ": expected number"}
		}
	}
	return nil
}
