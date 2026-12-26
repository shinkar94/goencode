//go:build windows && amd64

package goencode

// Deterministic flow tests for the hardware backend's state machine, run
// through the hwMFT test seams (no COM — the hwBuild injection
// precedent): the pump side is simulated by incrementing the signal
// counters and raising ticks exactly like hwMFT.pump does.

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shinkar94/goencode/internal/mf"
)

// newFlowEncoder builds a never-attached hwMFT with the COM seams
// replaced: input samples are dummies, submit always succeeds, the pump
// side is driven by the tests through hwSignal, and the flow TTLs are
// shortened so the timeout paths stay fast. The pump is simulated, never
// started: pumpDone is pre-closed (Close must see the pump as joined —
// an open pumpDone is the intentional-leak shape, tested bespoke) and a
// DrainComplete token pre-fills the drained channel so the Close drain
// gate answers instantly.
func newFlowEncoder(t *testing.T) *hwMFT {
	t.Helper()
	oldIn, oldOut := hwNeedInputTTL, hwHaveOutputTTL
	hwNeedInputTTL, hwHaveOutputTTL = 150*time.Millisecond, 150*time.Millisecond
	oldDrain, oldJoin := drainTTL, pumpJoinTTL
	drainTTL, pumpJoinTTL = 150*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() {
		hwNeedInputTTL, hwHaveOutputTTL = oldIn, oldOut
		drainTTL, pumpJoinTTL = oldDrain, oldJoin
	})

	e := &hwMFT{
		backend:        "hardware",
		fps:            30,
		needInputTick:  make(chan struct{}, 1),
		haveOutputTick: make(chan struct{}, 1),
		drained:        make(chan struct{}, 1),
		errCh:          make(chan error, 1),
		pumpDone:       make(chan struct{}),
	}
	close(e.pumpDone) // the simulated pump has exited
	e.drained <- struct{}{}
	e.makeInputSample = func(f Frame) (*mf.Sample, error) { return new(mf.Sample), nil }
	e.submitInput = func(s *mf.Sample) error { return nil }
	e.releaseSample = func(s *mf.Sample) {}
	t.Cleanup(func() { e.Close() })
	return e
}

// hwSignal raises a pump signal exactly like hwMFT.pump: counter first,
// then the coalescing tick.
func hwSignal(e *hwMFT, cnt *int32, tick chan struct{}) {
	atomic.AddInt32(cnt, 1)
	select {
	case tick <- struct{}{}:
	default:
	}
}

func frame() Frame {
	const w, h = 64, 32
	return Frame{Data: make([]byte, w*h*3/2), Width: w, Height: h, Stride: w, PTS: 1}
}

// TestHWFlowCoalescedHaveOutputDrainsUntilPacket is the P1-1 regression:
// HaveOutput can be posted twice before Encode reaches its select (SPS/PPS
// preamble output + first AU). With cap-1 token channels the second signal
// was dropped, that output stayed signaled-but-never-pulled, QSV withheld
// NeedInput forever and every subsequent frame silently returned nil,nil.
// The counter must deliver BOTH signals: warm-up pull (NEED_MORE_INPUT
// retry) then the packet.
func TestHWFlowCoalescedHaveOutputDrainsUntilPacket(t *testing.T) {
	e := newFlowEncoder(t)
	hwSignal(e, &e.needInputCount, e.needInputTick)
	// Two HaveOutput signals, but only ONE tick survives (coalesced wake).
	hwSignal(e, &e.haveOutputCount, e.haveOutputTick)
	atomic.AddInt32(&e.haveOutputCount, 1) // second signal, tick dropped

	pulls := 0
	packet := []Packet{{Data: []byte{0, 0, 0, 1, 0x67}, Keyframe: true}}
	e.pullFn = func(pts int64) ([]Packet, bool, error) {
		pulls++
		if pulls == 1 {
			return nil, true, nil // warm-up: NEED_MORE_INPUT, keep draining
		}
		return packet, false, nil
	}

	got, err := e.Encode(frame())
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if len(got) != 1 || !got[0].Keyframe {
		t.Fatalf("packet = %+v, want the pulled keyframe", got)
	}
	if pulls != 2 {
		t.Fatalf("pull calls = %d, want 2 (warm-up + AU)", pulls)
	}
	if n := atomic.LoadInt32(&e.haveOutputCount); n != 0 {
		t.Fatalf("haveOutput counter = %d after Encode, want 0 (no signaled output left unpulled)", n)
	}
	if n := atomic.LoadInt32(&e.needInputCount); n != 0 {
		t.Fatalf("needInput counter = %d after Encode, want 0", n)
	}
}

