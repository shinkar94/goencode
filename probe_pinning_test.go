//go:build windows && (386 || amd64)

package goencode

import (
	"testing"

	"github.com/shinkar94/goencode/internal/mf"
)

// TestCategoryVideoEncoderPinned pins the MFTEnumEx category GUID used by
// Probe()/countEncoders to the SDK literal MF_CATEGORY_VIDEO_ENCODER
// (mfobjects.h), in both directions. A transcription error here matches no
// registered category — every enumeration silently comes back empty and
// the probe reports no hardware encoder on any machine (v0.3.2 and
// earlier).
func TestCategoryVideoEncoderPinned(t *testing.T) {
	// {F79EAC7D-E545-4387-BDEE-D647D7BDE42A}, mfobjects.h.
	want := guidFromParts(0xF79EAC7D, 0xE545, 0x4387, [8]byte{0xBD, 0xEE, 0xD6, 0x47, 0xD7, 0xBD, 0xE4, 0x2A})
	// The single source of truth the probe passes to MFTEnumEx (the
	// encoder path enumerates with the same constant).
	got := mf.CategoryVideoEncoder
	if got != want {
		t.Fatalf("category GUID %s != SDK literal %s", got, want)
	}
	if want != got {
		t.Fatalf("category GUID %s != SDK literal %s (reverse)", want, got)
	}
	if s := got.String(); s != "{F79EAC7D-E545-4387-BDEE-D647D7BDE42A}" {
		t.Fatalf("category GUID String() = %s, want {F79EAC7D-E545-4387-BDEE-D647D7BDE42A}", s)
	}
}
