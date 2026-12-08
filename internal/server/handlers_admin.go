package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/applog"
	"github.com/SEObserver/crawlobserver/internal/backup"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/SEObserver/crawlobserver/internal/updater"
)

func (s *Server) handleStorageStats(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	stats, err := s.store.StorageStats(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, stats)
}

func (s *Server) handleSessionStorage(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	stats, err := s.store.SessionStorageStats(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, stats)
}

func (s *Server) handleGlobalStats(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}

	sessionStats, storageResult, err := s.store.GlobalStats(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}

	// Get exact per-session storage from system.parts
	sessionStorage, err := s.store.SessionStorageStats(r.Context())
	if err != nil {
		// Non-fatal: fall back to proportional estimation
		applog.Warnf("server", "session storage stats unavailable: %v", err)
		sessionStorage = map[string]uint64{}
	}

	// Load sessions
	sessions, err := s.store.ListSessions(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}

	// Load projects
	var projectMap map[string]string // id -> name
	if s.keyStore != nil {
		projects, _ := s.keyStore.ListProjects()
		projectMap = make(map[string]string, len(projects))
		for _, p := range projects {
			projectMap[p.ID] = p.Name
		}
	}

	// Build session-to-project mapping
	type sessionInfo struct {
		ProjectID *string
		SeedURLs  []string
	}
	sessionMap := map[string]sessionInfo{}
	for _, sess := range sessions {
		sessionMap[sess.ID] = sessionInfo{ProjectID: sess.ProjectID, SeedURLs: sess.SeedURLs}
	}

	// Aggregate by project
	type projectStats struct {
		ProjectID    *string `json:"project_id"`
		ProjectName  string  `json:"project_name"`
		Sessions     int     `json:"sessions"`
		TotalPages   uint64  `json:"total_pages"`
		TotalLinks   uint64  `json:"total_links"`
		ErrorCount   uint64  `json:"error_count"`
		AvgFetchMs   float64 `json:"avg_fetch_ms"`
		StorageBytes uint64  `json:"storage_bytes"`
	}

	type fetchAcc struct {
		sum   float64
		count uint64
	}

	projectAgg := map[string]*projectStats{}
	projectFetch := map[string]*fetchAcc{}
	var globalPages, globalLinks, globalErrors uint64
	var globalFetchSum float64
	var globalFetchCount uint64

	for _, gs := range sessionStats {
		info, ok := sessionMap[gs.SessionID]
		if !ok {
			// Data partitions without a visible crawl_sessions row are not user-facing
			// sessions. They can be synthetic snapshots or stale orphaned partitions,
			// and must not be grouped as "(No project)" in the Stats UI.
			continue
		}
		key := ""
		if info.ProjectID != nil {
			key = *info.ProjectID
		}
		ps, ok := projectAgg[key]
		if !ok {
			ps = &projectStats{ProjectID: info.ProjectID}
			if info.ProjectID != nil && projectMap != nil {
				ps.ProjectName = projectMap[*info.ProjectID]
			} else {
				ps.ProjectName = "(No project)"
			}
			projectAgg[key] = ps
			projectFetch[key] = &fetchAcc{}
		}
		ps.Sessions++
		ps.TotalPages += gs.TotalPages
		ps.TotalLinks += gs.TotalLinks
		ps.ErrorCount += gs.ErrorCount

		fa := projectFetch[key]
		fa.sum += gs.AvgFetchMs * float64(gs.TotalPages)
		fa.count += gs.TotalPages

		globalFetchSum += gs.AvgFetchMs * float64(gs.TotalPages)
		globalFetchCount += gs.TotalPages

		// Exact storage from system.parts partitions
		ps.StorageBytes += sessionStorage[gs.SessionID]

		globalPages += gs.TotalPages
		globalLinks += gs.TotalLinks
		globalErrors += gs.ErrorCount
	}

	// Compute weighted avg fetch per project
	for key, ps := range projectAgg {
		if fa := projectFetch[key]; fa.count > 0 {
			ps.AvgFetchMs = fa.sum / float64(fa.count)
		}
	}

	projectList := make([]projectStats, 0, len(projectAgg))
	for _, ps := range projectAgg {
		projectList = append(projectList, *ps)
	}

	var globalAvgFetch float64
	if globalFetchCount > 0 {
		globalAvgFetch = globalFetchSum / float64(globalFetchCount)
	}

	var totalStorage uint64
	for _, t := range storageResult.Tables {
		totalStorage += t.BytesOnDisk
	}

	writeJSON(w, map[string]interface{}{
		"total_pages":    globalPages,
		"total_links":    globalLinks,
		"total_errors":   globalErrors,
		"avg_fetch_ms":   globalAvgFetch,
		"total_storage":  totalStorage,
		"total_sessions": len(sessions),
		"projects":       projectList,
		"storage_tables": storageResult.Tables,
	})
}

