package migratekit

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"
)

const lockBoth = "ALTER TABLE items ADD COLUMN note TEXT;\nALTER TABLE other ADD COLUMN note TEXT;"

// crossing holds other, and asks for items once a migration that has items
// waits for other. Its own deadlock check comes late, so postgres cancels the
// migration. The channel has the error of its second read.
func crossing(t *testing.T, dsn string) chan error {
	t.Helper()
	db := openRecordDB(t, dsn)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.Exec("SET LOCAL deadlock_timeout = '1min'; SELECT 1 FROM other"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer func() { _ = tx.Rollback() }()
		for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			var n int
			if err := db.QueryRow("SELECT count(*) FROM pg_locks WHERE NOT granted AND relation = 'other'::regclass").Scan(&n); err != nil {
				done <- err
				return
			}
			if n > 0 {
				_, err := tx.Exec("SELECT 1 FROM items")
				done <- err
				return
			}
		}
		done <- errors.New("no migration waited for other")
	}()
	return done
}

func notes(t *testing.T, dsn string) (n int) {
	t.Helper()
	if err := openRecordDB(t, dsn).QueryRow("SELECT count(*) FROM pg_attribute WHERE attname = 'note' AND attrelid IN ('items'::regclass, 'other'::regclass)").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A migration postgres cancels to end a deadlock is rolled back whole, so it is
// tried again like one whose lock timed out.
func TestADeadlockedMigrationIsRetried(t *testing.T) {
	dsn := baseSchema(t)
	files := merged(lockBase, map[string]string{"2_both.up.sql": lockBoth})
	other := crossing(t, dsn)
	var logs bytes.Buffer
	res, err := upWith(release(files), dsn, RunOptions{Logger: logTo(&logs), Limits: Limits{LockTimeout: time.Minute, RetryBackoff: 10 * time.Millisecond}})
	if oerr := <-other; oerr != nil {
		t.Errorf("the other session = %v; want it let through", oerr)
	}
	if err != nil || res.After != (State{Version: 2, Applied: true}) {
		t.Fatalf("up = %+v, %v; want 2 applied\n%s", res, err, logs.String())
	}
	if n := strings.Count(logs.String(), "to end a deadlock; retrying"); n != 1 {
		t.Errorf("the deadlock is logged %d times, want once:\n%s", n, logs.String())
	}
	if n := notes(t, dsn); n != 2 {
		t.Errorf("%d of 2 columns", n)
	}
	if got, want := appliedVersions(t, dsn), map[uint]string{1: "items", 2: "both"}; !maps.Equal(got, want) {
		t.Errorf("record = %v, want %v", got, want)
	}
}

// Out of attempts, the run fails with the schema clean at the version before,
// and the next run applies the migration without a force.
func TestADeadlockInEveryAttemptLeavesTheSchemaClean(t *testing.T) {
	dsn := baseSchema(t)
	files := merged(lockBase, map[string]string{"2_both.up.sql": lockBoth})
	other := crossing(t, dsn)
	_, err := upWith(release(files), dsn, RunOptions{Limits: Limits{LockTimeout: time.Minute, LockAttempts: 1}})
	<-other
	var lerr *LockTimeoutError
	if !errors.As(err, &lerr) || lerr.Version != 2 || lerr.PartlyApplied || !isDeadlock(lerr.Err) {
		t.Fatalf("up = %v; want a *LockTimeoutError for 2 with the deadlock", err)
	}
	for _, want := range []string{"2_both.up.sql", "1 attempt", "to end a deadlock", "waited for one it held", "strongest lock first", "schema is unchanged", "40P01"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
	if st := stateWith(t, files, dsn); st != (State{Version: 1, Applied: true}) || notes(t, dsn) != 0 {
		t.Fatalf("state = %+v with %d columns; want clean at 1 with none", st, notes(t, dsn))
	}
	if res := mustUp(t, release(files), dsn); res.After != (State{Version: 2, Applied: true}) {
		t.Errorf("the next up = %+v; want 2", res)
	}
}

// A file that is not provably one transaction is not tried again: part of it
// may be committed, so it stays dirty for a person to look at.
func TestADeadlockedFileThatIsNotProvenStaysDirty(t *testing.T) {
	dsn := baseSchema(t)
	files := merged(lockBase, map[string]string{"2_both.up.sql": "DO $$ BEGIN\n" + lockBoth + "\nCOMMIT; END $$;"})
	other := crossing(t, dsn)
	var logs bytes.Buffer
	_, err := upWith(release(files), dsn, RunOptions{Logger: logTo(&logs), Limits: Limits{LockTimeout: time.Minute}})
	<-other
	if !isDeadlock(err) || strings.Contains(logs.String(), "retrying") {
		t.Fatalf("up = %v; want the deadlock, without a retry\n%s", err, logs.String())
	}
	if st := stateWith(t, files, dsn); st != (State{Version: 2, Dirty: true, Applied: true}) {
		t.Errorf("state = %+v; want dirty at 2", st)
	}
}
