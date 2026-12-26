//go:build windows && (386 || amd64)

package mf

import (
	"fmt"
	"unsafe"
)

// IMFSample vtable slots. IMFAttributes occupies slots 3-34, IMFSample
// methods continue from 35 (real ABI; the mingw header order is wrong).
const (
	sampleSlotSetSampleDuration = 38
	sampleSlotSetSampleTime     = 36
	sampleSlotGetBufferByIndex  = 40
	sampleSlotConvertContiguous = 41
	sampleSlotAddBuffer         = 42
)

// IMFMediaBuffer vtable slots (IUnknown 0-2 + IMFMediaBuffer; this header
// matches the real ABI).
const (
	bufferSlotLock             = 3
	bufferSlotUnlock           = 4
	bufferSlotGetCurrentLength = 5
	bufferSlotSetCurrentLength = 6
)

// IMF2DBuffer vtable slots (IUnknown 0-2 + declaration order from
// mfobjects.h: Lock2D, Unlock2D, GetContiguousLength).
const (
	buf2dSlotLock2D              = 3
	buf2dSlotUnlock2D            = 4
	buf2dSlotGetContiguousLength = 5
)

// HResult is a Media Foundation/COM HRESULT.
type HResult uintptr

func (h HResult) Error() string   { return fmt.Sprintf("mf: hr=0x%08x", uintptr(h)) }
func (h HResult) HResult() uint64 { return uint64(h) }

// Sample wraps an IMFSample object.
type Sample struct {
	p unsafe.Pointer
}

// Release releases the object.
func (s *Sample) Release() { Release(s.p) }

// NewSample creates an empty sample.
func NewSample() (*Sample, error) {
	p, r := CreateSample()
	if r != 0 {
		return nil, HResult(r)
	}
	return &Sample{p: p}, nil
}

// SetSampleTime sets the PTS in 100 ns units.
func (s *Sample) SetSampleTime(hns int64) {
	callSlot(s.p, sampleSlotSetSampleTime, uintptr(hns))
}

// SetSampleDuration sets the duration in 100 ns units.
func (s *Sample) SetSampleDuration(hns int64) {
	callSlot(s.p, sampleSlotSetSampleDuration, uintptr(hns))
}

// AddBuffer attaches an IMFMediaBuffer.
func (s *Sample) AddBuffer(b unsafe.Pointer) {
	callSlot(s.p, sampleSlotAddBuffer, uintptr(b))
}

// lockSlotFn is the raw IMFMediaBuffer::Lock slot call — the driver
// boundary. A package var so the nil-lock regression test
// (sample_nillock_test.go) can simulate the driver behavior without COM;
// production always calls callSlot.
var lockSlotFn = func(b unsafe.Pointer, dst *unsafe.Pointer, maxLen *uint32) uintptr {
	return callSlot(b, bufferSlotLock, uintptr(unsafe.Pointer(dst)), uintptr(unsafe.Pointer(maxLen)))
}

// lockBuffer locks a buffer: returns the data pointer and max length.
//
// 386 quirk (п. 17 journal, real-hardware + WOW64 verified): the 32-bit
// IMFMediaBuffer::Lock reads an optional fourth stack slot and writes
// [this+0x4c] through it when non-null — with the callSlotPad the hidden
// slot is null and the write is skipped.
func lockBuffer(b unsafe.Pointer) (unsafe.Pointer, uint32, error) {
	var dst unsafe.Pointer
	var maxLen uint32
	r := lockSlotFn(b, &dst, &maxLen)
	if r != 0 {
		return nil, 0, HResult(r)
	}
	if dst == nil {
		// v0.6.1 live QSV failure: the Lock slot can succeed (hr=0) with a
		// NULL pData on MFT-provided OUTPUT buffers — passing (nil, 0, nil)
		// through made the unguarded unsafe.Slice copies panic the encode
		// loop. A null data pointer on a successful Lock is never usable.
		return nil, 0, fmt.Errorf("mf: IMFMediaBuffer::Lock returned a null data pointer (hr=0, maxLen=%d)", maxLen)
	}
	return dst, maxLen, nil
}

