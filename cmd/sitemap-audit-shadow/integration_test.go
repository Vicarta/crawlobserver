//go:build integration

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

func TestShadowReadOnlySettingsReconciliationAndRedaction(t *testing.T) {
	ctx := context.Background()
	writer, reader := shadowIntegrationStores(t)
	goodID := seedShadowSession(t, ctx, writer, 1)
	badID := seedShadowSession(t, ctx, writer, 2)
	defer cleanupShadowSessions(t, writer, goodID, badID)

	var readonly, executionTime, maxRows, maxBytes, maxMemory uint64
	if err := reader.Conn().QueryRow(ctx, `SELECT toUInt64(getSetting('readonly')), toUInt64(getSetting('max_execution_time')),
		toUInt64(getSetting('max_rows_to_read')), toUInt64(getSetting('max_bytes_to_read')), toUInt64(getSetting('max_memory_usage'))`).Scan(
		&readonly, &executionTime, &maxRows, &maxBytes, &maxMemory,
	); err != nil {
		t.Fatalf("reading shadow query settings failed")
	}
	if readonly != 1 || executionTime == 0 || maxRows == 0 || maxBytes == 0 || maxMemory == 0 {
		t.Fatalf("unexpected read-only query settings: readonly=%d execution=%d rows=%d bytes=%d memory=%d",
			readonly, executionTime, maxRows, maxBytes, maxMemory)
	}
	if executionTime > 30 || maxRows > 5000000 || maxBytes > 1073741824 || maxMemory > 1073741824 {
		t.Fatalf("shadow query settings exceed configured bounds: execution=%d rows=%d bytes=%d memory=%d",
			executionTime, maxRows, maxBytes, maxMemory)
	}

	good := inspectSession(ctx, reader, goodID)
	if good.Status != "passed" || good.Normalized.Sitemap["present"] != 1 || good.Legacy.TotalSitemapURLs != 1 {
		t.Fatalf("shadow fixture did not reconcile: %+v", good)
	}
	bad := inspectSession(ctx, reader, badID)
	if bad.Status != "failed" || bad.Reconciliation.ObservationIdentitiesMatch == nil || *bad.Reconciliation.ObservationIdentitiesMatch {
		t.Fatalf("observation identity mismatch was not rejected: %+v", bad)
	}

	var denied *clickhouse.Exception
	if err := reader.Conn().Exec(ctx, `INSERT INTO crawlobserver.sitemap_urls
		(crawl_session_id, sitemap_url, loc, lastmod, changefreq, priority) VALUES (?, ?, ?, '', '', '')`,
		uuid.NewString(), "https://example.test/sitemap.xml", "https://example.test/write-probe"); !errors.As(err, &denied) || denied.Code != 164 {
		t.Fatal("expected ClickHouse to deny the write explicitly as read-only")
	}

	missing := inspectSession(ctx, reader, uuid.NewString())
	encoded, err := json.Marshal(output{SchemaVersion: shadowSchemaVersion, ReadOnly: true, Status: "review", Sessions: []sessionReport{good, bad, missing}})
	if err != nil {
		t.Fatal("marshalling shadow output failed")
	}
	password := envFirst("CH_PASSWORD", "CLICKHOUSE_PASSWORD", "")
	if strings.Contains(string(encoded), "password") || (password != "" && strings.Contains(string(encoded), password)) {
		t.Fatal("shadow output contains a credential marker")
	}
	if missing.ErrorCode != "session_read_failed" {
		t.Fatalf("session failure was not reduced to a stable code: %+v", missing)
	}
}

func shadowIntegrationStores(t *testing.T) (*storage.Store, *storage.Store) {
	t.Helper()
	host := envFirst("CH_HOST", "CLICKHOUSE_HOST", "localhost")
	port := integrationPort()
	username := envFirst("CH_USER", "CLICKHOUSE_USER", "default")
	password := envFirst("CH_PASSWORD", "CLICKHOUSE_PASSWORD", "")
	writer, err := storage.NewStore(host, port, "default", username, password)
	if err != nil {
		if os.Getenv("CRAWLOBSERVER_REQUIRE_CLICKHOUSE") == "1" {
			t.Fatal("ClickHouse required but unavailable")
		}
		t.Skip("ClickHouse unavailable")
	}
	t.Cleanup(func() { _ = writer.Close() })
	ctx := context.Background()
	if err := writer.Conn().Exec(ctx, "CREATE DATABASE IF NOT EXISTS crawlobserver"); err != nil {
		t.Fatal("creating ClickHouse fixture database failed")
	}
	if err := writer.Migrate(ctx); err != nil {
		t.Fatal("ClickHouse fixture migration failed")
	}
	reader, err := storage.NewReadOnlyStore(host, port, "default", username, password)
	if err != nil {
		t.Fatal("opening bounded read-only ClickHouse connection failed")
	}
	t.Cleanup(func() { _ = reader.Close() })
	return writer, reader
}

