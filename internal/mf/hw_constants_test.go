//go:build windows && (386 || amd64)

package mf

import "testing"

// TestHWBackendConstantsPinned pins the constants the v0.4.0 hardware
// backend added to the mf layer, ported from the hw-mft-lab pinning tests
// (SDK 10.0.22621.0). Every value here guards against the v0.3.2
// transcription-bug class: a wrong GUID/flag/hr silently matches nothing.
func TestHWBackendConstantsPinned(t *testing.T) {
	if FlagHardware != 0x00000004 {
		t.Errorf("FlagHardware = %#x, want 0x4 (mfapi.h MFT_ENUM_FLAG_HARDWARE)", FlagHardware)
	}
	if MFTMessageSetD3DManager != 0x2 {
		t.Errorf("MFTMessageSetD3DManager = %#x, want 0x2 (mftransform.h:167)", MFTMessageSetD3DManager)
	}
	if MFETransformStreamChange != 0xC00D6D61 {
		// uint32: the HRESULT overflows int on windows/386.
		t.Errorf("MFETransformStreamChange = %#x, want 0xC00D6D61 (MF_E_TRANSFORM_STREAM_CHANGE)", uint32(MFETransformStreamChange))
	}
	if OutputStreamProvidesSamples != 0x100 {
		t.Errorf("OutputStreamProvidesSamples = %#x, want 0x100 (mftransform.h:132)", OutputStreamProvidesSamples)
	}
	// MFT_FRIENDLY_NAME_Attribute, mftransform.h:1300.
	wantName := "{314FFBAE-5B41-4C95-9C19-4E7D586FACE3}"
	if got := MFTFriendlyName.String(); got != wantName {
		t.Errorf("MFTFriendlyName = %s, want %s", got, wantName)
	}
	// IID_IMF2DBuffer, mfobjects.h (the hw-mft-lab proven value — 2D
	// buffers lock via Lock2D; a plain IMFMediaBuffer::Lock yields
	// nothing on them).
	want2D := "{7DC9D5F9-9ED9-44EC-9BBF-0600BB589FBB}"
	if got := IIDIMF2DBuffer.String(); got != want2D {
		t.Errorf("IIDIMF2DBuffer = %s, want %s", got, want2D)
	}
	// IMFAttributes::GetString slot (declaration order: GetItem=3 ...
	// GetStringLength=11, GetString=12) — the activation friendly-name
	// read depends on it.
	if slotAttrsGetString != 12 {
		t.Errorf("slotAttrsGetString = %d, want 12", slotAttrsGetString)
	}
	// IMF2DBuffer slots (IUnknown 0-2, then Lock2D, Unlock2D,
	// GetContiguousLength).
	if buf2dSlotLock2D != 3 || buf2dSlotUnlock2D != 4 || buf2dSlotGetContiguousLength != 5 {
		t.Errorf("IMF2DBuffer slots = %d/%d/%d, want 3/4/5", buf2dSlotLock2D, buf2dSlotUnlock2D, buf2dSlotGetContiguousLength)
	}
	// IMFDXGIDeviceManager::ResetDevice = 7 (mfobjects.h; the hw-mft-lab
	// pinned value) — the SET_D3D_MANAGER handshake depends on it.
	if managerSlotResetDevice != 7 {
		t.Errorf("managerSlotResetDevice = %d, want 7", managerSlotResetDevice)
	}
}