// unlockBuffer releases a Lock.
func unlockBuffer(b unsafe.Pointer, dst unsafe.Pointer) {
	callSlot(b, bufferSlotUnlock, uintptr(unsafe.Pointer(&dst)))
}

// setCurrentLength updates the buffer's filled-byte count.
func setCurrentLength(b unsafe.Pointer, cb uint32) {
	callSlot(b, bufferSlotSetCurrentLength, uintptr(cb))
}

// sampleBuffer reads buffer i of a sample (GetBufferByIndex slot call).
func sampleBuffer(s *Sample, i uintptr) (unsafe.Pointer, error) {
	var bufPtr unsafe.Pointer
	r := callSlot(s.p, sampleSlotGetBufferByIndex, i, uintptr(unsafe.Pointer(&bufPtr)))
	if r != 0 {
		return nil, HResult(r)
	}
	return bufPtr, nil
}

// Test seams (package vars; production always sees the real
// implementations). The nil-lock regression test (sample_nillock_test.go)
// overrides them to simulate driver behavior without COM: lockSlotFn (the
// driver boundary above), the builder/reader bookkeeping
// (lockBufferFn / unlockBufferFn / setCurrentLengthFn), and the
// allocation / GetBufferByIndex / deferred Release the builder/reader
// paths touch before and after the lock.
var (
	lockBufferFn         = lockBuffer
	unlockBufferFn       = unlockBuffer
	setCurrentLengthFn   = setCurrentLength
	createMemoryBufferFn = CreateMemoryBuffer
	sampleBufferFn       = sampleBuffer
	releaseFn            = Release
)

// LockBufferProbe and UnlockBufferProbe expose the raw buffer Lock/Unlock
// to the staged 386 diagnostics (probe386_diag_test.go); not used by the
// encoder itself.
func LockBufferProbe(b unsafe.Pointer) (unsafe.Pointer, uint32, error) {
	return lockBuffer(b)
}

// LockBufferProbe4 is the 4-slot variant: the 32-bit (windows/386) Lock
// implementation reads a fourth stack slot (ret 0x10) and faults on the
// standard 3-slot call; the extra slot is passed as zero.
func LockBufferProbe4(b unsafe.Pointer) (unsafe.Pointer, uint32, error) {
	var dst unsafe.Pointer
	var maxLen uint32
	r := callSlot(b, bufferSlotLock,
		uintptr(unsafe.Pointer(&dst)),
		uintptr(unsafe.Pointer(&maxLen)),
		0,
	)
	if r != 0 {
		return nil, 0, HResult(r)
	}
	return dst, maxLen, nil
}

func UnlockBufferProbe(b unsafe.Pointer, dst unsafe.Pointer) {
	unlockBuffer(b, dst)
}

// NewNV12Sample builds a sample holding a copy of the NV12 data.
func NewNV12Sample(data []byte, pts100ns, duration100ns int64) (*Sample, error) {
	buf, r := createMemoryBufferFn(uint32(len(data)))
	if r != 0 {
		return nil, HResult(r)
	}
	defer releaseFn(buf)

	dst, _, err := lockBufferFn(buf)
	if err != nil {
		return nil, err
	}
	copy(unsafe.Slice((*byte)(dst), len(data)), data)
	setCurrentLengthFn(buf, uint32(len(data)))
	unlockBufferFn(buf, dst)

	s, err := NewSample()
	if err != nil {
		return nil, err
	}
	s.AddBuffer(buf)
	s.SetSampleTime(pts100ns)
	s.SetSampleDuration(duration100ns)
	return s, nil
}

// SampleBytes returns a copy of the encoded bytes of an IMFSample.
//
// windows/386 quirk (п. 17 journal): the 32-bit ConvertToContiguousBuffer
// reads hidden stack slots beyond its signature and writes through them
// when non-null — the callSlot zero padding makes those reads harmless.
func SampleBytes(s *Sample) ([]byte, error) {
	if r := callSlot(s.p, sampleSlotConvertContiguous); r != 0 {
		return nil, HResult(r)
	}
	return sampleBytesBuffer0(s)
}

