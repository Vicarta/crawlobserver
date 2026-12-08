package server

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

func (s *Server) sitemapAuditSession(w http.ResponseWriter, r *http.Request) *storage.CrawlSession {
	id := r.PathValue("id")
	if err := uuid.Validate(id); err != nil {
		writeError(w, http.StatusBadRequest, "invalid session ID")
		return nil
	}
	sess, err := s.store.GetSession(r.Context(), id)
	if err != nil || sess == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return nil
	}
	if auth := apikeys.FromContext(r.Context()); auth != nil && !auth.IsAdmin() &&
		(sess.ProjectID == nil || !auth.HasProjectAccess(*sess.ProjectID)) {
		writeError(w, http.StatusForbidden, "session not accessible with this API key")
		return nil
	}
	return sess
}

func (s *Server) handleSitemapAuditSummary(w http.ResponseWriter, r *http.Request) {
	sess := s.sitemapAuditSession(w, r)
	if sess == nil {
		return
	}
	summary, err := s.store.GetSitemapAuditSummary(r.Context(), sess.ID, sess.Status)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, summary)
}

func (s *Server) handleSitemapAuditRows(w http.ResponseWriter, r *http.Request) {
	sess := s.sitemapAuditSession(w, r)
	if sess == nil {
		return
	}
	filter, err := parseSitemapAuditFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	rows, err := s.store.ListSitemapAuditRows(r.Context(), sess.ID, sess.Status, filter)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if rows.Rows == nil {
		rows.Rows = []storage.SitemapAuditRow{}
	}
	writeJSON(w, rows)
}

func parseSitemapAuditFilter(r *http.Request) (storage.SitemapAuditFilter, error) {
	values := r.URL.Query()
	f := storage.SitemapAuditFilter{
		Universe: values.Get("universe"), Category: values.Get("category"), Source: values.Get("source"),
		Query: strings.TrimSpace(values.Get("q")), Verdict: values.Get("verdict"), Sort: values.Get("sort"),
		Direction: values.Get("direction"), Lineage: values.Get("lineage"), Classification: values.Get("classification"), Limit: 100,
	}
	if f.Universe == "" {
		f.Universe = "sitemap"
	}
	categories := []string{"", "present", "missing_404_410", "redirect", "error", "not_crawled"}
	switch f.Universe {
	case "sitemap":
	case "crawl_only":
		categories = []string{"", "actionable_missing", "expected_exclusion", "legacy_unknown"}
		if f.Source != "" || f.Verdict != "" || f.Classification != "" {
			return f, fmt.Errorf("source and lastmod filters are available only in the sitemap universe")
		}
	default:
		return f, fmt.Errorf("universe must be sitemap or crawl_only")
	}
	if !slices.Contains(categories, f.Category) {
		return f, fmt.Errorf("invalid category for the selected universe")
	}
	if !slices.Contains([]string{"", "aligned", "sitemap_stale", "sitemap_ahead", "not_comparable", "page_signal_missing", "future"}, f.Verdict) {
		return f, fmt.Errorf("invalid lastmod verdict")
	}
	if !slices.Contains([]string{"", "missing", "invalid", "valid_date", "valid_datetime", "future", "conflicting"}, f.Classification) {
		return f, fmt.Errorf("invalid lastmod classification")
	}
	if !slices.Contains([]string{"", "same_cohort", "prior_cohort", "unknown"}, f.Lineage) {
		return f, fmt.Errorf("invalid attempt lineage")
	}
	if !slices.Contains([]string{"", "url", "category"}, f.Sort) || !slices.Contains([]string{"", "asc", "desc"}, f.Direction) {
		return f, fmt.Errorf("invalid sort or direction")
	}
	if len(f.Query) > 2048 || len(f.Source) > 4096 {
		return f, fmt.Errorf("URL filter too long")
	}
	if raw := values.Get("status"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || n < 100 || n > 599 {
			return f, fmt.Errorf("status must be an HTTP status code")
		}
		f.Status = uint16(n)
	}
	if raw := values.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 1000 {
			return f, fmt.Errorf("limit must be between 1 and 1000")
		}
		f.Limit = n
	}
	if raw := values.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return f, fmt.Errorf("offset must be non-negative")
		}
		f.Offset = n
	}
	return f, nil
}
