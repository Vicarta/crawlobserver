package server

import (
	"encoding/json"
	"net/http"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/crawler"
)

func (s *Server) projectPrimaryRequestPressureSettings(projectID string) (*apikeys.ProjectPrimaryRequestPressureSettings, error) {
	global := config.DefaultPrimaryRequestPressureConfig()
	if s.cfg != nil {
		global = s.cfg.Crawler.PrimaryRequestPressure
	}
	if s.keyStore == nil {
		settings := apikeys.ProjectPrimaryRequestPressureSettingsFromConfig(projectID, global)
		return &settings, nil
	}
	settings, err := s.keyStore.GetProjectPrimaryRequestPressureSettings(projectID)
	if err != nil {
		return nil, err
	}
	if settings.UpdatedAt.IsZero() {
		effective := apikeys.ProjectPrimaryRequestPressureSettingsFromConfig(projectID, global)
		settings = &effective
	}
	return settings, nil
}

func (s *Server) applyProjectPrimaryRequestPressureSettings(req *crawler.CrawlRequest) error {
	if req.ProjectID == nil || s.keyStore == nil {
		return nil
	}
	settings, err := s.projectPrimaryRequestPressureSettings(*req.ProjectID)
	if err != nil {
		return err
	}
	pressure := settings.ToConfig()
	req.PrimaryRequestPressure = &pressure
	return nil
}

func (s *Server) handleProjectPrimaryRequestPressureSettings(w http.ResponseWriter, r *http.Request) {
	if s.keyStore == nil {
		writeError(w, http.StatusServiceUnavailable, "project storage unavailable")
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	settings, err := s.projectPrimaryRequestPressureSettings(projectID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, settings)
}

func (s *Server) handleUpdateProjectPrimaryRequestPressureSettings(w http.ResponseWriter, r *http.Request) {
	if s.keyStore == nil {
		writeError(w, http.StatusServiceUnavailable, "project storage unavailable")
		return
	}
	if !requireAdminAccess(w, r) {
		return
	}
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	var body apikeys.ProjectPrimaryRequestPressureSettings
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body.ProjectID = projectID
	if err := body.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	settings, err := s.keyStore.SaveProjectPrimaryRequestPressureSettings(body)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, settings)
}
