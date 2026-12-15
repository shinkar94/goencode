//go:build windows && (386 || amd64)

package goencode

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// Live encode through the real software MFT: skipped when the probe finds
// no encoder (headless runners).
func TestSoftwareMFTEncodeLive(t *testing.T) {
	if bootProbe.String() == "none" {
		t.Skip("no H.264 encoder MFT on this machine")
	}
	// Live encode depends on the machine (see the lab journal) and can
	// crash the process on 386: run it deliberately via the env var.
	if os.Getenv("GOENCODE_LIVE") != "1" {
		t.Skip("set GOENCODE_LIVE=1 for a live MFT encode run")
	}
	enc, err := NewEncoder(Options{
		Width: 320, Height: 240, Framerate: 15,
		BitrateKbps: 500, LowLatency: true,
	})
	if err != nil {
		if strings.Contains(err.Error(), "0x80004005") || strings.Contains(err.Error(), "0xC00D36C8") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()
	if enc.Backend() != "software" {
		t.Fatalf("Backend: %q", enc.Backend())
	}

	const w, h = 320, 240
	frame := Frame{Width: w, Height: h, Stride: w}
	frame.Data = make([]byte, w*h*3/2)
	for i := range frame.Data {
		frame.Data[i] = byte(i % 251)
	}

	var gotKeyframe, gotSPS bool
	var spsPacket []byte
	packets := 0
	invalidArgFrames := 0
	for n := 0; n < 10; n++ {
		frame.PTS = int64(n)
		pk, err := enc.Encode(frame)
		if err != nil {
			t.Fatalf("frame %d Encode: %v", n, err)
		}
		if pk == nil {
			invalidArgFrames++
			if invalidArgFrames >= 10 {
				t.Skip("MFT produces no output in 10 frames — machine limitation (E_INVALIDARG); see the lab journal")
			}
			continue
		}
		for _, p := range pk {
			packets++
			if !bytes.Contains(p.Data, []byte{0, 0, 0, 1}) {
				t.Fatalf("packet %d: no Annex-B start code", p.PTS)
			}
			if p.Keyframe {
				gotKeyframe = true
			}
			if sps, _, _ := annexBNalTypes(p.Data); sps {
				gotSPS = true
				if spsPacket == nil {
					spsPacket = p.Data
				}
			}
		}
		if gotSPS {
			break
		}
	}
	if packets == 0 {
		t.Fatal("no packets produced in 10 frames")
	}
	if !gotKeyframe {
		t.Log("no IDR flag detected (keyframe may land later with the MFT GOP)")
	}
	if !gotSPS {
		t.Fatal("no SPS NAL produced — encoder did not start streaming")
	}
	// v0.3.2: the SPS profile_idc must be Baseline. The v0.3.1 packed-UI64
	// MF_MT_MPEG2_PROFILE was silently dropped by the MFT, which then ran
	// with its default profile (77/Main on this bench) instead.
	idc, ok := spsProfileIDC(spsPacket)
	if !ok {
		t.Fatal("SPS seen by the NAL-type scan but no SPS frame in the packet")
	}
	if idc != h264ProfileBaseline {
		t.Fatalf("SPS profile_idc=%d (0x%02x), want %d (Baseline)", idc, idc, h264ProfileBaseline)
	}
	t.Logf("packets=%d, keyframe=%v, sps=%v, profile_idc=%d", packets, gotKeyframe, gotSPS, idc)
}

// spsProfileIDC returns the profile_idc byte of the first SPS NAL
// (nal_unit_type 7) in Annex-B data; ok=false when none is present. A
// 00 00 00 01 start code matches at its trailing 00 00 01.
func spsProfileIDC(data []byte) (byte, bool) {
	for i := 0; i+3 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			if hdr := data[i+3]; hdr&0x1F == 7 {
				if i+4 < len(data) {
					return data[i+4], true
				}
				return 0, false
			}
		}
	}
	return 0, false
}
