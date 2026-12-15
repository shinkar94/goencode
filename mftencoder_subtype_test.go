//go:build windows && (386 || amd64)

package goencode

import (
	"strings"
	"testing"

	"github.com/shinkar94/goencode/internal/mf"
)

// Regression guard for the Frame contract: the MFT input media type must
// declare NV12 (packed, interleaved UV) — the exact layout every caller
// feeds via Frame.Data. Declaring IYUV (planar I420) instead made the MFT
// read the NV12 buffer as separate planes: luma survived, chroma scrambled
// (monochrome/green artifacts; the v0.1.1 chroma corruption, fixed in
// v0.1.2). This test fails on the pre-fix code and passes post-fix.
func TestSoftwareMFTInputSubtypeNV12(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	enc, err := NewEncoder(Options{Width: 320, Height: 240})
	if err != nil {
		// Some machines block MFT output production — a machine limitation,
		// not a package bug (see the lab journal).
		if strings.Contains(err.Error(), "0x80004005") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()

	e, ok := enc.(*softwareMFT)
	if !ok {
		t.Fatalf("backend %q is not the software MFT", enc.Backend())
	}
	inMT, err := e.t.GetInputCurrentType(0)
	if err != nil {
		t.Fatalf("GetInputCurrentType: %v", err)
	}
	defer inMT.Release()
	sub, err := inMT.GetGUID(&mf.MTSubtype)
	if err != nil {
		t.Fatalf("GetGUID(MF_MT_SUBTYPE): %v", err)
	}
	if sub != mf.VideoFormatNV12 {
		t.Fatalf("declared MFT input subtype %s, want NV12 (Frame contract feeds packed NV12)", &sub)
	}
}

// The committed output type must carry MF_MT_MPEG2_PROFILE as a real
// VT_UI4 attribute with eAVEncH264VProfile_Base (66). The pre-0.3.2 code
// wrote it as a packed UI64 (SetUINT64), a type the MFT never reads, so
// the encoder silently produced its default High profile instead.
func TestSoftwareMFTOutputProfileBaseline(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	e := newTestEncoder(t)
	defer e.Close()
	outMT, err := e.t.GetOutputCurrentType(0)
	if err != nil {
		t.Fatalf("GetOutputCurrentType: %v", err)
	}
	defer outMT.Release()
	profile, err := outMT.GetUINT32(&mf.MTMpeg2Profile)
	if err != nil {
		t.Fatalf("GetUINT32(MF_MT_MPEG2_PROFILE): %v", err)
	}
	if profile != h264ProfileBaseline {
		t.Fatalf("output profile %d, want %d (Baseline)", profile, h264ProfileBaseline)
	}
}

// Options.LowLatency must reach the MFT: the encoder's ICodecAPI view
// reports CODECAPI_AVLowLatencyMode = VT_BOOL TRUE after construction.
func TestSoftwareMFTLowLatencyMode(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	enc, err := NewEncoder(Options{Width: 320, Height: 240, LowLatency: true})
	if err != nil {
		// Some machines block MFT output production — a machine limitation,
		// not a package bug (see the lab journal).
		if strings.Contains(err.Error(), "0x80004005") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()

	e, ok := enc.(*softwareMFT)
	if !ok {
		t.Fatalf("backend %q is not the software MFT", enc.Backend())
	}
	capi, qhr := e.t.CodecAPI()
	if qhr != 0 {
		t.Fatalf("QueryInterface(ICodecAPI): hr=0x%08x", qhr)
	}
	defer capi.Release()
	if sup := capi.IsSupported(&mf.CODECAPIAVLowLatencyMode); sup != 0 {
		t.Fatalf("IsSupported(CODECAPI_AVLowLatencyMode): hr=0x%08x, want S_OK", sup)
	}
	vt, val, ghr := capi.GetLowLatencyMode()
	if ghr != 0 {
		t.Fatalf("GetValue(CODECAPI_AVLowLatencyMode): hr=0x%08x", ghr)
	}
	if vt != mf.VTBool || val != mf.VariantTrue {
		t.Fatalf("AVLowLatencyMode readback vt=%d val=0x%04x, want VT_BOOL TRUE", vt, val)
	}
}
