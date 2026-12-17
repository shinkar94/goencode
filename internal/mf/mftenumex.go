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
	acts, _, err := EnumActivationsAlloc(category, flags, in, out)
	return acts, err
}

// EnumActivationsAlloc is EnumActivations and additionally returns the raw
// CoTaskMemAlloc'd activation array so the caller can free it
// (CoTaskMemFree) — the leak-free variant for repeated enumeration.
func EnumActivationsAlloc(category *windows.GUID, flags uint32, in, out *RegisterTypeInfo) ([]unsafe.Pointer, unsafe.Pointer, error) {
	var activates unsafe.Pointer
	var count uint32
	hr := callMFTEnumEx(category, flags, in, out, &activates, &count)
	if hr != 0 {
		return nil, nil, fmt.Errorf("MFTEnumEx: hr=0x%08x", hr)
	}
	if activates == nil || count == 0 {
		return nil, nil, nil
	}
	return unsafe.Slice((*unsafe.Pointer)(activates), int(count)), activates, nil
}

// slotAttrsGetString is IMFAttributes::GetString (declaration order from
// mfobjects.h: GetItem, GetItemType, CompareItem, Compare, GetUINT32,
// GetUINT64, GetDouble, GetGUID, GetStringLength, GetString).
const slotAttrsGetString = 12

// ActivationFriendlyName reads MFT_FRIENDLY_NAME_Attribute off a raw
// IMFActivate object (which derives IMFAttributes). ok=false when the
// attribute is absent or the read fails; names are bounded by a fixed
// 512-entry UTF-16 buffer (the hw-mft-lab pattern).
func ActivationFriendlyName(act unsafe.Pointer) (name string, ok bool) {
	var buf [512]uint16
	var cch uint32
	r := callSlot(act, slotAttrsGetString,
		uintptr(unsafe.Pointer(&MFTFriendlyName)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&cch)))
	if r != 0 {
		return "", false
	}
	return windows.UTF16ToString(buf[:]), true
}
