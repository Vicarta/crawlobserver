package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SEObserver/crawlobserver/internal/storage"
)

func (*mockStore) GetSitemapAuditSummary(context.Context, string, string) (storage.SitemapAuditSummary, error) {
	return storage.SitemapAuditSummary{ObservationTrust: storage.SitemapObservationUnknown}, nil
}

func (*mockStore) ListSitemapAuditRows(context.Context, string, string, storage.SitemapAuditFilter) (storage.SitemapAuditRows, error) {
	return storage.SitemapAuditRows{}, nil
}

type sitemapAuditTestStore struct {
	StorageService
	calls  int
	filter storage.SitemapAuditFilter
}

func (s *sitemapAuditTestStore) GetSitemapAuditSummary(ctx context.Context, id, status string) (storage.SitemapAuditSummary, error) {
	s.calls++
	return s.StorageService.GetSitemapAuditSummary(ctx, id, status)
}

func (s *sitemapAuditTestStore) ListSitemapAuditRows(_ context.Context, _, _ string, filter storage.SitemapAuditFilter) (storage.SitemapAuditRows, error) {
	s.calls++
	s.filter = filter
	return storage.SitemapAuditRows{Limit: filter.Limit, Offset: filter.Offset}, nil
}

func TestSitemapAuditSessionAccessAndFilters(t *testing.T) {
	srv, handler, keys := newTestServer(t)
	project, err := keys.CreateProject("Own Sitemap")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := keys.CreateProject("Foreign Sitemap")
	if err != nil {
		t.Fatal(err)
	}
	key, err := keys.CreateAPIKey("Sitemap reader", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	ownID, foreignID := "4d36e96e-e325-11ee-8aaa-0242ac120002", "4d36e96e-e325-11ee-8aaa-0242ac120003"
	base := srv.store.(*mockStore)
	base.getSessionByID = map[string]*storage.CrawlSession{
		ownID: {ID: ownID, ProjectID: &project.ID, Status: "completed"}, foreignID: {ID: foreignID, ProjectID: &foreign.ID},
	}
	store := &sitemapAuditTestStore{StorageService: base}
	srv.store = store
	for _, tc := range []struct {
		id, path, credential string
		want, calls          int
	}{
		{ownID, "", "", http.StatusUnauthorized, 0},
		{foreignID, "", key.FullKey, http.StatusForbidden, 0},
		{foreignID, "/rows", key.FullKey, http.StatusForbidden, 0},
		{"invalid", "", key.FullKey, http.StatusBadRequest, 0},
		{"4d36e96e-e325-11ee-8aaa-0242ac120001", "", key.FullKey, http.StatusNotFound, 0},
		{ownID, "/rows?universe=crawl_only&category=present", key.FullKey, http.StatusBadRequest, 0},
		{ownID, "/rows?limit=1001", key.FullKey, http.StatusBadRequest, 0},
		{ownID, "", key.FullKey, http.StatusOK, 1},
		{ownID, "/rows?universe=crawl_only&category=expected_exclusion&limit=15&offset=5&status=200&direction=desc", key.FullKey, http.StatusOK, 1},
	} {
		store.calls = 0
		req := httptest.NewRequest(http.MethodGet, "/api/sessions/"+tc.id+"/sitemap-audit"+tc.path, nil)
		if tc.credential != "" {
			req.Header.Set("X-API-Key", tc.credential)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want || store.calls != tc.calls {
			t.Fatalf("%s %s: got status %d, calls %d: %s", tc.id, tc.path, rec.Code, store.calls, rec.Body.String())
		}
		if tc.want == http.StatusOK && tc.path != "" {
			var body storage.SitemapAuditRows
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Rows == nil || body.Limit != 15 || body.Offset != 5 {
				t.Fatalf("malformed row response: %s (%v)", rec.Body.String(), err)
			}
			if store.filter.Category != "expected_exclusion" || store.filter.Universe != "crawl_only" || store.filter.Status != 200 || store.filter.Direction != "desc" {
				t.Fatalf("wrong storage filter: %+v", store.filter)
			}
		}
	}
}
