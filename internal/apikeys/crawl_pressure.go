package apikeys

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/SEObserver/crawlobserver/internal/config"
)

// ProjectPrimaryRequestPressureSettings bounds primary page requests for a project.
// Durations use milliseconds in the API so their units are explicit.
type ProjectPrimaryRequestPressureSettings struct {
	ProjectID              string    `json:"project_id"`
	MaxInFlightPerOrigin   int       `json:"max_in_flight_per_origin"`
	MinimumStartIntervalMS int64     `json:"minimum_start_interval_ms"`
	FailureWindow          int       `json:"failure_window"`
	FailureTrigger         int       `json:"failure_trigger"`
	InitialCooldownMS      int64     `json:"initial_cooldown_ms"`
	MaximumCooldownMS      int64     `json:"maximum_cooldown_ms"`
	RecoverySuccesses      int       `json:"recovery_successes"`
	UpdatedAt              time.Time `json:"updated_at"`
}

func DefaultProjectPrimaryRequestPressureSettings(projectID string) ProjectPrimaryRequestPressureSettings {
	return ProjectPrimaryRequestPressureSettingsFromConfig(projectID, config.DefaultPrimaryRequestPressureConfig())
}

func ProjectPrimaryRequestPressureSettingsFromConfig(projectID string, pressure config.PrimaryRequestPressureConfig) ProjectPrimaryRequestPressureSettings {
	pressure = pressure.WithDefaults()
	return ProjectPrimaryRequestPressureSettings{
		ProjectID:              projectID,
		MaxInFlightPerOrigin:   pressure.MaxInFlightPerOrigin,
		MinimumStartIntervalMS: pressure.MinimumStartInterval.Milliseconds(),
		FailureWindow:          pressure.FailureWindow,
		FailureTrigger:         pressure.FailureTrigger,
		InitialCooldownMS:      pressure.InitialCooldown.Milliseconds(),
		MaximumCooldownMS:      pressure.MaximumCooldown.Milliseconds(),
		RecoverySuccesses:      pressure.RecoverySuccesses,
	}
}

func (s ProjectPrimaryRequestPressureSettings) ToConfig() config.PrimaryRequestPressureConfig {
	return config.PrimaryRequestPressureConfig{
		MaxInFlightPerOrigin: s.MaxInFlightPerOrigin,
		MinimumStartInterval: time.Duration(s.MinimumStartIntervalMS) * time.Millisecond,
		FailureWindow:        s.FailureWindow,
		FailureTrigger:       s.FailureTrigger,
		InitialCooldown:      time.Duration(s.InitialCooldownMS) * time.Millisecond,
		MaximumCooldown:      time.Duration(s.MaximumCooldownMS) * time.Millisecond,
		RecoverySuccesses:    s.RecoverySuccesses,
	}
}

func (s ProjectPrimaryRequestPressureSettings) Validate() error {
	if s.MaxInFlightPerOrigin < 1 || s.MaxInFlightPerOrigin > 100 {
		return fmt.Errorf("max_in_flight_per_origin must be between 1 and 100")
	}
	if s.MinimumStartIntervalMS < 0 || s.MinimumStartIntervalMS > 60_000 {
		return fmt.Errorf("minimum_start_interval_ms must be between 0 and 60000")
	}
	if s.FailureWindow < 1 || s.FailureWindow > 10_000 {
		return fmt.Errorf("failure_window must be between 1 and 10000")
	}
	if s.FailureTrigger < 1 || s.FailureTrigger > s.FailureWindow {
		return fmt.Errorf("failure_trigger must be between 1 and failure_window")
	}
	if s.InitialCooldownMS < 1 || s.InitialCooldownMS > 600_000 {
		return fmt.Errorf("initial_cooldown_ms must be between 1 and 600000")
	}
	if s.MaximumCooldownMS < s.InitialCooldownMS || s.MaximumCooldownMS > 600_000 {
		return fmt.Errorf("maximum_cooldown_ms must be greater than or equal to initial_cooldown_ms and at most 600000")
	}
	if s.RecoverySuccesses < 1 || s.RecoverySuccesses > 10_000 {
		return fmt.Errorf("recovery_successes must be between 1 and 10000")
	}
	return nil
}

func migrateProjectPrimaryRequestPressureSettings(db *sql.DB) error {
	_, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS project_primary_request_pressure_settings (
			project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
			max_in_flight_per_origin INTEGER NOT NULL,
			minimum_start_interval_ms INTEGER NOT NULL,
			failure_window INTEGER NOT NULL,
			failure_trigger INTEGER NOT NULL,
			initial_cooldown_ms INTEGER NOT NULL,
			maximum_cooldown_ms INTEGER NOT NULL,
			recovery_successes INTEGER NOT NULL,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		)
	`)
	if err != nil {
		return fmt.Errorf("creating project_primary_request_pressure_settings table: %w", err)
	}
	return nil
}

func (s *Store) GetProjectPrimaryRequestPressureSettings(projectID string) (*ProjectPrimaryRequestPressureSettings, error) {
	defaults := DefaultProjectPrimaryRequestPressureSettings(projectID)
	var settings ProjectPrimaryRequestPressureSettings
	err := s.db.QueryRow(`
		SELECT project_id, max_in_flight_per_origin, minimum_start_interval_ms, failure_window,
			failure_trigger, initial_cooldown_ms, maximum_cooldown_ms, recovery_successes, updated_at
		FROM project_primary_request_pressure_settings WHERE project_id = ?`, projectID).Scan(
		&settings.ProjectID, &settings.MaxInFlightPerOrigin, &settings.MinimumStartIntervalMS,
		&settings.FailureWindow, &settings.FailureTrigger, &settings.InitialCooldownMS,
		&settings.MaximumCooldownMS, &settings.RecoverySuccesses, &settings.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return &defaults, nil
	}
	if err != nil {
		return nil, err
	}
	return &settings, nil
}

func (s *Store) SaveProjectPrimaryRequestPressureSettings(settings ProjectPrimaryRequestPressureSettings) (*ProjectPrimaryRequestPressureSettings, error) {
	if settings.ProjectID == "" {
		return nil, fmt.Errorf("project_id is required")
	}
	if err := settings.Validate(); err != nil {
		return nil, err
	}
	settings.UpdatedAt = time.Now().UTC()
	_, err := s.db.Exec(`
		INSERT INTO project_primary_request_pressure_settings (
			project_id, max_in_flight_per_origin, minimum_start_interval_ms, failure_window,
			failure_trigger, initial_cooldown_ms, maximum_cooldown_ms, recovery_successes, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET
			max_in_flight_per_origin = excluded.max_in_flight_per_origin,
			minimum_start_interval_ms = excluded.minimum_start_interval_ms,
			failure_window = excluded.failure_window,
			failure_trigger = excluded.failure_trigger,
			initial_cooldown_ms = excluded.initial_cooldown_ms,
			maximum_cooldown_ms = excluded.maximum_cooldown_ms,
			recovery_successes = excluded.recovery_successes,
			updated_at = excluded.updated_at`,
		settings.ProjectID, settings.MaxInFlightPerOrigin, settings.MinimumStartIntervalMS,
		settings.FailureWindow, settings.FailureTrigger, settings.InitialCooldownMS,
		settings.MaximumCooldownMS, settings.RecoverySuccesses, settings.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return s.GetProjectPrimaryRequestPressureSettings(settings.ProjectID)
}
