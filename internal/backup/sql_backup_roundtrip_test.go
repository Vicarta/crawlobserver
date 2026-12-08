//go:build integration

package backup

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSitemapSQLBackupRestoreRehearsal(t *testing.T) {
	endpoint := os.Getenv("CH_TEST_HTTP_URL")
	if endpoint == "" {
		t.Skip("CH_TEST_HTTP_URL must name a disposable loopback ClickHouse")
	}
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" ||
		net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback() {
		t.Fatal("refusing to restore outside a disposable loopback ClickHouse")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	db := fmt.Sprintf("sitemap_backup_fixture_%d", time.Now().UnixNano())
	query := func(sql string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(sql))
		if err != nil {
			return "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil || resp.StatusCode != 200 {
			return "", fmt.Errorf("ClickHouse HTTP %d: %s (%v)", resp.StatusCode, string(body), err)
		}
		return strings.TrimSpace(string(body)), nil
	}
	for _, sql := range []string{
		"CREATE DATABASE " + db,
		"CREATE TABLE " + db + ".sitemap_observations (session_id String, trust String) ENGINE = MergeTree ORDER BY session_id",
		"INSERT INTO " + db + ".sitemap_observations VALUES ('fixture-session', 'complete')",
	} {
		if _, err := query(sql); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := query("DROP DATABASE IF EXISTS " + db); err != nil {
			t.Logf("cleanup fixture: %v", err)
		}
	})
	opts := SQLBackupOptions{CHURL: endpoint, Database: db, Username: "default", BackupDir: t.TempDir()}
	backup, err := CreateSQLBackup(ctx, opts, "sitemap-fixture")
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(opts.BackupDir, backup.Filename)
	if _, err := query("TRUNCATE TABLE " + db + ".sitemap_observations"); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSQLBackup(ctx, archive, opts); err != nil {
		t.Fatal(err)
	}
	got, err := query("SELECT session_id, trust FROM " + db + ".sitemap_observations")
	if err != nil || got != "fixture-session\tcomplete" {
		t.Fatalf("restored row: %q (%v)", got, err)
	}
}
