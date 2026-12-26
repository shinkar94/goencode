//go:build windows && (386 || amd64)

package mf

// The v0.6.1 regression tests: a live QSV session hit IMFMediaBuffer::Lock
// succeeding (hr=0) with a NULL pData on the MFT-provided OUTPUT buffer;
// lockBuffer passed (nil, 0, nil) through and the unguarded unsafe.Slice
// copies panicked the encode loop at ~frame 108. The driver behavior is
// simulated at the lockSlotFn seam (the raw Lock slot call — the driver
// boundary) so the REAL lockBuffer, its null-data-pointer guard included,
// stays in the path: the tests pin the production guard, not a copy of
// it, and disabling the guard makes them fail again. No COM is touched —
// the allocation / GetBufferByIndex / Release steps the builder/reader
// paths perform around the lock are seamed to fake pointers that are
// never dereferenced on the error path.

import (
	"strings"
	"testing"
	"unsafe"
)

// installNullLockSeam overrides the lock seam to simulate the live QSV
// failure (the Lock slot call succeeds — hr=0 — and hands back a NULL
// data pointer) and seams the surrounding buffer plumbing to fakes,
// counting the bookkeeping calls. Everything is restored via t.Cleanup.
func installNullLockSeam(t *testing.T) (setLenCalls, unlockCalls, releaseCalls *int) {
	t.Helper()
	oldSlot := lockSlotFn
	lockSlotFn = func(b unsafe.Pointer, dst *unsafe.Pointer, maxLen *uint32) uintptr {
		*dst = nil
		*maxLen = 0
		return 0
	}
	oldBuf := createMemoryBufferFn
	createMemoryBufferFn = func(cb uint32) (unsafe.Pointer, uintptr) {
		return unsafe.Pointer(&cb), 0 // fake buffer: never dereferenced on the error path
	}
	oldGetBuf := sampleBufferFn
	sampleBufferFn = func(s *Sample, i uintptr) (unsafe.Pointer, error) {
		return unsafe.Pointer(&i), nil // fake buffer: never dereferenced on the error path
	}
	oldRelease, oldSetLen, oldUnlock := releaseFn, setCurrentLengthFn, unlockBufferFn
	var setLen, unlock, release int
	setCurrentLengthFn = func(b unsafe.Pointer, cb uint32) { setLen++ }
	unlockBufferFn = func(b unsafe.Pointer, dst unsafe.Pointer) { unlock++ }
	releaseFn = func(p unsafe.Pointer) { release++ }
	t.Cleanup(func() {
		lockSlotFn, createMemoryBufferFn, sampleBufferFn = oldSlot, oldBuf, oldGetBuf
		releaseFn, setCurrentLengthFn, unlockBufferFn = oldRelease, oldSetLen, oldUnlock
	})
	return &setLen, &unlock, &release
}

// TestNewNV12SampleNullLockReturnsError pins the input-side panic site
// (the NewNV12Sample copy): a null Lock data pointer must come back as a
// descriptive error — never a panic — and the SetCurrentLength/Unlock
// bookkeeping must never run on the null pointer. The data slice is
// non-empty on purpose: with the guard removed lockBuffer hands back
// (nil, 0, nil) and the unsafe.Slice(nil, len) copy panics again.
func TestNewNV12SampleNullLockReturnsError(t *testing.T) {
	setLen, unlock, release := installNullLockSeam(t)

	const w, h = 64, 32
	data := make([]byte, w*h*3/2)
	s, err := NewNV12Sample(data, 1, 3333)
	if err == nil {
		t.Fatal("NewNV12Sample with a null Lock data pointer returned no error")
	}
	if s != nil {
		t.Fatal("NewNV12Sample returned a sample on a null Lock data pointer")
	}
	if !strings.Contains(err.Error(), "null data pointer") {
		t.Fatalf("err = %v, want the null-data-pointer guard error", err)
	}
	if *setLen != 0 || *unlock != 0 {
		t.Fatalf("bookkeeping ran on a null Lock data pointer: SetCurrentLength=%d Unlock=%d", *setLen, *unlock)
	}
	if *release != 1 {
		t.Fatalf("buffer releases = %d, want 1 (the deferred Release must still run)", *release)
	}
}

// TestSampleBytesBuffer0NullLockReturnsError pins the output-side panic
// site (sampleBytesBuffer0, the contiguous read fallback under
// SampleBytes2D — the ranked live failure site): the same contract, plus
// the deferred buffer Release. Direct call instead of the exported
// wrappers: SampleBytes/SampleBytes2D begin with real slot calls
// (ConvertToContiguousBuffer / 2D QueryInterface) that would dereference
// a fake sample object — the read error itself is classified and pinned
// live by the hardware backend's log line.
func TestSampleBytesBuffer0NullLockReturnsError(t *testing.T) {
	_, unlock, release := installNullLockSeam(t)

	s := &Sample{p: nil} // never dereferenced: GetBufferByIndex is seamed
	out, err := sampleBytesBuffer0(s)
	if err == nil {
		t.Fatal("sampleBytesBuffer0 with a null Lock data pointer returned no error")
	}
	if out != nil {
		t.Fatal("sampleBytesBuffer0 returned bytes on a null Lock data pointer")
	}
	if !strings.Contains(err.Error(), "null data pointer") {
		t.Fatalf("err = %v, want the null-data-pointer guard error", err)
	}
	if *unlock != 0 {
		t.Fatalf("Unlock ran on a null Lock data pointer (%d times)", *unlock)
	}
	if *release != 1 {
		t.Fatalf("buffer releases = %d, want 1 (the deferred Release must still run)", *release)
	}
}
