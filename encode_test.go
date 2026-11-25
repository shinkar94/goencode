package goencode

import "testing"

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

// NewEncoder in v0 reports the probe result in its error.
func TestNewEncoderV0ReportsProbe(t *testing.T) {
	_, err := NewEncoder(Options{Width: 640, Height: 400})
	if err == nil {
		t.Fatal("v0 NewEncoder must report a not-implemented error")
	}
	p := Probe()
	want := "goencode: encoder construction lands in v1 (probe: " + p.String() + ")"
	if err.Error() != want {
		t.Fatalf("error %q, want %q", err.Error(), want)
	}
}
