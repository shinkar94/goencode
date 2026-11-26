//go:build windows && (386 || amd64)

package mf

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RegisterTypeInfo is MFT_REGISTER_TYPE_INFO.
type RegisterTypeInfo struct {
	MajorType windows.GUID
	Subtype   windows.GUID
}

// MFTEnumExCount enumerates encoder/decoder MFTs for the category with the
// given MFT_ENUM_FLAG set and returns the activation count. Activations are
// released and the array freed — the caller receives only the count.
func MFTEnumExCount(category *windows.GUID, flags uint32, in, out *RegisterTypeInfo) (int, error) {
	var activates unsafe.Pointer
	var count uint32
	hr := callMFTEnumEx(category, flags, in, out, &activates, &count)
	if hr != 0 {
		return 0, fmt.Errorf("MFTEnumEx: hr=0x%08x", hr)
	}
	if activates != nil && count > 0 {
		entries := unsafe.Slice((*unsafe.Pointer)(activates), int(count))
		for _, e := range entries {
			callSlot(e, 2) // IUnknown::Release
		}
		CoTaskMemFree(activates)
	}
	return int(count), nil
}

// EnumActivations enumerates without releasing — returns the raw activation
// pointers for ActivateObject. The caller must release each pointer
// (Release) and free the array (CoTaskMemFree).
func EnumActivations(category *windows.GUID, flags uint32, in, out *RegisterTypeInfo) ([]unsafe.Pointer, error) {
	var activates unsafe.Pointer
	var count uint32
	hr := callMFTEnumEx(category, flags, in, out, &activates, &count)
	if hr != 0 {
		return nil, fmt.Errorf("MFTEnumEx: hr=0x%08x", hr)
	}
	if activates == nil || count == 0 {
		return nil, nil
	}
	return unsafe.Slice((*unsafe.Pointer)(activates), int(count)), nil
}
