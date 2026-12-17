// Package goencode converts raw NV12 video frames into an H.264 Annex-B
// byte stream via Windows Media Foundation encoder MFTs. Windows-only,
// pure syscalls, no cgo.
package goencode

import (
	"errors"
	"fmt"
	"log"
	"sync"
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
	// Backend reports the backend actually in use: "hardware", "software"
	// or "none" (truthful stats, mirroring the capture-backend convention).
	Backend() string
}

// Options configures NewEncoder.
type Options struct {
	Width  int
	Height int
	// Framerate is the target frame rate in fps; <= 0 means 30.
	Framerate int
	// BitrateKbps is the target bitrate; <= 0 = computed default
	// (~0.07 bpp — the MFT rejects output types without a bitrate).
	BitrateKbps int
	// GopSeconds is the keyframe interval in seconds; 0 = MFT default.
	GopSeconds int
	// LowLatency wires CODECAPI_AVLowLatencyMode on the encoder MFT:
	// frames are emitted as soon as they are encoded, with no MFT
	// pipeline queue. Ignored (buffered pipeline) if the MFT has no
	// ICodecAPI. Applies to both backends.
	LowLatency bool
	// PreferHardware is the alias of Backend "auto": when Backend is
	// empty, hardware MFTs are attempted first and the software encoder
	// is the fallback (which is exactly what its documentation always
	// promised). An explicit Backend value takes precedence.
	PreferHardware bool
	// Backend selects the encode backend: "" or "software" (default,
	// the software Microsoft H.264 encoder MFT — unchanged behavior),
	// "auto" (probe-gated hardware attempt with unconditional software
	// fallback) or "hardware" (hardware only; returns a
	// HardwareUnavailableError instead of silently falling back).
	// Any other value fails the constructor.
	Backend string
}

// Backend knob values for Options.Backend.
const (
	// BackendSoftware is the software Microsoft H.264 encoder MFT — the
	// default when Options.Backend is empty.
	BackendSoftware = "software"
	// BackendAuto attempts a hardware encoder MFT first (probe-gated:
	// enumeration, Store-codec-extension skip, vendor-matched adapter,
	// activation + media-type acceptance) and falls back to software
	// unconditionally when the attempt does not prove out.
	BackendAuto = "auto"
	// BackendHardware requires a hardware encoder MFT and fails honestly
	// with HardwareUnavailableError when none proves out — for tests and
	// field diagnosis, never a silent fallback.
	BackendHardware = "hardware"
)

// HardwareUnavailableError is returned by NewEncoder when Backend is
// "hardware" (or a cached "auto" attempt) and no hardware encoder MFT
// proves out. No silent fallback happened.
type HardwareUnavailableError struct {
	// Probe is the machine's encoder-MFT registration snapshot.
	Probe ProbeResult
	// Detail carries the per-candidate failures: name, HRESULT, adapter.
	Detail string
}

func (e *HardwareUnavailableError) Error() string {
	if e.Detail == "" {
		return "goencode: no hardware H.264 encoder MFT available (probe: " + e.Probe.String() + ")"
	}
	return "goencode: no hardware H.264 encoder MFT available (probe: " + e.Probe.String() + "): " + e.Detail
}

// BackendInfo reports which backend an Encoder actually uses, with the
// hardware facts for park routing analysis.
type BackendInfo struct {
	// Backend is "software" or "hardware" (mirrors Encoder.Backend()).
	Backend string
	// Vendor is the hardware vendor token: "intel", "nvidia", "amd" or
	// "" (software backend / unknown).
	Vendor string
	// AdapterLUID is the DXGI LUID of the adapter the encoder's D3D
	// device was created on (0 when not applicable).
	AdapterLUID uint64
	// Detail is a free-form diagnostic line (encoder MFT name, adapter).
	Detail string
}

// Informer is an optional diagnostics interface on Encoder: type-assert an
// Encoder to Informer to read its BackendInfo. All goencode backends
// implement it; the assertion stays optional for foreign Encoder
// implementations.
type Informer interface {
	BackendInfo() BackendInfo
}

// ErrNoEncoder is returned by NewEncoder when no usable H.264 encoder MFT
// is registered on this system.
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

