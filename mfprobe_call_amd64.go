//go:build windows && amd64

package goencode

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win64 ABI: a 16-byte struct argument is passed by a hidden pointer to a
// caller copy.
func callMFTEnumEx(category *windows.GUID, flags uint32, in, out *mftRegisterTypeInfo, activates *unsafe.Pointer, count *uint32) uintptr {
	r, _, _ := procMFTEnumEx.Call(
		uintptr(unsafe.Pointer(category)),
		uintptr(flags),
		uintptr(unsafe.Pointer(in)),
		uintptr(unsafe.Pointer(out)),
		uintptr(unsafe.Pointer(activates)),
		uintptr(unsafe.Pointer(count)),
	)
	return r
}
