package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/apikeys"
	"github.com/SEObserver/crawlobserver/internal/config"
	"github.com/SEObserver/crawlobserver/internal/storage"
	"github.com/google/uuid"
)

type fullRecrawlSnapshotReadStore struct {
	qualitySnapshotServerStore
	reads     int
	transform func(int, *storage.ProjectCurrentSnapshot, error) (*storage.ProjectCurrentSnapshot, error)
}

func (s *fullRecrawlSnapshotReadStore) GetProjectCurrentSnapshot(ctx context.Context, projectID string) (*storage.ProjectCurrentSnapshot, error) {
	s.reads++
	snapshot, err := s.qualitySnapshotServerStore.GetProjectCurrentSnapshot(ctx, projectID)
	if s.transform != nil {
		return s.transform(s.reads, snapshot, err)
	}
	return snapshot, err
}

func TestValidateFullRecrawlEventReasonsAndExplicitInputs(t *testing.T) {
	projectID := uuid.NewString()
	baselineID := uuid.NewString()
	seed := "https://example.test/"
	tests := []struct {
		name   string
		mutate func(*fullRecrawlEvent)
	}{
		{name: "missing trusted baseline", mutate: func(e *fullRecrawlEvent) {
			e.Reason, e.Profile, e.Seeds, e.CrawlScope = "missing_trusted_baseline", "server_default", []string{seed}, "host"
		}},
		{name: "scope changed", mutate: func(e *fullRecrawlEvent) {
			e.Reason, e.Seeds, e.CrawlScope = "scope_changed", []string{seed}, "domain"
		}},
		{name: "structure changed", mutate: func(e *fullRecrawlEvent) { e.Reason = "structure_changed" }},
		{name: "URL migration", mutate: func(e *fullRecrawlEvent) { e.Reason, e.Seeds = "url_migration", []string{seed} }},
		{name: "sitewide collection change", mutate: func(e *fullRecrawlEvent) {
			e.Reason, e.Collection = "sitewide_collection_change", &fullRecrawlCollection{StoreHTML: boolPtr(true)}
		}},
		{name: "Delta coverage gap", mutate: func(e *fullRecrawlEvent) { e.Reason = "delta_coverage_gap" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			event := fullRecrawlEvent{
				EventID: uuid.NewString(), ProjectID: projectID, Reason: "structure_changed",
				ObservedAt: time.Now().UTC(), EvidenceRef: "ticket/123",
				ExpectedBaselineSessionID: baselineID, ExpectedContentWatermarkSessionID: baselineID,
			}
			tt.mutate(&event)
			if event.Reason == "missing_trusted_baseline" {
				event.ExpectedBaselineSessionID = ""
				event.ExpectedContentWatermarkSessionID = ""
			}
			if err := validateFullRecrawlEvent(event); err != nil {
				t.Fatalf("validateFullRecrawlEvent() error = %v", err)
			}
		})
	}

	bad := fullRecrawlEvent{
		EventID: uuid.NewString(), ProjectID: projectID, Reason: "lastmod_shift",
		ObservedAt: time.Now().UTC(), EvidenceRef: "ticket/123", ExpectedBaselineSessionID: baselineID,
		ExpectedContentWatermarkSessionID: baselineID,
	}
	if err := validateFullRecrawlEvent(bad); err == nil {
		t.Fatal("unapproved inferred trigger reason was accepted")
	}
	bad.Reason = "url_migration"
	bad.Seeds = []string{"javascript:alert(1)"}
	if err := validateFullRecrawlEvent(bad); err == nil {
		t.Fatal("unsafe non-HTTP seed was accepted")
	}
}

