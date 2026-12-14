package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/ctaylor1/briefcast/db"
	"gorm.io/gorm"
)

// A failed release used to leave the transcription lock held for its whole
// lease, so nothing was transcribed for 30 minutes on prod (2026-12-14).
func TestRemoteLeaseReleaseRetriesAFailedRelease(t *testing.T) {
	setupRetentionTestDB(t)
	lock, ok, err := db.TryLock("TranscribePendingEpisodes", 30)
	if err != nil || !ok {
		t.Fatalf("TryLock: ok=%v err=%v", ok, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l := &remoteLease{ctx: ctx, cancel: cancel, lock: *lock}

	const name = "test:fail_first_lease_release"
	var attempts atomic.Int32
	if err := db.DB.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "job_locks" && attempts.Add(1) == 1 {
			_ = tx.AddError(errors.New("database is locked"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.DB.Callback().Update().Remove(name) })

	l.release()

	if got := attempts.Load(); got != 2 {
		t.Fatalf("expected 2 release attempts, got %d", got)
	}
	if db.GetLock("TranscribePendingEpisodes").IsLocked() {
		t.Fatal("transcription lock still held after the retried release")
	}
}
