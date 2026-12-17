//go:build windows && amd64

package goencode

import (
	"strings"
	"testing"

	"github.com/shinkar94/goencode/internal/d3d"
	"github.com/shinkar94/goencode/internal/mf"
)

// TestHWAdapterOrdering pins the attach attempt order: vendor-matched
// adapters first (factory order), then foreign adapters with the primary
// (desktop-attached) one LAST — a failed foreign-adapter attach poisons the
// Intel QSV runtime per-process, so the first attach must be the matched
// one and the primary goes last in the documented fallback. Software
// adapters never attach.
func TestHWAdapterOrdering(t *testing.T) {
	adapters := []d3d.Adapter{
		{Description: "primary nvidia", VendorID: 0x10DE, LUID: d3d.LUID{Low: 1}, Primary: true},
		{Description: "intel igpu", VendorID: 0x8086, LUID: d3d.LUID{Low: 2}},
		{Description: "software renderer", VendorID: 0x1414, LUID: d3d.LUID{Low: 3}, IsSoftware: true},
		{Description: "secondary nvidia", VendorID: 0x10DE, LUID: d3d.LUID{Low: 4}},
		{Description: "amd dgpu", VendorID: 0x1002, LUID: d3d.LUID{Low: 5}},
	}
	luids := func(got []d3d.Adapter) []uint32 {
		out := make([]uint32, len(got))
		for i, a := range got {
			out[i] = a.LUID.Low
		}
		return out
	}

	// Intel MFT: matched adapter first, then foreign (primary last).
	got := orderAdapters(adapters, 0x8086)
	want := []uint32{2, 4, 5, 1}
	for i, w := range want {
		if got[i].LUID.Low != w {
			t.Fatalf("orderAdapters(intel) = %v, want %v (matched first, foreign next, primary last, no software)", luids(got), want)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("orderAdapters(intel) length %d, want %d", len(got), len(want))
	}

	// Unknown vendor: every real adapter, foreign-first-primary-last
	// (foreign adapters keep factory order).
	got = orderAdapters(adapters, 0)
	want = []uint32{2, 4, 5, 1}
	if len(got) != len(want) {
		t.Fatalf("orderAdapters(unknown) length %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].LUID.Low != w {
			t.Fatalf("orderAdapters(unknown) = %v, want %v", luids(got), want)
		}
	}

	// NVIDIA vendor: the two matched adapters keep factory order first,
	// then the foreign non-primary adapters (amd, intel).
	got = orderAdapters(adapters, 0x10DE)
	want = []uint32{1, 4, 2, 5}
	if len(got) != len(want) {
		t.Fatalf("orderAdapters(nvidia) length %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].LUID.Low != w {
			t.Fatalf("orderAdapters(nvidia) = %v, want %v", luids(got), want)
		}
	}
}

// TestHWConstantsPinned ports the hw-mft-lab pinning tests: every GUID,
// flag, message and HRESULT the hardware backend relies on is pinned to
// its SDK header value (a transcription error here silently matches
// nothing — the v0.3.2 category bug class).
func TestHWConstantsPinned(t *testing.T) {
	if mf.FlagHardware != 0x00000004 {
		t.Errorf("FlagHardware = %#x, want 0x4 (mfapi.h MFT_ENUM_FLAG_HARDWARE)", mf.FlagHardware)
	}
	// hw|async, the enumeration shape the hardware backend uses.
	if got := mf.FlagHardware | mf.FlagAsyncMFT; got != 0x6 {
		t.Errorf("FlagHardware|FlagAsyncMFT = %#x, want 0x6", got)
	}
	if mf.MFTMessageSetD3DManager != 0x2 {
		t.Errorf("MFTMessageSetD3DManager = %#x, want 0x2 (mftransform.h MFT_MESSAGE_SET_D3D_MANAGER)", mf.MFTMessageSetD3DManager)
	}
	if mf.MFETransformStreamChange != 0xC00D6D61 {
		t.Errorf("MFETransformStreamChange = %#x, want 0xC00D6D61 (MF_E_TRANSFORM_STREAM_CHANGE)", mf.MFETransformStreamChange)
	}
	if mf.MFETransformNeedMoreInput != 0xC00D6D72 {
		t.Errorf("MFETransformNeedMoreInput = %#x, want 0xC00D6D72", mf.MFETransformNeedMoreInput)
	}
	if mf.OutputStreamProvidesSamples != 0x100 {
		t.Errorf("OutputStreamProvidesSamples = %#x, want 0x100 (MFT_OUTPUT_STREAM_PROVIDES_SAMPLES)", mf.OutputStreamProvidesSamples)
	}

	// Category GUID, both directions (the v0.3.2 transcription-bug guard).
	wantCategory := guidFromParts(0xF79EAC7D, 0xE545, 0x4387, [8]byte{0xBD, 0xEE, 0xD6, 0x47, 0xD7, 0xBD, 0xE4, 0x2A})
	if mf.CategoryVideoEncoder != wantCategory || wantCategory != mf.CategoryVideoEncoder {
		t.Fatalf("category GUID drifted: %s", mf.CategoryVideoEncoder.String())
	}
	// MFT_FRIENDLY_NAME_Attribute (mftransform.h:1300).
	wantName := guidFromParts(0x314FFBAE, 0x5B41, 0x4C95, [8]byte{0x9C, 0x19, 0x4E, 0x7D, 0x58, 0x6F, 0xAC, 0xE3})
	if mf.MFTFriendlyName != wantName || wantName != mf.MFTFriendlyName {
		t.Fatalf("MFTFriendlyName drifted: %s", mf.MFTFriendlyName.String())
	}
	// IID_IMF2DBuffer (mfobjects.h; the hw-mft-lab proven value).
	want2D := guidFromParts(0x7DC9D5F9, 0x9ED9, 0x44EC, [8]byte{0x9B, 0xBF, 0x06, 0x00, 0xBB, 0x58, 0x9F, 0xBB})
	if mf.IIDIMF2DBuffer != want2D || want2D != mf.IIDIMF2DBuffer {
		t.Fatalf("IIDIMF2DBuffer drifted: %s", mf.IIDIMF2DBuffer.String())
	}
}

// TestHWBackendInfoFields: the hardware BackendInfo renders the matched
// adapter facts without touching COM (a zero-COM hwMFT literal drives the
// method).
func TestHWBackendInfoFields(t *testing.T) {
	e := hwMFT{
		backend:     "hardware",
		vendor:      "intel",
		adapterLUID: uint64(0x0000C6E7)<<32 | 0x1234,
		mftName:     "Intel(R) Quick Sync Video H.264 Encoder MFT",
		devDesc:     "Intel(R) Iris(R) Xe Graphics",
	}
	var _ Informer = &e // compile-time: *hwMFT implements Informer
	if got := e.Backend(); got != "hardware" {
		t.Errorf("Backend() = %q, want hardware", got)
	}
	bi := e.BackendInfo()
	if bi.Backend != "hardware" || bi.Vendor != "intel" {
		t.Errorf("BackendInfo backend/vendor = %q/%q, want hardware/intel", bi.Backend, bi.Vendor)
	}
	if bi.AdapterLUID != uint64(0x0000C6E7)<<32|0x1234 {
		t.Errorf("BackendInfo.AdapterLUID = %#x", bi.AdapterLUID)
	}
	if !strings.Contains(bi.Detail, "Quick Sync") || !strings.Contains(bi.Detail, "0000C6E7-00001234") {
		t.Errorf("BackendInfo.Detail = %q, want the MFT name and the %08X-%08X LUID", bi.Detail, uint32(0x0000C6E7), uint32(0x1234))
	}
}