// TestHWFlowWarmUpNeverProducesThenTimesOut: an encoder that keeps
// answering NEED_MORE_INPUT must exit nil,nil at the HaveOutput TTL —
// bounded, no hang, no error.
func TestHWFlowWarmUpNeverProducesThenTimesOut(t *testing.T) {
	e := newFlowEncoder(t)
	hwSignal(e, &e.needInputCount, e.needInputTick)
	hwSignal(e, &e.haveOutputCount, e.haveOutputTick)
	pulls := 0
	e.pullFn = func(pts int64) ([]Packet, bool, error) {
		pulls++
		return nil, true, nil
	}
	got, err := e.Encode(frame())
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got != nil {
		t.Fatalf("packets = %+v, want nil after the TTL", got)
	}
	if pulls == 0 {
		t.Fatal("no pull attempted before the timeout")
	}
}

// TestHWFlowNeedInputGateTimeout: no NeedInput signal -> nil,nil inside
// the TTL, no pull, no submit.
func TestHWFlowNeedInputGateTimeout(t *testing.T) {
	e := newFlowEncoder(t)
	submits := 0
	e.submitInput = func(s *mf.Sample) error { submits++; return nil }
	got, err := e.Encode(frame())
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if got != nil {
		t.Fatalf("packets = %+v, want nil on the NeedInput timeout", got)
	}
	if submits != 0 {
		t.Fatalf("submits = %d, want 0 (the MFT never asked for input)", submits)
	}
}

// TestHWFlowPumpDeathSurfaces is the P1-2 regression: a pump GetEvent
// failure lands in errCh; Encode must return that error (never a
// clean-looking nil,nil) and keep returning it, and Close must report it
// instead of success.
func TestHWFlowPumpDeathSurfaces(t *testing.T) {
	e := newFlowEncoder(t)
	hwSignal(e, &e.needInputCount, e.needInputTick)
	pumpErr := errors.New("mf: hr=0xdeadbeef (injected pump death)")
	e.errCh <- pumpErr

	// Entry check: the error surfaces even with a signal pending.
	if _, err := e.Encode(frame()); err == nil || !strings.Contains(err.Error(), "pump failed") || !errors.Is(err, pumpErr) {
		t.Fatalf("Encode with a dead pump: err=%v, want the wrapped pump error", err)
	}
	// Persistent: the second call reports it too.
	if _, err := e.Encode(frame()); !errors.Is(err, pumpErr) {
		t.Fatalf("second Encode after pump death: err=%v, want the persistent pump error", err)
	}
	// Gate-timeout path: with the channel drained again, the timeout
	// branch lifts the stored error instead of returning nil,nil.
	atomic.StoreInt32(&e.needInputCount, 0)
	if _, err := e.Encode(frame()); !errors.Is(err, pumpErr) {
		t.Fatalf("Encode timeout with a dead pump: err=%v, want the pump error", err)
	}
	// Close reports the failure instead of success.
	if err := e.Close(); !errors.Is(err, pumpErr) {
		t.Fatalf("Close with a dead pump: err=%v, want the pump error", err)
	}
}

