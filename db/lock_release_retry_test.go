package db

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

var errReleaseLocked = errors.New("database is locked")

// shortenLockReleaseRetries replaces the retry pauses with n zero-length ones.
func shortenLockReleaseRetries(t *testing.T, n int) {
	t.Helper()
	saved := lockReleaseRetryDelays
	lockReleaseRetryDelays = make([]time.Duration, n)
	t.Cleanup(func() { lockReleaseRetryDelays = saved })
}

// failJobLockUpdates fails the first `failures` updates of job_locks (all of
// them when failures < 0) and counts every attempt.
func failJobLockUpdates(t *testing.T, failures int32) *atomic.Int32 {
	t.Helper()
	const name = "test:fail_job_lock_update"
	var attempts atomic.Int32
	if err := DB.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table != "job_locks" {
			return
		}
		if n := attempts.Add(1); failures < 0 || n <= failures {
			_ = tx.AddError(errReleaseLocked)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = DB.Callback().Update().Remove(name) })
	return &attempts
}

// A release that failed once used to leave the lock held for its whole lease,
// which stopped feed refreshes for two hours on prod (2026-12-14).
func TestUnlockByIDRetriesAFailedRelease(t *testing.T) {
	setupDBForTest(t)
	shortenLockReleaseRetries(t, 3)
	lock, acquired, err := TryLock("release-retry-job", 120)
	if err != nil || !acquired {
		t.Fatalf("TryLock: acquired=%v err=%v", acquired, err)
	}
	attempts := failJobLockUpdates(t, 2)

	UnlockByID(lock.ID)

	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected 3 release attempts, got %d", got)
	}
	if GetLock("release-retry-job").IsLocked() {
		t.Fatal("lock still held after a release that succeeded on retry")
	}
}

func TestUnlockByIDStopsAfterTheLastRetry(t *testing.T) {
	setupDBForTest(t)
	shortenLockReleaseRetries(t, 3)
	lock, acquired, err := TryLock("release-exhausted-job", 120)
	if err != nil || !acquired {
		t.Fatalf("TryLock: acquired=%v err=%v", acquired, err)
	}
	attempts := failJobLockUpdates(t, -1)

	UnlockByID(lock.ID)

	if got := attempts.Load(); got != 4 {
		t.Fatalf("expected 4 release attempts (1 + 3 retries), got %d", got)
	}
	if !GetLock("release-exhausted-job").IsLocked() {
		t.Fatal("expected the lock to stay held when every release attempt failed")
	}
}

func TestReleaseJobLockReturnsTheLastError(t *testing.T) {
	shortenLockReleaseRetries(t, 2)
	calls := 0
	err := ReleaseJobLock("lock-id", func() error {
		calls++
		return errReleaseLocked
	})
	if !errors.Is(err, errReleaseLocked) || calls != 3 {
		t.Fatalf("want the last error after 3 calls, got err=%v calls=%d", err, calls)
	}
	calls = 0
	if err := ReleaseJobLock("lock-id", func() error { calls++; return nil }); err != nil || calls != 1 {
		t.Fatalf("a release that succeeds first time: err=%v calls=%d", err, calls)
	}
}
