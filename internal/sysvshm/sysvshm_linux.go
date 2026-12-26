package sysvshm

import (
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const procShm = "/proc/sysvipc/shm"

func reclaimOrphans(now time.Time) int {
	b, err := os.ReadFile(procShm)
	if err != nil {
		return 0
	}
	n := 0
	for _, s := range orphans(string(b), os.Getuid(), now) {
		if _, err := unix.SysvShmCtl(s, unix.IPC_RMID, nil); err == nil {
			n++
		}
	}
	return n
}

// orphans are the ids in a /proc/sysvipc/shm listing that ReclaimOrphans
// removes for uid at now.
func orphans(listing string, uid int, now time.Time) []int {
	lines := strings.Split(strings.TrimSpace(listing), "\n")
	if len(lines) < 2 {
		return nil
	}
	col := map[string]int{}
	for i, name := range strings.Fields(lines[0]) {
		col[name] = i
	}
	for _, name := range []string{"shmid", "size", "nattch", "uid", "ctime"} {
		if _, ok := col[name]; !ok {
			return nil
		}
	}
	var ids []int
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		num := func(name string) int64 {
			if col[name] >= len(f) {
				return -1
			}
			v, err := strconv.ParseInt(f[col[name]], 10, 64)
			if err != nil {
				return -1
			}
			return v
		}
		id, size, nattch, owner, ctime := num("shmid"), num("size"), num("nattch"), num("uid"), num("ctime")
		if id < 0 || nattch != 0 || owner != int64(uid) || size < 0 || size > maxSize || ctime < 0 {
			continue
		}
		if now.Sub(time.Unix(ctime, 0)) < MinAge {
			continue
		}
		ids = append(ids, int(id))
	}
	return ids
}
