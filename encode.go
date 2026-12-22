// Package goencode converts raw NV12 video frames into an H.264 Annex-B
// byte stream via Windows Media Foundation encoder MFTs. Windows-only,
// pure syscalls, no cgo.
package goencode

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"unsafe"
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
	// ColorSpace selects the VideoProcessor color-space setup of the GPU
	// zero-copy backend (NewGPUEncoder). The zero value is the proven
	// BT.601 studio default — byte-parity with the CPU conversion path
	// (goframeproc pkg/yuv semantics) is lab-proven. Other values fail the
	// NewGPUEncoder constructor: an HDR/BT.2020 branch is a planned Phase
	// B+ hook (design-record decision В5 — the parameter seam exists, the
	// HDR pipeline does not yet). The system-memory hardware and software
	// backends ignore this field: their input contract is already-converted
	// NV12, so the color conversion belongs to the caller there.
	ColorSpace ColorSpace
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

// ColorSpace parameterizes the VideoProcessor color-space setup of the GPU
// zero-copy backend (design-record decision В5): the D3D11 VP stream and
// output color-space bits are derived from this knob, not hard-coded. The
// zero value is the proven default; every other value is rejected by
// NewGPUEncoder until its branch is implemented (honest failure, no silent
// substitution).
type ColorSpace int

const (
	// ColorSpaceBT601Studio is the proven default: BT.601 matrix with
	// studio (16..235) Y range — byte-parity with the CPU conversion path
	// (goframeproc pkg/yuv BT.601 studio semantics) is proven on the lab
	// bench (PSNR 99.00 on desktop rows). The HDR/BT.2020 value arrives as
	// a new constant in a later phase; code must not assume only this
	// value exists.
	ColorSpaceBT601Studio ColorSpace = 0
)

// vpColorSpaceBits maps the public knob to the D3D11_VIDEO_PROCESSOR_COLOR_SPACE
// bits (d3d11.h:10778): Usage=0 (progressive), RGB_Range=0 (full-range RGB
// in), YCbCr_Matrix=0 (BT.601), YCbCr_xvYCC=0, Nominal_Range=1 (16..235
// studio range out) — the hw-mft-lab vpColorSpace601Studio value, proven
// byte-parity. Unknown values error: the seam is implemented, the HDR
// branch is Phase B+.
func (c ColorSpace) vpColorSpaceBits() (uint32, error) {
	switch c {
	case ColorSpaceBT601Studio:
		return 1 << 4, nil
	default:
		return 0, fmt.Errorf("goencode: unsupported ColorSpace %d (only the proven BT.601 studio default exists; the HDR/BT.2020 branch is a planned Phase B+ hook)", int(c))
	}
}

// TextureFrame is one resident BGRA frame for the GPU zero-copy path: the
// duplication texture as an opaque ID3D11Texture2D pointer, straight from
// the capture layer. Tex is READ-ONLY for the encoder (one VideoProcessor
// input view is created and released around the synchronous conversion; the
// encoder never writes the texture).
//
// Requirements (the VP input contract, proven in hw-mft-lab): BGRA8
// (DXGI_FORMAT_B8G8R8A8_UNORM), default usage, created with the
// D3D11_BIND_SHADER_RESOURCE | D3D11_BIND_RENDER_TARGET binds — some
// drivers reject VP input views without RENDER_TARGET. The source may be
// any even positive size; the VideoProcessor scales it to the encoder's
// configured size. The caller may release the texture right after
// EncodeTexture returns (the encoder's synchronous GPU work is done).
//
// The frame carries NO cursor: the GPU path hands over the desktop texture
// as-is (owner decision В3 — cursor overlay belongs to the client).
type TextureFrame struct {
	Tex           unsafe.Pointer // ID3D11Texture2D* (BGRA8, read-only)
	Width, Height int            // source pixel size
	PTS           int64          // presentation timestamp in frames
}

// GPUEncoder is the Phase B zero-copy encoder: a hardware H.264 encoder MFT
// bound to the CALLER's D3D11 device (the capture device), fed per-frame
// unique NV12 textures produced on that device by goencode's VideoProcessor
// stage. The Encoder methods remain available (Encode takes the unchanged
// system-memory NV12 Frame contract; on this encoder the MFT is simply
// bound to the caller's device instead of a goencode-owned one).
//
// Ownership contract (design-record §4b, decision В4 release-after-submit):
// every EncodeTexture call converts into a FRESH NV12 texture — nothing the
// MFT has seen is ever rewritten; the encoder drops its own texture
// reference right after ProcessInput returns (the MF sample/buffer chain
// and the MFT hold their own references; D3D11 defers actual destruction
// until queued GPU work completes). Submit is gated on NeedInput and the
// output is drained until a packet emerges (the hardware pump discipline).
type GPUEncoder interface {
	Encoder
	// EncodeTexture converts one resident BGRA frame to NV12 ON THE GPU
	// (VideoProcessor, Options.ColorSpace — BT.601 studio default) and
	// submits it. Packets flow as []Packet like Encoder.Encode; like that
	// method, it may return (nil, nil) when the pipeline is warming up.
	EncodeTexture(f TextureFrame) ([]Packet, error)
}

// gpuBuild is the GPU-construction seam behind NewGPUEncoder: the real
// windows/amd64 builder in production, an honest unavailable answer on
// windows/386. Injectable like hwBuild so constructor tests run without
// Media Foundation.
var gpuBuild = gpuBuildTarget

// NewGPUEncoder builds a hardware encoder bound to the caller's D3D11
// device (the capture device). The device flows as an opaque pointer:
// goencode never imports capture packages and never releases the caller's
// device.
//
// The hardware encoder MFT is chosen by vendor match with the device's
// adapter (the adapter is FIXED by the device — it is probed, never
// shopped): NVIDIA capture device → NVIDIA MFT (true zero-copy), Intel →
// QSV. No matching hardware MFT proves out → *HardwareUnavailableError
// (fall back to NewEncoder with the system-memory hardware backend or
// software). Options.Backend is ignored — NewGPUEncoder is inherently the
// hardware path. Width/Height must be positive and even.
func NewGPUEncoder(opts Options, device unsafe.Pointer) (GPUEncoder, error) {
	if device == nil {
		return nil, errors.New("goencode: NewGPUEncoder requires a non-nil ID3D11Device pointer (the capture device)")
	}
	if opts.Width <= 0 || opts.Height <= 0 || opts.Width%2 != 0 || opts.Height%2 != 0 {
		return nil, errors.New("goencode: width/height must be positive and even")
	}
	if _, err := opts.ColorSpace.vpColorSpaceBits(); err != nil {
		return nil, err
	}
	return gpuBuild(opts, device)
}

// ErrNoEncoder is returned by NewEncoder when no usable H.264 encoder MFT
// is registered on this system.
var ErrNoEncoder = errors.New("goencode: no usable H.264 encoder MFT")

// ErrLeaked is returned (wrapped) by Close when the encoder took the
// intentional-leak path: the async event pump did not exit after the
// sentinel, so the COM references (event generator, transform, and on the
// hardware path the device objects) are deliberately left unreleased —
// releasing them under a live pump is a use-after-free (the v0.3.2
// leak-not-crash discipline, unchanged). Distinguish with
// errors.Is(err, ErrLeaked). The encoder is still closed: Encode fails
// with "closed", a double Close stays a nil no-op, and the process is
// safe — only the references live until process exit. When the pump
// recorded an error before dying, the returned error wraps that too.
var ErrLeaked = errors.New("goencode: encoder references intentionally leaked (event pump did not exit)")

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
