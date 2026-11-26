//go:build windows && (386 || amd64)

package mf

import "unsafe"

// IMFMediaEventGenerator vtable slots.
const (
	eventGenSlotGetEvent = 3
)

// IMFMediaEvent vtable slots.
const (
	eventSlotGetType   = 3
	eventSlotGetStatus = 5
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
