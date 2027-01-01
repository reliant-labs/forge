package migratekit

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
)

// Every test here starts from failedAtThird: 1 and 2 applied, the schema dirty
// at 3. finishThird is what the caller then finds: 3's table is there.
func finishThird(t *testing.T, dsn string) {
	t.Helper()
	if _, err := openRecordDB(t, dsn).Exec("CREATE TABLE ledger (id INT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
}

// The stopped migration is recorded without running, its reason is logged, and
// the next release's Up goes on after it.
func TestConfirmStoppedRecordsTheStoppedMigration(t *testing.T) {
	dsn, _ := failedAtThird(t)
	finishThird(t, dsn)
	var logs bytes.Buffer
	mg, err := Open(Options{FS: release(merged(olderFiles, brokenThird)), Dir: "migrations", DSN: dsn, Run: RunOptions{Logger: logTo(&logs)}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mg.Close() }()

	var shown bytes.Buffer
	if err := mg.ShowStopped(&shown, 3); err != nil {
		t.Fatalf("ShowStopped(3): %v", err)
	}
	for _, want := range []string{"3_ledger.up.sql stopped part-way", brokenThird["3_ledger.up.sql"], "Check that every change"} {
		if !strings.Contains(shown.String(), want) {
			t.Errorf("ShowStopped = %q; want it to contain %q", shown.String(), want)
		}
	}
	if st, _ := mg.State(); st != (State{Version: 3, Dirty: true, Applied: true}) {
		t.Fatalf("state after ShowStopped = %+v; want still dirty at 3", st)
	}

	if err := mg.ConfirmStopped(3, " ledger is there "); err != nil {
		t.Fatalf("ConfirmStopped(3): %v", err)
	}
	if st, _ := mg.State(); st != (State{Version: 3, Applied: true}) {
		t.Fatalf("state after ConfirmStopped(3) = %+v; want clean at 3", st)
	}
	if got, want := appliedVersions(t, dsn), map[uint]string{1: "accounts", 2: "plans", 3: "ledger"}; !maps.Equal(got, want) {
		t.Errorf("record = %v; want %v", got, want)
	}
	for _, want := range []string{"version=3", "3_ledger.up.sql", "ledger is there"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %q; want it to name %q", logs.String(), want)
		}
	}
	res := mustUp(t, release(merged(merged(olderFiles, fixedThird), fourth)), dsn)
	if res.Before != (State{Version: 3, Applied: true}) || res.After != (State{Version: 4, Applied: true}) {
		t.Fatalf("up = %+v; want 4 alone applied", res)
	}
}

// Each refusal leaves the state and the record exactly as they were.
func TestConfirmStoppedRefusesAndWritesNothing(t *testing.T) {
	dsn, _ := failedAtThird(t)
	finishThird(t, dsn)
	dirty, record := State{Version: 3, Dirty: true, Applied: true}, map[uint]string{1: "accounts", 2: "plans"}
	refuses := func(mg *Migrator, version uint, want ForceRefusal) {
		t.Helper()
		for name, err := range map[string]error{"ConfirmStopped": mg.ConfirmStopped(version, "looked"), "ShowStopped": mg.ShowStopped(&bytes.Buffer{}, version)} {
			var refused *ForceRefusedError
			if !errors.As(err, &refused) || refused.Reason != want || refused.Error() == "" {
				t.Errorf("%s(%d) = %v; want a %s refusal", name, version, err, want)
			}
		}
	}
	mg := openFiles(t, merged(merged(olderFiles, brokenThird), fourth), dsn)
	refuses(mg, 2, ForceStoppedElsewhere)
	refuses(mg, 4, ForceStoppedElsewhere)
	refuses(openFiles(t, olderFiles, dsn), 3, ForceNotEmbedded)
	if err := mg.ConfirmStopped(3, " "); err == nil || !strings.Contains(err.Error(), "a reason is required") {
		t.Errorf("ConfirmStopped without a reason = %v; want a refusal", err)
	}
	if st, _ := mg.State(); st != dirty {
		t.Errorf("state after the refusals = %+v; want %+v", st, dirty)
	}
	if got := appliedVersions(t, dsn); !maps.Equal(got, record) {
		t.Errorf("record after the refusals = %v; want %v", got, record)
	}

	if err := mg.ConfirmStopped(3, "looked"); err != nil {
		t.Fatal(err)
	}
	refuses(mg, 3, ForceNotDirty)
}

// Somebody steps back while the confirmation waits for the run lock: it reads
// the state again under the lock, and does not record a migration that is to
// run again.
func TestConfirmStoppedReadsTheStateUnderTheLock(t *testing.T) {
	dsn, _ := failedAtThird(t)
	files := merged(olderFiles, brokenThird)
	admin := openRecordDB(t, dsn)
	back, confirm := openFiles(t, files, dsn), openFiles(t, files, dsn)
	pid := backendPID(t, confirm)

	checked, proceed := make(chan struct{}), make(chan struct{})
	back.afterStoppedCheck = func() { close(checked); <-proceed }
	backErr, confirmErr := make(chan error, 1), make(chan error, 1)
	go func() { backErr <- back.ForceStopped(3, 2) }()
	<-checked
	go func() { confirmErr <- confirm.ConfirmStopped(3, "looked") }()
	waitUntil(t, "the confirmation waits on the run lock", func() bool { return pollsTheRunLock(t, admin, pid) })
	close(proceed)

	if err := <-backErr; err != nil {
		t.Fatalf("ForceStopped(3, 2): %v", err)
	}
	var refused *ForceRefusedError
	if err := <-confirmErr; !errors.As(err, &refused) || refused.Reason != ForceNotDirty {
		t.Fatalf("ConfirmStopped(3) = %v; want a not-dirty refusal", err)
	}
	if st := stateWith(t, files, dsn); st != (State{Version: 2, Applied: true}) {
		t.Errorf("state = %+v; want clean at 2", st)
	}
}

// A confirmation whose session dies between its check and its writes fails: it
// does not write over what another run did meanwhile.
func TestConfirmStoppedLosingItsSessionWritesNothing(t *testing.T) {
	dsn, _ := failedAtThird(t)
	files := merged(olderFiles, brokenThird)
	admin := openRecordDB(t, dsn)
	mg := openFiles(t, files, dsn)
	pid := backendPID(t, mg)
	mg.afterStoppedCheck = func() {
		if _, err := admin.ExecContext(context.Background(), "SELECT pg_terminate_backend($1)", pid); err != nil {
			t.Error(err)
		}
	}
	err := mg.ConfirmStopped(3, "looked")
	var refused *ForceRefusedError
	if err == nil || errors.As(err, &refused) {
		t.Fatalf("ConfirmStopped(3) = %v; want a failed write", err)
	}
	if st := stateWith(t, files, dsn); st != (State{Version: 3, Dirty: true, Applied: true}) {
		t.Errorf("state = %+v; want still dirty at 3", st)
	}
}

// The old, unchecked force keeps working, and says in the log that it checked
// nothing. The two checked ones don't, and neither does -1, which has no
// checked form.
func TestOnlyTheUncheckedForceWarns(t *testing.T) {
	const warning = "forced without checking"
	for name, tc := range map[string]struct {
		run   func(*Migrator) error
		warns bool
	}{
		"Force":          {func(mg *Migrator) error { return mg.Force(3) }, true},
		"Force(-1)":      {func(mg *Migrator) error { return mg.Force(-1) }, false},
		"ForceStopped":   {func(mg *Migrator) error { return mg.ForceStopped(3, 2) }, false},
		"ConfirmStopped": {func(mg *Migrator) error { return mg.ConfirmStopped(3, "looked") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			dsn, _ := failedAtThird(t)
			var logs bytes.Buffer
			mg, err := Open(Options{FS: release(merged(olderFiles, brokenThird)), Dir: "migrations", DSN: dsn, Run: RunOptions{Logger: logTo(&logs)}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = mg.Close() }()
			if err := tc.run(mg); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(logs.String(), warning); got != tc.warns {
				t.Errorf("warned = %v, want %v; log: %s", got, tc.warns, logs.String())
			}
		})
	}
}
