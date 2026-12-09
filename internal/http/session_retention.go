package http

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/A2gent/brute/internal/datacleanup"
	"github.com/A2gent/brute/internal/logging"
	"github.com/A2gent/brute/internal/session"
)

// Settings for automatic cleanup of JSONL session logs. Zero/blank disables a limit.
const (
	sessionsRetentionMaxMBSettingKey    = "AAGENT_SESSIONS_RETENTION_MAX_MB"
	sessionsRetentionMaxDaysSettingKey  = "AAGENT_SESSIONS_RETENTION_MAX_DAYS"
	sessionsRetentionMaxFilesSettingKey = "AAGENT_SESSIONS_RETENTION_MAX_FILES"

	// dataRetentionDaysSettingKey deletes speech clips, sessions, logs and generated files
	// older than N days. 0 keeps everything.
	dataRetentionDaysSettingKey = "AAGENT_DATA_RETENTION_DAYS"
	defaultDataRetentionDays    = 30

	// defaultSessionsRetentionMaxMB is applied when the size setting was never saved.
	defaultSessionsRetentionMaxMB = 1024
	sessionsRetentionInterval     = time.Hour
)

// maxDataRetentionDays keeps day-to-duration conversion well below time.Duration overflow.
const maxDataRetentionDays = 36500

func dataRetentionDays(settings map[string]string) time.Duration {
	raw := strings.TrimSpace(settings[dataRetentionDaysSettingKey])
	if raw == "" {
		return defaultDataRetentionDays * 24 * time.Hour
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days < 0 {
		return defaultDataRetentionDays * 24 * time.Hour
	}
	return time.Duration(min(days, maxDataRetentionDays)) * 24 * time.Hour
}

func dataRetentionDirs(dataPath string) []string {
	if strings.TrimSpace(dataPath) == "" {
		return nil
	}
	return []string{
		filepath.Join(dataPath, "speech-clips"),
		filepath.Join(dataPath, "logs"),
		filepath.Join(dataPath, "generated"),
		filepath.Join(dataPath, "sessions"),
	}
}

func retentionPolicyFromSettings(settings map[string]string) session.RetentionPolicy {
	num := func(key string) (int64, bool) {
		raw := strings.TrimSpace(settings[key])
		if raw == "" {
			return 0, false
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	mb, ok := num(sessionsRetentionMaxMBSettingKey)
	if !ok {
		mb = defaultSessionsRetentionMaxMB
	}
	days, _ := num(sessionsRetentionMaxDaysSettingKey)
	files, _ := num(sessionsRetentionMaxFilesSettingKey)
	return session.RetentionPolicy{
		MaxBytes: mb << 20,
		MaxAge:   time.Duration(days) * 24 * time.Hour,
		MaxFiles: int(files),
	}
}

func (s *Server) pruneSessionLogs(settings map[string]string) {
	n, freed := session.PruneJSONLLogs(s.sessionManager.JSONLFolder(), retentionPolicyFromSettings(settings), time.Now())
	if n > 0 {
		logging.Info("Session log retention removed %d files (%d MB)", n, freed>>20)
	}
}

func (s *Server) applyDataRetention() {
	settings, err := s.store.GetSettings()
	if err != nil {
		return
	}
	s.pruneSessionLogs(settings)
	maxAge := dataRetentionDays(settings)
	if maxAge <= 0 || s.config == nil {
		return
	}
	n, freed := 0, int64(0)
	for _, dir := range dataRetentionDirs(s.config.DataPath) {
		dn, df := datacleanup.PruneOlderThan(dir, maxAge, time.Now())
		n += dn
		freed += df
	}
	if n > 0 {
		logging.Info("Data retention removed %d files (%d MB)", n, freed>>20)
	}
}

// runDataRetention prunes at startup and then periodically, so data cannot grow unbounded.
func (s *Server) runDataRetention(ctx context.Context) {
	ticker := time.NewTicker(sessionsRetentionInterval)
	defer ticker.Stop()
	for {
		s.applyDataRetention()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
