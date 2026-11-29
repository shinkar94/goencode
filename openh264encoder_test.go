//go:build windows && (386 || amd64)

package goencode

import (
	"bytes"
	"errors"
	"sync"
	"testing"

	"github.com/shinkar94/goencode/internal/openh264"
)

// kernelEncoder builds an openh264Encoder shell with persistent buffers
// for kernel tests — no DLL load involved.
func kernelEncoder(w, h int) *openh264Encoder {
	return &openh264Encoder{
		w: w, h: h, fps: 30,
		y: make([]byte, w*h),
		u: make([]byte, w/2*h/2),
		v: make([]byte, w/2*h/2),
	}
}

// gradientNV12 lays out a deterministic NV12 buffer with the given stride:
// luma byte((x*7+y*13)%251), chroma U byte((x+y)%251), V byte((x*3+y)%251).
func gradientNV12(w, h, stride int) []byte {
	buf := make([]byte, stride*(h+h/2))
	for r := 0; r < h; r++ {
		for x := 0; x < stride; x++ {
			buf[r*stride+x] = byte((x*7 + r*13) % 251)
		}
	}
	for r := 0; r < h/2; r++ {
		for x := 0; x < stride/2; x++ {
			off := h*stride + r*stride + 2*x
			buf[off] = byte((x + r) % 251)
			buf[off+1] = byte((3*x + r) % 251)
		}
	}
	return buf
}

// TestNV12ToI420Kernel: the NV12→I420 kernel must produce byte-exact Y/U/V
// planes and handle Stride > Width row margins.
func TestNV12ToI420Kernel(t *testing.T) {
	const w, h, stride = 64, 32, 80
	e := kernelEncoder(w, h)
	var pic openh264.Picture
	e.convertNV12(&pic, Frame{Data: gradientNV12(w, h, stride), Width: w, Height: h, Stride: stride, PTS: 3})

	if pic.StrideY != w || pic.StrideUV != w/2 {
		t.Fatalf("picture strides %d/%d, want %d/%d", pic.StrideY, pic.StrideUV, w, w/2)
	}
	if pic.PTSMS != 100 { // PTS 3 @ 30fps = 100ms
		t.Fatalf("PTSMS=%d, want 100", pic.PTSMS)
	}

	nv12 := gradientNV12(w, h, stride)
	for r := 0; r < h; r++ {
		for x := 0; x < w; x++ {
			if got := pic.Y[r*w+x]; got != nv12[r*stride+x] {
				t.Fatalf("Y[%d][%d]=%d, want %d", r, x, got, nv12[r*stride+x])
			}
		}
	}
	for r := 0; r < h/2; r++ {
		for x := 0; x < w/2; x++ {
			off := h*stride + r*stride + 2*x
			if got := pic.U[r*(w/2)+x]; got != nv12[off] {
				t.Fatalf("U[%d][%d]=%d, want %d", r, x, got, nv12[off])
			}
			if got := pic.V[r*(w/2)+x]; got != nv12[off+1] {
				t.Fatalf("V[%d][%d]=%d, want %d", r, x, got, nv12[off+1])
			}
		}
	}

	// Stride==Width: Y aliases the caller's buffer (zero copy).
	contig := gradientNV12(w, h, w)
	e.convertNV12(&pic, Frame{Data: contig, Width: w, Height: h, Stride: w})
	if &pic.Y[0] != &contig[0] {
		t.Fatal("Stride==Width must alias Frame.Data for the Y plane")
	}
}

