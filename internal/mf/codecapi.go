//go:build windows && (386 || amd64)

package mf

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// ICodecAPI binding. IID 901db4c7-31ce-41a2-85dc-8fa0bf41b8da
// (um/icodecapi.h:95-98; same IID in legacy um/strmif.h:4550). Vtable
// slots follow IUnknown 0-2 and declaration order, um/icodecapi.h:99-171:
// 3 IsSupported, 8 GetValue, 9 SetValue. CODECAPI_AVLowLatencyMode
// {9C27891A-ED7A-40E1-88E8-B22727A024EE} lives in um/codecapi.h:344 —
// this SDK has no mfcodecapi.h. VARIANT: VT_BOOL=11, VARIANT_BOOL is a
// short, VARIANT_TRUE=0xFFFF (um/oaidl.h:476-494, wtypes.h:745/761).
var (
	IIDICodecAPI = guid(0x901DB4C7, 0x31CE, 0x41A2, [8]byte{0x85, 0xDC, 0x8F, 0xA0, 0xBF, 0x41, 0xB8, 0xDA})

	CODECAPIAVLowLatencyMode = guid(0x9C27891A, 0xED7A, 0x40E1, [8]byte{0x88, 0xE8, 0xB2, 0x27, 0x27, 0xA0, 0x24, 0xEE})
)

// ICodecAPI vtable slots (see the header note for provenance).
const (
	codecAPISlotIsSupported = 3
	codecAPISlotGetValue    = 8
	codecAPISlotSetValue    = 9

	VTBool      = 11 // VT_BOOL
	VariantTrue = 0xFFFF
)

// variantBool is a VARIANT for VT_BOOL values: 24 bytes on both arches
// (vt + three reserved WORDs = 8, then the DECIMAL-sized union whose
// first two bytes are boolVal at offset 8) — oversized is safe for
// GetValue on 386, where callSlot's zero padding covers hidden slots.
type variantBool struct {
	vt        uint16
	_reserved [3]uint16
	boolVal   uint16
	_union    [14]byte
}

// CodecAPI wraps the ICodecAPI view of a COM object.
type CodecAPI struct{ p unsafe.Pointer }

// QueryCodecAPI returns the ICodecAPI view of an object, or (nil, hr) if
// the object does not implement the interface.
func QueryCodecAPI(obj unsafe.Pointer) (*CodecAPI, uintptr) {
	p, hr := QueryInterface(obj, &IIDICodecAPI)
	if hr != 0 {
		return nil, hr
	}
	return &CodecAPI{p: p}, 0
}

// Release releases the ICodecAPI pointer.
func (c *CodecAPI) Release() { Release(c.p) }

// IsSupported reports whether the codec API is supported: S_OK = yes,
// S_FALSE / E_NOTIMPL = no.
func (c *CodecAPI) IsSupported(api *windows.GUID) uintptr {
	return callSlot(c.p, codecAPISlotIsSupported, uintptr(unsafe.Pointer(api)))
}

// GetValue reads the current value of a codec API into a VARIANT.
func (c *CodecAPI) GetValue(api *windows.GUID) (variantBool, uintptr) {
	var v variantBool
	r := callSlot(c.p, codecAPISlotGetValue, uintptr(unsafe.Pointer(api)), uintptr(unsafe.Pointer(&v)))
	return v, r
}

// SetValue writes a VARIANT value for a codec API.
func (c *CodecAPI) SetValue(api *windows.GUID, v *variantBool) uintptr {
	return callSlot(c.p, codecAPISlotSetValue, uintptr(unsafe.Pointer(api)), uintptr(unsafe.Pointer(v)))
}

// SetLowLatencyMode sets CODECAPI_AVLowLatencyMode = VT_BOOL on/off.
func (c *CodecAPI) SetLowLatencyMode(on bool) uintptr {
	v := variantBool{vt: VTBool}
	if on {
		v.boolVal = VariantTrue
	}
	return c.SetValue(&CODECAPIAVLowLatencyMode, &v)
}

// GetLowLatencyMode reads back CODECAPI_AVLowLatencyMode: returns
// (vt, boolVal, hr); vt == VTBool means the read returned a VT_BOOL.
func (c *CodecAPI) GetLowLatencyMode() (uint16, uint16, uintptr) {
	v, hr := c.GetValue(&CODECAPIAVLowLatencyMode)
	return v.vt, v.boolVal, hr
}

// CodecAPI returns the ICodecAPI view of the MFT object, or (nil, hr) if
// the QI fails.
func (t *Transform) CodecAPI() (*CodecAPI, uintptr) {
	return QueryCodecAPI(t.p)
}
