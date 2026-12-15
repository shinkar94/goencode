//go:build windows && (386 || amd64)

package mf

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// IMFMediaType vtable slots (IUnknown 0-2 + IMFAttributes, declaration
// order from mfobjects.h: GetItem, GetItemType, CompareItem, Compare
// precede GetUINT32; GetStringLength..DeleteAllItems separate it from
// GetGUID/SetUINT32).
const (
	slotMediaTypeGetUINT32 = 7
	slotMediaTypeGetGUID   = 10
	slotMediaTypeSetUINT32 = 21
	slotMediaTypeSetUINT64 = 22
	slotMediaTypeSetGUID   = 24
)

// MediaType wraps an IMFMediaType object.
type MediaType struct{ p unsafe.Pointer }

// Release releases the object.
func (m *MediaType) Release() { Release(m.p) }

// GetUINT32 reads a uint32 attribute.
func (m *MediaType) GetUINT32(key *windows.GUID) (uint32, error) {
	var value uint32
	r := callSlot(m.p, slotMediaTypeGetUINT32, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&value)))
	if r != 0 {
		return 0, HResult(r)
	}
	return value, nil
}

// GetGUID reads a GUID attribute.
func (m *MediaType) GetGUID(key *windows.GUID) (windows.GUID, error) {
	var value windows.GUID
	r := callSlot(m.p, slotMediaTypeGetGUID, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&value)))
	if r != 0 {
		return windows.GUID{}, HResult(r)
	}
	return value, nil
}

// SetGUID sets a GUID attribute.
func (m *MediaType) SetGUID(key *windows.GUID, value *windows.GUID) uintptr {
	return callSlot(m.p, slotMediaTypeSetGUID, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(value)))
}

// SetUINT32 sets a uint32 attribute.
func (m *MediaType) SetUINT32(key *windows.GUID, value uint32) uintptr {
	return callSlot(m.p, slotMediaTypeSetUINT32, uintptr(unsafe.Pointer(key)), uintptr(value))
}

// SetUINT64 sets a uint64 attribute (per-arch calling convention).
func (m *MediaType) SetUINT64(key *windows.GUID, value uint64) uintptr {
	return setUINT64Slot(m.p, slotMediaTypeSetUINT64, key, value)
}

// SetVideoDefaults fills the common video attributes: major type, frame
// size/rate and progressive interlace. subtype may be nil.
func (m *MediaType) SetVideoDefaults(subtype *windows.GUID, w, h, fps int) {
	m.SetGUID(&MTMajorType, &MediaTypeVideo)
	if subtype != nil {
		m.SetGUID(&MTSubtype, subtype)
	}
	m.SetUINT64(&MTFrameSize, uint64(w)<<32|uint64(h))
	m.SetUINT64(&MTFrameRate, uint64(fps)<<32|1)
	m.SetUINT32(&MTInterlaceMode, InterlaceProgressive)
}