// TestOpenH264Encode: forced openh264 — packet shape, keyframe cadence on
// frame 0, PTS passthrough, close semantics, concurrent instances.
func TestOpenH264Encode(t *testing.T) {
	enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferOpenH264})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	if enc.Backend() != "openh264" {
		t.Fatalf("Backend: %q", enc.Backend())
	}

	const w, h = 320, 240
	gray := Frame{Width: w, Height: h, Stride: w, Data: bytes.Repeat([]byte{0x80}, w*h*3/2)}
	pk, err := enc.Encode(gray)
	if err != nil {
		t.Fatalf("frame 0 Encode: %v", err)
	}
	if len(pk) != 1 {
		t.Fatalf("frame 0: %d packets, want exactly 1", len(pk))
	}
	if !bytes.HasPrefix(pk[0].Data, []byte{0, 0, 0, 1}) {
		t.Fatal("frame 0 packet does not start with a 4-byte Annex-B start code")
	}
	sps, pps, idr := annexBNalTypes(pk[0].Data)
	if !sps || !pps || !idr {
		t.Fatalf("frame 0 NALs sps=%v pps=%v idr=%v, want all true (SPS+PPS+IDR)", sps, pps, idr)
	}
	if !pk[0].Keyframe {
		t.Fatal("frame 0 Keyframe=false")
	}
	if pk[0].PTS != 0 {
		t.Fatalf("frame 0 PTS=%d, want 0", pk[0].PTS)
	}

	// Frame 1: different content — must be a non-key packet with the PTS
	// passed through.
	grad := Frame{Width: w, Height: h, Stride: w, PTS: 7, Data: gradientNV12(w, h, w)}
	pk2, err := enc.Encode(grad)
	if err != nil {
		t.Fatalf("frame 1 Encode: %v", err)
	}
	if len(pk2) != 1 {
		t.Fatalf("frame 1: %d packets, want exactly 1", len(pk2))
	}
	if pk2[0].Keyframe {
		t.Fatal("frame 1 must not be a keyframe")
	}
	if pk2[0].PTS != 7 {
		t.Fatalf("frame 1 PTS=%d, want 7 (passthrough)", pk2[0].PTS)
	}

	if err := enc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := enc.Close(); err != nil { // double close is a no-op
		t.Fatalf("second Close: %v", err)
	}
	if _, err := enc.Encode(gray); err == nil {
		t.Fatal("Encode after Close accepted")
	}

	// Two independent instances work concurrently.
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferOpenH264})
			if err != nil {
				t.Errorf("concurrent NewEncoder: %v", err)
				return
			}
			defer enc.Close()
			for n := 0; n < 5; n++ {
				f := grad
				f.PTS = int64(n)
				pk, err := enc.Encode(f)
				if err != nil {
					t.Errorf("concurrent Encode %d: %v", n, err)
					return
				}
				if n == 0 && (len(pk) != 1 || !pk[0].Keyframe) {
					t.Errorf("concurrent instance: first packet %+v, want 1 keyframe", pk)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// TestOpenH264IDRCadence: GopSeconds=1 at 30fps must produce IDR keyframes
// every 30 frames.
func TestOpenH264IDRCadence(t *testing.T) {
	enc, err := NewEncoder(Options{Width: 320, Height: 240, Framerate: 30, GopSeconds: 1, PreferBackend: PreferOpenH264})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()

	const w, h, frames = 320, 240, 65
	f := Frame{Width: w, Height: h, Stride: w, Data: bytes.Repeat([]byte{0x80}, w*h*3/2)}
	var keys []int
	for n := 0; n < frames; n++ {
		f.PTS = int64(n)
		pk, err := enc.Encode(f)
		if err != nil {
			t.Fatalf("frame %d: %v", n, err)
		}
		for _, p := range pk {
			if p.Keyframe {
				keys = append(keys, n)
			}
		}
	}
	want := []int{0, 30, 60} // IDR interval 30 → frames 0, 30, 60 within 65
	if len(keys) != len(want) {
		t.Fatalf("keyframes %v, want exactly %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keyframes %v, want exactly %v", keys, want)
		}
	}
}

// TestOpenH264Allocs: steady-state Encode allocates only Packet.Data (plus
// the packet slice) — ≤ 2 allocs per call.
func TestOpenH264Allocs(t *testing.T) {
	enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferOpenH264})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()

	const w, h = 320, 240
	frames := []Frame{
		{Width: w, Height: h, Stride: w, PTS: 0, Data: bytes.Repeat([]byte{0x80}, w*h*3/2)},
		{Width: w, Height: h, Stride: w, PTS: 1, Data: gradientNV12(w, h, w)},
	}
	for i := 0; i < 10; i++ { // warm-up: settle buffers and capacities
		if _, err := enc.Encode(frames[i%2]); err != nil {
			t.Fatalf("warm-up frame %d: %v", i, err)
		}
	}
	allocs := testing.AllocsPerRun(10, func() {
		if _, err := enc.Encode(frames[0]); err != nil {
			t.Errorf("Encode: %v", err)
		}
	})
	if allocs > 2 {
		t.Fatalf("steady-state Encode allocs=%v, want ≤ 2", allocs)
	}
}

// closeEncoder is a failing-encode stub MFT for the policy seams.
type stubMFT struct {
	encodeErr error
	encodes   int
	closed    bool
}

func (s *stubMFT) Encode(f Frame) ([]Packet, error) {
	s.encodes++
	if s.encodeErr != nil {
		return nil, s.encodeErr
	}
	return []Packet{{Keyframe: s.encodes == 1, PTS: f.PTS, Data: []byte{0, 0, 0, 1, 0x67}}}, nil
}
func (s *stubMFT) Close() error { s.closed = true; return nil }
func (s *stubMFT) Backend() string {
	if s.closed {
		return "none"
	}
	return "software"
}

// TestAutoPrefersWorkingMFT: "" and "auto" never yield ErrNoEncoder where
// either backend works. On a machine with a registered software MFT the
// trial must pass and auto must hand out the MFT — a fallback here means
// the trial false-negatives on healthy machines (the P0 regression this
// test guards; run it on a machine whose MFT passes a live encode, e.g.
// via TestSoftwareMFTEncodeLive).
func TestAutoPrefersWorkingMFT(t *testing.T) {
	resetPolicySeams(t) // leave the verdict cache clean for later tests

	// The machine's capability, captured at process boot (see bootProbe):
	// run-time probes after in-process MF work are unreliable.
	software := bootProbe.Software

	for _, prefer := range []string{"", PreferAuto} {
		enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: prefer})
		if err != nil {
			if errors.Is(err, ErrNoEncoder) {
				t.Fatalf("PreferBackend=%q: ErrNoEncoder although both backends are available", prefer)
			}
			t.Fatalf("PreferBackend=%q: %v", prefer, err)
		}
		if software {
			if b := enc.Backend(); b != "software" {
				t.Fatalf("PreferBackend=%q: Backend %q, want software (trial must pass on a healthy MFT)", prefer, b)
			}
		} else if b := enc.Backend(); b != "openh264" {
			t.Fatalf("PreferBackend=%q: no MFT registered, Backend %q, want openh264", prefer, b)
		}
		enc.Close()
	}
}
