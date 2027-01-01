package migratekit

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
)

// ConfirmStopped records the migration the schema is stopped at as applied,
// and clears the dirty flag. It is for a caller who looked and found all of
// its changes in the database: the run was killed after postgres applied them,
// or somebody finished them by hand. It runs no SQL of the migration and
// verifies nothing. ShowStopped prints what to look for.
//
// It is ForceStopped's other half, and makes the same check under the same
// locks: with a *ForceRefusedError, and nothing written, it refuses unless the
// schema is dirty at exactly version, a migration this binary embeds. So it
// can't record a version that never ran, nor one somebody repaired meanwhile.
//
// reason is required, and logged with the version.
func (mg *Migrator) ConfirmStopped(version uint, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("confirm migration version %d: a reason is required: say what you found in the database", version)
	}
	err := mg.repairStopped(version, func(st State) error {
		return checkConfirm(mg.source, st, version)
	})
	if err != nil {
		return fmt.Errorf("confirm migration version %d: %w", version, err)
	}
	mg.run.logger().Warn("a migration that stopped part-way was confirmed as applied; no SQL was run",
		"version", version, "migration", mg.source.name(version), "reason", reason)
	return nil
}

// ShowStopped writes the SQL of the migration the schema is stopped at to w,
// and what to check before ConfirmStopped. It refuses as ConfirmStopped does.
func (mg *Migrator) ShowStopped(w io.Writer, version uint) error {
	st, err := mg.State()
	if err != nil {
		return err
	}
	if err := checkConfirm(mg.source, st, version); err != nil {
		return err
	}
	if mg.files == nil {
		return errors.New("this migrator keeps no migration files; use one from Open")
	}
	name := mg.source.name(version)
	sql, err := fs.ReadFile(mg.files, path.Join(mg.dir, name))
	if err != nil {
		return fmt.Errorf("read embedded migration %s: %w", name, err)
	}
	_, err = fmt.Fprintf(w, "%s stopped part-way. Its SQL:\n\n%s\n\nCheck that every change it makes is in the database, and that an index it builds is valid: nothing else checks it.\n",
		name, strings.TrimSpace(string(sql)))
	return err
}

// checkConfirm is ConfirmStopped's whole policy.
func checkConfirm(source sourceSet, st State, version uint) error {
	refuse := func(r ForceRefusal) error {
		return &ForceRefusedError{Reason: r, StoppedAt: version, Version: version, State: st}
	}
	switch {
	case !st.Applied || !st.Dirty:
		return refuse(ForceNotDirty)
	case st.Version != version:
		return refuse(ForceStoppedElsewhere)
	case !source.has(version):
		return refuse(ForceNotEmbedded)
	}
	return nil
}