// SampleBytes2D reads the first buffer of a sample, IMF2DBuffer::Lock2D
// first (the canonical read for 2D / DXGI-backed buffers where a plain
// IMFMediaBuffer::Lock yields nothing — hw-mft-lab discipline), falling
// back to the contiguous Lock path for ordinary memory buffers.
func SampleBytes2D(s *Sample) ([]byte, error) {
	bufPtr, err := sampleBufferFn(s, 0)
	if err != nil {
		return nil, err
	}
	defer releaseFn(bufPtr)

	data, err2d := bufferBytes2D(bufPtr)
	if err2d == nil {
		return data, nil
	}
	// Contiguous fallback: ConvertToContiguousBuffer + Lock. Failures wrap
	// the 2D classification (QI-2D result, Lock2D hr/scanline/pitch) plus
	// the contiguous error (the lockBuffer guard carries maxLen) so a
	// recurrence leaves the full driver-behavior record, not a bare hr.
	if r := callSlot(s.p, sampleSlotConvertContiguous); r != 0 {
		return nil, fmt.Errorf("mf: sample read: 2D path failed (%v); ConvertToContiguousBuffer: %w", err2d, HResult(r))
	}
	data, err = sampleBytesBuffer0(s)
	if err != nil {
		return nil, fmt.Errorf("mf: sample read: 2D path failed (%v); contiguous fallback: %w", err2d, err)
	}
	return data, nil
}

// bufferBytes2D copies a single IMFMediaBuffer via IMF2DBuffer::Lock2D;
// err != nil when the buffer is not 2D or the 2D lock fails. The error
// carries the 2D classification (QI result, Lock2D hr/scanline/pitch) so
// the SampleBytes2D wrappers and the encoder log leave a driver-behavior
// record.
func bufferBytes2D(bufPtr unsafe.Pointer) ([]byte, error) {
	b2d, hr := QueryInterface(bufPtr, &IIDIMF2DBuffer)
	if hr != 0 || b2d == nil {
		return nil, fmt.Errorf("mf: buffer is not 2D-backed (QueryInterface(IMF2DBuffer): %w)", HResult(hr))
	}
	defer Release(b2d)
	var scanline unsafe.Pointer
	var pitch int32
	if r := callSlot(b2d, buf2dSlotLock2D, uintptr(unsafe.Pointer(&scanline)), uintptr(unsafe.Pointer(&pitch))); r != 0 {
		return nil, fmt.Errorf("mf: Lock2D failed: %w", HResult(r))
	}
	unlock2D := func() {
		callSlot(b2d, buf2dSlotUnlock2D, uintptr(unsafe.Pointer(&scanline)), uintptr(unsafe.Pointer(&pitch)))
	}
	if scanline == nil || pitch == 0 {
		unlock2D()
		return nil, fmt.Errorf("mf: Lock2D returned null scanline/pitch (scanline=0x%x pitch=%d)", scanline, pitch)
	}
	// Size: the 2D contiguous length, capped by the buffer's current
	// length (the actual filled byte count) when the buffer reports one.
	var contiguous uint32
	callSlot(b2d, buf2dSlotGetContiguousLength, uintptr(unsafe.Pointer(&contiguous)))
	var cb uint32
	callSlot(bufPtr, bufferSlotGetCurrentLength, uintptr(unsafe.Pointer(&cb)))
	if cb == 0 || (contiguous != 0 && contiguous < cb) {
		cb = contiguous
	}
	absPitch := int(pitch)
	if absPitch < 0 {
		absPitch = -absPitch
	}
	out := append([]byte(nil), unsafe.Slice((*byte)(scanline), uintptr(absPitch))[:cb]...)
	unlock2D()
	return out, nil
}

// sampleBytesBuffer0 copies the first buffer of the sample.
func sampleBytesBuffer0(s *Sample) ([]byte, error) {
	bufPtr, err := sampleBufferFn(s, 0)
	if err != nil {
		return nil, err
	}
	defer releaseFn(bufPtr)

	dst, _, err := lockBufferFn(bufPtr)
	if err != nil {
		return nil, err
	}
	var cb uint32
	callSlot(bufPtr, bufferSlotGetCurrentLength, uintptr(unsafe.Pointer(&cb)))
	out := append([]byte(nil), unsafe.Slice((*byte)(dst), cb)...)
	unlockBufferFn(bufPtr, dst)
	return out, nil
}
