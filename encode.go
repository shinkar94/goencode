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
	// BitrateKbps is the target bitrate; <= 0 = MFT default.
	BitrateKbps int
	// GopSeconds is the keyframe interval in seconds; 0 = MFT default.
	GopSeconds int
	// LowLatency disables B-frames and minimizes internal buffering.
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

// NewEncoder picks the best available backend for opts. In v0 the
// construction itself is not implemented yet — the probe is real, the
// encoder is the v1 milestone; the error names the probe result.
func NewEncoder(opts Options) (Encoder, error) {
	p := Probe()
	return nil, fmt.Errorf("goencode: encoder construction lands in v1 (probe: %s)", p)
}
