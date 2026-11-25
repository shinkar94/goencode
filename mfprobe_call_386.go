//go:build windows && 386

package goencode

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// Win32 stdcall: value-type arguments are pushed on the stack, so the
// 16-byte GUID category goes in as four little-endian dwords, NOT as a
// pointer (the amd64 hidden-pointer convention crashes here).
func callMFTEnumEx(category *windows.GUID, flags uint32, in, out *mftRegisterTypeInfo, activates *unsafe.Pointer, count *uint32) uintptr {
	g := *category // copy: the callee may clobber stack arguments
	r, _, _ := procMFTEnumEx.Call(
		uintptr(g.Data1),
		uintptr(uint32(g.Data2)|uint32(g.Data3)<<16),
		uintptr(uint32(g.Data4[0])|uint32(g.Data4[1])<<8|uint32(g.Data4[2])<<16|uint32(g.Data4[3])<<24),
		uintptr(uint32(g.Data4[4])|uint32(g.Data4[5])<<8|uint32(g.Data4[6])<<16|uint32(g.Data4[7])<<24),
		uintptr(flags),
		uintptr(unsafe.Pointer(in)),
		uintptr(unsafe.Pointer(out)),
		uintptr(unsafe.Pointer(activates)),
		uintptr(unsafe.Pointer(count)),
	)
	return r
}
