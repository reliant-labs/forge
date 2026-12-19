package cli

import (
	"errors"
	"testing"
	"time"
)

// Closing done publishes err and lets readiness and cleanup both observe exit.
// err must only be read after done closes.
type mobileProcessExit struct {
	done chan struct{}
	err  error
}

func watchMobileProcess(wait func() error) *mobileProcessExit {
	exit := &mobileProcessExit{done: make(chan struct{})}
	go func() {
		exit.err = wait()
		close(exit.done)
	}()
	return exit
}

func TestMobileProcessEarlyExit(t *testing.T) {
	for _, want := range []error{nil, errors.New("pnpm exited before readiness")} {
		exit := watchMobileProcess(func() error { return want })
		// Readiness observes an early exit, then deferred cleanup observes it
		// again. Neither observer may consume the other's notification.
		for _, observer := range []string{"readiness", "cleanup"} {
			select {
			case <-exit.done:
				if !errors.Is(exit.err, want) {
					t.Fatalf("%s: exit error = %v, want %v", observer, exit.err, want)
				}
			case <-time.After(time.Second):
				t.Fatalf("%s blocked after early process exit", observer)
			}
		}
	}
}
