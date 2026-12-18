//go:build windows && (386 || amd64)

package goencode

// Sentinel/unit tests for the GPU zero-copy seam: constructor validation,
// the color-space parameterization and the construction seam wiring run
// without COM in the plain test process (the hwBuild injection precedent).
// The arch-specific and live tests live in the per-arch files.

import (
	"errors"
	"strings"
	"testing"
	"unsafe"
)

// fakeGPUDeviceStorage backs the fake device pointer: a safe, addressable,
// non-nil stand-in — the device flows through NewGPUEncoder unexamined
// (owner layer rule), so an opaque safe pointer proves the wiring without
// any COM.
var fakeGPUDeviceStorage = [16]byte{}

var fakeGPUDevice = unsafe.Pointer(&fakeGPUDeviceStorage[0])

// TestGPUColorSpaceKnobPinned pins the color-space seam: the zero value is
// the proven BT.601 studio default and maps to the hw-mft-lab
// vpColorSpace601Studio VP bits (1<<4 — Nominal_Range studio, BT.601
// matrix); unknown values are rejected with the Phase B+ hook named.
func TestGPUColorSpaceKnobPinned(t *testing.T) {
	var zero ColorSpace
	if zero != ColorSpaceBT601Studio {
		t.Fatalf("the zero ColorSpace = %d, want ColorSpaceBT601Studio (%d)", int(zero), int(ColorSpaceBT601Studio))
	}
	bits, err := ColorSpaceBT601Studio.vpColorSpaceBits()
	if err != nil {
		t.Fatalf("vpColorSpaceBits(default): %v", err)
	}
	if bits != 1<<4 {
		t.Fatalf("vpColorSpaceBits(BT601Studio) = %#x, want 0x10 (D3D11_VIDEO_PROCESSOR_COLOR_SPACE: BT.601 matrix, studio range)", bits)
	}
	for _, c := range []ColorSpace{1, 2, 16, -1, 99} {
		bits, err := c.vpColorSpaceBits()
		if err == nil {
			t.Fatalf("vpColorSpaceBits(%d) = %#x, want an error (no HDR/2020 branch in v0.5.0)", int(c), bits)
		}
		if !strings.Contains(err.Error(), "Phase B+") {
			t.Errorf("vpColorSpaceBits(%d) err = %v, want the Phase B+ hook named", int(c), err)
		}
	}
}

// TestNewGPUEncoderValidatesBeforeBuild pins the constructor validation
// order: nil device, dimensions and the color-space knob all fail BEFORE
// the construction seam fires (injected to explode).
func TestNewGPUEncoderValidatesBeforeBuild(t *testing.T) {
	buildCalls := 0
	old := gpuBuild
	gpuBuild = func(opts Options, device unsafe.Pointer) (GPUEncoder, error) {
		buildCalls++
		return nil, errors.New("injected: gpu build must not be reached")
	}
	t.Cleanup(func() { gpuBuild = old })

	if _, err := NewGPUEncoder(Options{Width: 320, Height: 240}, nil); err == nil || !strings.Contains(err.Error(), "non-nil ID3D11Device") {
		t.Errorf("nil device: err=%v, want the non-nil device requirement", err)
	}
	if _, err := NewGPUEncoder(Options{Width: 0, Height: 240}, fakeGPUDevice); err == nil || !strings.Contains(err.Error(), "positive and even") {
		t.Errorf("zero width: err=%v, want the even-dimensions error", err)
	}
	if _, err := NewGPUEncoder(Options{Width: 321, Height: 240}, fakeGPUDevice); err == nil || !strings.Contains(err.Error(), "positive and even") {
		t.Errorf("odd width: err=%v, want the even-dimensions error", err)
	}
	if _, err := NewGPUEncoder(Options{Width: 320, Height: 240, ColorSpace: ColorSpace(7)}, fakeGPUDevice); err == nil || !strings.Contains(err.Error(), "unsupported ColorSpace") {
		t.Errorf("unknown color space: err=%v, want the unsupported-knob error", err)
	}
	if buildCalls != 0 {
		t.Fatalf("gpuBuild calls = %d after failed validation, want 0 (validation precedes any construction)", buildCalls)
	}
}

// gpuTestEncoder is the compile-time proof the seam wiring test needs: a
// GPUEncoder stand-in that records what it was built with.
type gpuTestEncoder struct {
	fakeEncoder
	encoded bool
}

func (e *gpuTestEncoder) EncodeTexture(f TextureFrame) ([]Packet, error) {
	e.encoded = true
	return nil, nil
}

var _ GPUEncoder = (*gpuTestEncoder)(nil)

// TestNewGPUEncoderSeamWiring: the constructor validates, then hands the
// ORIGINAL opaque device pointer and options to the gpuBuild seam
// unchanged (owner layer rule — the device flows through unexamined).
func TestNewGPUEncoderSeamWiring(t *testing.T) {
	gotDevice := unsafe.Pointer(nil)
	gotOpts := Options{}
	old := gpuBuild
	gpuBuild = func(opts Options, device unsafe.Pointer) (GPUEncoder, error) {
		gotDevice = device
		gotOpts = opts
		return &gpuTestEncoder{}, nil
	}
	t.Cleanup(func() { gpuBuild = old })

	opts := Options{Width: 320, Height: 240, Framerate: 60, LowLatency: true}
	enc, err := NewGPUEncoder(opts, fakeGPUDevice)
	if err != nil {
		t.Fatalf("NewGPUEncoder: %v", err)
	}
	if gotDevice != fakeGPUDevice {
		t.Fatalf("gpuBuild device = %v, want the original pointer unexamined", gotDevice)
	}
	if gotOpts.Width != 320 || gotOpts.Framerate != 60 || !gotOpts.LowLatency {
		t.Fatalf("gpuBuild opts = %+v, want the constructor options verbatim", gotOpts)
	}
	if _, err := enc.EncodeTexture(TextureFrame{PTS: 1}); err != nil {
		t.Fatalf("EncodeTexture over the injected encoder: %v", err)
	}
}