// --- Project handlers ---

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	auth := apikeys.FromContext(r.Context())
	if auth != nil && !auth.IsAdmin() {
		projects, err := s.visibleProjects(auth, r.URL.Query().Get("search"))
		if err != nil {
			internalError(w, r, err)
			return
		}
		if r.URL.Query().Get("limit") != "" {
			limit, offset := clampPagination(queryInt(r, "limit", 30), queryInt(r, "offset", 0))
			total := len(projects)
			end := offset + limit
			if offset > total {
				offset = total
			}
			if end > total {
				end = total
			}
			writeJSON(w, map[string]any{
				"projects": projects[offset:end],
				"total":    total,
			})
			return
		}
		writeJSON(w, projects)
		return
	}

	// Paginated mode if ?limit= is present
	if r.URL.Query().Get("limit") != "" {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 30
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, offset = clampPagination(limit, offset)
		search := r.URL.Query().Get("search")

		projects, total, err := s.keyStore.ListProjectsPaginated(limit, offset, search)
		if err != nil {
			internalError(w, r, err)
			return
		}
		writeJSON(w, map[string]any{
			"projects": projects,
			"total":    total,
		})
		return
	}

	projects, err := s.keyStore.ListProjects()
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, projects)
}

func (s *Server) visibleProjects(auth *apikeys.AuthInfo, search string) ([]apikeys.Project, error) {
	allowed := map[string]struct{}{}
	for _, id := range auth.AllowedProjectIDs() {
		allowed[id] = struct{}{}
	}
	search = strings.ToLower(strings.TrimSpace(search))
	all, err := s.keyStore.ListProjects()
	if err != nil {
		return nil, err
	}
	projects := make([]apikeys.Project, 0, len(allowed))
	for _, project := range all {
		if _, ok := allowed[project.ID]; !ok {
			continue
		}
		if search != "" && !strings.Contains(strings.ToLower(project.Name), search) {
			continue
		}
		projects = append(projects, project)
	}
	return projects, nil
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	p, err := s.keyStore.CreateProject(req.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to create project")
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, p)
}

func (s *Server) handleRenameProject(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := s.keyStore.RenameProject(id, req.Name); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, map[string]string{"status": "renamed"})
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	lock := qualityPromotionLock(id)
	lock.Lock()
	defer lock.Unlock()
	if err := s.deleteProjectCurrentSnapshot(r.Context(), id); err != nil {
		internalError(w, r, err)
		return
	}
	if err := s.keyStore.DeleteProject(id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

func (s *Server) handleDeleteProjectWithSessions(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	lock := qualityPromotionLock(id)
	lock.Lock()
	defer lock.Unlock()
	if err := s.deleteProjectCurrentSnapshot(r.Context(), id); err != nil {
		internalError(w, r, err)
		return
	}

	// List all sessions belonging to this project
	sessions, err := s.store.ListSessions(r.Context(), id)
	if err != nil {
		internalError(w, r, err)
		return
	}

	// Delete each session (skip running ones)
	for _, sess := range sessions {
		if s.manager.IsRunning(sess.ID) {
			continue
		}
		if err := s.store.DeleteSession(r.Context(), sess.ID); err != nil {
			applog.Errorf("server", "failed to delete session %s: %v", sess.ID, err)
			internalError(w, r, fmt.Errorf("deleting session %s: %w", sess.ID, err))
			return
		}
	}

	// Delete the project itself
	if err := s.keyStore.DeleteProject(id); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

func (s *Server) handleAssociateSession(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	pid := r.PathValue("pid")
	sid := r.PathValue("sid")

	// Verify project exists
	if _, err := s.keyStore.GetProject(pid); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	if err := s.store.UpdateSessionProject(r.Context(), sid, &pid); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, map[string]string{"status": "associated"})
}

func (s *Server) handleDisassociateSession(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	sid := r.PathValue("sid")
	if err := s.store.UpdateSessionProject(r.Context(), sid, nil); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, map[string]string{"status": "disassociated"})
}

