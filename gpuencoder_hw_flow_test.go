//go:build windows && amd64

package goencode

// Deterministic flow and ownership tests for the GPU zero-copy path, run
// through the gpuEncoder test seams on top of the hwMFT flow harness (no
// COM — the hwMFT seam precedent). The ownership contract under test is
// decision В4 release-after-submit: our texture reference drops right
// after ProcessInput returns, nothing is held to Close, and the caller's
// device is never released from here.

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/shinkar94/goencode/internal/d3d"
	"github.com/shinkar94/goencode/internal/mf"
)

// gpuFlowHarness carries the seam counters and the event log shared by the
// GPU flow tests.
type gpuFlowHarness struct {
	e         *gpuEncoder
	tex       unsafe.Pointer // safe non-nil texture stand-in
	log       []string
	converts  int
	wraps     int
	submits   int
	sampleDro int
	texDrops  int
	packet    []Packet
}

// newGPUFlowEncoder wraps the hwMFT flow harness with GPU seams: the VP
// conversion and the surface-buffer wrap are dummies, submit always
// succeeds, and every seam appends to an ordered event log so the tests can
// pin the release-after-submit ordering exactly.
func newGPUFlowEncoder(t *testing.T) *gpuFlowHarness {
	t.Helper()
	h := &gpuFlowHarness{
		e:   &gpuEncoder{hwMFT: newFlowEncoder(t), colorSpace: ColorSpaceBT601Studio},
		tex: safeTestPointer(),
	}
	// The caller device contract: the embedded hwMFT never owns a device.
	if h.e.hwMFT.dev != nil {
		t.Fatal("gpu encoder must not own a d3d.Device (the caller's device is not released from here)")
	}
	h.e.convertTex = func(f TextureFrame) (unsafe.Pointer, error) {
		h.log = append(h.log, "convert")
		h.converts++
		return h.tex, nil
	}
	h.e.wrapTex = func(nv12 unsafe.Pointer, pts100ns, dur100ns int64) (*mf.Sample, error) {
		h.log = append(h.log, "wrap")
		h.wraps++
		return new(mf.Sample), nil
	}
	h.e.hwMFT.submitInput = func(s *mf.Sample) error {
		h.log = append(h.log, "submit")
		h.submits++
		return nil
	}
	h.e.hwMFT.releaseSample = func(s *mf.Sample) {
		h.log = append(h.log, "dropSample")
		h.sampleDro++
	}
	h.e.releaseTex = func(tex unsafe.Pointer) {
		h.log = append(h.log, "dropTex")
		h.texDrops++
	}
	h.packet = []Packet{{Data: []byte{0, 0, 0, 1, 0x67}, Keyframe: true}}
	h.e.hwMFT.pullFn = func(pts int64) ([]Packet, bool, error) {
		return h.packet, false, nil
	}
	t.Cleanup(func() { h.e.Close() })
	return h
}

// safeTestPointer returns a safe non-nil opaque pointer for the texture
// stand-ins (no COM behind it).
func safeTestPointer() unsafe.Pointer {
	var storage [16]byte
	return unsafe.Pointer(&storage[0])
}

func gpuTextureFrame(tex unsafe.Pointer) TextureFrame {
	return TextureFrame{Tex: tex, Width: 640, Height: 360, PTS: 1}
}

