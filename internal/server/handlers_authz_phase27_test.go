package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/customtests"
	"github.com/SEObserver/crawlobserver/internal/extraction"
	"github.com/SEObserver/crawlobserver/internal/storage"
)

type phase27AuthzStore struct {
	StorageService
	calls []string
}

func (s *phase27AuthzStore) record(call string) {
	s.calls = append(s.calls, call)
}

func (s *phase27AuthzStore) GetSession(ctx context.Context, sessionID string) (*storage.CrawlSession, error) {
	s.record("GetSession")
	return s.StorageService.GetSession(ctx, sessionID)
}

func (s *phase27AuthzStore) GetPageBodies(ctx context.Context, sessionID string, limit, offset int) ([]storage.PageBody, error) {
	s.record("GetPageBodies")
	return s.StorageService.GetPageBodies(ctx, sessionID, limit, offset)
}

func (s *phase27AuthzStore) InsertPageResourceRefs(ctx context.Context, refs []storage.PageResourceRef) error {
	s.record("InsertPageResourceRefs")
	return s.StorageService.InsertPageResourceRefs(ctx, refs)
}

func (s *phase27AuthzStore) InsertPageResourceChecks(ctx context.Context, checks []storage.PageResourceCheck) error {
	s.record("InsertPageResourceChecks")
	return s.StorageService.InsertPageResourceChecks(ctx, checks)
}

func (s *phase27AuthzStore) HasStoredHTML(ctx context.Context, sessionID string) (bool, error) {
	s.record("HasStoredHTML")
	return s.StorageService.HasStoredHTML(ctx, sessionID)
}

func (s *phase27AuthzStore) RunCustomTestsSQL(ctx context.Context, sessionID string, rules []customtests.TestRule) (map[string]map[string]string, error) {
	s.record("RunCustomTestsSQL")
	return s.StorageService.RunCustomTestsSQL(ctx, sessionID, rules)
}

func (s *phase27AuthzStore) StreamPagesHTML(ctx context.Context, sessionID string) (<-chan storage.PageHTMLRow, error) {
	s.record("StreamPagesHTML")
	return s.StorageService.StreamPagesHTML(ctx, sessionID)
}

func (s *phase27AuthzStore) RunExtractionsPostCrawl(ctx context.Context, sessionID string, extractors []extraction.Extractor) (*extraction.ExtractionResult, error) {
	s.record("RunExtractionsPostCrawl")
	return s.StorageService.RunExtractionsPostCrawl(ctx, sessionID, extractors)
}

func (s *phase27AuthzStore) ListLogs(ctx context.Context, limit, offset int, level, component, search string) ([]applog.LogRow, int, error) {
	s.record("ListLogs")
	return s.StorageService.ListLogs(ctx, limit, offset, level, component, search)
}

func (s *phase27AuthzStore) ExportLogs(ctx context.Context) ([]applog.LogRow, error) {
	s.record("ExportLogs")
	return s.StorageService.ExportLogs(ctx)
}