// TestHWFlowCloseLeakWrapsErrLeaked pins the v0.6.0 leak contract on the
// hardware backend: an OPEN pumpDone (the pump did not exit after the
// sentinel) forces the intentional-leak path even when the sentinel
// QueueEvent itself fails — releasing under a live pump is a
// use-after-free — and Close wraps ErrLeaked so the caller can
// distinguish a leak from a clean close (previously the leak path was a
// silent nil). Bespoke encoder: the shared harness pre-closes pumpDone,
// this shape needs the pump alive.
func TestHWFlowCloseLeakWrapsErrLeaked(t *testing.T) {
	oldDrain, oldJoin := drainTTL, pumpJoinTTL
	drainTTL, pumpJoinTTL = 100*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { drainTTL, pumpJoinTTL = oldDrain, oldJoin })

	e := &hwMFT{
		backend:  "hardware",
		fps:      30,
		drained:  make(chan struct{}, 1),
		errCh:    make(chan error, 1),
		pumpDone: make(chan struct{}), // OPEN: the pump never exits
	}
	e.queueSentinel = func() uintptr { return 0x80004005 } // failing sentinel

	err := e.Close()
	if !errors.Is(err, ErrLeaked) {
		t.Fatalf("Close with a live pump: err=%v, want the ErrLeaked wrap", err)
	}
	// The encoder is still closed: double Close stays a nil no-op.
	if err := e.Close(); err != nil {
		t.Fatalf("double Close after the leak: %v, want nil", err)
	}
	// Encode fails with "closed".
	if _, err := e.Encode(frame()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Encode after the leak: err=%v, want a 'closed' error", err)
	}
}

// TestHWFlowInFlightReleasedAtNextNeedInput pins the input-ownership
// invariant: the encoder's Go-side reference is NOT released after
// ProcessInput — it is released exactly when the NEXT NeedInput signal is
// consumed, and any leftover dies in Close.
func TestHWFlowInFlightReleasedAtNextNeedInput(t *testing.T) {
	e := newFlowEncoder(t)
	releases := 0
	e.releaseSample = func(s *mf.Sample) { releases++ }
	// No real output: the drain loop times out (bounded by the short TTL).
	e.pullFn = func(pts int64) ([]Packet, bool, error) { return nil, false, nil }

	hwSignal(e, &e.needInputCount, e.needInputTick)
	if _, err := e.Encode(frame()); err != nil {
		t.Fatalf("Encode #1: %v", err)
	}
	if e.inFlight == nil {
		t.Fatal("inFlight not held after ProcessInput — the sample would be unreferenced while the MFT may still read it")
	}
	if releases != 0 {
		t.Fatalf("releases after frame 1 = %d, want 0 (the reference must survive until the next NeedInput)", releases)
	}

	// The NEXT NeedInput: the previous sample's reference is dropped.
	hwSignal(e, &e.needInputCount, e.needInputTick)
	if _, err := e.Encode(frame()); err != nil {
		t.Fatalf("Encode #2: %v", err)
	}
	if releases != 1 {
		t.Fatalf("releases after the next NeedInput = %d, want 1", releases)
	}
	if e.inFlight == nil {
		t.Fatal("inFlight for frame 2 not held")
	}

	// Close frees the leftover reference.
	e.Close()
	if releases != 2 {
		t.Fatalf("releases after Close = %d, want 2 (the outstanding input reference dies in Close)", releases)
	}
}

// TestHWFlowStreamChangeHandlerShape pins the ProcessOutput failure
// mapping: NEED_MORE_INPUT and the dynamic format change (0xC00D6D61) are
// retryable — the stream change requeries the stream info and reapplies
// the output type exactly once — everything else is a hard error.
func TestHWFlowStreamChangeHandlerShape(t *testing.T) {
	e := newFlowEncoder(t)
	reapplies := 0
	e.refreshAndReapply = func() error { reapplies++; return nil }

	pkts, retry, err := e.handleOutputError(mf.HResult(mf.MFETransformNeedMoreInput))
	if !retry || err != nil || pkts != nil {
		t.Fatalf("NEED_MORE_INPUT: (%+v, %v, %v), want retry", pkts, retry, err)
	}
	if reapplies != 0 {
		t.Fatalf("NEED_MORE_INPUT reapplied the output type (%d times)", reapplies)
	}

	pkts, retry, err = e.handleOutputError(mf.HResult(mf.MFETransformStreamChange))
	if !retry || err != nil || pkts != nil {
		t.Fatalf("STREAM_CHANGE: (%+v, %v, %v), want retry", pkts, retry, err)
	}
	if reapplies != 1 {
		t.Fatalf("STREAM_CHANGE reapply calls = %d, want 1", reapplies)
	}
	rerr := errors.New("SetOutputType after stream change: hr=0x8000ffff")
	e.refreshAndReapply = func() error { return rerr }
	_, retry, err = e.handleOutputError(mf.HResult(mf.MFETransformStreamChange))
	if retry || !errors.Is(err, rerr) {
		t.Fatalf("failed reapply: retry=%v err=%v, want a hard error", retry, err)
	}
	e.refreshAndReapply = func() error { reapplies++; return nil }
	_, retry, err = e.handleOutputError(mf.HResult(0x80004005))
	if retry || err == nil {
		t.Fatalf("unknown hr: retry=%v err=%v, want a hard error", retry, err)
	}
	if reapplies != 1 {
		t.Fatalf("reapply calls after all cases = %d, want 1", reapplies)
	}
}