// TestGPUFlowReleaseAfterSubmitOrdering is the В4 contract test: convert ->
// wrap -> submit -> our sample reference drops -> OUR TEXTURE REFERENCE
// DROPS (release-after-submit), exactly once, and Close neither releases
// another texture nor leaks the VP stage (it is released and cleared) nor
// touches the caller device.
func TestGPUFlowReleaseAfterSubmitOrdering(t *testing.T) {
	h := newGPUFlowEncoder(t)
	hwSignal(h.e.hwMFT, &h.e.needInputCount, h.e.needInputTick)
	hwSignal(h.e.hwMFT, &h.e.haveOutputCount, h.e.haveOutputTick)

	pkts, err := h.e.EncodeTexture(gpuTextureFrame(h.tex))
	if err != nil {
		t.Fatalf("EncodeTexture: %v", err)
	}
	if len(pkts) != 1 || !pkts[0].Keyframe {
		t.Fatalf("packets = %+v, want the pulled keyframe", pkts)
	}
	want := []string{"convert", "wrap", "submit", "dropSample", "dropTex"}
	if strings.Join(h.log, ",") != strings.Join(want, ",") {
		t.Fatalf("event log = %v, want %v (release-after-submit: our texture reference drops right after ProcessInput)", h.log, want)
	}
	if h.texDrops != 1 || h.converts != 1 || h.wraps != 1 || h.submits != 1 {
		t.Fatalf("counters: convert=%d wrap=%d submit=%d texDrops=%d, want 1 each",
			h.converts, h.wraps, h.submits, h.texDrops)
	}

	// Close: the VP stage is released and cleared; no further texture or
	// sample references exist to drop (nothing was held to Close).
	if err := h.e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if h.e.vp != nil {
		t.Fatal("Close left the VP stage unreleased")
	}
	if h.texDrops != 1 {
		t.Fatalf("texDrops after Close = %d, want 1 (release-after-submit holds nothing to Close)", h.texDrops)
	}
	if h.sampleDro != 1 {
		t.Fatalf("sampleDrops after Close = %d, want 1 (the texture path holds no sysmem sample)", h.sampleDro)
	}
	// Second Close is a no-op (the embedded closed flag).
	if err := h.e.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}
}

// TestGPUFlowCoalescedHaveOutputDrainsUntilPacket mirrors the P1-1 hardware
// regression on the texture path: two coalesced HaveOutput signals (only
// one tick survives) must BOTH be pulled — warm-up NEED_MORE_INPUT retry,
// then the packet — before EncodeTexture returns.
func TestGPUFlowCoalescedHaveOutputDrainsUntilPacket(t *testing.T) {
	h := newGPUFlowEncoder(t)
	hwSignal(h.e.hwMFT, &h.e.needInputCount, h.e.needInputTick)
	hwSignal(h.e.hwMFT, &h.e.haveOutputCount, h.e.haveOutputTick)
	atomic.AddInt32(&h.e.haveOutputCount, 1) // second signal, tick dropped

	pulls := 0
	pkt := []Packet{{Data: []byte{0, 0, 0, 1, 0x67}, Keyframe: true}}
	h.e.hwMFT.pullFn = func(pts int64) ([]Packet, bool, error) {
		pulls++
		if pulls == 1 {
			return nil, true, nil // warm-up: NEED_MORE_INPUT, keep draining
		}
		return pkt, false, nil
	}
	got, err := h.e.EncodeTexture(gpuTextureFrame(h.tex))
	if err != nil {
		t.Fatalf("EncodeTexture: %v", err)
	}
	if len(got) != 1 || !got[0].Keyframe {
		t.Fatalf("packets = %+v, want the drained keyframe", got)
	}
	if pulls != 2 {
		t.Fatalf("pull calls = %d, want 2 (drain-until-packet is shared with the system-memory path)", pulls)
	}
	if n := atomic.LoadInt32(&h.e.haveOutputCount); n != 0 {
		t.Fatalf("haveOutput counter = %d after EncodeTexture, want 0", n)
	}
}

// TestGPUFlowSubmitFailureDropsEverything: a rejected ProcessInput drops
// BOTH our references (the MF buffer chain dies with the sample) and
// surfaces the error; the encoder stays closeable.
func TestGPUFlowSubmitFailureDropsEverything(t *testing.T) {
	h := newGPUFlowEncoder(t)
	h.e.hwMFT.submitInput = func(s *mf.Sample) error {
		h.submits++
		return errors.New("mf: hr=0xc00d36b5 (injected)")
	}
	hwSignal(h.e.hwMFT, &h.e.needInputCount, h.e.needInputTick)
	if _, err := h.e.EncodeTexture(gpuTextureFrame(h.tex)); err == nil {
		t.Fatal("EncodeTexture over a rejected submit unexpectedly succeeded")
	}
	if h.texDrops != 1 || h.sampleDro != 1 {
		t.Fatalf("after a rejected submit: texDrops=%d sampleDrops=%d, want 1/1 (nothing leaks)", h.texDrops, h.sampleDro)
	}
	if err := h.e.Close(); err != nil {
		t.Fatalf("Close after an EncodeTexture error: %v", err)
	}
}

