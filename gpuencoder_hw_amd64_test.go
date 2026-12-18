//go:build windows && amd64

package goencode

import (
	"strings"
	"testing"

	"github.com/shinkar94/goencode/internal/d3d"
	"github.com/shinkar94/goencode/internal/mf"
)

// TestGPUConstantsPinned pins every constant the GPU zero-copy path relies
// on to its SDK header value (the v0.4.0 transcription-bug guard class — a
// wrong slot or GUID here silently corrupts the wrong object). Values from
// the hw-mft-lab d3d.go tables (SDK 10.0.22621.0) and the dxgi.h/d3d11.h
// DEFINE_GUID lines.
func TestGPUConstantsPinned(t *testing.T) {
	// DXGI formats / D3D11 flags.
	if d3d.FormatB8G8R8A8UNORM != 87 {
		t.Errorf("FormatB8G8R8A8UNORM = %d, want 87 (DXGI_FORMAT_B8G8R8A8_UNORM)", d3d.FormatB8G8R8A8UNORM)
	}
	if d3d.FormatNV12 != 103 {
		t.Errorf("FormatNV12 = %d, want 103 (DXGI_FORMAT_NV12)", d3d.FormatNV12)
	}
	if d3d.BindShaderResource != 0x8 || d3d.BindRenderTarget != 0x20 {
		t.Errorf("bind flags = %#x/%#x, want 0x8/0x20 (D3D11_BIND_SHADER_RESOURCE/RENDER_TARGET)",
			d3d.BindShaderResource, d3d.BindRenderTarget)
	}
	// VP color-space bits: BT.601 matrix, studio range (hw-mft-lab
	// vpColorSpace601Studio) — the value the public ColorSpaceBT601Studio
	// maps to.
	if d3d.VPColorSpace601Studio != 1<<4 {
		t.Errorf("VPColorSpace601Studio = %#x, want 0x10", d3d.VPColorSpace601Studio)
	}
	// D3D11 device/context slots.
	if d3d.SlotCreateTexture2D != 5 || d3d.SlotGetImmediateContext != 40 {
		t.Errorf("device slots = %d/%d, want 5/40", d3d.SlotCreateTexture2D, d3d.SlotGetImmediateContext)
	}
	if d3d.SlotCtxMap != 14 || d3d.SlotCtxUnmap != 15 || d3d.SlotCtxCopyResource != 47 ||
		d3d.SlotCtxUpdateSubresource != 48 || d3d.SlotCtxFlush != 111 {
		t.Errorf("context slots drifted: map/unmap/copy/update/flush = %d/%d/%d/%d/%d",
			d3d.SlotCtxMap, d3d.SlotCtxUnmap, d3d.SlotCtxCopyResource, d3d.SlotCtxUpdateSubresource, d3d.SlotCtxFlush)
	}
	// Video device/context slots.
	if d3d.SlotCreateVideoProcessor != 4 || d3d.SlotCreateVPInputView != 8 ||
		d3d.SlotCreateVPOutputView != 9 || d3d.SlotCreateVPEnumerator != 10 {
		t.Errorf("video device slots drifted: %d/%d/%d/%d, want 4/8/9/10",
			d3d.SlotCreateVideoProcessor, d3d.SlotCreateVPInputView, d3d.SlotCreateVPOutputView, d3d.SlotCreateVPEnumerator)
	}
	if d3d.SlotSetOutputColorSpace != 15 || d3d.SlotSetStreamColorSpace != 28 ||
		d3d.SlotSetStreamSourceRect != 30 || d3d.SlotSetStreamDestRect != 31 || d3d.SlotVideoProcessorBlt != 53 {
		t.Errorf("video context slots drifted: %d/%d/%d/%d/%d, want 15/28/30/31/53",
			d3d.SlotSetOutputColorSpace, d3d.SlotSetStreamColorSpace, d3d.SlotSetStreamSourceRect, d3d.SlotSetStreamDestRect, d3d.SlotVideoProcessorBlt)
	}
	if d3d.SlotDXGIDeviceGetAdapter != 7 {
		t.Errorf("SlotDXGIDeviceGetAdapter = %d, want 7 (IUnknown 0-2 + IDXGIObject 3-6 + GetAdapter)", d3d.SlotDXGIDeviceGetAdapter)
	}

	// IID_ID3D11Texture2D (d3d11.h; the MFCreateDXGISurfaceBuffer surface
	// IID) and the video views — the hw-mft-lab proven values.
	wantTex2D := guidFromParts(0x6F15AAF2, 0xD208, 0x4E89, [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C})
	if d3d.IIDID3D11Texture2D != wantTex2D {
		t.Fatalf("IIDID3D11Texture2D drifted: %s", d3d.IIDID3D11Texture2D.String())
	}
	// IID_IDXGIDevice — the SDK dxgi.h:3118 value. The transcribed
	// {54ec77fa-1377-4426-8d32-0a2c0e5d3c8e} matches NO interface
	// (E_NOINTERFACE everywhere, confirmed live 2026-12-18); the true value
	// is the device->adapter probe route.
	wantDXGIDevice := guidFromParts(0x54EC77FA, 0x1377, 0x44E6, [8]byte{0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C})
	if d3d.IIDXGIDevice != wantDXGIDevice {
		t.Fatalf("IID_IDXGIDevice drifted: %s (want 54ec77fa-1377-44e6-8c32-88fd5f44c84c)", d3d.IIDXGIDevice.String())
	}
	wantVideoDevice := guidFromParts(0x10EC4D5B, 0x975A, 0x4689, [8]byte{0xB9, 0xE4, 0xD0, 0xAA, 0xC3, 0x0F, 0xE3, 0x33})
	if d3d.IIDID3D11VideoDevice != wantVideoDevice {
		t.Fatalf("IID_ID3D11VideoDevice drifted: %s", d3d.IIDID3D11VideoDevice.String())
	}
	wantVideoContext := guidFromParts(0x61F21C45, 0x3C0E, 0x4A74, [8]byte{0x9C, 0xEA, 0x67, 0x10, 0x0D, 0x9A, 0xD5, 0xE4})
	if d3d.IIDID3D11VideoContext != wantVideoContext {
		t.Fatalf("IID_ID3D11VideoContext drifted: %s", d3d.IIDID3D11VideoContext.String())
	}
	_ = mf.VideoFormatNV12 // keep the mf import tied to the pinning contract
}