// --- API Key handlers ---

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	keys, err := s.keyStore.ListAPIKeys()
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, keys)
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	var req struct {
		Name       string  `json:"name"`
		Type       string  `json:"type"`
		ProjectID  *string `json:"project_id"`
		Capability string  `json:"capability"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.Type == "" {
		writeError(w, http.StatusBadRequest, "name and type are required")
		return
	}
	result, err := s.keyStore.CreateAPIKeyWithCapability(req.Name, req.Type, req.ProjectID, req.Capability)
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to create API key")
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, result)
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	id := r.PathValue("id")
	if err := s.keyStore.DeleteAPIKey(id); err != nil {
		writeError(w, http.StatusNotFound, "API key not found")
		return
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

// --- Update & Backup handlers ---

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.UpdateStatus == nil {
		writeJSON(w, map[string]interface{}{"available": false, "current_version": updater.Version, "update_supported": updater.IsSelfUpdateSupported()})
		return
	}
	snap := s.UpdateStatus.Snapshot()
	if !updater.IsSelfUpdateSupported() {
		snap.Available = false
	}
	writeJSON(w, map[string]interface{}{
		"available":        snap.Available,
		"current_version":  snap.CurrentVersion,
		"latest_version":   snap.LatestVersion,
		"release_url":      snap.ReleaseURL,
		"checked_at":       snap.CheckedAt,
		"error":            snap.Error,
		"update_supported": updater.IsSelfUpdateSupported(),
	})
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	if updater.IsDockerBuild() {
		writeError(w, http.StatusBadRequest, "self-update is not supported for this deployment; update via Docker Compose")
		return
	}
	if s.UpdateStatus == nil {
		writeError(w, http.StatusBadRequest, "update check not available")
		return
	}
	release := s.UpdateStatus.Release()
	if release == nil {
		writeError(w, http.StatusBadRequest, "no release info available, check for updates first")
		return
	}

	// Auto-backup SQLite + config before applying update
	if s.BackupOpts != nil && s.BackupOpts.SQLitePath != "" {
		weeklyRetention := s.cfg != nil && s.cfg.Backup.RetainWeekly == 1
		preUpdateOpts := backup.BackupOptions{
			SQLitePath: s.BackupOpts.SQLitePath,
			ConfigPath: s.BackupOpts.ConfigPath,
			BackupDir:  s.BackupOpts.BackupDir,
			PreUpdate:  weeklyRetention,
		}
		info, err := backup.Create(preUpdateOpts, updater.Version)
		if err != nil {
			applog.Warnf("server", "pre-update backup failed: %v", err)
		} else {
			applog.Infof("server", "Pre-update backup created: %s", info.Filename)
		}
		if weeklyRetention {
			applog.Info("server", "Calendar backup pruning deferred until a full archive succeeds")
		} else {
			s.pruneBackupRetention(s.BackupOpts.BackupDir, time.Now())
		}
	}

	if s.IsDesktop {
		newAppPath, err := updater.DownloadDesktopUpdate(release)
		if err != nil {
			internalError(w, r, err)
			return
		}
		if err := updater.SelfUpdateDesktop(newAppPath); err != nil {
			internalError(w, r, err)
			return
		}
	} else {
		tmpPath, err := updater.DownloadUpdate(release)
		if err != nil {
			internalError(w, r, err)
			return
		}
		if err := updater.SelfUpdate(tmpPath); err != nil {
			internalError(w, r, err)
			return
		}
	}

	writeJSON(w, map[string]string{"status": "installed", "message": "Restart the application to use the new version."})
}

func (s *Server) handleListBackups(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	backupDir := s.backupDir()
	if backupDir == "" {
		writeJSON(w, []backup.BackupInfo{})
		return
	}
	backups, err := backup.ListBackups(backupDir)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if backups == nil {
		backups = []backup.BackupInfo{}
	}
	writeJSON(w, backups)
}

// backupDir returns the configured backup directory from either SQLBackupOpts or BackupOpts.
func (s *Server) backupDir() string {
	if s.SQLBackupOpts != nil {
		return s.SQLBackupOpts.BackupDir
	}
	if s.BackupOpts != nil {
		return s.BackupOpts.BackupDir
	}
	return ""
}

func (s *Server) backupRetain() int {
	retain := s.ExportRetain
	if retain < 1 && s.cfg != nil {
		retain = s.cfg.Backup.Retain
	}
	if retain < 1 {
		return 5
	}
	return retain
}

func (s *Server) backupRetentionPolicy() (int, int, *time.Location, error) {
	retain := s.backupRetain()
	weekly := 0
	timezone := ""
	if s.cfg != nil {
		weekly = s.cfg.Backup.RetainWeekly
		timezone = s.cfg.Backup.Timezone
	}
	if weekly != 0 && weekly != 1 {
		return 0, 0, nil, fmt.Errorf("backup.retain_weekly must be 0 or 1")
	}
	location := time.Local
	if weekly == 1 {
		var err error
		location, err = backup.RetentionLocation(timezone)
		if err != nil {
			return 0, 0, nil, err
		}
	}
	return retain, weekly, location, nil
}

func (s *Server) pruneBackupRetention(backupDir string, now time.Time) {
	retain, weekly, location, err := s.backupRetentionPolicy()
	if err != nil {
		applog.Errorf("server", "Backup retention failed: %v", err)
		return
	}
	pruned, err := backup.PruneBackupsWithPolicy(backupDir, retain, weekly, location, now)
	if err != nil {
		applog.Errorf("server", "Backup retention failed: %v", err)
		return
	}
	if pruned > 0 {
		applog.Infof("server", "Pruned %d old backup(s)", pruned)
	}
	if weekly != 1 {
		return
	}
	archiveTimes, err := s.retainedArchiveTimes(backupDir, retain, weekly, location, now)
	if err != nil {
		applog.Errorf("server", "Reading retained backups for critical export retention failed: %v", err)
		return
	}
	if pruned, err := storage.PruneWeeklyCriticalExports(s.criticalExportDir(backupDir), location, archiveTimes, now); err != nil {
		applog.Errorf("server", "Critical export retention failed: %v", err)
	} else if pruned > 0 {
		applog.Infof("server", "Pruned %d old critical export(s)", pruned)
	}
}

func (s *Server) retainedArchiveTimes(backupDir string, retain, weekly int, location *time.Location, now time.Time) ([]time.Time, error) {
	backups, err := backup.ListBackups(backupDir)
	if err != nil {
		return nil, err
	}
	retained, err := backup.BackupsToRetain(backups, retain, weekly, location, now)
	if err != nil {
		return nil, err
	}
	times := make([]time.Time, 0, len(retained))
	for _, archive := range retained {
		if backup.IsPreUpdateBackupFilename(archive.Filename) {
			continue
		}
		times = append(times, archive.CreatedAt)
	}
	return times, nil
}

func (s *Server) criticalExportDir(backupDir string) string {
	if s.ExportDir != "" {
		return s.ExportDir
	}
	return filepath.Join(backupDir, "exports")
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}

	// SQL backup for external ClickHouse (no restart needed)
	if s.SQLBackupOpts != nil {
		applog.Info("server", "Creating SQL backup (live, no ClickHouse restart)...")
		info, err := backup.CreateSQLBackup(r.Context(), *s.SQLBackupOpts, updater.Version)
		if err != nil {
			internalError(w, r, err)
			return
		}
		s.pruneBackupRetention(s.SQLBackupOpts.BackupDir, time.Now())
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, info)
		return
	}

	// Filesystem backup for managed ClickHouse (requires restart)
	if s.BackupOpts == nil {
		writeError(w, http.StatusBadRequest, "backup not configured")
		return
	}

	if s.StopClickHouse != nil {
		applog.Info("server", "Stopping ClickHouse for backup...")
		s.StopClickHouse()
	}

	info, err := backup.Create(*s.BackupOpts, updater.Version)

	if s.StartClickHouse != nil {
		applog.Info("server", "Restarting ClickHouse after backup...")
		if startErr := s.StartClickHouse(); startErr != nil {
			applog.Warnf("server", "failed to restart ClickHouse: %v", startErr)
		}
	}

	if err != nil {
		internalError(w, r, err)
		return
	}

	s.pruneBackupRetention(s.BackupOpts.BackupDir, time.Now())

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, info)
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}

	dir := s.backupDir()
	if dir == "" {
		writeError(w, http.StatusBadRequest, "backup not configured")
		return
	}

	var req struct {
		Filename string `json:"filename"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Filename == "" {
		writeError(w, http.StatusBadRequest, "filename is required")
		return
	}

	cleanName := filepath.Base(req.Filename)
	if cleanName == "." || cleanName == "/" || cleanName == "\\" {
		writeError(w, http.StatusBadRequest, "invalid filename")
		return
	}

	archivePath := filepath.Join(dir, cleanName)
	if _, err := os.Stat(archivePath); err != nil {
		writeError(w, http.StatusNotFound, "backup not found")
		return
	}

	// SQL restore for external ClickHouse
	if s.SQLBackupOpts != nil {
		applog.Info("server", "Restoring SQL backup (live)...")
		if err := backup.RestoreSQLBackup(r.Context(), archivePath, *s.SQLBackupOpts); err != nil {
			internalError(w, r, err)
			return
		}
		writeJSON(w, map[string]string{"status": "restored", "message": "Data restored successfully."})
		return
	}

	// Filesystem restore for managed ClickHouse
	if s.StopClickHouse != nil {
		applog.Info("server", "Stopping ClickHouse for restore...")
		s.StopClickHouse()
	}

	err := backup.Restore(archivePath, *s.BackupOpts)

	if s.StartClickHouse != nil {
		applog.Info("server", "Restarting ClickHouse after restore...")
		if startErr := s.StartClickHouse(); startErr != nil {
			applog.Warnf("server", "failed to restart ClickHouse: %v", startErr)
		}
	}

	if err != nil {
		internalError(w, r, err)
		return
	}

	writeJSON(w, map[string]string{"status": "restored", "message": "Restart the application to apply restored data."})
}

