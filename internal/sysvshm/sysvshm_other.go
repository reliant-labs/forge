//go:build !linux

package sysvshm

import "time"

func reclaimOrphans(time.Time) int { return 0 }