// TestGPUFlowWrapFailureDropsTexture: a failed MFCreateDXGISurfaceBuffer /
// sample construction releases the just-converted texture — no half-built
// chains leak.
func TestGPUFlowWrapFailureDropsTexture(t *testing.T) {
	h := newGPUFlowEncoder(t)
	h.e.wrapTex = func(nv12 unsafe.Pointer, pts100ns, dur100ns int64) (*mf.Sample, error) {
		h.wraps++
		return nil, errors.New("mf: hr=0x80070057 (injected wrap failure)")
	}
	hwSignal(h.e.hwMFT, &h.e.needInputCount, h.e.needInputTick)
	if _, err := h.e.EncodeTexture(gpuTextureFrame(h.tex)); err == nil {
		t.Fatal("EncodeTexture over a failed wrap unexpectedly succeeded")
	}
	if h.wraps != 1 || h.texDrops != 1 || h.submits != 0 {
		t.Fatalf("after a failed wrap: wraps=%d texDrops=%d submits=%d, want 1/1/0", h.wraps, h.texDrops, h.submits)
	}
}

// TestGPUFlowValidationBeforeGate: nil texture and odd dimensions fail
// BEFORE any seam or gate fires — no conversion, no submit, no
// NeedInput consumed.
func TestGPUFlowValidationBeforeGate(t *testing.T) {
	h := newGPUFlowEncoder(t)
	if _, err := h.e.EncodeTexture(TextureFrame{Width: 640, Height: 360}); err == nil || !strings.Contains(err.Error(), "non-nil") {
		t.Errorf("nil Tex: err=%v, want the non-nil texture error", err)
	}
	if _, err := h.e.EncodeTexture(TextureFrame{Tex: h.tex, Width: 641, Height: 360}); err == nil || !strings.Contains(err.Error(), "positive and even") {
		t.Errorf("odd width: err=%v, want the even-dimensions error", err)
	}
	if h.converts != 0 || h.submits != 0 {
		t.Fatalf("validation failures must not reach the seams: converts=%d submits=%d", h.converts, h.submits)
	}
	if n := atomic.LoadInt32(&h.e.needInputCount); n != 0 {
		t.Fatalf("needInput counter = %d after failed validation, want 0 (nothing consumed)", n)
	}

	// EncodeTexture after Close reports the closed encoder like Encode.
	if err := h.e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := h.e.EncodeTexture(gpuTextureFrame(h.tex)); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("EncodeTexture after Close: err=%v, want a 'closed' error", err)
	}
}

// TestGPUFlowMixedPathLeftoverReleased: when a system-memory Encode left an
// outstanding input sample, EncodeTexture's gate wait releases it exactly
// once (mixed-path safety) before its own conversion.
func TestGPUFlowMixedPathLeftoverReleased(t *testing.T) {
	h := newGPUFlowEncoder(t)
	leftover := new(mf.Sample)
	h.e.hwMFT.inFlight = leftover
	hwSignal(h.e.hwMFT, &h.e.needInputCount, h.e.needInputTick)
	if _, err := h.e.EncodeTexture(gpuTextureFrame(h.tex)); err != nil {
		t.Fatalf("EncodeTexture: %v", err)
	}
	// One drop for the leftover at the gate + one for the frame's sample
	// after submit; the leftover pointer is cleared.
	if h.sampleDro != 2 {
		t.Fatalf("sampleDrops = %d, want 2 (leftover at the gate + this frame after submit)", h.sampleDro)
	}
	if h.e.hwMFT.inFlight != nil {
		t.Fatal("inFlight not cleared by EncodeTexture")
	}
	if got := h.log[0]; got != "dropSample" {
		t.Fatalf("first event = %q, want dropSample (the leftover dies at the gate, before the conversion)", got)
	}
}

