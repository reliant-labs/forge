// Package sysvshm reclaims the System V shared-memory segments postgres
// servers leave behind.
//
// Every postgres server creates one small SysV segment as its interlock, even
// with shared_memory_type=mmap, and holds it attached for its whole life. A
// postmaster that is SIGKILLed, or whose data directory is deleted before it
// is reaped (a t.TempDir of a killed test run), never removes it. Nothing
// else does either, so the segments pile up until the kernel's SHMMNI table is
// full and every initdb fails with "could not create shared memory segment: No
// space left on device" (one CI host had thousands, a month old).
package sysvshm

import "time"

// MinAge is how old a segment must be before ReclaimOrphans removes it, so a
// server that created its segment and has not attached it yet keeps it.
const MinAge = time.Minute

// maxSize is the largest segment reclaimed: postgres's interlock is a header
// of a few dozen bytes. Anything bigger is not one of ours to judge.
const maxSize = 4096

// ReclaimOrphans removes every SysV segment this user owns that no process
// has attached, of at most a page, created at least MinAge ago. A segment
// with no process attached serves no live postgres: a server stays attached
// to its interlock until it exits. Best-effort and silent: it returns how many
// it removed. Only Linux, which lists the segments in /proc, is swept.
func ReclaimOrphans() int { return reclaimOrphans(time.Now()) }
