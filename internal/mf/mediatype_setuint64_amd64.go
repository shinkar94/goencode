//go:build windows && amd64

package mf

import (
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win64: a uint64 argument occupies one stack slot.
func setUINT64Slot(obj unsafe.Pointer, slot int, key *windows.GUID, value uint64) uintptr {
	r, _, _ := syscall.SyscallN(vtableEntry(obj, slot),
		uintptr(obj),
		uintptr(unsafe.Pointer(key)),
		uintptr(value),
	)
	return r
}
