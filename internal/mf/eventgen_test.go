//go:build windows && (386 || amd64)

package mf

import "testing"

// TestEventSlotConstantsPinned pins the IMFMediaEvent vtable slots to the
// SDK layout: the interface derives IMFAttributes (30 methods, slots 3-32),
// so its own methods start at slot 33. The old 3/5 values called
// IMFAttributes::GetItem/CompareItem — a 4-byte value passed as the 12-byte
// GUID key, the discarded hr left the event type 0 and the async pump
// never dispatched (v0.3.2 and earlier).
func TestEventSlotConstantsPinned(t *testing.T) {
	if eventSlotGetType != 33 {
		t.Fatalf("eventSlotGetType = %d, want 33 (mfobjects.h IMFMediaEvent::GetType)", eventSlotGetType)
	}
	if eventSlotGetStatus != 35 {
		t.Fatalf("eventSlotGetStatus = %d, want 35 (mfobjects.h IMFMediaEvent::GetStatus)", eventSlotGetStatus)
	}
	// IMFMediaEventGenerator derives IUnknown directly (GetEvent=3,
	// BeginGetEvent=4, EndGetEvent=5, QueueEvent=6) — always correct,
	// pinned here as regression guards.
	if eventGenSlotGetEvent != 3 {
		t.Fatalf("eventGenSlotGetEvent = %d, want 3", eventGenSlotGetEvent)
	}
	if eventGenSlotQueueEvent != 6 {
		t.Fatalf("eventGenSlotQueueEvent = %d, want 6", eventGenSlotQueueEvent)
	}
}
