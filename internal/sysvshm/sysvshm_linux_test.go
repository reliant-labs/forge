package sysvshm

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestOrphans_OnlyOldUnattachedSmallSegmentsOfThisUser(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	old, fresh := now.Add(-time.Hour).Unix(), now.Add(-time.Second).Unix()
	row := func(id, size, nattch, uid int, ctime int64) string {
		return " 1 " + itoa(id) + " 600 " + itoa(size) + " 0 0 " + itoa(nattch) + " " + itoa(uid) + " 1 1 1 0 0 " + itoa64(ctime) + " 0 4096"
	}
	listing := "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n" +
		row(1, 56, 0, 1001, old) + "\n" + // an orphaned interlock: removed
		row(2, 56, 1, 1001, old) + "\n" + // a live server's: kept
		row(3, 56, 0, 1002, old) + "\n" + // another user's: kept
		row(4, 56, 0, 1001, fresh) + "\n" + // just created, not attached yet: kept
		row(5, 1<<20, 0, 1001, old) + "\n" // too big to be an interlock: kept
	if got := orphans(listing, 1001, now); !slices.Equal(got, []int{1}) {
		t.Fatalf("orphans = %v, want [1]", got)
	}
	if got := orphans("garbage", 1001, now); got != nil {
		t.Fatalf("orphans of an unreadable listing = %v, want none", got)
	}
}

func itoa(n int) string     { return itoa64(int64(n)) }
func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
