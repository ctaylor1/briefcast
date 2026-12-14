package db

import (
	"errors"
	"testing"

	"gorm.io/gorm"
)

var errInjectedLocked = errors.New("database is locked")

// failSettingsReads makes every GORM read of the settings table fail, as a
// read does when SQLite stays locked past the busy timeout. The returned func
// removes the failure early; cleanup removes it otherwise.
func failSettingsReads(t *testing.T) func() {
	t.Helper()
	const name = "test:fail_settings_read"
	if err := DB.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "settings" {
			_ = tx.AddError(errInjectedLocked)
		}
	}); err != nil {
		t.Fatal(err)
	}
	removed := false
	remove := func() {
		if !removed {
			removed = true
			_ = DB.Callback().Query().Remove(name)
		}
	}
	t.Cleanup(remove)
	return remove
}

// forgetCachedSetting clears the settings this process last read, so a test
// sees the state of a process that has not read settings yet.
func forgetCachedSetting(t *testing.T) {
	t.Helper()
	lastGoodSetting.Store(nil)
	t.Cleanup(func() { lastGoodSetting.Store(nil) })
}

// countSettingsRows counts rows with plain SQL, past any GORM callback.
func countSettingsRows(t *testing.T) int64 {
	t.Helper()
	sqlDB, err := DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := sqlDB.QueryRow("SELECT COUNT(*) FROM settings").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// A failed settings read used to insert a default row that could shadow the
// real one, which reset summarization to off on prod (2026-12-14).
func TestGetOrCreateSettingReadFailureKeepsSettingsAndWritesNothing(t *testing.T) {
	setupDBForTest(t)
	forgetCachedSetting(t)
	setting := GetOrCreateSetting()
	setting.SummarizationEnabled = true
	setting.SummarizationUserPrompt = "custom user prompt"
	if err := UpdateSettings(setting); err != nil {
		t.Fatalf("UpdateSettings failed: %v", err)
	}
	rowsBefore := countSettingsRows(t)

	stopFailing := failSettingsReads(t)
	got := GetOrCreateSetting()
	if got.ID != setting.ID || !got.SummarizationEnabled || got.SummarizationUserPrompt != "custom user prompt" {
		t.Fatalf("a failed read returned other settings: id=%q enabled=%v prompt=%q", got.ID, got.SummarizationEnabled, got.SummarizationUserPrompt)
	}
	// The fallback is a copy: changing it must not change what the next caller gets.
	got.SummarizationEnabled = false
	if again := GetOrCreateSetting(); !again.SummarizationEnabled {
		t.Fatal("changing a returned setting changed the remembered settings")
	}
	stopFailing()

	if rows := countSettingsRows(t); rows != rowsBefore {
		t.Fatalf("a failed read changed the settings rows from %d to %d", rowsBefore, rows)
	}
	reloaded := GetOrCreateSetting()
	if reloaded.ID != setting.ID || !reloaded.SummarizationEnabled || reloaded.SummarizationUserPrompt != "custom user prompt" {
		t.Fatalf("settings changed after a failed read: id=%q enabled=%v", reloaded.ID, reloaded.SummarizationEnabled)
	}
}

func TestGetOrCreateSettingReadFailureBeforeFirstReadReturnsUnsavedDefaults(t *testing.T) {
	setupDBForTest(t)
	forgetCachedSetting(t)
	rowsBefore := countSettingsRows(t)

	stopFailing := failSettingsReads(t)
	got := GetOrCreateSetting()
	stopFailing()

	if got.ID != "" {
		t.Fatalf("expected unsaved defaults without an ID, got id %q", got.ID)
	}
	if !got.RetentionKeepAll || !got.RetentionDeleteOnlyPlayed || got.SummarizationEnabled {
		t.Fatalf("expected safe defaults (keep all, summaries off), got %+v", got)
	}
	if err := UpdateSettings(got); !errors.Is(err, ErrSettingsNotLoaded) {
		t.Fatalf("saving settings that were never loaded: want ErrSettingsNotLoaded, got %v", err)
	}
	if err := UpdateSettings(nil); !errors.Is(err, ErrSettingsNotLoaded) {
		t.Fatalf("saving nil settings: want ErrSettingsNotLoaded, got %v", err)
	}
	if rows := countSettingsRows(t); rows != rowsBefore {
		t.Fatalf("settings rows changed from %d to %d", rowsBefore, rows)
	}
}
