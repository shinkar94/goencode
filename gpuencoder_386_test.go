//go:build windows && 386

package goencode

import (
	"errors"
	"strings"
	"testing"
	"unsafe"
)

// TestGPUEncoderStubUnavailableOn386: the GPU seam answers honestly on 386
// — a HardwareUnavailableError, no attach attempt, no panic (the hwProbe
// 386 stub precedent). Validation still runs first (mirrored from the
// shared tests; pinned here for the arch).
func TestGPUEncoderStubUnavailableOn386(t *testing.T) {
	var storage [16]byte
	dev := unsafe.Pointer(&storage[0]) // safe non-nil opaque stand-in
	if _, err := NewGPUEncoder(Options{Width: 320, Height: 240}, nil); err == nil || !strings.Contains(err.Error(), "non-nil ID3D11Device") {
		t.Errorf("nil device: err=%v, want the non-nil device requirement", err)
	}
	_, err := NewGPUEncoder(Options{Width: 320, Height: 240}, dev)
	var hue *HardwareUnavailableError
	if !errors.As(err, &hue) {
		t.Fatalf("err = %T (%v), want *HardwareUnavailableError", err, err)
	}
	if !strings.Contains(hue.Detail, "amd64") {
		t.Errorf("Detail = %q, want the amd64-only explanation", hue.Detail)
	}
}
