package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SEObserver/crawlobserver/internal/storage"
)

type snapshotServerErrorFixture struct {
	StorageService
	project    string
	snapshot   string
	readCalled bool
}

func (f *snapshotServerErrorFixture) GetPublishedProjectCurrentSnapshot(context.Context, string) (*storage.ProjectCurrentSnapshot, error) {
	return &storage.ProjectCurrentSnapshot{ProjectID: f.project, CurrentSessionID: f.snapshot}, nil
}

func (f *snapshotServerErrorFixture) ReadSnapshotServerErrors(_ context.Context, id string, _, _ int) (storage.SnapshotServerErrorReport, error) {
	f.readCalled = true
	return storage.SnapshotServerErrorReport{SnapshotSessionID: id, Pending: 2, Confirmed: 1}, nil
}

func TestSnapshotServerErrorsProjectScope(t *testing.T) {
	srv, handler, keys := newTestServer(t)
	project, err := keys.CreateProject("Own server errors")
	if err != nil {
		t.Fatal(err)
	}
	other, err := keys.CreateProject("Other server errors")
	if err != nil {
		t.Fatal(err)
	}
	okKey, err := keys.CreateAPIKey("Read server errors", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherKey, err := keys.CreateAPIKey("Other project", "project", &other.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &snapshotServerErrorFixture{StorageService: srv.store, project: project.ID, snapshot: "fixture-snapshot"}
	srv.store = fixture
	for _, tc := range []struct {
		key  string
		want int
	}{
		{"", http.StatusUnauthorized}, {otherKey.FullKey, http.StatusForbidden}, {okKey.FullKey, http.StatusOK},
	} {
		fixture.readCalled = false
		req := httptest.NewRequest(http.MethodGet, "/api/projects/"+project.ID+"/current-snapshot/server-errors", nil)
		if tc.key != "" {
			req.Header.Set("X-API-Key", tc.key)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want || fixture.readCalled != (tc.want == http.StatusOK) {
			t.Fatalf("status %d, read=%v, want status %d: %s", rec.Code, fixture.readCalled, tc.want, rec.Body.String())
		}
		if tc.want == http.StatusOK && (!strings.Contains(rec.Body.String(), `"pending":2`) || !strings.Contains(rec.Body.String(), `"snapshot_session_id":"fixture-snapshot"`)) {
			t.Fatalf("incorrect snapshot binding or count: %s", rec.Body.String())
		}
	}
}
