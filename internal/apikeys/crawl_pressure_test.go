package apikeys

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectPrimaryRequestPressureSettingsDefaultAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pressure.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.CreateProject("pressure-site")
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	defaults, err := store.GetProjectPrimaryRequestPressureSettings(project.ID)
	if err != nil {
		store.Close()
		t.Fatal(err)
	}
	if defaults.MaxInFlightPerOrigin != 2 || defaults.FailureWindow != 20 || defaults.FailureTrigger != 3 || defaults.InitialCooldownMS != 5000 || defaults.MaximumCooldownMS != 60000 || defaults.RecoverySuccesses != 5 {
		store.Close()
		t.Fatalf("unexpected pressure defaults: %+v", defaults)
	}
	if !defaults.UpdatedAt.IsZero() {
		store.Close()
		t.Fatalf("default settings have UpdatedAt %v; want zero to indicate no project override", defaults.UpdatedAt)
	}

	defaults.MaxInFlightPerOrigin = 4
	defaults.MinimumStartIntervalMS = 1250
	defaults.FailureWindow = 40
	defaults.FailureTrigger = 4
	defaults.InitialCooldownMS = 7000
	defaults.MaximumCooldownMS = 90000
	defaults.RecoverySuccesses = 8
	saved, err := store.SaveProjectPrimaryRequestPressureSettings(*defaults)
	if err != nil {
		store.Close()
		t.Fatalf("SaveProjectPrimaryRequestPressureSettings: %v", err)
	}
	if saved.MaxInFlightPerOrigin != 4 || saved.MinimumStartIntervalMS != 1250 || saved.FailureWindow != 40 || saved.FailureTrigger != 4 || saved.InitialCooldownMS != 7000 || saved.MaximumCooldownMS != 90000 || saved.RecoverySuccesses != 8 || saved.UpdatedAt.IsZero() {
		store.Close()
		t.Fatalf("unexpected saved settings: %+v", saved)
	}
	store.Close()

	reopened, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := migrateProjectPrimaryRequestPressureSettings(reopened.db); err != nil {
		t.Fatalf("rerun pressure settings migration: %v", err)
	}
	loaded, err := reopened.GetProjectPrimaryRequestPressureSettings(project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ProjectID != saved.ProjectID || loaded.MaxInFlightPerOrigin != saved.MaxInFlightPerOrigin || loaded.MinimumStartIntervalMS != saved.MinimumStartIntervalMS || loaded.FailureWindow != saved.FailureWindow || loaded.FailureTrigger != saved.FailureTrigger || loaded.InitialCooldownMS != saved.InitialCooldownMS || loaded.MaximumCooldownMS != saved.MaximumCooldownMS || loaded.RecoverySuccesses != saved.RecoverySuccesses || !loaded.UpdatedAt.Equal(saved.UpdatedAt) {
		t.Fatalf("reopened settings = %+v; want %+v", loaded, saved)
	}
	resolved := loaded.ToConfig()
	if resolved.MinimumStartInterval.String() != "1.25s" || resolved.MaximumCooldown.String() != "1m30s" {
		t.Fatalf("settings config conversion = %+v", resolved)
	}
}

func TestProjectPrimaryRequestPressureSettingsRejectInvalidValues(t *testing.T) {
	store := newTestStore(t)
	project, err := store.CreateProject("invalid-pressure")
	if err != nil {
		t.Fatal(err)
	}
	base := DefaultProjectPrimaryRequestPressureSettings(project.ID)
	tests := []struct {
		name    string
		change  func(*ProjectPrimaryRequestPressureSettings)
		message string
	}{
		{"in-flight lower bound", func(s *ProjectPrimaryRequestPressureSettings) { s.MaxInFlightPerOrigin = 0 }, "max_in_flight_per_origin"},
		{"in-flight upper bound", func(s *ProjectPrimaryRequestPressureSettings) { s.MaxInFlightPerOrigin = 101 }, "max_in_flight_per_origin"},
		{"negative interval", func(s *ProjectPrimaryRequestPressureSettings) { s.MinimumStartIntervalMS = -1 }, "minimum_start_interval_ms"},
		{"interval upper bound", func(s *ProjectPrimaryRequestPressureSettings) { s.MinimumStartIntervalMS = 60001 }, "minimum_start_interval_ms"},
		{"failure window lower bound", func(s *ProjectPrimaryRequestPressureSettings) { s.FailureWindow = 0 }, "failure_window"},
		{"trigger exceeds window", func(s *ProjectPrimaryRequestPressureSettings) { s.FailureTrigger = s.FailureWindow + 1 }, "failure_trigger"},
		{"zero cooldown", func(s *ProjectPrimaryRequestPressureSettings) { s.InitialCooldownMS = 0 }, "initial_cooldown_ms"},
		{"maximum below initial", func(s *ProjectPrimaryRequestPressureSettings) { s.MaximumCooldownMS = s.InitialCooldownMS - 1 }, "maximum_cooldown_ms"},
		{"recovery lower bound", func(s *ProjectPrimaryRequestPressureSettings) { s.RecoverySuccesses = 0 }, "recovery_successes"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := base
			tt.change(&settings)
			if _, err := store.SaveProjectPrimaryRequestPressureSettings(settings); err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("Save error = %v; want error containing %q", err, tt.message)
			}
		})
	}
}