func TestPhase27ProjectReadOnlyAuthorizationMatrix(t *testing.T) {
	srv, handler, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("phase27-project")
	if err != nil {
		t.Fatal(err)
	}
	key, err := keyStore.CreateAPIKey("phase27-read-only", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	targetedKey, err := keyStore.CreateAPIKeyWithCapability("phase27-targeted-rescan", "project", &project.ID, apikeys.CapabilityTargetedRescan)
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := keyStore.CreateProject("phase27-other-project")
	if err != nil {
		t.Fatal(err)
	}
	foreignKey, err := keyStore.CreateAPIKey("phase27-foreign-read-only", "project", &otherProject.ID)
	if err != nil {
		t.Fatal(err)
	}
	ruleset, err := keyStore.CreateRuleset("phase27 rules", []customtests.TestRule{})
	if err != nil {
		t.Fatal(err)
	}
	extractorSet, err := keyStore.CreateExtractorSet("phase27 extractors", []extraction.Extractor{})
	if err != nil {
		t.Fatal(err)
	}

	mock := srv.store.(*mockStore)
	store := &phase27AuthzStore{StorageService: srv.store}
	srv.store = store
	sessionID := "phase27-session"
	mock.getSessionByID = map[string]*storage.CrawlSession{
		sessionID: {ID: sessionID, ProjectID: &project.ID, Status: "completed"},
	}

	tests := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "resource reparse", method: http.MethodPost, path: "/api/sessions/" + sessionID + "/reparse-resources"},
		{name: "run custom tests", method: http.MethodPost, path: "/api/sessions/" + sessionID + "/run-tests", body: `{"ruleset_id":"` + ruleset.ID + `"}`},
		{name: "run extractions", method: http.MethodPost, path: "/api/sessions/" + sessionID + "/run-extractions", body: `{"extractor_set_id":"` + extractorSet.ID + `"}`},
		{name: "session interlinking simulation", method: http.MethodPost, path: "/api/sessions/" + sessionID + "/simulate-interlinking", body: `{"links":[{"source":"https://example.com/a","target":"https://example.com/b"}]}`},
		{name: "current snapshot interlinking simulation", method: http.MethodPost, path: "/api/projects/" + project.ID + "/current-snapshot/simulate-interlinking", body: `{"links":[{"source":"https://example.com/a","target":"https://example.com/b"}]}`},
		{name: "list rulesets", method: http.MethodGet, path: "/api/rulesets"},
		{name: "create ruleset", method: http.MethodPost, path: "/api/rulesets", body: `{"name":"unauthorized","rules":[]}`},
		{name: "read ruleset", method: http.MethodGet, path: "/api/rulesets/" + ruleset.ID},
		{name: "update ruleset", method: http.MethodPut, path: "/api/rulesets/" + ruleset.ID, body: `{"name":"unauthorized","rules":[]}`},
		{name: "delete ruleset", method: http.MethodDelete, path: "/api/rulesets/" + ruleset.ID},
		{name: "list extractor sets", method: http.MethodGet, path: "/api/extractor-sets"},
		{name: "create extractor set", method: http.MethodPost, path: "/api/extractor-sets", body: `{"name":"unauthorized","extractors":[]}`},
		{name: "read extractor set", method: http.MethodGet, path: "/api/extractor-sets/" + extractorSet.ID},
		{name: "update extractor set", method: http.MethodPut, path: "/api/extractor-sets/" + extractorSet.ID, body: `{"name":"unauthorized","extractors":[]}`},
		{name: "delete extractor set", method: http.MethodDelete, path: "/api/extractor-sets/" + extractorSet.ID},
		{name: "list logs", method: http.MethodGet, path: "/api/logs"},
		{name: "export logs", method: http.MethodGet, path: "/api/logs/export"},
		{name: "list backups", method: http.MethodGet, path: "/api/backups"},
		{name: "create backup", method: http.MethodPost, path: "/api/backups"},
		{name: "restore backup", method: http.MethodPost, path: "/api/backups/restore", body: `{"filename":"backup-fixture.tar.gz"}`},
		{name: "delete backup", method: http.MethodDelete, path: "/api/backups/backup-fixture.tar.gz"},
		{name: "export critical data", method: http.MethodPost, path: "/api/admin/export-critical"},
	}

	credentials := []struct {
		name       string
		key        string
		wantStatus int
		wantError  string
	}{
		{name: "project read-only", key: key.FullKey, wantStatus: http.StatusForbidden, wantError: "read-only credentials"},
		{name: "targeted-rescan capability", key: targetedKey.FullKey, wantStatus: http.StatusForbidden, wantError: "read-only credentials"},
		{name: "foreign-project read-only", key: foreignKey.FullKey, wantStatus: http.StatusForbidden, wantError: "read-only credentials"},
		{name: "unauthenticated", wantStatus: http.StatusUnauthorized, wantError: "unauthorized"},
	}
	for _, credential := range credentials {
		for _, tt := range tests {
			t.Run(credential.name+"/"+tt.name, func(t *testing.T) {
				req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
				if credential.key != "" {
					req.Header.Set("X-API-Key", credential.key)
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != credential.wantStatus {
					t.Errorf("status = %d, want %d: %s", rec.Code, credential.wantStatus, rec.Body.String())
				}
				if !strings.Contains(rec.Body.String(), credential.wantError) {
					t.Errorf("response = %q, want %q authorization denial", rec.Body.String(), credential.wantError)
				}
				if len(store.calls) != 0 {
					t.Errorf("storage calls = %v, want no downstream work", store.calls)
				}
				store.calls = nil
			})
		}
	}

	t.Run("foreign project cannot read session", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/pages", nil)
		req.Header.Set("X-API-Key", foreignKey.FullKey)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		if len(store.calls) != 1 || store.calls[0] != "GetSession" {
			t.Fatalf("storage calls = %v, want only the session-scope lookup", store.calls)
		}
		store.calls = nil
	})

	storedRuleset, err := keyStore.GetRuleset(ruleset.ID)
	if err != nil || storedRuleset.Name != ruleset.Name {
		t.Fatalf("ruleset changed after denied requests: %#v, %v", storedRuleset, err)
	}
	storedSet, err := keyStore.GetExtractorSet(extractorSet.ID)
	if err != nil || storedSet.Name != extractorSet.Name {
		t.Fatalf("extractor set changed after denied requests: %#v, %v", storedSet, err)
	}
}

