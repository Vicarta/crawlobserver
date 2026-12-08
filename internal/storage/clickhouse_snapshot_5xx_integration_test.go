//go:build integration

package storage

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSnapshotServerErrorProtectsPageAndLinksUntilIndependentConfirmation(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	initial, first, second, pending, confirmed := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	const url = "https://example.test/about"
	for i, item := range []struct {
		id     string
		status uint16
	}{
		{initial, 200}, {first, 500}, {second, 503},
	} {
		at := now.Add(time.Duration(i) * time.Minute)
		if err := s.InsertPages(ctx, []PageRow{{CrawlSessionID: item.id, URL: url, StatusCode: item.status, CrawledAt: at}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InsertLinks(ctx, []LinkRow{{CrawlSessionID: initial, SourceURL: url, TargetURL: "https://example.test/contact", CrawledAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertLinks(ctx, []LinkRow{{CrawlSessionID: second, SourceURL: url, TargetURL: "https://example.test/status", CrawledAt: now}}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []struct {
		prior, candidate, delta, state string
		status                         uint16
		links, protected, observations int
	}{
		{initial, pending, first, "pending", 200, 1, 1, 1},
		{pending, confirmed, second, "confirmed", 503, 0, 0, 2},
	} {
		if err := s.copySnapshotPages(ctx, stage.prior, stage.candidate); err != nil {
			t.Fatal(err)
		}
		if err := s.copySnapshotLinks(ctx, stage.prior, stage.candidate); err != nil {
			t.Fatal(err)
		}
		protected, err := s.prepareSnapshotServerErrors(ctx, stage.prior, stage.candidate, &CrawlSession{ID: stage.delta, FinishedAt: now}, 2)
		if err != nil || len(protected) != stage.protected {
			t.Fatalf("%s protection=%v err=%v", stage.state, protected, err)
		}
		if err := s.overlayDeltaPages(ctx, stage.candidate, stage.delta, protected...); err != nil {
			t.Fatal(err)
		}
		if err := s.overlayDeltaLinks(ctx, stage.candidate, stage.delta, protected...); err != nil {
			t.Fatal(err)
		}
		page, err := s.GetPage(ctx, stage.candidate, url)
		if err != nil || page.StatusCode != stage.status {
			t.Fatalf("%s status: want %d, got %+v (%v)", stage.state, stage.status, page, err)
		}
		var count uint64
		if err := s.conn.QueryRow(ctx, `SELECT count() FROM crawlobserver.links WHERE crawl_session_id = ?`, stage.candidate).Scan(&count); err != nil || int(count) != stage.links {
			t.Fatalf("%s links: want %d, got %d (%v)", stage.state, stage.links, count, err)
		}
		var state string
		if err := s.conn.QueryRow(ctx, `SELECT state, length(observations) FROM crawlobserver.current_snapshot_server_errors WHERE crawl_session_id = ?`, stage.candidate).Scan(&state, &count); err != nil || state != stage.state || int(count) != stage.observations {
			t.Fatalf("wrong evidence: %s %d (%v)", state, count, err)
		}
	}
	for id, status := range map[string]uint16{initial: 200, first: 500, second: 503} {
		page, err := s.GetPage(ctx, id, url)
		if err != nil || page.StatusCode != status {
			t.Fatalf("source %s changed: %+v (%v)", id, page, err)
		}
	}
}
