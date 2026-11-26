//go:build windows && 386

package mf

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 stdcall: a uint64 argument is pushed as two dwords (low, high).
func setUINT64Slot(obj unsafe.Pointer, slot int, key *windows.GUID, value uint64) uintptr {
	r, _, _ := syscall.SyscallN(vtableEntry(obj, slot),
		uintptr(obj),
		uintptr(unsafe.Pointer(key)),
		uintptr(value),
		uintptr(value>>32),
	)
	return r
}