// TestHWFlowCloseContract: double Close is a no-op, Encode after Close
// reports the closed encoder, and a never-attached encoder (nil COM
// fields) is closeable.
func TestHWFlowCloseContract(t *testing.T) {
	e := newFlowEncoder(t)
	if err := e.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}
	if _, err := e.Encode(frame()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Encode after Close: err=%v, want a 'closed' error", err)
	}

	// The zero-value encoder (never attached, nil COM fields, nil tick
	// channels) closes cleanly and stays closed.
	bare := &hwMFT{backend: "hardware", fps: 30}
	if err := bare.Close(); err != nil {
		t.Fatalf("bare Close: %v", err)
	}
	if err := bare.Close(); err != nil {
		t.Fatalf("bare double Close: %v", err)
	}
}

// TestHWFlowSubmitErrorReleasesSample: a rejected ProcessInput drops the
// just-built sample reference and surfaces the error — the encoder stays
// closeable.
func TestHWFlowSubmitErrorReleasesSample(t *testing.T) {
	e := newFlowEncoder(t)
	releases := 0
	e.releaseSample = func(s *mf.Sample) { releases++ }
	e.submitInput = func(s *mf.Sample) error { return errors.New("mf: hr=0xc00d36b5 (injected)") }
	hwSignal(e, &e.needInputCount, e.needInputTick)
	if _, err := e.Encode(frame()); err == nil {
		t.Fatal("Encode over a rejected submit unexpectedly succeeded")
	}
	if releases != 1 {
		t.Fatalf("releases after a rejected submit = %d, want 1 (the sample reference must not leak)", releases)
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close after an Encode error: %v", err)
	}
}

// TestHWFlowNullLockSampleReturnsError pins the v0.6.1 contract: when the
// input sample cannot be built because the buffer Lock yielded a null
// data pointer (the live QSV failure shape), Encode RETURNS the error —
// never a panic, never a swallowed nil,nil — and nothing half-built is
// left behind. The internal/mf guard itself (the real lockBuffer turning
// a null pointer into this error) is pinned by the lockSlotFn-seam tests
// in internal/mf (unreachable from this package), so here the
// makeInputSample seam carries the exact error the guard produces.
func TestHWFlowNullLockSampleReturnsError(t *testing.T) {
	e := newFlowEncoder(t)
	hwSignal(e, &e.needInputCount, e.needInputTick)
	lockErr := errors.New("mf: IMFMediaBuffer::Lock returned a null data pointer (hr=0, maxLen=0)")
	e.makeInputSample = func(f Frame) (*mf.Sample, error) { return nil, lockErr }

	got, err := e.Encode(frame())
	if got != nil {
		t.Fatalf("packets = %+v, want nil on the null-lock failure", got)
	}
	if !errors.Is(err, lockErr) {
		t.Fatalf("Encode: err=%v, want the null-data-pointer error returned (never a panic, never nil,nil)", err)
	}
	if e.inFlight != nil {
		t.Fatal("inFlight held a sample that failed to build")
	}
	if err := e.Close(); err != nil {
		t.Fatalf("Close after the null-lock error: %v", err)
	}
}
