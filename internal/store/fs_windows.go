//go:build windows

package store

import (
	"syscall"
	"time"
	"unsafe"
)

const (
	movefileReplaceExisting = 0x1
	movefileWriteThrough    = 0x8
)

var (
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	procMoveFileExW = kernel32.NewProc("MoveFileExW")
)

// replaceFile atomically replaces dst with src using MoveFileExW with
// MOVEFILE_REPLACE_EXISTING|MOVEFILE_WRITE_THROUGH and short retries for
// transient Windows sharing violations.
func replaceFile(src, dst string) error {
	srcPtr, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	dstPtr, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	delays := []time.Duration{20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		r1, _, callErr := procMoveFileExW.Call(
			uintptr(unsafe.Pointer(srcPtr)),
			uintptr(unsafe.Pointer(dstPtr)),
			uintptr(movefileReplaceExisting|movefileWriteThrough),
		)
		if r1 != 0 {
			return nil
		}
		if attempt >= len(delays) {
			return callErr
		}
		time.Sleep(delays[attempt])
	}
}

// syncDir is a no-op on Windows because MoveFileExW uses MOVEFILE_WRITE_THROUGH.
func syncDir(string) error { return nil }
