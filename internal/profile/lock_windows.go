//go:build windows

package profile

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
	procMoveFileEx   = kernel32.NewProc("MoveFileExW")
)

func lockFile(f *os.File) error {
	var overlap syscall.Overlapped
	const exclusive = 2
	const failImmediately = 1
	result, _, err := procLockFileEx.Call(f.Fd(), exclusive|failImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&overlap)))
	if result != 0 {
		return nil
	}
	if err == syscall.Errno(33) {
		return fmt.Errorf("%w: %s", ErrProfileLocked, f.Name())
	}
	return err
}

func unlockFile(f *os.File) error {
	var overlap syscall.Overlapped
	result, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlap)))
	if result != 0 {
		return nil
	}
	return err
}

func replaceFile(src, dst string) error {
	from, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	const replaceExisting = 1
	const writeThrough = 8
	result, _, err := procMoveFileEx.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), replaceExisting|writeThrough)
	if result != 0 {
		return nil
	}
	return err
}

func syncDir(string) error { return nil }