// TestGPUCandidateQualifies pins the vendor-match selection against the
// caller device's adapter: Store extensions never qualify, unknown vendors
// never qualify, mismatched vendors never qualify — only the exact
// vendor match may attach, and it is the FIRST attach (no LUID shopping).
func TestGPUCandidateQualifies(t *testing.T) {
	cases := []struct {
		name          string
		adapterVendor uint32
		wantVendor    uint32
		wantOK        bool
	}{
		{"NVIDIA H.264 Encoder MFT", 0x10DE, 0x10DE, true}, // NVIDIA capture device -> NVIDIA MFT
		{"Intel(R) Quick Sync Video H.264 Encoder MFT", 0x8086, 0x8086, true},
		{"AMD MFT H264 Encoder", 0x1002, 0x1002, true},
		// Foreign adapters: never attach (the first attach must be right).
		{"NVIDIA H.264 Encoder MFT", 0x8086, 0, false},
		{"Intel(R) Quick Sync Video H.264 Encoder MFT", 0x10DE, 0, false},
		// Unknown vendor name: cannot be matched — never attach.
		{"Qualcomm Encoder MFT", 0x10DE, 0, false},
		{"Qualcomm Encoder MFT", 0, 0, false},
		// Store codec extensions: never activated at all.
		{"Microsoft VP9 Video Extension Encoder- MFT", 0x10DE, 0, false},
		{"Microsoft AVC DX12 Encoder", 0x10DE, 0, false},
	}
	for _, c := range cases {
		v, ok := gpuCandidateQualifies(c.name, c.adapterVendor)
		if ok != c.wantOK || v != c.wantVendor {
			t.Errorf("gpuCandidateQualifies(%q, adapter 0x%04X) = (0x%04X, %v), want (0x%04X, %v)",
				c.name, c.adapterVendor, v, ok, c.wantVendor, c.wantOK)
		}
	}
}

// TestGPUEncoderBackendInfoGPU: the GPU BackendInfo carries the hardware
// facts plus the zero-copy marker (a zero-COM gpuEncoder literal drives the
// method).
func TestGPUEncoderBackendInfoGPU(t *testing.T) {
	hw := &hwMFT{
		backend:     "hardware",
		vendor:      "nvidia",
		adapterLUID: uint64(0x0001E7E9),
		mftName:     "NVIDIA H.264 Encoder MFT",
		devDesc:     "NVIDIA GeForce RTX 5060 Ti",
	}
	e := gpuEncoder{hwMFT: hw}
	var _ Informer = &e // compile-time: *gpuEncoder implements Informer
	var _ GPUEncoder = &e
	if got := e.Backend(); got != "hardware" {
		t.Errorf("Backend() = %q, want hardware (the GPU path is a hardware backend)", got)
	}
	bi := e.BackendInfo()
	if bi.Backend != "hardware" || bi.Vendor != "nvidia" {
		t.Errorf("BackendInfo backend/vendor = %q/%q, want hardware/nvidia", bi.Backend, bi.Vendor)
	}
	if bi.AdapterLUID != 0x0001E7E9 {
		t.Errorf("BackendInfo.AdapterLUID = %#x, want 0x1e7e9 (the CALLER adapter)", bi.AdapterLUID)
	}
	if !strings.Contains(bi.Detail, "GPU zero-copy") || !strings.Contains(bi.Detail, "RTX 5060 Ti") {
		t.Errorf("BackendInfo.Detail = %q, want the zero-copy marker and the adapter description", bi.Detail)
	}
}
