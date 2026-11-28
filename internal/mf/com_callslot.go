package mf

import (
	"syscall"
	"unsafe"
)

// callSlot dispatches a COM vtable call: slot 0-2 are IUnknown
// (QueryInterface/AddRef/Release), the rest are interface methods in
// declaration order.
//
// Every call is padded with four zero slots: some 32-bit (windows/386)
// mfplat implementations read hidden stack slots beyond their declared
// signatures and write through them when non-null — garbage slots fault
// into random memory (п. 17 journal: buffer Lock and
// ConvertToContiguousBuffer faults on real 386 hardware and under WOW64;
// a zero hidden slot makes the implementations skip the write). The extra
// slots are harmless on amd64 (unused register/stack fills).
func callSlot(p unsafe.Pointer, slot int, args ...uintptr) uintptr {
	all := append([]uintptr{uintptr(p)}, args...)
	all = append(all, 0, 0, 0, 0)
	r, _, _ := syscall.SyscallN(vtableEntry(p, slot), all...)
	return r
}