// TestGPUFlowVPStageReleasedOnceAtClose: a VP stage wired onto the encoder
// is released exactly once at Close (double-Close safe) — the wind-down
// ordering lives in the embedded hwMFT.Close (drain -> END_STREAMING ->
// pump join -> transform -> manager), the VP stage goes after it.
func TestGPUFlowVPStageReleasedOnceAtClose(t *testing.T) {
	h := newGPUFlowEncoder(t)
	// A zero-value VPStage is safe to Release (nil COM fields) — its only
	// observable here is the clearing in Close.
	h.e.vp = &d3d.VPStage{}
	if err := h.e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if h.e.vp != nil {
		t.Fatal("Close did not clear the VP stage")
	}
	if err := h.e.Close(); err != nil {
		t.Fatalf("double Close: %v", err)
	}
}

// TestGPUFlowCloseLeakStillReleasesVP pins the GPU Close contract on the
// leak path: an OPEN pumpDone + failing sentinel (via the queueSentinel
// seam) forces the embedded hwMFT.Close onto the intentional-leak path,
// and the returned error wraps ErrLeaked — but the VP stage release still
// runs after the hardware wind-down: the leak holds only the MFT/device
// references, never the VP stage. (On a zero-value stage the release's
// only observable is the clearing in Close — the
// TestGPUFlowVPStageReleasedOnceAtClose precedent.)
func TestGPUFlowCloseLeakStillReleasesVP(t *testing.T) {
	h := newGPUFlowEncoder(t)
	// Re-open the pump: the harness pre-closes pumpDone (its pump is
	// simulated, never started); this test needs the pump-alive shape.
	h.e.pumpDone = make(chan struct{})
	h.e.queueSentinel = func() uintptr { return 0xdeadbeef } // failing sentinel
	h.e.vp = &d3d.VPStage{}

	err := h.e.Close()
	if !errors.Is(err, ErrLeaked) {
		t.Fatalf("Close with a live pump: err=%v, want the ErrLeaked wrap", err)
	}
	if h.e.vp != nil {
		t.Fatal("Close did not release the VP stage on the leak path (the VP release must stay unconditional after the hardware wind-down)")
	}
	// Double Close is a no-op (the embedded closed flag), still without
	// touching the VP stage.
	if err := h.e.Close(); err != nil {
		t.Fatalf("double Close after the leak: %v, want nil", err)
	}
	if h.e.vp != nil {
		t.Fatal("double Close resurrected the VP stage")
	}
}

// TestHWFlowRemovedReasonHook pins the P2-1 diagnostic hook: the default
// (nil hook) reads the owned d3d.Device — nil-guarded to 0x00000000 when
// the encoder owns no device — and the GPU path overrides the hook to read
// the CALLER's device, so a caller-device removal is reported truthfully.
func TestHWFlowRemovedReasonHook(t *testing.T) {
	// Default, no owned device (the GPU shape): 0, no panic.
	e := &hwMFT{}
	if got := e.removedReasonNow(); got != 0 {
		t.Fatalf("default removedReasonNow with no device = 0x%08x, want 0", got)
	}
	// Default with an owned nil Device pointer: still 0, no panic.
	e2 := &hwMFT{dev: nil}
	if got := e2.removedReasonNow(); got != 0 {
		t.Fatalf("default removedReasonNow with nil dev = 0x%08x, want 0", got)
	}
	// The GPU override: the hook value wins over the (nil) owned device.
	injected := uint32(0x887A0006) // DXGI_ERROR_DEVICE_REMOVED shape
	e3 := &hwMFT{removedReason: func() uint32 { return injected }}
	if got := e3.removedReasonNow(); got != injected {
		t.Fatalf("hooked removedReasonNow = 0x%08x, want the caller-device verdict 0x%08x", got, injected)
	}
}
