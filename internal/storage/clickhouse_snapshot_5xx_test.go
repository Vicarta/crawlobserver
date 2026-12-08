package storage

import (
	"testing"
	"time"
)

func TestSnapshotServerErrorIndependentConfirmation(t *testing.T) {
	now := time.Now()
	const page = "https://example.test/about"
	initial := applySnapshotServerError(snapshotServerError{}, page, "delta-a", 200, 500, now, 2)
	if initial.State != "pending" || len(initial.Observations) != 1 || initial.StatusCode != 500 {
		t.Fatalf("first failure was not quarantined: %+v", initial)
	}
	replay := applySnapshotServerError(initial, page, "delta-a", 200, 503, now.Add(time.Minute), 2)
	if replay.State != "pending" || len(replay.Observations) != 1 || replay.StatusCode != 500 || !replay.LastSeenAt.Equal(now) {
		t.Fatalf("replay advanced confirmation: %+v", replay)
	}
	for _, inconclusive := range []uint16{0, 304} {
		if got := applySnapshotServerError(replay, page, "delta-b", 200, inconclusive, now, 2); got.State != "pending" {
			t.Fatalf("%d resolved pending state: %+v", inconclusive, got)
		}
	}
	confirmed := applySnapshotServerError(replay, page, "delta-b", 200, 503, now.Add(time.Minute), 2)
	if confirmed.State != "confirmed" || len(confirmed.Observations) != 2 || confirmed.StatusCode != 503 {
		t.Fatalf("independent failure did not confirm: %+v", confirmed)
	}
	if cleared := applySnapshotServerError(confirmed, page, "delta-c", 503, 200, now, 2); cleared.State != "" {
		t.Fatalf("success did not clear confirmation: %+v", cleared)
	}
}