func TestPhase27ProjectReadOnlyStillReadsOwnSession(t *testing.T) {
	srv, handler, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("phase27-readable-project")
	if err != nil {
		t.Fatal(err)
	}
	key, err := keyStore.CreateAPIKey("phase27-reader", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	sessionID := "phase27-readable-session"
	srv.store.(*mockStore).getSessionByID = map[string]*storage.CrawlSession{
		sessionID: {ID: sessionID, ProjectID: &project.ID, Status: "completed"},
	}
	req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+sessionID+"/pages", nil)
	req.Header.Set("X-API-Key", key.FullKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("own-session read status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestPhase27GeneralKeyRetainsSystemAndWorkAccess(t *testing.T) {
	_, handler, keyStore := newTestServer(t)
	key, err := keyStore.CreateAPIKey("phase27-general", "general", nil)
	if err != nil {
		t.Fatal(err)
	}
	requests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
	}{
		{name: "global rulesets", method: http.MethodGet, path: "/api/rulesets", wantStatus: http.StatusOK},
		{name: "global extractor sets", method: http.MethodGet, path: "/api/extractor-sets", wantStatus: http.StatusOK},
		{name: "global logs", method: http.MethodGet, path: "/api/logs", wantStatus: http.StatusOK},
		{name: "global log export", method: http.MethodGet, path: "/api/logs/export", wantStatus: http.StatusOK},
		{name: "global backups", method: http.MethodGet, path: "/api/backups", wantStatus: http.StatusOK},
		{name: "global ruleset write reaches validation", method: http.MethodPost, path: "/api/rulesets", body: `{"name":"","rules":[]}`, wantStatus: http.StatusBadRequest},
		{name: "global extractor write reaches validation", method: http.MethodPost, path: "/api/extractor-sets", body: `{"name":"","extractors":[]}`, wantStatus: http.StatusBadRequest},
		{name: "list backups reaches configured fallback", method: http.MethodGet, path: "/api/backups", wantStatus: http.StatusOK},
		{name: "resource reparse", method: http.MethodPost, path: "/api/sessions/session-1/reparse-resources", wantStatus: http.StatusOK},
		{name: "run custom tests reaches validation", method: http.MethodPost, path: "/api/sessions/session-1/run-tests", body: `{}`, wantStatus: http.StatusBadRequest},
		{name: "run extractions reaches validation", method: http.MethodPost, path: "/api/sessions/session-1/run-extractions", body: `{}`, wantStatus: http.StatusBadRequest},
		{name: "session simulation reaches validation", method: http.MethodPost, path: "/api/sessions/session-1/simulate-interlinking", body: `{}`, wantStatus: http.StatusBadRequest},
		{name: "current snapshot simulation reaches storage check", method: http.MethodPost, path: "/api/projects/project-1/current-snapshot/simulate-interlinking", body: `{}`, wantStatus: http.StatusNotImplemented},
		{name: "backup creation reaches configuration check", method: http.MethodPost, path: "/api/backups", wantStatus: http.StatusBadRequest},
		{name: "critical export reaches configuration check", method: http.MethodPost, path: "/api/admin/export-critical", wantStatus: http.StatusBadRequest},
	}
	for _, tt := range requests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.Header.Set("X-API-Key", key.FullKey)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

var _ StorageService = (*phase27AuthzStore)(nil)
