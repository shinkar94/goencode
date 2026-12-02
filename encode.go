// Package goencode converts raw NV12 video frames into an H.264 Annex-B
// byte stream via Windows Media Foundation encoder MFTs. Windows-only,
// pure syscalls, no cgo.
package goencode

import (
	"errors"
	"fmt"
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
	// LowLatency wires CODECAPI_AVLowLatencyMode on the software encoder
	// MFT: frames are emitted as soon as they are encoded, with no MFT
	// pipeline queue. Ignored (buffered pipeline) if the MFT has no
	// ICodecAPI.
	LowLatency bool
	// PreferHardware tries hardware MFTs first, falls back to software.
	PreferHardware bool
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

// NewEncoder picks the best available backend for opts: the software
// Microsoft H.264 encoder MFT (v1). Hardware MFTs are the v2 milestone —
// PreferHardware is accepted but the software path is used today.
// Width/Height must be positive and even (NV12 requirement).
func NewEncoder(opts Options) (Encoder, error) {
	if opts.Width <= 0 || opts.Height <= 0 || opts.Width%2 != 0 || opts.Height%2 != 0 {
		return nil, errors.New("goencode: width/height must be positive and even")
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