func TestFullRecrawlEnrollmentWatermarkConsumesOldEventWithoutStarting(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	now := time.Now().UTC()
	event := fullRecrawlEvent{
		EventID: uuid.NewString(), ProjectID: fixture.projectID, Reason: "structure_changed",
		ObservedAt: now.Add(-time.Hour), EvidenceRef: "migration/old",
		ExpectedBaselineSessionID:         fixture.baseline.ID,
		ExpectedContentWatermarkSessionID: fixture.snapshot.ContentWatermarkSessionID,
	}
	dir, eventPath := writeFullRecrawlFixture(t, fixture, event, now.Add(-time.Minute))
	equalEvent := event
	equalEvent.EventID = uuid.NewString()
	equalEvent.ObservedAt = now.Add(-time.Minute)
	equalRaw, err := json.Marshal(equalEvent)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, equalEvent.EventID+".json"), equalRaw, 0600); err != nil {
		t.Fatal(err)
	}

	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err != nil || suppress {
		t.Fatalf("processFullRecrawlEvent() = (%t, %v), want ignored event without blocking Delta", suppress, err)
	}
	if len(fixture.manager.startCalls) != 0 {
		t.Fatalf("pre-enrollment event started crawl: %#v", fixture.manager.startCalls)
	}
	if _, err := os.Stat(eventPath); err != nil {
		t.Fatalf("operator event was unexpectedly removed: %v", err)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "ignored_before_enrollment" {
		t.Fatalf("pre-enrollment receipt = %#v, err %v", receipt, err)
	}
	raw, err = os.ReadFile(fullRecrawlReceiptPath(dir, equalEvent.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "ignored_before_enrollment" {
		t.Fatalf("equal-watermark receipt = %#v, err %v", receipt, err)
	}
}

func TestRunDueDeltaProjectsLaunchesOneFullRecrawlAndPersistsReceiptAcrossRestart(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	fixture.settings.Enabled = true
	fixture.settings.Timezone = "UTC"
	fixture.settings.ScheduleTime = time.Now().UTC().Add(time.Hour).Format("15:04")
	if _, err := fixture.keyStore.SaveProjectDeltaSettings(*fixture.settings); err != nil {
		t.Fatal(err)
	}
	setTrustedFullRecrawlConfig(t, fixture)
	pressureSettings := apikeys.DefaultProjectPrimaryRequestPressureSettings(fixture.projectID)
	pressureSettings.MaxInFlightPerOrigin = 7
	pressureSettings.MinimumStartIntervalMS = 75
	if _, err := fixture.keyStore.SaveProjectPrimaryRequestPressureSettings(pressureSettings); err != nil {
		t.Fatal(err)
	}
	before := *fixture.snapshot
	event := fullRecrawlEvent{
		EventID: uuid.NewString(), ProjectID: fixture.projectID, Reason: "structure_changed",
		ObservedAt: time.Now().UTC().Add(-time.Minute), EvidenceRef: "incident/structure-change",
		ExpectedBaselineSessionID:         fixture.baseline.ID,
		ExpectedContentWatermarkSessionID: fixture.snapshot.ContentWatermarkSessionID,
	}
	dir, _ := writeFullRecrawlFixture(t, fixture, event, time.Now().UTC().Add(-2*time.Minute))

	fixture.server.runDueDeltaProjects(context.Background())
	if len(fixture.manager.startCalls) != 1 {
		t.Fatalf("first tick StartCrawl calls = %d, want one", len(fixture.manager.startCalls))
	}
	req := fixture.manager.startCalls[0]
	if req.Label != "Automatic Full Crawl" || req.ProjectID == nil || *req.ProjectID != fixture.projectID {
		t.Fatalf("full-recrawl request binding = %#v", req)
	}
	if req.PrimaryRequestPressure == nil || req.PrimaryRequestPressure.MaxInFlightPerOrigin != 7 ||
		req.PrimaryRequestPressure.MinimumStartInterval != 75*time.Millisecond {
		t.Fatalf("full-recrawl primary request pressure = %#v", req.PrimaryRequestPressure)
	}
	if req.ReservedSessionID == "" || req.DeltaPlan != nil || req.DeltaPlannedPages != 0 || req.MaxPages != 0 || req.DiscoveryBudget != nil {
		t.Fatalf("full-recrawl request contains no reservation or Delta limits: %#v", req)
	}
	if req.PreservedCfg == nil || req.PreservedCfg.MaxPages != 777 ||
		req.PreservedCfg.CrawlScope != "domain" || !req.PreservedCfg.StoreHTML ||
		req.PreservedCfg.FetchSitemaps == nil || !*req.PreservedCfg.FetchSitemaps ||
		req.PreservedCfg.CrawlSitemapOnly || req.PreservedCfg.DeltaPlan != nil || req.PreservedCfg.DeltaPlannedPages != 0 || req.PreservedCfg.DiscoveryBudget != nil {
		t.Fatalf("preserved full-crawl config = %#v", req.PreservedCfg)
	}
	if !reflect.DeepEqual(*fixture.snapshot, before) {
		t.Fatal("starting Full Crawl mutated the previous Current Snapshot")
	}

	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil {
		t.Fatalf("read durable receipt: %v", err)
	}
	if receipt.Status != "started" || receipt.SessionID != req.ReservedSessionID ||
		receipt.CurrentSessionID != fixture.baseline.ID || receipt.SourceSessionID != fixture.snapshot.SourceSessionID {
		t.Fatalf("full-recrawl receipt = %#v", receipt)
	}

	// A fresh server instance sees the one-shot receipt and cannot repeat the launch.
	restarted := &Server{cfg: fixture.server.cfg, store: fixture.server.store, keyStore: fixture.keyStore, manager: fixture.manager}
	restarted.runDueDeltaProjects(context.Background())
	if len(fixture.manager.startCalls) != 1 {
		t.Fatalf("restart repeated Full Crawl; StartCrawl calls = %d", len(fixture.manager.startCalls))
	}
}

func TestFullRecrawlWaitsForProjectSessionsAndFailsClosedOnStorageError(t *testing.T) {
	for _, queued := range []bool{false, true} {
		name := "active"
		if queued {
			name = "queued"
		}
		t.Run(name, func(t *testing.T) {
			fixture := newDeltaLaunchFixture(t)
			setTrustedFullRecrawlConfig(t, fixture)
			event := validFullRecrawlEvent(fixture)
			writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
			if queued {
				fixture.manager.queued = map[string]bool{fixture.baseline.ID: true}
			} else {
				fixture.manager.running[fixture.baseline.ID] = true
			}
			suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
			if err != nil || !suppress || len(fixture.manager.startCalls) != 0 {
				t.Fatalf("busy project result = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
			}
			if !queued {
				fixture.manager.running[fixture.baseline.ID] = false
			} else {
				fixture.manager.queued[fixture.baseline.ID] = false
			}
			suppress, err = fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
			if err != nil || !suppress || len(fixture.manager.startCalls) != 1 {
				t.Fatalf("post-session result = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
			}
		})
	}

	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	fixture.server.store.(qualitySnapshotServerStore).mockStore.err = errors.New("storage unavailable")
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err == nil || !suppress || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("storage error result = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
}

func TestFullRecrawlStartFailureReceiptPreventsRetry(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	fixture.manager.startErr = errors.New("ambiguous manager error")
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err != nil || !suppress || len(fixture.manager.startCalls) != 1 {
		t.Fatalf("failed start result = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "start_failed" {
		t.Fatalf("failed-start receipt = %#v, err %v", receipt, err)
	}
	restarted := &Server{cfg: fixture.server.cfg, store: fixture.server.store, keyStore: fixture.keyStore, manager: fixture.manager}
	if suppress, err := restarted.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("receipt replay = (%t, %v), want no new launch", suppress, err)
	}
	if len(fixture.manager.startCalls) != 1 {
		t.Fatalf("ambiguous failure was retried; StartCrawl calls = %d", len(fixture.manager.startCalls))
	}
}

func TestFullRecrawlClaimDirectorySyncFailureCannotStartOrRetry(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	previousSync := syncFullRecrawlReceiptDir
	syncFullRecrawlReceiptDir = func(string) error { return errors.New("directory sync failed") }
	t.Cleanup(func() { syncFullRecrawlReceiptDir = previousSync })
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err == nil || !suppress || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("claim sync failure = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
	if _, err := os.Stat(fullRecrawlReceiptPath(dir, event.EventID)); err != nil {
		t.Fatalf("one-shot claim missing after sync error: %v", err)
	}
	syncFullRecrawlReceiptDir = previousSync
	if suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("persisted ambiguous claim = (%t, %v), want no retry and normal Delta fallback", suppress, err)
	}
	if len(fixture.manager.startCalls) != 0 {
		t.Fatalf("claim sync error was retried: %#v", fixture.manager.startCalls)
	}
}

func TestFullRecrawlClaimRechecksEnrollmentAndEnabledSetting(t *testing.T) {
	for _, tt := range []string{"marker_removed", "reenrolled", "delta_disabled"} {
		t.Run(tt, func(t *testing.T) {
			fixture := newDeltaLaunchFixture(t)
			setTrustedFullRecrawlConfig(t, fixture)
			event := validFullRecrawlEvent(fixture)
			enrolledAt := event.ObservedAt.Add(-time.Minute)
			dir, _ := writeFullRecrawlFixture(t, fixture, event, enrolledAt)
			switch tt {
			case "marker_removed":
				if err := os.Remove(filepath.Join(dir, fullRecrawlEnrollmentFile)); err != nil {
					t.Fatal(err)
				}
			case "reenrolled":
				if err := os.WriteFile(filepath.Join(dir, fullRecrawlEnrollmentFile), []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "delta_disabled":
				settings, err := fixture.keyStore.GetProjectDeltaSettings(fixture.projectID)
				if err != nil {
					t.Fatal(err)
				}
				settings.Enabled = false
				if _, err := fixture.keyStore.SaveProjectDeltaSettings(*settings); err != nil {
					t.Fatal(err)
				}
			}
			suppress, err := fixture.server.launchFullRecrawlEvent(
				context.Background(), dir, fullRecrawlReceiptPath(dir, event.EventID), event, enrolledAt,
			)
			if err != nil || suppress || len(fixture.manager.startCalls) != 0 {
				t.Fatalf("claim recheck = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
			}
		})
	}
}

func TestFullRecrawlEnrollmentRemovalDuringBaselineReadDoesNotClaim(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	store := fixture.server.store.(qualitySnapshotServerStore)
	fixture.server.store = &fullRecrawlSnapshotReadStore{
		qualitySnapshotServerStore: store,
		transform: func(read int, snapshot *storage.ProjectCurrentSnapshot, err error) (*storage.ProjectCurrentSnapshot, error) {
			if read == 1 {
				if removeErr := os.Remove(filepath.Join(dir, fullRecrawlEnrollmentFile)); removeErr != nil {
					t.Fatalf("remove enrollment marker during baseline read: %v", removeErr)
				}
			}
			return snapshot, err
		},
	}
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err != nil || suppress || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("marker-removal race = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
	if _, err := os.Stat(fullRecrawlReceiptPath(dir, event.EventID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker removal wrote a one-shot claim: stat err %v", err)
	}
}

func TestFullRecrawlRejectsChangedWatermarkLineageDuringValidation(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	store := fixture.server.store.(qualitySnapshotServerStore)
	fixture.server.store = &fullRecrawlSnapshotReadStore{
		qualitySnapshotServerStore: store,
		transform: func(read int, snapshot *storage.ProjectCurrentSnapshot, err error) (*storage.ProjectCurrentSnapshot, error) {
			if read == 3 && snapshot != nil {
				changed := *snapshot
				changed.ContentWatermarkStartedAt = changed.ContentWatermarkStartedAt.Add(time.Second)
				return &changed, err
			}
			return snapshot, err
		},
	}
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err != nil || suppress || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("changed watermark lineage = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "stale_baseline" {
		t.Fatalf("changed-lineage receipt = %#v, err %v", receipt, err)
	}
}

func TestRejectedEventReceiptSyncFailureDoesNotSuppressDueDelta(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	fixture.settings.Enabled = true
	fixture.settings.Timezone = "UTC"
	fixture.settings.ScheduleTime = time.Now().UTC().Add(-2 * time.Minute).Format("15:04")
	if _, err := fixture.keyStore.SaveProjectDeltaSettings(*fixture.settings); err != nil {
		t.Fatal(err)
	}
	event := validFullRecrawlEvent(fixture)
	event.Reason = "unapproved_reason"
	writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	previousSync := syncFullRecrawlReceiptDir
	syncFullRecrawlReceiptDir = func(string) error { return errors.New("directory sync failed") }
	t.Cleanup(func() { syncFullRecrawlReceiptDir = previousSync })
	fixture.server.runDueDeltaProjects(context.Background())
	if len(fixture.manager.startCalls) != 1 || fixture.manager.startCalls[0].Label != "Daily Delta Crawl" {
		t.Fatalf("invalid event receipt failure suppressed normal Delta: %#v", fixture.manager.startCalls)
	}
}

func TestFullRecrawlDefersOnManualOrQualityLaunchLockContention(t *testing.T) {
	for _, tt := range []string{"manual_gate", "quality_lock"} {
		t.Run(tt, func(t *testing.T) {
			fixture := newDeltaLaunchFixture(t)
			setTrustedFullRecrawlConfig(t, fixture)
			event := validFullRecrawlEvent(fixture)
			writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
			unlock := func() {}
			if tt == "manual_gate" {
				gate := manualProjectLaunchGate(fixture.projectID)
				gate.RLock()
				unlock = gate.RUnlock
			} else {
				lock := qualityPromotionLock(fixture.projectID)
				lock.Lock()
				unlock = lock.Unlock
			}
			suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
			unlock()
			if err != nil || suppress || len(fixture.manager.startCalls) != 0 {
				t.Fatalf("contended launch = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
			}
			suppress, err = fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
			if err != nil || !suppress || len(fixture.manager.startCalls) != 1 {
				t.Fatalf("post-contention launch = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
			}
		})
	}
}

func TestFullRecrawlStartingReceiptAndCancelledClaimNeverRetry(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	claim := fullRecrawlReceipt{
		EventID: event.EventID, ProjectID: event.ProjectID, Reason: event.Reason,
		Status: "starting", SessionID: uuid.NewString(), UpdatedAt: time.Now().UTC(),
	}
	if err := writeFullRecrawlReceipt(fullRecrawlReceiptPath(dir, event.EventID), claim, true); err != nil {
		t.Fatal(err)
	}
	if suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("unresolved startup receipt = (%t, %v), want normal Delta fallback", suppress, err)
	}
	if len(fixture.manager.startCalls) != 0 {
		t.Fatalf("unresolved claim retried StartCrawl: %#v", fixture.manager.startCalls)
	}

	fixture = newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event = validFullRecrawlEvent(fixture)
	dir, _ = writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	ctx := &cancelAfterOneCheckContext{Context: context.Background()}
	if suppress, err := fixture.server.processFullRecrawlEvent(ctx, fixture.projectID); err != nil || !suppress {
		t.Fatalf("cancelled claim = (%t, %v), want one-shot suppression", suppress, err)
	}
	if len(fixture.manager.startCalls) != 0 {
		t.Fatalf("cancelled scheduler started crawl: %#v", fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "cancelled_before_start" {
		t.Fatalf("cancelled claim receipt = %#v, err %v", receipt, err)
	}
}

func TestFullRecrawlStartingMalformedAndGuardStatesAllowScheduledDelta(t *testing.T) {
	tests := []struct {
		name       string
		receiptRaw string
		guard      bool
	}{
		{name: "starting receipt", receiptRaw: `{"status":"starting"}`},
		{name: "malformed receipt", receiptRaw: `{"status":`},
		{name: "unknown receipt", receiptRaw: `{"status":"future-state"}`},
		{name: "stale project guard", guard: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newDeltaLaunchFixture(t)
			fixture.settings.Enabled = true
			fixture.settings.Timezone = "UTC"
			fixture.settings.ScheduleTime = time.Now().UTC().Add(-2 * time.Minute).Format("15:04")
			if _, err := fixture.keyStore.SaveProjectDeltaSettings(*fixture.settings); err != nil {
				t.Fatal(err)
			}
			event := validFullRecrawlEvent(fixture)
			dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
			if tt.guard {
				if err := os.WriteFile(filepath.Join(dir, fullRecrawlGuardFile), []byte(event.EventID), 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(fullRecrawlReceiptPath(dir, event.EventID), []byte(tt.receiptRaw), 0600); err != nil {
				t.Fatal(err)
			}
			fixture.server.runDueDeltaProjects(context.Background())
			if len(fixture.manager.startCalls) != 1 || fixture.manager.startCalls[0].Label != "Daily Delta Crawl" {
				t.Fatalf("fallback starts = %#v, want ordinary Daily Delta only", fixture.manager.startCalls)
			}
		})
	}
}

type cancelAfterOneCheckContext struct {
	context.Context
	checks int
}

func (c *cancelAfterOneCheckContext) Err() error {
	c.checks++
	if c.checks > 1 {
		return context.Canceled
	}
	return nil
}

func TestFullRecrawlRejectsChangedCurrentSnapshotReference(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	fixture.snapshot.CurrentSessionID = uuid.NewString()
	if suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("stale baseline result = (%t, %v), want no Full Crawl and normal Delta fallback", suppress, err)
	}
	if len(fixture.manager.startCalls) != 0 {
		t.Fatalf("stale baseline started crawl: %#v", fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "stale_baseline" {
		t.Fatalf("stale baseline receipt = %#v, err %v", receipt, err)
	}
}

func TestFullRecrawlRejectsEventOlderThanCurrentContentWatermark(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	event.ObservedAt = time.Now().UTC().Add(-10 * time.Minute)
	fixture.snapshot.ContentWatermarkStartedAt = event.ObservedAt.Add(time.Minute)
	currentSessionID := fixture.snapshot.CurrentSessionID
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	if suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("stale content-watermark result = (%t, %v), want no Full Crawl and normal Delta fallback", suppress, err)
	}
	if fixture.snapshot.CurrentSessionID != currentSessionID || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("current snapshot changed or crawl started: snapshot=%#v calls=%#v", fixture.snapshot, fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "stale_baseline" {
		t.Fatalf("newer-watermark receipt = %#v, err %v", receipt, err)
	}
}

func TestFullRecrawlRejectsChangedContentWatermarkIDWithSameCurrentSession(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	dir, _ := writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	currentSessionID := fixture.snapshot.CurrentSessionID
	fixture.snapshot.ContentWatermarkSessionID = uuid.NewString()
	if suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID); err != nil || suppress {
		t.Fatalf("changed content-watermark result = (%t, %v), want stale event and Delta fallback", suppress, err)
	}
	if fixture.snapshot.CurrentSessionID != currentSessionID || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("current session changed or Full Crawl started: snapshot=%#v calls=%#v", fixture.snapshot, fixture.manager.startCalls)
	}
	var receipt fullRecrawlReceipt
	raw, err := os.ReadFile(fullRecrawlReceiptPath(dir, event.EventID))
	if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.Status != "stale_baseline" {
		t.Fatalf("changed content-watermark receipt = %#v, err %v", receipt, err)
	}
}

func TestFullRecrawlSnapshotLookupFailureFailsClosed(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	event := validFullRecrawlEvent(fixture)
	writeFullRecrawlFixture(t, fixture, event, event.ObservedAt.Add(-time.Minute))
	store := fixture.server.store.(qualitySnapshotServerStore)
	store.currentSnapshotGateMock.snapshotErr = errors.New("snapshot read failed")
	fixture.server.store = store
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err == nil || !suppress || len(fixture.manager.startCalls) != 0 {
		t.Fatalf("snapshot lookup failure = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
}

func TestMissingTrustedBaselineRequiresObservedAbsenceAndExplicitProfile(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	store := fixture.server.store.(qualitySnapshotServerStore)
	store.currentSnapshotGateMock.snapshot = nil
	store.qualityGateMock.trustedBaseline = nil
	fixture.server.store = store
	fixture.server.cfg.Crawler.MaxPages = 456
	event := fullRecrawlEvent{
		EventID: uuid.NewString(), ProjectID: fixture.projectID, Reason: "missing_trusted_baseline",
		ObservedAt: time.Now().UTC().Add(-time.Minute), EvidenceRef: "onboarding/no-baseline",
		Seeds: []string{"https://new.example.test/"}, CrawlScope: "host", Profile: "server_default",
	}
	writeFullRecrawlFixture(t, fixture, event, time.Now().UTC().Add(-2*time.Minute))
	suppress, err := fixture.server.processFullRecrawlEvent(context.Background(), fixture.projectID)
	if err != nil || !suppress || len(fixture.manager.startCalls) != 1 {
		t.Fatalf("initial full-recrawl result = (%t, %v), calls %#v", suppress, err, fixture.manager.startCalls)
	}
	if !reflect.DeepEqual(fixture.manager.startCalls[0].Seeds, event.Seeds) ||
		fixture.manager.startCalls[0].PreservedCfg.CrawlScope != "host" ||
		fixture.manager.startCalls[0].PreservedCfg.MaxPages != 456 {
		t.Fatalf("initial profile/seeds = %#v", fixture.manager.startCalls[0])
	}

	other := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, other)
	invalid := validFullRecrawlEvent(other)
	invalid.Reason = "missing_trusted_baseline"
	invalid.Profile = "server_default"
	invalid.Seeds = []string{"https://example.test/"}
	invalid.CrawlScope = "host"
	writeFullRecrawlFixture(t, other, invalid, time.Now().UTC().Add(-time.Minute))
	otherStore := other.server.store.(qualitySnapshotServerStore)
	otherStore.currentSnapshotGateMock.snapshot = nil
	otherStore.qualityGateMock.trustedBaseline = &storage.CrawlSession{ID: "prior-trusted", ProjectID: &other.projectID}
	other.server.store = otherStore
	suppress, err = other.server.processFullRecrawlEvent(context.Background(), other.projectID)
	if err != nil || suppress || len(other.manager.startCalls) != 0 {
		t.Fatalf("existing trusted baseline was mistaken for absence: (%t, %v), calls %#v", suppress, err, other.manager.startCalls)
	}
}

func TestFullRecrawlCrawlerConfigRequiresCanonicalUppercaseCompleteSnapshot(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	setTrustedFullRecrawlConfig(t, fixture)
	store := fixture.server.store.(qualitySnapshotServerStore)
	source := store.mockStore.getSessionByID[fixture.snapshot.SourceSessionID]
	event := validFullRecrawlEvent(fixture)
	source.Config = config.WithSessionPrimaryRequestPressure(source.Config, []config.PrimaryRequestPressureObservation{{Origin: "https://example.test", Requests: 1}})
	if _, err := fixture.server.fullRecrawlCrawlerConfig(event, source); err != nil {
		t.Fatalf("pressure-annotated saved session config was rejected: %v", err)
	}
	source.Config = `{"crawler":{"Workers":10,"Timeout":2000000000,"MaxBodySize":1048576,"UserAgent":"test"}}`
	if _, err := fixture.server.fullRecrawlCrawlerConfig(event, source); err == nil {
		t.Fatal("lowercase session config root was accepted")
	}
	source.Config = `{"Crawler":{"MaxPages":777}}`
	if _, err := fixture.server.fullRecrawlCrawlerConfig(event, source); err == nil {
		t.Fatal("sparse trusted baseline config was accepted")
	}
}

func TestNoEnrollmentKeepsNormalScheduledDeltaPath(t *testing.T) {
	fixture := newDeltaLaunchFixture(t)
	fixture.settings.Enabled = true
	fixture.settings.ScheduleTime = "00:00"
	if _, err := fixture.keyStore.SaveProjectDeltaSettings(*fixture.settings); err != nil {
		t.Fatal(err)
	}
	fixture.server.cfg.Server.SQLitePath = filepath.Join(t.TempDir(), "crawlobserver.db")
	dir, err := fullRecrawlProjectDir(fixture.server.cfg, fixture.projectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	event := validFullRecrawlEvent(fixture)
	eventRaw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, event.EventID+".json"), eventRaw, 0600); err != nil {
		t.Fatal(err)
	}
	fixture.server.runDueDeltaProjects(context.Background())
	if len(fixture.manager.startCalls) != 1 || fixture.manager.startCalls[0].Label != "Daily Delta Crawl" {
		t.Fatalf("default-off scheduler calls = %#v, want normal Daily Delta fallback", fixture.manager.startCalls)
	}
}

func TestMalformedOrFutureEnrollmentKeepsScheduledDeltaFallback(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value string
	}{
		{name: "malformed", value: "not-a-timestamp\n"},
		{name: "future", value: time.Now().UTC().Add(time.Hour).Format(time.RFC3339Nano) + "\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newDeltaLaunchFixture(t)
			fixture.settings.Enabled = true
			fixture.settings.Timezone = "UTC"
			fixture.settings.ScheduleTime = time.Now().UTC().Add(-2 * time.Minute).Format("15:04")
			if _, err := fixture.keyStore.SaveProjectDeltaSettings(*fixture.settings); err != nil {
				t.Fatal(err)
			}
			fixture.server.cfg.Server.SQLitePath = filepath.Join(t.TempDir(), "crawlobserver.db")
			dir, err := fullRecrawlProjectDir(fixture.server.cfg, fixture.projectID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, fullRecrawlEnrollmentFile), []byte(tt.value), 0600); err != nil {
				t.Fatal(err)
			}
			fixture.server.runDueDeltaProjects(context.Background())
			if len(fixture.manager.startCalls) != 1 || fixture.manager.startCalls[0].Label != "Daily Delta Crawl" {
				t.Fatalf("enrollment fallback starts = %#v, want ordinary Daily Delta", fixture.manager.startCalls)
			}
		})
	}
}

func validFullRecrawlEvent(f *deltaLaunchFixture) fullRecrawlEvent {
	return fullRecrawlEvent{
		EventID: uuid.NewString(), ProjectID: f.projectID, Reason: "structure_changed",
		ObservedAt: time.Now().UTC().Add(-time.Minute), EvidenceRef: "incident/structure-change",
		ExpectedBaselineSessionID:         f.baseline.ID,
		ExpectedContentWatermarkSessionID: f.snapshot.ContentWatermarkSessionID,
	}
}

func writeFullRecrawlFixture(t *testing.T, f *deltaLaunchFixture, event fullRecrawlEvent, enrolledAt time.Time) (string, string) {
	t.Helper()
	settings, err := f.keyStore.GetProjectDeltaSettings(f.projectID)
	if err != nil {
		t.Fatal(err)
	}
	settings.Enabled = true
	if _, err := f.keyStore.SaveProjectDeltaSettings(*settings); err != nil {
		t.Fatal(err)
	}
	f.server.cfg.Server.SQLitePath = filepath.Join(t.TempDir(), "crawlobserver.db")
	dir, err := fullRecrawlProjectDir(f.server.cfg, f.projectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fullRecrawlEnrollmentFile), []byte(enrolledAt.UTC().Format(time.RFC3339Nano)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, event.EventID+".json")
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func setTrustedFullRecrawlConfig(t *testing.T, f *deltaLaunchFixture) {
	t.Helper()
	store := f.server.store.(qualitySnapshotServerStore)
	source := store.mockStore.getSessionByID[f.snapshot.SourceSessionID]
	source.Status = "completed"
	source.PagesCrawled = 2
	source.SeedURLs = []string{"https://example.test/"}
	cfg := f.server.cfg.Crawler
	cfg.Workers = 10
	cfg.Timeout = 2 * time.Second
	cfg.MaxBodySize = 1024 * 1024
	cfg.UserAgent = "crawlobserver-test"
	cfg.MaxPages = 777
	cfg.MaxDepth = 8
	cfg.CrawlScope = "domain"
	cfg.StoreHTML = true
	cfg.FollowJSLinks = true
	cfg.CrawlSitemapOnly = true
	cfg.FetchSitemaps = boolPtr(false)
	cfg.DeltaPlannedPages = 32
	cfg.DeltaPlan = &config.DeltaPlanConfig{BaselineSessionID: "delta-only"}
	budget := 19
	cfg.DiscoveryBudget = &budget
	raw, err := json.Marshal(struct{ Crawler config.CrawlerConfig }{Crawler: cfg})
	if err != nil {
		t.Fatal(err)
	}
	source.Config = string(raw)
	store.mockStore.getSessionByID[source.ID] = source
	f.server.store = store
}
