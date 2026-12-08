package server

import (
	"context"
	"net/http"

	"github.com/SEObserver/crawlobserver/internal/storage"
)

type snapshotServerErrorReader interface {
	GetPublishedProjectCurrentSnapshot(context.Context, string) (*storage.ProjectCurrentSnapshot, error)
	ReadSnapshotServerErrors(context.Context, string, int, int) (storage.SnapshotServerErrorReport, error)
}

func (s *Server) handleSnapshotServerErrors(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !requireProjectAccess(w, r, projectID) {
		return
	}
	store, ok := s.store.(snapshotServerErrorReader)
	if !ok {
		writeError(w, http.StatusNotImplemented, "snapshot server-error evidence unavailable")
		return
	}
	snap, err := store.GetPublishedProjectCurrentSnapshot(r.Context(), projectID)
	if err != nil && isNotFoundErr(err) {
		writeError(w, http.StatusNotFound, "no published current snapshot")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	if snap == nil || snap.ProjectID != projectID {
		writeError(w, http.StatusNotFound, "no published current snapshot")
		return
	}
	limit, offset := clampPagination(queryInt(r, "limit", 25), queryInt(r, "offset", 0))
	report, err := store.ReadSnapshotServerErrors(r.Context(), snap.CurrentSessionID, min(limit, 100), offset)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, report)
}
