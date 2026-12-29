package hostslot

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Temporary: how often one attempt of each call fails, without any retry.
func TestRawCollisions(t *testing.T) {
	type calls struct {
		name    string
		read    func(string) ([]byte, error)
		replace func(string, string) error
	}
	for round := range 3 {
		for _, c := range []calls{
			{"old read, old replace", os.ReadFile, os.Rename},
			{"new read, new replace", readCountFile, replaceCountFile},
			{"old read, new replace", os.ReadFile, replaceCountFile},
			{"new read, old replace", readCountFile, os.Rename},
		} {
			dir := t.TempDir()
			path := filepath.Join(dir, SlotCountFile)
			if err := os.WriteFile(path, []byte("12\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var reads, missing, readRefused, readOther, torn, writes, writeRefused, writeOther atomic.Int64
			var sample sync.Map
			stop := time.Now().Add(20 * time.Second)
			var wg sync.WaitGroup
			for w := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					tmp := filepath.Join(dir, "tmp-"+strconv.Itoa(w))
					for time.Now().Before(stop) {
						if err := os.WriteFile(tmp, []byte("12\n"), 0o644); err != nil {
							sample.Store("write tmp: "+err.Error(), true)
							continue
						}
						writes.Add(1)
						if err := c.replace(tmp, path); refused(err) {
							writeRefused.Add(1)
						} else if err != nil {
							writeOther.Add(1)
							sample.Store("replace: "+err.Error(), true)
						}
					}
				}()
			}
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for time.Now().Before(stop) {
						reads.Add(1)
						b, err := c.read(path)
						switch {
						case err == nil && string(b) != "12\n":
							torn.Add(1)
						case err == nil:
						case errors.Is(err, fs.ErrNotExist):
							missing.Add(1)
						case refused(err):
							readRefused.Add(1)
						default:
							readOther.Add(1)
							sample.Store("read: "+err.Error(), true)
						}
					}
				}()
			}
			wg.Wait()
			t.Logf("RAW round %d | %s | reads %d missing %d refused %d other %d torn %d | replaces %d refused %d other %d", round, c.name,
				reads.Load(), missing.Load(), readRefused.Load(), readOther.Load(), torn.Load(), writes.Load(), writeRefused.Load(), writeOther.Load())
			n := 0
			sample.Range(func(k, _ any) bool { t.Logf("RAW sample %s: %v", c.name, k); n++; return n < 3 })
		}
	}
	t.Error("this line always fails, so that the log is shown")
}
