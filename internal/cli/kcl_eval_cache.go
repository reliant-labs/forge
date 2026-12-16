package cli

// A command-scoped cache of `forge kcl eval` children, keyed by everything
// the child is given and the files it reads.
//
// WHY. Each evaluation of an env's KCL is a child process that compiles the
// forge module: ~2-3s of wall clock even for a one-frontend static site. One
// `forge env deploy` evaluated the SAME declaration ~29 times on a static site
// (the capacity pre-flight, the ledger, the build's render, the bundle's
// ledger, shape, recorder, catalog and push base, then all of it again for the
// release bundle, the plan, the promote and the publish), ~70s of a deploy
// whose site built in 40s. Threading one render through those call sites would
// touch dozens of shared signatures; the evaluation is a pure function of its
// inputs within one command, so its bytes are shared instead.
//
// WHAT MAKES A HIT SOUND. The key carries the child's whole argument vector
// (every -D option, the release bindings, the render context and the dev-stack
// selection) and a fingerprint of the declaration's files: every file under
// the project's deploy/ (the env KCL, its libraries, env documents and the
// files a module reads with file.read), the evaluated source, and the
// project's forge.yaml and kcl.mod. Change any of them mid-command (a generate
// that rewrites a .k file) and the next render evaluates afresh.
//
// WHAT IS NEVER CACHED. A render that can change the machine: one that claims
// port blocks (render context "claim"), materializes files (fp.write_file) or
// reports block previews. Those run every time, as before. A failed
// evaluation is not cached either: its next caller retries it.
//
// Bytes, not parsed entities, are shared: every caller parses its own copy, so
// one caller mutating its entity model cannot leak into another's.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type kclEvalCacheKey struct{}

// kclEvalCache shares `forge kcl eval` results within one command.
type kclEvalCache struct {
	mu      sync.Mutex
	entries map[string]*kclEvalCacheEntry
}

type kclEvalCacheEntry struct {
	ready chan struct{} // closed once out/stderr are final
	ok    bool          // false: the evaluation failed, the next caller retries
	out   []byte
}

// withKCLEvalCache returns ctx carrying a fresh cache; a ctx that already
// carries one is returned unchanged, so nested scopes share it.
func withKCLEvalCache(ctx context.Context) context.Context {
	if kclEvalCacheFrom(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, kclEvalCacheKey{}, &kclEvalCache{entries: map[string]*kclEvalCacheEntry{}})
}

func kclEvalCacheFrom(ctx context.Context) *kclEvalCache {
	if ctx == nil {
		return nil
	}
	c, _ := ctx.Value(kclEvalCacheKey{}).(*kclEvalCache)
	return c
}

// kclEvalCacheable reports whether an evaluation with these child arguments
// is a pure read: no block claim, no materialized file, no preview report.
func kclEvalCacheable(args []string) bool {
	for i, a := range args {
		switch a {
		case "--materialize", "--render-preview-report":
			return false
		case "--render-context":
			if i+1 < len(args) && args[i+1] != "read" {
				return false
			}
		}
	}
	return true
}

// eval returns the cached output for (root, source, args), running run once
// per key. Concurrent callers for one key wait for the first; a caller whose
// ctx ends while waiting returns ctx.Err().
func (c *kclEvalCache) eval(ctx context.Context, root, source string, args []string, run func() ([]byte, error)) ([]byte, error) {
	fp, err := kclInputsFingerprint(root, source)
	if err != nil {
		// An input that cannot be read is the evaluation's to report.
		return run()
	}
	key := fp + "\x00" + strings.Join(args, "\x00")
	for {
		c.mu.Lock()
		e, ok := c.entries[key]
		if !ok {
			e = &kclEvalCacheEntry{ready: make(chan struct{})}
			c.entries[key] = e
			c.mu.Unlock()
			out, err := run()
			c.mu.Lock()
			if err == nil {
				e.ok, e.out = true, out
			} else {
				delete(c.entries, key)
			}
			close(e.ready)
			c.mu.Unlock()
			return out, err
		}
		c.mu.Unlock()
		select {
		case <-e.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if e.ok {
			return e.out, nil
		}
		// The evaluation this caller waited on failed: evaluate again.
	}
}

// kclInputsFingerprint digests the files an env evaluation reads by name and
// stat (size, modification time): every regular file under root/deploy, the
// evaluated source, and the project manifests at root. A stat, not a content
// hash, keeps it to a directory walk per render.
func kclInputsFingerprint(root, source string) (string, error) {
	h := sha256.New()
	seen := map[string]bool{}
	add := func(path string, info fs.FileInfo) {
		if seen[path] {
			return
		}
		seen[path] = true
		fmt.Fprintf(h, "%s\x00%d\x00%d\x00%v\n", path, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	walk := func(dir string) error {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			add(path, info)
			return nil
		})
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := walk(filepath.Join(root, "deploy")); err != nil {
		return "", err
	}
	if info, err := os.Stat(source); err == nil {
		if info.IsDir() {
			if err := walk(source); err != nil {
				return "", err
			}
		} else {
			add(source, info)
		}
	}
	for _, name := range []string{defaultProjectConfigFile, "kcl.mod", "kcl.mod.lock"} {
		path := filepath.Join(root, name)
		if info, err := os.Stat(path); err == nil {
			add(path, info)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
