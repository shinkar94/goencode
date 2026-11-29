package goencode

import (
	"strings"
	"testing"
)

// fakeEncoder implements the Encoder contract in-memory: the reference for
// consumer-side tests and a guard that the interface stays implementable
// without Media Foundation.
type fakeEncoder struct {
	frames int
	closed bool
}

func (f *fakeEncoder) Encode(fr Frame) ([]Packet, error) {
	if len(fr.Data) < fr.Stride*fr.Height+fr.Stride*(fr.Height/2) {
		return nil, errFakeShortFrame
	}
	f.frames++
	return []Packet{{Keyframe: f.frames == 1, PTS: fr.PTS, Data: []byte{0, 0, 0, 1, 0x67}}}, nil
}

func (f *fakeEncoder) Close() error { f.closed = true; return nil }
func (f *fakeEncoder) Backend() string {
	if f.closed {
		return "none"
	}
	return "software"
}

var errFakeShortFrame = &shortFrameError{}

type shortFrameError struct{}

func (*shortFrameError) Error() string { return "fake: NV12 buffer too small" }

// The Encoder contract exercised through the fake: keyframe on the first
// frame, PTS passthrough, NV12 size validation.
func TestFakeEncoderContract(t *testing.T) {
	const w, h = 64, 32
	f := Frame{
		Data:  make([]byte, w*h*3/2),
		Width: w, Height: h, Stride: w, PTS: 7,
	}
	var e Encoder = &fakeEncoder{}

	pk, err := e.Encode(f)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if len(pk) != 1 || !pk[0].Keyframe || pk[0].PTS != 7 {
		t.Fatalf("first packet: %+v", pk[0])
	}
	if e.Backend() != "software" {
		t.Fatalf("Backend: %q", e.Backend())
	}

	short := f
	short.Data = short.Data[:w*h] // UV plane missing
	if _, err := e.Encode(short); err == nil {
		t.Fatal("short frame accepted")
	}

	if err := e.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if e.Backend() != "none" {
		t.Fatalf("Backend after close: %q", e.Backend())
	}
}

// NewEncoder constructs a software encoder where the probe finds one; on
// machines without a usable MFT it returns ErrNoEncoder. Forced to the
// MFT backend so the test exercises that path specifically (the auto
// policy could hand out openh264).
func TestNewEncoderSoftware(t *testing.T) {
	if !Probe().Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferMFT})
	if err != nil {
		// Some machines block MFT output production — a machine limitation,
		// not a package bug (see the lab journal).
		if strings.Contains(err.Error(), "0x80004005") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()
	if enc.Backend() != "software" {
		t.Fatalf("Backend: %q", enc.Backend())
	}
}
