package storage

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// An observed redirect row retains its first-hop status for the page report.
// Quality and protection use the terminal status of the original request.
const finalOutcomeHTTPStatus = "if(outcome_source_session_id = '', status_code, outcome_final_status_code)"

const CreateCurrentSnapshotServerErrors = `
CREATE TABLE IF NOT EXISTS crawlobserver.current_snapshot_server_errors (
    crawl_session_id UUID,
    url String,
    status_code UInt16,
    observations Array(String),
    first_seen_at DateTime64(3, 'UTC'),
    last_seen_at DateTime64(3, 'UTC'),
    state LowCardinality(String)
) ENGINE = MergeTree
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id, url)`

const CreateCurrentSnapshotDeltaPreparations = `
CREATE TABLE IF NOT EXISTS crawlobserver.current_snapshot_delta_preparations (
    crawl_session_id UUID,
    project_id String,
    previous_session_id UUID,
    delta_session_id UUID,
    expected_snapshot_revision UInt64,
    promotion_id String,
    prepared_at DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(prepared_at)
PARTITION BY crawl_session_id
ORDER BY (crawl_session_id)`

const CreateCurrentSnapshotServerErrorObservations = `
CREATE TABLE IF NOT EXISTS crawlobserver.current_snapshot_server_error_observations (
    project_id String,
    candidate_session_id UUID,
    delta_session_id UUID,
    url String,
    final_status UInt16,
    state LowCardinality(String),
    confirmations UInt8,
    confirmations_required UInt8,
    observed_at DateTime64(3, 'UTC')
) ENGINE = ReplacingMergeTree(observed_at)
PARTITION BY toYYYYMM(observed_at)
ORDER BY (project_id, url, delta_session_id, candidate_session_id)`

func (s *Store) recordPreparedDeltaSnapshot(ctx context.Context, old, candidate ProjectCurrentSnapshot, deltaID, promotionID string) error {
	return s.conn.Exec(ctx, `INSERT INTO crawlobserver.current_snapshot_delta_preparations
		(crawl_session_id, project_id, previous_session_id, delta_session_id, expected_snapshot_revision, promotion_id, prepared_at)
		VALUES (toUUID(?), ?, toUUID(?), toUUID(?), ?, ?, ?)`, candidate.CurrentSessionID, old.ProjectID,
		old.CurrentSessionID, deltaID, old.SnapshotRevision, promotionID, time.Now().UTC())
}

type snapshotServerError struct {
	URL          string    `json:"url"`
	StatusCode   uint16    `json:"status_code"`
	Observations []string  `json:"observation_session_ids"`
	FirstSeenAt  time.Time `json:"first_seen_at"`
	LastSeenAt   time.Time `json:"last_seen_at"`
	State        string    `json:"state"`
}

type SnapshotServerErrorReport struct {
	SnapshotSessionID string                `json:"snapshot_session_id"`
	Pending           uint64                `json:"pending"`
	Confirmed         uint64                `json:"confirmed"`
	Rows              []snapshotServerError `json:"rows"`
}

func (s *Store) ReadSnapshotServerErrors(ctx context.Context, snapshotID string, limit, offset int) (SnapshotServerErrorReport, error) {
	report := SnapshotServerErrorReport{SnapshotSessionID: snapshotID, Rows: []snapshotServerError{}}
	if err := s.conn.QueryRow(ctx, `SELECT countIf(state = 'pending'), countIf(state = 'confirmed')
		FROM crawlobserver.current_snapshot_server_errors WHERE crawl_session_id = ?`, snapshotID).Scan(&report.Pending, &report.Confirmed); err != nil {
		return report, err
	}
	rows, err := s.conn.Query(ctx, `SELECT url, status_code, observations, first_seen_at, last_seen_at, state
		FROM crawlobserver.current_snapshot_server_errors WHERE crawl_session_id = ?
		ORDER BY state = 'pending' DESC, last_seen_at DESC, url LIMIT ? OFFSET ?`, snapshotID, limit, offset)
	if err != nil {
		return report, err
	}
	defer rows.Close()
	for rows.Next() {
		var state snapshotServerError
		if err := rows.Scan(&state.URL, &state.StatusCode, &state.Observations, &state.FirstSeenAt, &state.LastSeenAt, &state.State); err != nil {
			return report, err
		}
		report.Rows = append(report.Rows, state)
	}
	return report, rows.Err()
}

func applySnapshotServerError(prior snapshotServerError, url, sessionID string, old, current uint16, at time.Time, required int) snapshotServerError {
	if current == 304 || current == 0 {
		return prior
	}
	if current < 500 || current > 599 {
		return snapshotServerError{}
	}
	if prior.State == "" {
		if old < 200 || old >= 500 {
			return snapshotServerError{}
		}
		prior = snapshotServerError{URL: url, FirstSeenAt: at, State: "pending"}
	}
	if !slices.Contains(prior.Observations, sessionID) {
		if len(prior.Observations) < 10 {
			prior.Observations = append(prior.Observations, sessionID)
		}
		prior.LastSeenAt, prior.StatusCode = at, current
	}
	if len(prior.Observations) >= required {
		prior.State = "confirmed"
	}
	return prior
}

