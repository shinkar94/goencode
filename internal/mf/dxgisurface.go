//go:build windows && (386 || amd64)

package mf

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

// procMFCreateDXGISurfaceBuffer wraps DXGI surfaces into IMFMediaBuffers —
// the zero-copy sample construction for D3D-aware transforms (the
// hw-mft-lab dxgi input mode discipline).
var procMFCreateDXGISurfaceBuffer = mfplat.NewProc("MFCreateDXGISurfaceBuffer")

// CreateDXGISurfaceBuffer wraps a DXGI surface resource into an
// IMFMediaBuffer (mfapi.h MFCreateDXGISurfaceBuffer(riid, punkSurface,
// dwSubresource, fBottomUp)). iid names the surface interface (the GPU
// path passes IID_ID3D11Texture2D); the returned buffer holds its own
// reference to the surface — the caller keeps its own reference alive until
// after ProcessInput (release-after-submit, hw-mft-lab Phase B0 discipline)
// and releases it separately. bottomUp=false keeps the top-down row order
// the VideoProcessor produces. Returns the raw buffer pointer plus the
// HRESULT; the caller releases the pointer with Release.
func CreateDXGISurfaceBuffer(iid *windows.GUID, surf unsafe.Pointer, subresource uint32, bottomUp bool) (unsafe.Pointer, uintptr) {
	var p unsafe.Pointer
	r, _, _ := procMFCreateDXGISurfaceBuffer.Call(
		uintptr(unsafe.Pointer(iid)),
		uintptr(surf),
		uintptr(subresource),
		boolToUintptr(bottomUp),
		uintptr(unsafe.Pointer(&p)))
	return p, r
}

func boolToUintptr(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}
