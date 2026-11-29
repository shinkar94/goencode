//go:build windows && (386 || amd64)

package openh264

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"
)

func TestMain(m *testing.M) {
	// Redirect DLL extraction to a throwaway dir: tests never touch the
	// user's real %LOCALAPPDATA% and always start from a clean slate (the
	// cache integrity test plants garbage there first).
	dir, err := os.MkdirTemp("", "goencode-test-openh264")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("LOCALAPPDATA", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// TestOpenH264StructLayout pins the Go-side struct layout against
// per-arch tables: the amd64 values were measured in bench/openh264-lab,
// the 386 values follow the MSVC x86 ABI rules (4-byte pointers; Go
// places int64 fields 4-byte aligned while C puts long long at 8 — see
// structs_windows_386.go). A drift means the DLL reads and writes fields
// at offsets Go does not expect.
func TestOpenH264StructLayout(t *testing.T) {
	type check struct {
		name string
		got  uintptr
		want uintptr
	}
	checks := []check{
		{"SEncParamBase.size", unsafe.Sizeof(encParamBase{}), 24},
		{"SEncParamBase.iPicWidth", unsafe.Offsetof(encParamBase{}.iPicWidth), 4},
		{"SEncParamBase.fMaxFrameRate", unsafe.Offsetof(encParamBase{}.fMaxFrameRate), 20},
		{"OpenH264Version.size", unsafe.Sizeof(openh264Version{}), 16},
	}
	switch runtime.GOARCH {
	case "amd64":
		checks = append(checks,
			check{"SSourcePicture.size", unsafe.Sizeof(sourcePicture{}), 72},
			check{"SSourcePicture.iStride", unsafe.Offsetof(sourcePicture{}.iStride), 4},
			check{"SSourcePicture.pData", unsafe.Offsetof(sourcePicture{}.pData), 24},
			check{"SSourcePicture.iPicWidth", unsafe.Offsetof(sourcePicture{}.iPicWidth), 56},
			check{"SSourcePicture.uiTimeStamp", unsafe.Offsetof(sourcePicture{}.uiTimeStamp), 64},
			check{"SLayerBSInfo.size", unsafe.Sizeof(layerBSInfo{}), 40},
			check{"SLayerBSInfo.eFrameType", unsafe.Offsetof(layerBSInfo{}.eFrameType), 4},
			check{"SLayerBSInfo.uiLayerType", unsafe.Offsetof(layerBSInfo{}.uiLayerType), 8},
			check{"SLayerBSInfo.iNalCount", unsafe.Offsetof(layerBSInfo{}.iNalCount), 16},
			check{"SLayerBSInfo.pNalLengthInByte", unsafe.Offsetof(layerBSInfo{}.pNalLengthInByte), 24},
			check{"SLayerBSInfo.pBsBuf", unsafe.Offsetof(layerBSInfo{}.pBsBuf), 32},
			check{"SFrameBSInfo.size", unsafe.Sizeof(frameBSInfo{}), 5144},
			check{"SFrameBSInfo.sLayerInfo", unsafe.Offsetof(frameBSInfo{}.sLayerInfo), 8},
			check{"SFrameBSInfo.eFrameType", unsafe.Offsetof(frameBSInfo{}.eFrameType), 5128},
			check{"SFrameBSInfo.iFrameSizeInBytes", unsafe.Offsetof(frameBSInfo{}.iFrameSizeInBytes), 5132},
			check{"SFrameBSInfo.uiTimeStamp", unsafe.Offsetof(frameBSInfo{}.uiTimeStamp), 5136},
		)
	case "386":
		checks = append(checks,
			check{"SSourcePicture.size", unsafe.Sizeof(sourcePicture{}), 72},
			check{"SSourcePicture.iStride", unsafe.Offsetof(sourcePicture{}.iStride), 4},
			check{"SSourcePicture.pData", unsafe.Offsetof(sourcePicture{}.pData), 20},
			check{"SSourcePicture.iPicWidth", unsafe.Offsetof(sourcePicture{}.iPicWidth), 36},
			check{"SSourcePicture.uiTimeStamp", unsafe.Offsetof(sourcePicture{}.uiTimeStamp), 44},
			check{"SLayerBSInfo.size", unsafe.Sizeof(layerBSInfo{}), 28},
			check{"SLayerBSInfo.eFrameType", unsafe.Offsetof(layerBSInfo{}.eFrameType), 4},
			check{"SLayerBSInfo.uiLayerType", unsafe.Offsetof(layerBSInfo{}.uiLayerType), 8},
			check{"SLayerBSInfo.iNalCount", unsafe.Offsetof(layerBSInfo{}.iNalCount), 16},
			check{"SLayerBSInfo.pNalLengthInByte", unsafe.Offsetof(layerBSInfo{}.pNalLengthInByte), 20},
			check{"SLayerBSInfo.pBsBuf", unsafe.Offsetof(layerBSInfo{}.pBsBuf), 24},
			check{"SFrameBSInfo.size", unsafe.Sizeof(frameBSInfo{}), 4128},
			check{"SFrameBSInfo.sLayerInfo", unsafe.Offsetof(frameBSInfo{}.sLayerInfo), 4},
			check{"SFrameBSInfo.eFrameType", unsafe.Offsetof(frameBSInfo{}.eFrameType), 3588},
			check{"SFrameBSInfo.iFrameSizeInBytes", unsafe.Offsetof(frameBSInfo{}.iFrameSizeInBytes), 3592},
			check{"SFrameBSInfo.uiTimeStamp", unsafe.Offsetof(frameBSInfo{}.uiTimeStamp), 3596},
		)
	default:
		t.Skipf("no pinned table for GOARCH=%s", runtime.GOARCH)
	}
	bad := false
	for _, k := range checks {
		if k.got != k.want {
			t.Errorf("%-34s got=%-4d want=%-4d MISMATCH", k.name, k.got, k.want)
			bad = true
		}
	}
	if bad {
		t.Fatal("struct layout drift detected — DLL ABI assumptions broken")
	}
}

// TestOpenH264SourcePicture asserts the SSourcePicture the encoder feeds
// to EncodeFrame: the openh264 analogue of the MFT NV12-subtype test —
// verify what is FED, not what comes back.
func TestOpenH264SourcePicture(t *testing.T) {
	const w, h = 64, 32
	pic := &Picture{
		Y:        make([]byte, w*h),
		U:        make([]byte, w*h/4),
		V:        make([]byte, w*h/4),
		StrideY:  w,
		StrideUV: w / 2,
		PTSMS:    500,
	}
	sp := newSourcePicture(pic, w, h)

	if sp.iColorFormat != videoFormatI420 {
		t.Errorf("iColorFormat=%d, want videoFormatI420 (%d)", sp.iColorFormat, videoFormatI420)
	}
	if sp.iStride[0] != w || sp.iStride[1] != w/2 || sp.iStride[2] != w/2 {
		t.Errorf("iStride=%v, want [%d %d %d] (I420 strides w/w/2/2)",
			sp.iStride, w, w/2, w/2)
	}
	if sp.iPicWidth != w || sp.iPicHeight != h {
		t.Errorf("pic size %dx%d, want %dx%d", sp.iPicWidth, sp.iPicHeight, w, h)
	}
	// Plane pointers must reference exactly the planes we feed.
	if sp.pData[0] != unsafe.Pointer(&pic.Y[0]) ||
		sp.pData[1] != unsafe.Pointer(&pic.U[0]) ||
		sp.pData[2] != unsafe.Pointer(&pic.V[0]) {
		t.Fatalf("pData %v %v %v does not reference the fed planes",
			sp.pData[0], sp.pData[1], sp.pData[2])
	}
	// uiTimeStamp: real milliseconds where the field offset is verified
	// (amd64); pinned to 0 on 386 where the Go field may sit one dword off
	// the DLL's view (structs_windows_386.go).
	if runtime.GOARCH == "386" {
		if sp.uiTimeStamp != 0 {
			t.Errorf("386 uiTimeStamp=%d, want 0 (pinned)", sp.uiTimeStamp)
		}
	} else if sp.uiTimeStamp != 500 {
		t.Errorf("uiTimeStamp=%d, want 500", sp.uiTimeStamp)
	}
}

// TestOpenH264CacheIntegrity: garbage at the extraction path must not
// break construction — the loader detects the hash mismatch and rewrites
// the file from the embedded bytes. Must stay the only constructing test
// in this test binary so it runs before the DLL is extracted.
func TestOpenH264CacheIntegrity(t *testing.T) {
	path := dllPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("garbage, definitely not a DLL"), 0o644); err != nil {
		t.Fatal(err)
	}

	enc, err := New(Options{Width: 320, Height: 240, BitrateBps: 300000})
	if err != nil {
		t.Fatalf("New with garbage at the extraction path: %v", err)
	}
	defer enc.Close()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("extraction file gone: %v", err)
	}
	got := sha256.Sum256(data)
	if hex.EncodeToString(got[:]) != dllSHA256 {
		t.Fatalf("extraction file not replaced with the hash-valid DLL (sha256 %s)", hex.EncodeToString(got[:]))
	}
}