func (s *Store) prepareSnapshotServerErrors(ctx context.Context, publishedID, candidateID string, delta *CrawlSession, required int) ([]string, error) {
	if required < 2 || required > 10 {
		return nil, fmt.Errorf("5xx confirmation threshold must be between 2 and 10")
	}
	rows, err := s.conn.Query(ctx, `SELECT url, status_code, observations, first_seen_at, last_seen_at, state
		FROM crawlobserver.current_snapshot_server_errors WHERE crawl_session_id = ?`, publishedID)
	if err != nil {
		return nil, fmt.Errorf("reading published snapshot server-error state: %w", err)
	}
	states := make(map[string]snapshotServerError)
	for rows.Next() {
		var state snapshotServerError
		if err := rows.Scan(&state.URL, &state.StatusCode, &state.Observations, &state.FirstSeenAt, &state.LastSeenAt, &state.State); err != nil {
			rows.Close()
			return nil, err
		}
		states[state.URL] = state
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = s.conn.Query(ctx, `SELECT delta.url, delta.final_status, old.final_status
		FROM (SELECT url, `+finalOutcomeHTTPStatus+` AS final_status FROM crawlobserver.pages FINAL WHERE crawl_session_id = ?) AS delta
		LEFT JOIN (SELECT url, `+finalOutcomeHTTPStatus+` AS final_status FROM crawlobserver.pages FINAL WHERE crawl_session_id = ?) AS old ON delta.url = old.url`,
		delta.ID, publishedID)
	if err != nil {
		return nil, fmt.Errorf("reading final server-error transition candidates: %w", err)
	}
	at := delta.FinishedAt
	if at.IsZero() {
		at = delta.StartedAt
	}
	var protected []string
	type observation struct {
		url, state    string
		status        uint16
		confirmations uint8
	}
	var observations []observation
	for rows.Next() {
		var key string
		var current, previous uint16
		if err := rows.Scan(&key, &current, &previous); err != nil {
			rows.Close()
			return nil, err
		}
		prior := states[key]
		next := applySnapshotServerError(prior, key, delta.ID, previous, current, at, required)
		if current != 0 && current != 304 {
			if next.State != "" {
				observations = append(observations, observation{key, next.State, current, uint8(len(next.Observations))})
			} else if prior.State != "" {
				observations = append(observations, observation{key, "resolved", current, uint8(len(prior.Observations))})
			}
		}
		if next.State == "" {
			delete(states, key)
			continue
		}
		states[key] = next
		if current == 0 || (next.State == "pending" && current >= 500 && current <= 599) {
			protected = append(protected, key)
		}
	}
	err = rows.Err()
	rows.Close()
	if err == nil && len(observations) > 0 && delta.ProjectID != nil {
		// These observations become published evidence only if the journal
		// references the candidate. Preparing or discarding it never changes
		// the active row-level state.
		batch, batchErr := s.conn.PrepareBatch(ctx, `INSERT INTO crawlobserver.current_snapshot_server_error_observations
			(project_id, candidate_session_id, delta_session_id, url, final_status, state, confirmations, confirmations_required, observed_at)`)
		if batchErr != nil {
			return nil, batchErr
		}
		for _, row := range observations {
			if batchErr := batch.Append(*delta.ProjectID, candidateID, delta.ID, row.url, row.status, row.state, row.confirmations, uint8(required), at); batchErr != nil {
				return nil, batchErr
			}
		}
		if batchErr := batch.Send(); batchErr != nil {
			return nil, batchErr
		}
	}
	if err != nil || len(states) == 0 {
		return protected, err
	}
	batch, err := s.conn.PrepareBatch(ctx, `INSERT INTO crawlobserver.current_snapshot_server_errors
		(crawl_session_id, url, status_code, observations, first_seen_at, last_seen_at, state)`)
	if err != nil {
		return nil, err
	}
	for _, state := range states {
		if err := batch.Append(candidateID, state.URL, state.StatusCode, state.Observations, state.FirstSeenAt, state.LastSeenAt, state.State); err != nil {
			return nil, err
		}
	}
	if err := batch.Send(); err != nil {
		return nil, fmt.Errorf("saving candidate server-error evidence: %w", err)
	}
	return protected, nil
}

func (s *Store) DeltaPendingServerErrorURLs(ctx context.Context, snapshotID string, limit int) ([]string, error) {
	rows, err := s.conn.Query(ctx, `SELECT url FROM crawlobserver.current_snapshot_server_errors
		WHERE crawl_session_id = ? AND state = 'pending' ORDER BY last_seen_at, url LIMIT ?`, snapshotID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanStringColumn(rows)
}
