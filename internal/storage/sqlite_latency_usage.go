package storage

import (
	"database/sql"
	"time"
)

type LatencyRunSample struct {
	StartedAt         time.Time
	CompletedAt       time.Time
	Model             string
	DurationMS        int64
	APIDurationMS     int64
	TTFTMS            *int64
	Turns             int
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
}

type ToolLatencySample struct {
	Name       string
	At         time.Time
	DurationMS int64
	IsError    bool
}

type LatencyUsageStore interface {
	ListLatencySamples(provider string, since time.Time) ([]LatencyRunSample, []ToolLatencySample, error)
}

// Queries repeat tokenUsageMessageSQL/tokenUsageProviderSQL verbatim so idx_messages_token_usage applies.
func (s *SQLiteStore) ListLatencySamples(provider string, since time.Time) ([]LatencyRunSample, []ToolLatencySample, error) {
	from := since.Local().Add(-24 * time.Hour)
	runs, err := s.listLatencyRuns(provider, since, from)
	if err != nil {
		return nil, nil, err
	}
	cliTools, err := s.listLatencyTools(`
		SELECT COALESCE(json_extract(t.value, '$.name'), ''),
		       COALESCE(json_extract(t.value, '$.started_at'), ''), m.timestamp,
		       COALESCE(json_extract(t.value, '$.duration_ms'), 0),
		       COALESCE(json_extract(t.value, '$.is_error'), 0)
		FROM messages m, json_each(m.metadata, '$.runtime_tools') t
		WHERE `+tokenUsageMessageSQL+` AND `+tokenUsageProviderSQL+` = ? AND m.timestamp >= ?
		  AND json_extract(t.value, '$.duration_ms') > 0`, since, provider, from)
	if err != nil {
		return nil, nil, err
	}
	nativeTools, err := s.listLatencyTools(`
		WITH calls AS (
			SELECT session_id, timestamp, tool_calls FROM messages
			WHERE `+tokenUsageMessageSQL+` AND `+tokenUsageProviderSQL+` = ? AND timestamp >= ?
			  AND json_type(metadata, '$.runtime_tools') IS NULL
			  AND json_valid(tool_calls) AND json_array_length(tool_calls) > 0
		)
		SELECT COALESCE(NULLIF(json_extract(r.value, '$.name'), ''),
		                (SELECT json_extract(c.value, '$.name') FROM json_each(m.tool_calls) c
		                 WHERE json_extract(c.value, '$.id') = json_extract(r.value, '$.tool_call_id')), ''),
		       '', t.timestamp,
		       COALESCE(json_extract(r.value, '$.duration_ms'), 0),
		       COALESCE(json_extract(r.value, '$.is_error'), 0)
		FROM calls m
		JOIN messages t ON t.id = (SELECT x.id FROM messages x WHERE x.session_id = m.session_id AND x.role = 'tool'
		                           AND x.timestamp > m.timestamp ORDER BY x.timestamp LIMIT 1),
		     json_each(t.tool_results) r
		WHERE json_valid(t.tool_results) AND json_extract(r.value, '$.duration_ms') > 0`, since, provider, from)
	if err != nil {
		return nil, nil, err
	}
	return runs, append(cliTools, nativeTools...), nil
}

func (s *SQLiteStore) listLatencyRuns(provider string, since, from time.Time) ([]LatencyRunSample, error) {
	rows, err := s.sessionReader().Query(`
		SELECT timestamp,
		       COALESCE(json_extract(metadata, '$.llm_started_at'), ''),
		       COALESCE(json_extract(metadata, '$.llm_model'), ''),
		       COALESCE(json_extract(metadata, '$.llm_duration_ms'), 0),
		       COALESCE(json_extract(metadata, '$.runtime_cost.duration_api_ms'), 0),
		       json_extract(metadata, '$.llm_ttft_ms'),
		       COALESCE(json_extract(metadata, '$.runtime_cost.num_turns'), 0),
		       COALESCE(json_extract(metadata, '$.llm_usage.input_tokens'), 0),
		       COALESCE(json_extract(metadata, '$.llm_usage.cached_input_tokens'), 0),
		       COALESCE(json_extract(metadata, '$.llm_usage.output_tokens'), 0)
		FROM messages
		WHERE `+tokenUsageMessageSQL+` AND `+tokenUsageProviderSQL+` = ? AND timestamp >= ?
		  AND json_extract(metadata, '$.llm_duration_ms') IS NOT NULL`, provider, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LatencyRunSample
	for rows.Next() {
		var sample LatencyRunSample
		var startedAt string
		var ttft sql.NullFloat64
		var duration, apiDuration, turns float64
		if err := rows.Scan(&sample.CompletedAt, &startedAt, &sample.Model, &duration, &apiDuration, &ttft, &turns,
			&sample.InputTokens, &sample.CachedInputTokens, &sample.OutputTokens); err != nil {
			return nil, err
		}
		if sample.CompletedAt.Before(since) {
			continue
		}
		sample.DurationMS, sample.APIDurationMS, sample.Turns = int64(duration), int64(apiDuration), int(turns)
		if ttft.Valid {
			ms := int64(ttft.Float64)
			sample.TTFTMS = &ms
		}
		sample.StartedAt = sample.CompletedAt
		if started, err := time.Parse(time.RFC3339Nano, startedAt); err == nil && started.Before(sample.CompletedAt) {
			sample.StartedAt = started
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) listLatencyTools(query string, since time.Time, args ...interface{}) ([]ToolLatencySample, error) {
	rows, err := s.sessionReader().Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ToolLatencySample
	for rows.Next() {
		var sample ToolLatencySample
		var startedAt string
		var duration float64
		if err := rows.Scan(&sample.Name, &startedAt, &sample.At, &duration, &sample.IsError); err != nil {
			return nil, err
		}
		if started, err := time.Parse(time.RFC3339Nano, startedAt); err == nil {
			sample.At = started
		}
		if sample.At.Before(since) {
			continue
		}
		sample.DurationMS = int64(duration)
		out = append(out, sample)
	}
	return out, rows.Err()
}
