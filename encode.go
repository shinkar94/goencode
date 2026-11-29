// Package goencode converts raw NV12 video frames into an H.264 Annex-B
// byte stream on Windows: the Microsoft software encoder MFT (Media
// Foundation) first, with the bundled Cisco openh264 2.4.0 DLL as an
// automatic fallback. Windows-only, pure syscalls, no cgo.
package goencode

import (
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"
)

// Frame is a raw NV12 frame: Height Y rows of Stride bytes, then Height/2
// interleaved UV rows of the same stride.
type Frame struct {
	Data   []byte
	Width  int
	Height int
	Stride int
	PTS    int64
}

// Packet is one encoded access unit: a complete Annex-B NAL sequence
// (00 00 00 01 start codes) for a single frame.
type Packet struct {
	Data     []byte
	Keyframe bool
	PTS      int64
}

// Encoder converts NV12 frames into H.264 Annex-B packets. Not safe for
// concurrent use: one goroutine calls Encode sequentially.
type Encoder interface {
	// Encode encodes one frame; low-latency mode yields exactly one packet.
	Encode(f Frame) ([]Packet, error)
	// Close flushes pending output and releases system resources.
	Close() error
	// Backend reports the backend actually in use: "software" (Media
	// Foundation encoder MFT), "openh264" (bundled Cisco DLL),
	// "hardware" (future) or "none" (truthful stats, mirroring the
	// capture-backend convention).
	Backend() string
}

// Values for Options.PreferBackend.
const (
	// PreferAuto tries the software MFT (with a short trial encode) and
	// falls back to the bundled openh264 backend. The "" zero value means
	// auto.
	PreferAuto = "auto"
	// PreferMFT uses only the software MFT; failures return ErrNoEncoder.
	PreferMFT = "mft"
	// PreferOpenH264 uses only the bundled openh264 backend.
	PreferOpenH264 = "openh264"
)

// Options configures NewEncoder.
type Options struct {
	Width  int
	Height int
	// Framerate is the target frame rate in fps; <= 0 means 30.
	Framerate int
	// BitrateKbps is the target bitrate; <= 0 = computed default
	// (~0.07 bpp — the MFT rejects output types without a bitrate).
	BitrateKbps int
	// GopSeconds is the keyframe interval in seconds; 0 = backend default
	// (30 frames — 1s at 30fps — on both backends).
	GopSeconds int
	// LowLatency disables B-frames and minimizes internal buffering. Not
	// wired into the MFT driver yet (no CODECAPI_AVLowLatencyMode call —
	// v0.2.x TODO); the openh264 backend has no B-frames in its
	// configuration, so the flag is a no-op there.
	LowLatency bool
	// PreferBackend selects the construction policy: "" / "auto" (MFT
	// first, openh264 fallback), "mft" or "openh264". Unknown values make
	// NewEncoder fail.
	PreferBackend string
	// PreferHardware tries hardware MFTs first, falls back to software.
	// Reserved for v2, no effect today.
	PreferHardware bool
}

// ErrNoEncoder is returned by NewEncoder when no usable H.264 encoder
// could be constructed — neither the software MFT nor the bundled
// openh264 backend.
var ErrNoEncoder = errors.New("goencode: no usable H.264 encoder MFT")

// ProbeResult reports which H.264 encoder MFT classes are registered.
type ProbeResult struct {
	Hardware bool
	Software bool
}

// String renders the probe result as a backend tag for stats.
func (p ProbeResult) String() string {
	switch {
	case p.Hardware && p.Software:
		return "hardware+software"
	case p.Hardware:
		return "hardware"
	case p.Software:
		return "software"
	default:
		return "none"
	}
}

// Constructor seams: swappable at package level so policy tests can
// simulate MFT and openh264 failures without a second machine.
var (
	newMFTEncoder      = newSoftwareMFT
	newOpenH264Encoder = newOpenH264
)

// mftTrialFailed is the per-process verdict cache: once the software MFT
// fails its trial encode, later constructors skip straight to openh264.
// nil = not yet proven unusable.
var mftTrialFailed atomic.Pointer[trialFailure]

type trialFailure struct{ err error }

