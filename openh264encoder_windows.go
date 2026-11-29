//go:build windows && (386 || amd64)

package goencode

import (
	"errors"
	"runtime"
	"sync"

	"github.com/shinkar94/goencode/internal/openh264"
)

// openh264Encoder is the fallback backend: the Cisco openh264 2.4.0 DLL
// (bundled, extracted and hash-verified by internal/openh264) fed with
// I420 planes split out of the pipeline's NV12 frames. In this
// configuration openh264 has no B-frames, so the low-latency contract
// holds: one packet per frame, starting at frame 0 — no MFT-style
// warm-up. BitrateKbps is honored like the MFT path; LowLatency needs no
// option (nothing to disable). GopSeconds=0 maps to the openh264 default
// IDR interval of 30 frames (1s at 30fps).
type openh264Encoder struct {
	mu  sync.Mutex
	enc *openh264.Encoder
	fps int64

	w, h    int
	y, u, v []byte // persistent I420 planes; y aliases Frame.Data when Stride==Width
	pic     openh264.Picture
	bs      []byte // persistent Annex-B scratch

	closed bool
}

// newOpenH264 constructs the openh264 backend. The bitrate default
// mirrors the MFT path (~0.07 bpp — the MFT rejects output types without
// MF_MT_AVG_BITRATE and openh264 matches its default).
func newOpenH264(opts Options) (Encoder, error) {
	fps := int64(opts.Framerate)
	if fps <= 0 {
		fps = 30
	}
	bitrate := opts.BitrateKbps
	if bitrate <= 0 {
		bitrate = opts.Width * opts.Height * int(fps) * 7 / 100_000
		if bitrate < 1 {
			bitrate = 1
		}
	}
	enc, err := openh264.New(openh264.Options{
		Width:      opts.Width,
		Height:     opts.Height,
		Framerate:  int(fps),
		BitrateBps: bitrate * 1000,
		// GopSeconds=0 → 0 → openh264 default IDR interval 30 frames.
		GopFrames: opts.GopSeconds * int(fps),
	})
	if err != nil {
		return nil, err
	}
	e := &openh264Encoder{
		enc: enc,
		fps: fps,
		w:   opts.Width,
		h:   opts.Height,
		y:   make([]byte, opts.Width*opts.Height),
		u:   make([]byte, opts.Width/2*opts.Height/2),
		v:   make([]byte, opts.Width/2*opts.Height/2),
		bs:  make([]byte, 0, 1<<16),
	}
	return e, nil
}

// Encode implements Encoder: NV12 in, at most one Annex-B packet out (a
// skip frame yields no packets). Steady state allocates only the returned
// packet payload (Packet.Data); the conversion buffers and the bitstream
// scratch are persistent and sized at construction.
func (e *openh264Encoder) Encode(f Frame) ([]Packet, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, errors.New("goencode: encoder closed")
	}
	if len(f.Data) < f.Stride*f.Height+f.Stride*(f.Height/2) {
		return nil, errors.New("goencode: NV12 buffer too small")
	}
	// TODO(v0.2.1): reject Stride < Width explicitly (currently malformed
	// input produces overlapping rows instead of an error).
	if f.Width != e.w || f.Height != e.h {
		return nil, errors.New("goencode: frame size does not match the encoder")
	}

	e.convertNV12(&e.pic, f)
	bs, keyframe, err := e.enc.EncodeFrame(&e.pic, e.bs[:0])
	e.bs = bs
	runtime.KeepAlive(f.Data)
	if err != nil {
		return nil, err
	}
	if len(bs) == 0 {
		return nil, nil // skip frame
	}
	p := Packet{Data: make([]byte, len(bs)), Keyframe: keyframe, PTS: f.PTS}
	copy(p.Data, bs)
	return []Packet{p}, nil
}

// convertNV12 fills pic.Y/U/V from one NV12 frame. Y aliases f.Data when
// Stride==Width and is row-copied into the persistent plane otherwise; UV
// is always deinterleaved into the persistent w/2 × h/2 planes. Scalar,
// zero-alloc.
func (e *openh264Encoder) convertNV12(pic *openh264.Picture, f Frame) {
	w, h := e.w, e.h
	pic.StrideY = w
	pic.StrideUV = w / 2 // I420 strides: w / w / 2 / 2
	if f.Stride == w {
		pic.Y = f.Data[: w*h : w*h]
	} else {
		for r := 0; r < h; r++ {
			copy(e.y[r*w:(r+1)*w], f.Data[r*f.Stride:r*f.Stride+w])
		}
		pic.Y = e.y
	}
	u, v := e.u, e.v
	cw := w / 2
	src := f.Data[f.Stride*h:]
	for r := 0; r < h/2; r++ {
		row := src[r*f.Stride:]
		du := u[r*cw : r*cw+cw]
		dv := v[r*cw : r*cw+cw]
		for x := 0; x < cw; x++ {
			du[x] = row[2*x]
			dv[x] = row[2*x+1]
		}
	}
	pic.U = u
	pic.V = v
	pic.PTSMS = f.PTS * 1000 / e.fps
}

// Close implements Encoder. Idempotent.
func (e *openh264Encoder) Close() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	return e.enc.Close()
}

// Backend implements Encoder.
func (e *openh264Encoder) Backend() string { return "openh264" }
