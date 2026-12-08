package crawler

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
)

func TestApplyPrimaryRequestPressureFreezesIntoSessionConfig(t *testing.T) {
	cfg := testManagerConfig()
	pressure := config.PrimaryRequestPressureConfig{
		MaxInFlightPerOrigin: 4,
		MinimumStartInterval: 125 * time.Millisecond,
		FailureWindow:        40,
		FailureTrigger:       4,
		InitialCooldown:      7 * time.Second,
		MaximumCooldown:      90 * time.Second,
		RecoverySuccesses:    8,
	}
	applyPrimaryRequestPressureOverride(&cfg.Crawler, &pressure)
	engine := NewEngine(cfg, nil)
	engine.SessionID([]string{"https://example.test"})
	if engine.session.Config.Crawler.PrimaryRequestPressure != pressure {
		t.Fatalf("session pressure = %+v; want %+v", engine.session.Config.Crawler.PrimaryRequestPressure, pressure)
	}
	serialized, err := config.SessionConfigJSON(engine.session.Config)
	if err != nil {
		t.Fatal(err)
	}
	var decoded config.Config
	if err := json.Unmarshal([]byte(serialized), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Crawler.PrimaryRequestPressure != pressure {
		t.Fatalf("serialized session pressure = %+v; want %+v", decoded.Crawler.PrimaryRequestPressure, pressure)
	}
}

func TestDeltaConditionalSeedsExcludePending5xxRechecks(t *testing.T) {
	const pending, ordinary = "https://example.test/pending", "https://example.test/ordinary"
	seeds := []string{pending, ordinary}
	plan := &config.DeltaPlanConfig{CandidateSources: map[string][]string{
		pending: {"manual_queue", config.DeltaSourcePendingServerErrors},
	}}
	if got := deltaConditionalSeeds(seeds, plan); !slices.Equal(got, []string{ordinary}) || seeds[0] != pending {
		t.Fatalf("validator requests=%v seeds=%v", got, seeds)
	}
}
