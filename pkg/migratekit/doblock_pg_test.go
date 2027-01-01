package migratekit

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// A DO block that ends no transaction is tried again when its lock times out,
// and nothing of the first attempt is left.
func TestADoBlockIsRetriedAfterALockTimeout(t *testing.T) {
	dsn := baseSchema(t)
	logs := newReleaseOnRetry(holdReader(t, dsn), "retrying", "2_note.up.sql")
	_, err := upWith(release(killFiles("DO block: pause")), dsn,
		RunOptions{Logger: logs.logger(), Limits: Limits{LockTimeout: 200 * time.Millisecond, RetryBackoff: 10 * time.Millisecond}})
	if err != nil {
		t.Fatalf("up = %v", err)
	}
	assertRunOnce(t, dsn, State{Version: 2, Applied: true}, map[uint]string{1: "items", 2: "note"})
}

// A DO block with a COMMIT or ROLLBACK of its own can't run in a transaction
// block. It runs the old way, without one, and does what it did before.
func TestADoBlockThatEndsItsTransactionRunsTheOldWay(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		rows int
	}{
		"COMMIT":         {"INSERT INTO other VALUES (1); COMMIT; INSERT INTO other VALUES (2);", 2},
		"ROLLBACK":       {"INSERT INTO other VALUES (1); ROLLBACK; INSERT INTO other VALUES (2);", 1},
		"COMMIT in a DO": {"DO $x$ BEGIN INSERT INTO other VALUES (1); COMMIT; END $x$; INSERT INTO other VALUES (2);", 2},
	} {
		t.Run(name, func(t *testing.T) {
			dsn := baseSchema(t)
			files := merged(lockBase, map[string]string{"2_batches.up.sql": "DO $$ BEGIN " + c.body + " END $$;"})
			var logs bytes.Buffer
			res, err := upWith(release(files), dsn, RunOptions{Logger: logTo(&logs)})
			if err != nil || res.After != (State{Version: 2, Applied: true}) {
				t.Fatalf("up = %+v, %v; want 2 applied", res, err)
			}
			var rows int
			if err := openRecordDB(t, dsn).QueryRow("SELECT count(*) FROM other").Scan(&rows); err != nil || rows != c.rows {
				t.Errorf("%d rows, %v; want %d", rows, err, c.rows)
			}
			if strings.Contains(logs.String(), "refuses a statement") {
				t.Errorf("the block was first tried in a transaction:\n%s", logs.String())
			}
		})
	}
}

// An error inside the block leaves nothing of the file, and the schema dirty,
// as an error of any other file does.
func TestAnErrorInADoBlockMarksItDirty(t *testing.T) {
	dsn := baseSchema(t)
	files := merged(lockBase, map[string]string{"2_guard.up.sql": "INSERT INTO other VALUES (1);\nDO $$ BEGIN RAISE EXCEPTION 'rows are missing'; END $$;"})
	if _, err := upWith(release(files), dsn, RunOptions{}); err == nil || !strings.Contains(err.Error(), "rows are missing") {
		t.Fatalf("up = %v; want the block's error", err)
	}
	if st := stateWith(t, files, dsn); st != (State{Version: 2, Dirty: true, Applied: true}) {
		t.Errorf("state = %+v; want dirty at 2", st)
	}
	var rows int
	if err := openRecordDB(t, dsn).QueryRow("SELECT count(*) FROM other").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d rows, %v; want none", rows, err)
	}
}
