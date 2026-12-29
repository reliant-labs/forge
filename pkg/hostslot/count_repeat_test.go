package hostslot

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// Temporary: a busy process beside the test, CPU and small files.
func TestLoadHelper(t *testing.T) {
	if os.Getenv("KEEPER_LOAD") == "" {
		t.Skip("only as a child")
	}
	dir := t.TempDir()
	for end := time.Now().Add(9 * time.Minute); time.Now().Before(end); {
		x := 0
		for i := range 20_000_000 {
			x += i * i
		}
		p := filepath.Join(dir, strconv.Itoa(x%7))
		_ = os.WriteFile(p, make([]byte, 65536), 0o644)
		_ = os.Rename(p, p+"r")
		_ = os.Remove(p + "r")
	}
}

// Temporary: repeats the test that fails now and then on Windows, under load.
func TestRepeatConcurrentWriters(t *testing.T) {
	n := 6 * runtime.NumCPU()
	for range n {
		c := exec.Command(os.Args[0], "-test.run=^TestLoadHelper$")
		c.Env = append(os.Environ(), "KEEPER_LOAD=1")
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Process.Kill(); _ = c.Wait() }()
	}
	t.Logf("%d busy processes on %d CPUs", n, runtime.NumCPU())
	begin, done := time.Now(), 0
	for ; done < 60 && time.Since(begin) < 7*time.Minute; done++ {
		t.Run(strconv.Itoa(done), TestSetSlotCount_ConcurrentWriters)
	}
	t.Errorf("REPEATED %d times in %s (this line always fails, so that the log is shown)", done, time.Since(begin).Round(time.Second))
}