func integrationPort() int {
	value := envFirst("CH_PORT", "CLICKHOUSE_PORT", strconv.Itoa(defaultCHPort))
	port, err := strconv.Atoi(value)
	if err != nil {
		return defaultCHPort
	}
	return port
}

func seedShadowSession(t *testing.T, ctx context.Context, store *storage.Store, observedIdentities uint64) string {
	t.Helper()
	id := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Millisecond)
	url := "https://example.test/" + strings.ReplaceAll(id, "-", "")
	sitemapURL := "https://example.test/sitemap.xml"
	if err := store.InsertSession(ctx, &storage.CrawlSession{
		ID: id, StartedAt: now, FinishedAt: now, Status: "completed", SeedURLs: []string{"https://example.test"}, Config: "{}",
	}); err != nil {
		t.Fatal("inserting shadow fixture session failed")
	}
	if err := store.Conn().Exec(ctx, `INSERT INTO crawlobserver.sitemap_urls
		(crawl_session_id, sitemap_url, loc, lastmod, changefreq, priority) VALUES (?, ?, ?, '', '', '')`,
		id, sitemapURL, url); err != nil {
		t.Fatal("inserting legacy sitemap fixture failed")
	}
	if err := store.InsertSitemapObservation(ctx, storage.SitemapObservationRow{
		CrawlSessionID: id, SourceSessionID: id, Trust: storage.SitemapObservationComplete,
		ReasonCode: "complete", AttemptedDocuments: 1, SucceededDocuments: 1,
		ObservedEntries: 1, ObservedIdentities: observedIdentities, FetchedAt: now, PersistenceStatus: "stored",
	}); err != nil {
		t.Fatal("inserting sitemap observation fixture failed")
	}
	if err := store.InsertSitemapURLEvidence(ctx, []storage.SitemapURLEvidenceRow{{
		CrawlSessionID: id, SourceSessionID: id, IdentityKey: url, IdentityKind: storage.SitemapIdentityValid,
		SourceSitemapURL: sitemapURL, EntryIndex: 0, HasLocElement: true, LexicalLoc: url, DecodedLoc: url,
		ComparisonLoc: url, NormalizedURL: url, MatchProvenance: storage.SitemapMatchExact,
		LastModClassification: storage.SitemapLastModMissing, RecordedAt: now,
	}}); err != nil {
		t.Fatal("inserting normalized sitemap fixture failed")
	}
	if err := store.Conn().Exec(ctx, `INSERT INTO crawlobserver.pages
		(crawl_session_id, url, final_url, requested_url, status_code, content_type, is_indexable, crawled_at,
		outcome_source_session_id, sitemap_observation_cohort_id, outcome_observed_at, outcome_status_code,
		outcome_final_status_code, sitemap_eligibility_state)
		VALUES (?, ?, ?, ?, 200, 'text/html', true, ?, ?, ?, ?, 200, 200, 'eligible')`,
		id, url, url, url, now, id, id, now); err != nil {
		t.Fatal("inserting page outcome fixture failed")
	}
	return id
}

func cleanupShadowSessions(t *testing.T, store *storage.Store, sessionIDs ...string) {
	t.Helper()
	ctx := context.Background()
	for _, id := range sessionIDs {
		for _, table := range []string{
			"crawl_sessions", "pages", "sitemap_urls", "sitemap_observations", "sitemap_url_evidence", "sitemap_url_dispositions",
		} {
			column := "crawl_session_id"
			if table == "crawl_sessions" {
				column = "id"
			}
			query := "ALTER TABLE crawlobserver." + table + " DELETE WHERE " + column + " = ? SETTINGS mutations_sync = 2"
			if err := store.Conn().Exec(ctx, query, id); err != nil {
				t.Log("fixture cleanup did not complete")
			}
		}
	}
}
