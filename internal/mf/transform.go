//go:build windows && (386 || amd64)

package mf

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IMFTransform vtable slots (IUnknown 0-2, methods in declaration order
// from mftransform.h).
const (
	transformSlotGetAttributes        = 8
	transformSlotGetOutputStreamInfo  = 7
	transformSlotSetInputType         = 15
	transformSlotSetOutputType        = 16
	transformSlotGetInputCurrentType  = 17
	transformSlotGetOutputCurrentType = 18
	transformSlotProcessMessage       = 23
	transformSlotProcessInput         = 24
	transformSlotProcessOutput        = 25
)

// MFT_OUTPUT_STREAM_INFO.
type OutputStreamInfo struct {
	Flags     uint32
	Size      uint32
	Alignment uint32
}

// MFT_OUTPUT_DATA_BUFFER.
type OutputDataBuffer struct {
	StreamID uint32
	Sample   unsafe.Pointer
	Status   uint32
	Event    unsafe.Pointer
}

// Transform wraps an IMFTransform object.
type Transform struct{ p unsafe.Pointer }

// Release releases the object.
func (t *Transform) Release() { Release(t.p) }

// SetInputType sets the input media type on stream 0.
func (t *Transform) SetInputType(mt *MediaType) uintptr {
	return callSlot(t.p, transformSlotSetInputType, 0, uintptr(mt.p), 0)
}

// SetOutputType sets the output media type on stream 0.
func (t *Transform) SetOutputType(mt *MediaType) uintptr {
	return callSlot(t.p, transformSlotSetOutputType, 0, uintptr(mt.p), 0)
}

// GetInputCurrentType returns the media type currently set on the given
// input stream (the committed type, not the enumeration).
func (t *Transform) GetInputCurrentType(stream uint32) (*MediaType, error) {
	var p unsafe.Pointer
	r := callSlot(t.p, transformSlotGetInputCurrentType, uintptr(stream), uintptr(unsafe.Pointer(&p)))
	if r != 0 {
		return nil, HResult(r)
	}
	return &MediaType{p: p}, nil
}

// GetOutputCurrentType returns the media type currently set on the given
// output stream (the committed type, not the enumeration).
func (t *Transform) GetOutputCurrentType(stream uint32) (*MediaType, error) {
	var p unsafe.Pointer
	r := callSlot(t.p, transformSlotGetOutputCurrentType, uintptr(stream), uintptr(unsafe.Pointer(&p)))
	if r != 0 {
		return nil, HResult(r)
	}
	return &MediaType{p: p}, nil
}

// GetOutputStreamInfo returns the output stream info for stream 0.
func (t *Transform) GetOutputStreamInfo() (OutputStreamInfo, error) {
	var info OutputStreamInfo
	r := callSlot(t.p, transformSlotGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		return OutputStreamInfo{}, HResult(r)
	}
	return info, nil
}

// GetAttributes returns the MFT's attribute store (IMFAttributes).
func (t *Transform) GetAttributes() (*MediaType, error) {
	var p unsafe.Pointer
	r := callSlot(t.p, transformSlotGetAttributes, uintptr(unsafe.Pointer(&p)))
	if r != 0 {
		return nil, HResult(r)
	}
	return &MediaType{p: p}, nil
}

// UnlockAsync sets MF_TRANSFORM_ASYNC_UNLOCK=1 (dual-mode MFTs are locked:
// without the unlock, QueryInterface(IMFMediaEventGenerator) fails).
func (t *Transform) UnlockAsync() {
	if attrs, err := t.GetAttributes(); err == nil {
		defer attrs.Release()
		attrs.SetUINT32(&TransformAsyncUnlock, 1)
	}
}

// ProcessMessage sends a control message to the MFT.
func (t *Transform) ProcessMessage(message, param uint64) {
	callSlot(t.p, transformSlotProcessMessage, uintptr(message), uintptr(param))
}

// ProcessInput submits one input sample on stream 0.
func (t *Transform) ProcessInput(s *Sample) error {
	r := callSlot(t.p, transformSlotProcessInput, 0, uintptr(s.p), 0)
	if r != 0 {
		return HResult(r)
	}
	return nil
}

// ProcessOutput drains one output sample on stream 0 into the provided
// sample (caller-allocated buffer inside; required for non-PROVIDES MFTs).
func (t *Transform) ProcessOutput(out *Sample) (status uint32, err error) {
	var buf OutputDataBuffer
	var global uint32
	buf.StreamID = 0
	buf.Sample = out.p
	r := callSlot(t.p, transformSlotProcessOutput, 0, 1, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&global)))
	status = buf.Status
	if r != 0 {
		return status, HResult(r)
	}
	return status, nil
}

// QueryEventGenerator returns the IMFMediaEventGenerator view of the MFT.
func (t *Transform) QueryEventGenerator() (*EventGenerator, error) {
	var eg unsafe.Pointer
	r := callSlot(t.p, 0, uintptr(unsafe.Pointer(&IIDIMFMediaEventGenerator)), uintptr(unsafe.Pointer(&eg)))
	if r != 0 {
		return nil, fmt.Errorf("QueryInterface(IMFMediaEventGenerator): hr=0x%08x", r)
	}
	return &EventGenerator{p: eg}, nil
}

// CreateTransformFromCLSID activates a registered MFT by its CLSID
// (CoCreateInstance + QueryInterface(IID_IMFTransform)).
func CreateTransformFromCLSID(clsid *windows.GUID) (*Transform, error) {
	obj, hr := CoCreateInstance(clsid, &IIDIMFTransform)
	if hr != 0 || obj == nil {
		return nil, fmt.Errorf("CoCreateInstance: hr=0x%08x", hr)
	}
	return &Transform{p: obj}, nil
}

// CreateTransformFromActivation activates an IMFActivate (MFTEnumEx
// result) into an IMFTransform. The activation object is released.
func CreateTransformFromActivation(activate unsafe.Pointer) (*Transform, error) {
	obj, r := ActivateObject(activate, &IIDIMFTransform)
	Release(activate)
	if r != 0 || obj == nil {
		return nil, fmt.Errorf("ActivateObject: hr=0x%08x", r)
	}
	return &Transform{p: obj}, nil
}

// NewMediaType creates an empty IMFMediaType.
func NewMediaType() (*MediaType, error) {
	p, r := CreateMediaType()
	if r != 0 {
		return nil, HResult(r)
	}
	return &MediaType{p: p}, nil
}
