//go:build windows && (386 || amd64)

package mf

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// IMFMediaEventGenerator vtable slots (IUnknown 0-2, declaration order
// from mfobjects.h: GetEvent, BeginGetEvent, EndGetEvent, QueueEvent).
const (
	eventGenSlotGetEvent   = 3
	eventGenSlotQueueEvent = 6
)

// IMFMediaEvent vtable slots (IUnknown 0-2, IMFAttributes 3-32, declaration
// order from mfobjects.h: GetType, GetExtendedType, GetStatus, GetValue).
const (
	eventSlotGetType   = 33 // mfobjects.h IMFMediaEvent::GetType
	eventSlotGetStatus = 35 // mfobjects.h IMFMediaEvent::GetStatus
)

// EventGenerator wraps an IMFMediaEventGenerator.
type EventGenerator struct{ p unsafe.Pointer }

// Release releases the object.
func (e *EventGenerator) Release() { Release(e.p) }

// GetEvent blocks until the next event (flags 0 = blocking) and returns
// its type and status.
func (e *EventGenerator) GetEvent(flags uint32) (uint32, uintptr, error) {
	var ev unsafe.Pointer
	r := callSlot(e.p, eventGenSlotGetEvent, uintptr(flags), uintptr(unsafe.Pointer(&ev)))
	if r != 0 {
		return 0, 0, HResult(r)
	}
	defer Release(ev)
	var typ uint32
	var status uintptr
	callSlot(ev, eventSlotGetType, uintptr(unsafe.Pointer(&typ)))
	callSlot(ev, eventSlotGetStatus, uintptr(unsafe.Pointer(&status)))
	return typ, status, nil
}

// QueueEvent posts a synthetic event into the generator's queue (used to
// wake a pump parked in the blocking GetEvent). pvValue stays nil.
func (e *EventGenerator) QueueEvent(typ uint32, extType *windows.GUID, status uintptr) uintptr {
	return callSlot(e.p, eventGenSlotQueueEvent, uintptr(typ), uintptr(unsafe.Pointer(extType)), status, 0)
}
