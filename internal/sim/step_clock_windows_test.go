package sim

import (
	"syscall"
	"time"
	"unsafe"
)

// The Go 1.25 Windows monotonic clock samples the last system tick. Read the
// precise interrupt clock for individual steps near the 1.5 ms budget.
var readInterruptTime = syscall.NewLazyDLL("api-ms-win-core-realtime-l1-1-1.dll").NewProc("QueryInterruptTimePrecise")

func stepClockNow() time.Duration {
	var ticks uint64
	readInterruptTime.Call(uintptr(unsafe.Pointer(&ticks)))
	return time.Duration(ticks) * 100 * time.Nanosecond
}
