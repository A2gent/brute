package storage

import "time"

// Shared with idx_messages_token_usage: SQLite uses an expression index only when the
// query repeats its expressions exactly. Without it every request parses gigabytes of metadata.
const (
	tokenUsageProviderSQL = `COALESCE(json_extract(metadata, '$.llm_provider'), json_extract(metadata, '$.llm_provenance.provider'))`
	tokenUsageMessageSQL  = `role = 'assistant' AND CASE WHEN json_valid(metadata) THEN json_type(metadata, '$.llm_usage') = 'object' ELSE 0 END`
)

type TokenUsageSample struct {
	StartedAt         time.Time
	CompletedAt       time.Time
	InputTokens       int64
	CachedInputTokens int64
	OutputTokens      int64
}

type TokenUsageStore interface {
	ListTokenUsageSamples(provider string, since time.Time) ([]TokenUsageSample, error)
}

func (s *SQLiteStore) ListTokenUsageSamples(provider string, since time.Time) ([]TokenUsageSample, error) {
	// Stored timestamps are text in local time, so a UTC offset change can shift the
	// comparison. Read one extra day and filter precisely below.
	rows, err := s.sessionReader().Query(`
		SELECT timestamp,
		       COALESCE(json_extract(metadata, '$.llm_started_at'), ''),
		       COALESCE(json_extract(metadata, '$.llm_usage.input_tokens'), 0),
		       COALESCE(json_extract(metadata, '$.llm_usage.cached_input_tokens'), 0),
		       COALESCE(json_extract(metadata, '$.llm_usage.output_tokens'), 0)
		FROM messages
		WHERE `+tokenUsageMessageSQL+` AND `+tokenUsageProviderSQL+` = ? AND timestamp >= ?`,
		provider, since.Local().Add(-24*time.Hour))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TokenUsageSample
	for rows.Next() {
		var sample TokenUsageSample
		var startedAt string
		if err := rows.Scan(&sample.CompletedAt, &startedAt, &sample.InputTokens, &sample.CachedInputTokens, &sample.OutputTokens); err != nil {
			return nil, err
		}
		if sample.CompletedAt.Before(since) {
			continue
		}
		sample.StartedAt = sample.CompletedAt
		if started, err := time.Parse(time.RFC3339Nano, startedAt); err == nil && started.Before(sample.CompletedAt) {
			sample.StartedAt = started
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}
