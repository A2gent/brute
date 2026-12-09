package http

import (
	"testing"
	"time"
)

func TestRetentionPolicyFromSettings(t *testing.T) {
	p := retentionPolicyFromSettings(map[string]string{})
	if p.MaxBytes != 1<<30 || p.MaxAge != 0 || p.MaxFiles != 0 {
		t.Fatalf("defaults wrong: %+v", p)
	}
	p = retentionPolicyFromSettings(map[string]string{
		sessionsRetentionMaxMBSettingKey:    "0",
		sessionsRetentionMaxDaysSettingKey:  "30",
		sessionsRetentionMaxFilesSettingKey: "500",
	})
	if p.MaxBytes != 0 || p.MaxAge != 30*24*time.Hour || p.MaxFiles != 500 {
		t.Fatalf("custom wrong: %+v", p)
	}
}

func TestDataRetentionDays(t *testing.T) {
	if got := dataRetentionDays(map[string]string{}); got != 30*24*time.Hour {
		t.Fatalf("default = %v, want 30 days", got)
	}
	if got := dataRetentionDays(map[string]string{dataRetentionDaysSettingKey: "0"}); got != 0 {
		t.Fatalf("0 must disable cleanup, got %v", got)
	}
	if got := dataRetentionDays(map[string]string{dataRetentionDaysSettingKey: "-3"}); got != 30*24*time.Hour {
		t.Fatalf("negative must fall back to default, got %v", got)
	}
	if got := dataRetentionDays(map[string]string{dataRetentionDaysSettingKey: "7"}); got != 7*24*time.Hour {
		t.Fatalf("custom = %v, want 7 days", got)
	}
}