func (s *Server) handleDeleteBackup(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	dir := s.backupDir()
	if dir == "" {
		writeError(w, http.StatusBadRequest, "backup not configured")
		return
	}
	name := filepath.Base(r.PathValue("name"))
	if name == "." || name == "/" || name == "\\" {
		writeError(w, http.StatusBadRequest, "invalid filename")
		return
	}
	archivePath := filepath.Join(dir, name)
	if err := backup.DeleteBackup(archivePath); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

func (s *Server) handleExportCritical(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	if s.ExportDir == "" {
		writeError(w, http.StatusBadRequest, "export not configured")
		return
	}
	applog.Info("server", "Starting critical table export...")
	retain, weekly, _, err := s.backupRetentionPolicy()
	if err != nil {
		internalError(w, r, err)
		return
	}
	if weekly == 1 {
		retain = 0
	} else {
		retain = s.ExportRetain
		if retain < 1 {
			retain = 5
		}
	}
	if err := s.store.ExportCriticalTables(r.Context(), s.ExportDir, retain); err != nil {
		internalError(w, r, err)
		return
	}
	// Calendar-based exports are pruned only after a successful full archive.
	applog.Info("server", "Critical table export complete")
	writeJSON(w, map[string]string{"status": "exported", "dir": s.ExportDir})
}

// --- Session label & batch handlers ---

func (s *Server) handleRenameSession(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	sid := r.PathValue("sid")
	var req struct {
		Label string `json:"label"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := s.store.UpdateSessionLabel(r.Context(), sid, req.Label); err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, map[string]string{"status": "renamed"})
}

func (s *Server) handleBatchAssignSessions(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	pid := r.PathValue("pid")
	var req struct {
		SessionIDs []string `json:"session_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.SessionIDs) == 0 {
		writeError(w, http.StatusBadRequest, "session_ids required")
		return
	}
	if _, err := s.keyStore.GetProject(pid); err != nil {
		writeError(w, http.StatusNotFound, "project not found")
		return
	}
	for _, sid := range req.SessionIDs {
		if err := s.store.UpdateSessionProject(r.Context(), sid, &pid); err != nil {
			internalError(w, r, err)
			return
		}
	}
	writeJSON(w, map[string]string{"status": "assigned", "count": strconv.Itoa(len(req.SessionIDs))})
}

// --- Logs handlers ---

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 100
	}
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, offset = clampPagination(limit, offset)
	level := r.URL.Query().Get("level")
	component := r.URL.Query().Get("component")
	search := r.URL.Query().Get("search")

	logs, total, err := s.store.ListLogs(r.Context(), limit, offset, level, component, search)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, map[string]any{
		"logs":  logs,
		"total": total,
	})
}

func (s *Server) handleExportLogs(w http.ResponseWriter, r *http.Request) {
	if !requireFullAccess(w, r) {
		return
	}
	logs, err := s.store.ExportLogs(r.Context())
	if err != nil {
		internalError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", "attachment; filename=application_logs.jsonl")
	enc := json.NewEncoder(w)
	for _, l := range logs {
		enc.Encode(l)
	}
}
