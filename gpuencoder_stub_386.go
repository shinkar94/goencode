//go:build windows && 386

package goencode

import "unsafe"

// gpuBuildTarget is the windows/386 answer of the GPU seam: the GPU
// zero-copy path requires the amd64-only D3D11/VideoProcessor surface (the
// lab discipline and the syscall surface it needs were proven on 64-bit;
// the 386 tablet stays on the software path, exactly like the system-memory
// hardware backend). The constructor validates its arguments first (see
// NewGPUEncoder), then this stub answers honestly — a
// HardwareUnavailableError, no attach attempt, no panic.
func gpuBuildTarget(opts Options, device unsafe.Pointer) (GPUEncoder, error) {
	return nil, &HardwareUnavailableError{
		Probe:  Probe(),
		Detail: "the GPU zero-copy encoder requires windows/amd64 (windows/386 keeps the software path)",
	}
}
