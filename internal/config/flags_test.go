package config

import "testing"

// TestFlagSettingsAcceptBothForms: the documented config writes 1/0, and the
// Perl version refused a JSON boolean for restore_backup while the UI saves
// numbers for schedule.enabled and ui.auth. Every form has to load.
func TestFlagSettingsAcceptBothForms(t *testing.T) {
	cases := []struct {
		name         string
		value        any
		wantRestore  bool
		wantEnabled  bool
		wantAuth     bool
	}{
		{"numbers on", 1, true, true, true},
		{"numbers off", 0, false, false, false},
		{"booleans on", true, true, true, true},
		{"booleans off", false, false, false, false},
	}

	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			data := map[string]any{
				"backup_root":    t.TempDir(),
				"restore_backup": item.value,
				"schedule":       map[string]any{"enabled": item.value},
				"ui":             map[string]any{"auth": item.value},
			}

			cfg, err := New(data, "")
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			if got := cfg.RestoreBackup(); got != item.wantRestore {
				t.Errorf("RestoreBackup = %v, want %v", got, item.wantRestore)
			}
			if got := cfg.Schedule().Enabled; got != item.wantEnabled {
				t.Errorf("Schedule().Enabled = %v, want %v", got, item.wantEnabled)
			}
			if got := cfg.UI().Auth; got != item.wantAuth {
				t.Errorf("UI().Auth = %v, want %v", got, item.wantAuth)
			}
		})
	}
}

// TestRestoreBackupRefusesOtherValues keeps the validation strict: a typo must
// fail the load, not quietly change the restore behaviour.
func TestRestoreBackupRefusesOtherValues(t *testing.T) {
	for _, value := range []any{2, "yes", []any{1}} {
		data := map[string]any{"backup_root": t.TempDir(), "restore_backup": value}
		if _, err := New(data, ""); err == nil {
			t.Errorf("restore_backup=%v should be refused", value)
		}
	}
}