// NewEncoder picks the best available backend for opts: the software
// Microsoft H.264 encoder MFT, falling back to the bundled openh264 DLL
// when the MFT is absent, cannot be constructed, or fails its trial
// encode (auto policy — the default). PreferMFT and PreferOpenH264 force
// one backend; PreferHardware is reserved for v2, no effect today.
// Width/Height must be positive and even (NV12 requirement).
func NewEncoder(opts Options) (Encoder, error) {
	if opts.Width <= 0 || opts.Height <= 0 || opts.Width%2 != 0 || opts.Height%2 != 0 {
		return nil, errors.New("goencode: width/height must be positive and even")
	}
	switch opts.PreferBackend {
	case "", PreferAuto:
		return newAutoEncoder(opts)
	case PreferMFT:
		p := Probe()
		if !p.Software {
			return nil, fmt.Errorf("%w (probe: %s)", ErrNoEncoder, p)
		}
		e, err := newMFTEncoder(opts)
		if err != nil {
			return nil, fmt.Errorf("%w: %v (probe: %s)", ErrNoEncoder, err, p)
		}
		return e, nil
	case PreferOpenH264:
		e, err := newOpenH264Encoder(opts)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrNoEncoder, err)
		}
		return e, nil
	default:
		return nil, fmt.Errorf("goencode: unknown PreferBackend %q (want %q, %q or %q)",
			opts.PreferBackend, PreferAuto, PreferMFT, PreferOpenH264)
	}
}

// newAutoEncoder implements the auto policy: construct the software MFT
// and trial-encode it with synthetic frames; a trial failure closes the
// MFT and falls back to openh264. Only the trial failure is cached —
// construct errors are cheap and retried on the next call.
func newAutoEncoder(opts Options) (Encoder, error) {
	var mftErr error
	if failed := mftTrialFailed.Load(); failed != nil {
		mftErr = failed.err
	} else {
		e, err := newMFTEncoder(opts)
		if err != nil {
			mftErr = err
		} else if terr := trialMFT(e, opts); terr != nil {
			mftErr = terr
			mftTrialFailed.Store(&trialFailure{err: terr})
			e.Close()
			log.Printf("[goencode] MFT unusable (%v) — falling back to openh264", terr)
		} else {
			return e, nil // trial frames discarded; the warm encoder is returned
		}
	}
	e, err := newOpenH264Encoder(opts)
	if err != nil {
		return nil, fmt.Errorf("%w (mft: %v; openh264: %v)", ErrNoEncoder, mftErr, err)
	}
	return e, nil
}

// trialFrame lays out one distinguishable trial frame: a horizontal luma
// gradient phase-shifted per frame ((x + n*64) & 0xFF) plus chroma rows
// varying with n, x and y. Content must MOVE between frames — the MF
// encoder's rate control legitimately skips identical static frames
// (measured: 5 uniform frames yield zero packets on healthy machines),
// while a dead MFT produces nothing even for moving input.
func trialFrame(w, h, n int) Frame {
	f := Frame{Width: w, Height: h, Stride: w, PTS: int64(n)}
	f.Data = make([]byte, w*h*3/2)
	ph := (n * 64) & 0xFF
	for y := 0; y < h; y++ {
		row := f.Data[y*w : (y+1)*w]
		for x := range row {
			row[x] = byte((ph + x) & 0xFF)
		}
	}
	uv := f.Data[w*h:]
	for y := 0; y < h/2; y++ {
		row := uv[y*w : (y+1)*w]
		for x := 0; x < w/2; x++ {
			row[2*x] = byte((ph + x + y) & 0xFF) // U
			row[2*x+1] = byte((ph + y) & 0xFF)   // V
		}
	}
	return f
}

// trialMFT probes a freshly constructed MFT with up to 40 synthetic NV12
// frames (each a different moving pattern) or a 5s budget, whichever
// first. Usable means at least one packet and no Encode error — machines
// that reject input outright fail fast at the first Encode without
// burning the budget. The frame count covers the sync-mode MFT's warm-up:
// measured 2026-11-29 on the dev machine (320x240@30, harness-shape
// options), the first packet lands at frame 13 — without the async event
// pump the encoder buffers its first frames before emitting anything
// (tablet precedent: ~3s to first ProcessOutput ≈ 90 frames @30fps); the
// earlier 5-frame trial structurally never reached first output.
func trialMFT(e Encoder, opts Options) error {
	const (
		trialFrames = 40
		trialBudget = 5 * time.Second
	)
	deadline := time.Now().Add(trialBudget)
	for i := 0; i < trialFrames && time.Now().Before(deadline); i++ {
		pk, err := e.Encode(trialFrame(opts.Width, opts.Height, i))
		if err != nil {
			return err
		}
		if len(pk) > 0 {
			return nil
		}
	}
	return fmt.Errorf("no packets within the %d-frame / %s trial encode", trialFrames, trialBudget)
}
