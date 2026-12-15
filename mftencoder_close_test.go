//go:build windows && (386 || amd64)

package goencode

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// newTestEncoder builds one software-MFT encoder with the common machine
// guards (no encoder / output production blocked are machine limitations).
func newTestEncoder(t *testing.T) *softwareMFT {
	t.Helper()
	enc, err := NewEncoder(Options{Width: 320, Height: 240})
	if err != nil {
		if strings.Contains(err.Error(), "0x80004005") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder: %v", err)
	}
	e, ok := enc.(*softwareMFT)
	if !ok {
		t.Fatalf("backend %q is not the software MFT", enc.Backend())
	}
	return e
}

// The Close contract holds on every version and mode: double Close is a
// no-op, Encode after Close reports the closed encoder, and a failed
// Encode must not poison Close.
func TestSoftwareMFTCloseContract(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	e := newTestEncoder(t)
	if err := e.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}
	if _, err := e.Encode(Frame{Width: 320, Height: 240, Stride: 320}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Encode after Close: err=%v, want a 'closed' error", err)
	}

	// A short-frame Encode error (buffer below the NV12 contract) leaves
	// the encoder closeable.
	e2 := newTestEncoder(t)
	short := Frame{Width: 320, Height: 240, Stride: 320, Data: make([]byte, 16)}
	if _, err := e2.Encode(short); err == nil {
		t.Fatal("short-frame Encode unexpectedly succeeded")
	}
	if err := e2.Close(); err != nil {
		t.Fatalf("Close after Encode error: %v", err)
	}
}

// Construct+Close cycles must not accumulate goroutines: on async machines
// the event pump is joined at Close, and a pump left parked in GetEvent
// would grow NumGoroutine by one per encoder. Growth < 3 still catches
// every pump leaking while tolerating runtime noise. Deterministic: no
// -race, no live encode.
func TestSoftwareMFTCloseNoGoroutineLeak(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	// Warm-up cycle: absorbs lazily started runtime goroutines.
	e := newTestEncoder(t)
	e.Close()

	settle := func() int {
		for i := 0; i < 50; i++ {
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
		return runtime.NumGoroutine()
	}
	before := settle()
	for i := 0; i < 3; i++ {
		enc := newTestEncoder(t)
		enc.Close()
	}
	if after := settle(); after-before >= 3 {
		t.Fatalf("goroutine growth after 3 construct+Close cycles: %d -> %d", before, after)
	}
}
