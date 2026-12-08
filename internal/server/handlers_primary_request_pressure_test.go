package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/storage"
)

func TestProjectPrimaryRequestPressureSettingsAuthorizationAndValidation(t *testing.T) {
	srv, handler, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("pressure-api")
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := keyStore.CreateProject("pressure-api-other")
	if err != nil {
		t.Fatal(err)
	}
	projectKey, err := keyStore.CreateAPIKey("pressure-reader", "project", &project.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/projects/" + project.ID + "/primary-request-pressure"

	srv.cfg.Crawler.PrimaryRequestPressure = config.PrimaryRequestPressureConfig{
		MaxInFlightPerOrigin: 7,
		MinimumStartInterval: 250 * time.Millisecond,
		FailureWindow:        30,
		FailureTrigger:       4,
		InitialCooldown:      6 * time.Second,
		MaximumCooldown:      90 * time.Second,
		RecoverySuccesses:    8,
	}
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("X-API-Key", projectKey.FullKey)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("project GET settings: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got apikeys.ProjectPrimaryRequestPressureSettings
	decodeJSON(t, rec, &got)
	if got.MaxInFlightPerOrigin != 7 || got.MinimumStartIntervalMS != 250 || got.FailureWindow != 30 || got.FailureTrigger != 4 || got.InitialCooldownMS != 6000 || got.MaximumCooldownMS != 90000 || got.RecoverySuccesses != 8 || !got.UpdatedAt.IsZero() {
		t.Fatalf("project GET did not return effective global defaults: %+v", got)
	}

	otherPath := "/api/projects/" + otherProject.ID + "/primary-request-pressure"
	req = httptest.NewRequest(http.MethodGet, otherPath, nil)
	req.Header.Set("X-API-Key", projectKey.FullKey)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-project GET status=%d body=%s; want 403", rec.Code, rec.Body.String())
	}

	valid := apikeys.DefaultProjectPrimaryRequestPressureSettings(project.ID)
	valid.MinimumStartIntervalMS = 1250
	body := jsonBody(t, valid)
	req = httptest.NewRequest(http.MethodPut, path, body)
	req.Header.Set("X-API-Key", projectKey.FullKey)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("project PUT status=%d body=%s; want 403", rec.Code, rec.Body.String())
	}

	body = jsonBody(t, valid)
	req = authRequest(httptest.NewRequest(http.MethodPut, path, body))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PUT status=%d body=%s", rec.Code, rec.Body.String())
	}
	decodeJSON(t, rec, &got)
	if got.MinimumStartIntervalMS != 1250 || got.UpdatedAt.IsZero() {
		t.Fatalf("admin PUT response = %+v", got)
	}

	invalid := valid
	invalid.FailureTrigger = invalid.FailureWindow + 1
	body = jsonBody(t, invalid)
	req = authRequest(httptest.NewRequest(http.MethodPut, path, body))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "failure_trigger") {
		t.Fatalf("invalid admin PUT status=%d body=%s; want actionable 400", rec.Code, rec.Body.String())
	}
}

func TestFullCrawlUsesResolvedProjectPrimaryRequestPressure(t *testing.T) {
	srv, handler, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("pressure-full-crawl")
	if err != nil {
		t.Fatal(err)
	}
	settings := apikeys.DefaultProjectPrimaryRequestPressureSettings(project.ID)
	settings.MaxInFlightPerOrigin = 6
	settings.MinimumStartIntervalMS = 375
	settings.FailureWindow = 40
	settings.FailureTrigger = 5
	settings.InitialCooldownMS = 8000
	settings.MaximumCooldownMS = 120000
	settings.RecoverySuccesses = 9
	if _, err := keyStore.SaveProjectPrimaryRequestPressureSettings(settings); err != nil {
		t.Fatal(err)
	}
	manager := srv.manager.(*mockManager)
	manager.startResult = "pressure-session"
	body := jsonBody(t, map[string]interface{}{
		"seeds":      []string{"https://example.test"},
		"project_id": project.ID,
	})
	req := authRequest(httptest.NewRequest(http.MethodPost, "/api/crawl", body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("start full crawl: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(manager.startCalls) != 1 || manager.startCalls[0].PrimaryRequestPressure == nil {
		t.Fatalf("full crawl pressure config not passed: %+v", manager.startCalls)
	}
	pressure := manager.startCalls[0].PrimaryRequestPressure
	if pressure.MaxInFlightPerOrigin != 6 || pressure.MinimumStartInterval != 375*time.Millisecond || pressure.FailureTrigger != 5 || pressure.MaximumCooldown != 2*time.Minute || pressure.RecoverySuccesses != 9 {
		t.Fatalf("full crawl pressure = %+v", pressure)
	}
}

func TestDeltaCrawlRequestUsesResolvedProjectPrimaryRequestPressure(t *testing.T) {
	srv, _, keyStore := newTestServer(t)
	project, err := keyStore.CreateProject("pressure-delta-crawl")
	if err != nil {
		t.Fatal(err)
	}
	settings := apikeys.DefaultProjectPrimaryRequestPressureSettings(project.ID)
	settings.MaxInFlightPerOrigin = 3
	settings.MinimumStartIntervalMS = 50
	if _, err := keyStore.SaveProjectPrimaryRequestPressureSettings(settings); err != nil {
		t.Fatal(err)
	}
	result := &deltaCandidateResult{
		settings: &apikeys.ProjectDeltaSettings{ProjectID: project.ID, MaxDiscoveryDepth: 1},
		baseline: &storage.CrawlSession{ID: "baseline"},
		urls:     []string{"https://example.test/page"},
	}
	req, err := srv.deltaCrawlRequest(result)
	if err != nil {
		t.Fatal(err)
	}
	if req.PrimaryRequestPressure == nil || req.PrimaryRequestPressure.MaxInFlightPerOrigin != 3 || req.PrimaryRequestPressure.MinimumStartInterval != 50*time.Millisecond {
		t.Fatalf("delta crawl pressure = %+v", req.PrimaryRequestPressure)
	}
}
