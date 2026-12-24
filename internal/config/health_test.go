package config

import (
	"strings"
	"testing"
)

func TestHealthDefaults(t *testing.T) {
	cfg, err := New(map[string]any{"backup_root": "/var/backups/mysql"}, "test.json")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := cfg.Health()
	if !got.Enabled || got.MinFreeBytes != 1<<30 || got.MaxReplicationLagSeconds != 300 {
		t.Fatalf("Health() = %+v, want enabled, 1 GiB and 300 seconds", got)
	}
}

func TestHealthSettings(t *testing.T) {
	cfg, err := New(map[string]any{
		"backup_root": "/var/backups/mysql",
		"health": map[string]any{
			"enabled":                     0,
			"min_free_bytes":              2048,
			"max_replication_lag_seconds": 0,
		},
	}, "test.json")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	got := cfg.Health()
	if got.Enabled || got.MinFreeBytes != 2048 || got.MaxReplicationLagSeconds != 0 {
		t.Fatalf("Health() = %+v, want the configured values", got)
	}
}

func TestHealthValidation(t *testing.T) {
	cases := []struct {
		name   string
		health any
		want   string
	}{
		{"not an object", "on", "health must be an object"},
		{"enabled not a flag", map[string]any{"enabled": "yes"}, "health.enabled must be true or false"},
		{"negative bytes", map[string]any{"min_free_bytes": -1}, "health.min_free_bytes must be a whole number"},
		{"fractional lag", map[string]any{"max_replication_lag_seconds": 1.5}, "health.max_replication_lag_seconds must be a whole number"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(map[string]any{"backup_root": "/var/backups/mysql", "health": tc.health}, "test.json")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New error = %v, want %q", err, tc.want)
			}
		})
	}
}
