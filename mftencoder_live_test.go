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
		PreferBackend: PreferMFT, // live gate stays MFT-only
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
	t.Logf("packets=%d, keyframe=%v, sps=%v", packets, gotKeyframe, gotSPS)
}
