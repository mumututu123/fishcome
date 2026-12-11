//go:build !windows

package sim

import "time"

var stepClockOrigin = time.Now()

func stepClockNow() time.Duration { return time.Since(stepClockOrigin) }