// resolveBackend normalizes the Backend knob: "" resolves to "auto" when
// PreferHardware is set (the documented alias), to "software" otherwise.
// An explicit Backend wins over PreferHardware. Unknown values error.
func resolveBackend(o Options) (string, error) {
	switch o.Backend {
	case "":
		if o.PreferHardware {
			return BackendAuto, nil
		}
		return BackendSoftware, nil
	case BackendSoftware, BackendAuto, BackendHardware:
		return o.Backend, nil
	default:
		return "", fmt.Errorf("goencode: unknown Options.Backend %q (want %q, %q, %q or empty)",
			o.Backend, BackendSoftware, BackendAuto, BackendHardware)
	}
}

// hwFailCache remembers a failed hardware probe per process: a wrong
// first attach can poison a vendor runtime for the rest of the process
// (the Intel QSV finding), so later constructors skip the attempt.
var hwFailCache struct {
	mu     sync.Mutex
	failed bool
	detail string
}

// hwBuild is the hardware-construction seam: NewEncoder calls it for the
// "auto" and "hardware" modes. Tests replace it to exercise the ladder
// without Media Foundation (the lab_probe injection precedent).
var hwBuild = hwBuildCached

// hwProbeImpl is the per-target hardware builder: the real backend on
// windows/amd64, an honest unavailable answer elsewhere. Injectable for
// cache tests.
var hwProbeImpl = hwProbeTarget

// hwBuildCached runs hwProbeImpl once per process on failure and replays
// the cached HardwareUnavailableError afterwards.
func hwBuildCached(opts Options) (Encoder, error) {
	hwFailCache.mu.Lock()
	failed, detail := hwFailCache.failed, hwFailCache.detail
	hwFailCache.mu.Unlock()
	if failed {
		return nil, &HardwareUnavailableError{
			Probe:  Probe(),
			Detail: detail + " (unchanged since an earlier construction attempt)",
		}
	}
	e, err := hwProbeImpl(opts)
	if err != nil {
		// Store the bare candidate Detail, not the rendered error: the
		// replay wraps it in a fresh HardwareUnavailableError with the
		// current probe snapshot — the probe text must not double up.
		d := err.Error()
		var hue *HardwareUnavailableError
		if errors.As(err, &hue) {
			d = hue.Detail
		}
		hwFailCache.mu.Lock()
		hwFailCache.failed = true
		hwFailCache.detail = d
		hwFailCache.mu.Unlock()
	}
	return e, err
}

// resetHWFailCacheForTest clears the per-process probe-failure cache
// (test seam only).
func resetHWFailCacheForTest() {
	hwFailCache.mu.Lock()
	hwFailCache.failed = false
	hwFailCache.detail = ""
	hwFailCache.mu.Unlock()
}

// NewEncoder picks the backend for opts: the software Microsoft H.264
// encoder MFT by default (unchanged v1 behavior); with Backend "auto" /
// PreferHardware a probe-gated hardware MFT attempt runs first and the
// software encoder stays the unconditional fallback; Backend "hardware"
// fails honestly with HardwareUnavailableError when no hardware encoder
// proves out.
// Width/Height must be positive and even (NV12 requirement).
func NewEncoder(opts Options) (Encoder, error) {
	if opts.Width <= 0 || opts.Height <= 0 || opts.Width%2 != 0 || opts.Height%2 != 0 {
		return nil, errors.New("goencode: width/height must be positive and even")
	}
	mode, err := resolveBackend(opts)
	if err != nil {
		return nil, err
	}
	if mode == BackendAuto || mode == BackendHardware {
		e, herr := hwBuild(opts)
		if herr == nil {
			return e, nil
		}
		if mode == BackendHardware {
			// Strict mode: no silent fallback.
			return nil, herr
		}
		log.Printf("[goencode] hardware backend unavailable (%v) - falling back to software", herr)
	}
	p := Probe()
	if p.Software {
		e, err := newSoftwareMFT(opts)
		if err == nil {
			return e, nil
		}
		return nil, fmt.Errorf("%w: %v (probe: %s)", ErrNoEncoder, err, p)
	}
	return nil, fmt.Errorf("%w (probe: %s)", ErrNoEncoder, p)
}
