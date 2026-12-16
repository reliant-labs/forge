package testdocker

import (
	"errors"
	"testing"
)

func TestPullRetriesUntilAnAttemptSucceeds(t *testing.T) {
	pullBackoff = 0
	calls := 0
	out, err := Pull(func() ([]byte, error) {
		calls++
		if calls < 2 {
			return []byte("failed to extract layer"), errors.New("exit status 1")
		}
		return []byte("pulled"), nil
	})
	if err != nil || string(out) != "pulled" || calls != 2 {
		t.Fatalf("Pull = %q, %v after %d calls; want \"pulled\", nil after 2", out, err, calls)
	}
}

func TestPullGivesUpAfterItsAttempts(t *testing.T) {
	pullBackoff = 0
	calls := 0
	_, err := Pull(func() ([]byte, error) {
		calls++
		return nil, errors.New("exit status 1")
	})
	if err == nil || calls != pullAttempts {
		t.Fatalf("Pull = %v after %d calls; want an error after %d", err, calls, pullAttempts)
	}
}
