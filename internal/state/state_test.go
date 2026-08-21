package state

import (
	"errors"
	"testing"
	"time"
)

func TestRenameWithRetryRetriesBeforeSuccess(t *testing.T) {
	attempts := 0
	waits := make([]time.Duration, 0, 2)
	err := renameWithRetry("tmp", "target", func(string, string) error {
		attempts++
		if attempts < 3 {
			return errors.New("temporarily locked")
		}
		return nil
	}, func(delay time.Duration) {
		waits = append(waits, delay)
	})
	if err != nil {
		t.Fatal(err)
	}
	if attempts != 3 {
		t.Fatalf("rename attempts = %d, want 3", attempts)
	}
	want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}
	if len(waits) != len(want) || waits[0] != want[0] || waits[1] != want[1] {
		t.Fatalf("retry waits = %#v, want %#v", waits, want)
	}
}

func TestRenameWithRetryReturnsLastError(t *testing.T) {
	last := errors.New("permanent failure")
	attempts := 0
	err := renameWithRetry("tmp", "target", func(string, string) error {
		attempts++
		return last
	}, func(time.Duration) {})
	if !errors.Is(err, last) {
		t.Fatalf("error = %v, want %v", err, last)
	}
	if attempts != maxRenameAttempts {
		t.Fatalf("rename attempts = %d, want %d", attempts, maxRenameAttempts)
	}
}
