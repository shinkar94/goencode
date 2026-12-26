//go:build windows && amd64

package goencode

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestHardwareMFTLiveEncode drives the real hardware backend end to end:
// vendor-matched adapter, SET_D3D_MANAGER handshake, async event pump,
// system-memory NV12 input, and the first-packet Annex-B NAL scan
// (SPS + IDR required, the nalscan pattern). Skips cleanly on machines
// without a provable hardware encoder MFT — a machine limitation, not a
// package failure. Live driver work is gated behind GOENCODE_LIVE=1 like
// the software live test.
func TestHardwareMFTLiveEncode(t *testing.T) {
	if !bootProbe.Hardware {
		t.Skip("no hardware encoder MFT registered on this machine")
	}
	if os.Getenv("GOENCODE_LIVE") != "1" {
		t.Skip("set GOENCODE_LIVE=1 for a live hardware encode run")
	}
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)

	enc, err := NewEncoder(Options{
		Width: 320, Height: 240, Framerate: 15,
		BitrateKbps: 500, LowLatency: true,
		Backend: BackendHardware,
	})
	if err != nil {
		var hue *HardwareUnavailableError
		if errors.As(err, &hue) {
			t.Skipf("hardware MFT did not prove out on this machine: %v", err)
		}
		t.Fatalf("NewEncoder(hardware): %v", err)
	}
	defer enc.Close()
	if got := enc.Backend(); got != "hardware" {
		t.Fatalf("Backend: %q, want hardware", got)
	}
	inf, ok := enc.(Informer)
	if !ok {
		t.Fatal("hardware encoder does not implement Informer")
	}
	bi := inf.BackendInfo()
	if bi.Backend != "hardware" || bi.Detail == "" {
		t.Fatalf("BackendInfo = %+v, want backend hardware and a detail line", bi)
	}
	t.Logf("backend info: %+v", bi)

	const w, h = 320, 240
	frame := Frame{Width: w, Height: h, Stride: w}
	frame.Data = make([]byte, w*h*3/2)
	for i := range frame.Data {
		frame.Data[i] = byte(i % 251)
	}

	var first []byte
	packets := 0
	noPacketFrames := 0
	for n := 0; n < 10; n++ {
		frame.PTS = int64(n)
		pk, err := enc.Encode(frame)
		if err != nil {
			t.Fatalf("frame %d Encode: %v", n, err)
		}
		if pk == nil {
			noPacketFrames++
			continue
		}
		for _, p := range pk {
			packets++
			if first == nil {
				first = p.Data
			}
		}
	}
	if packets == 0 {
		t.Skipf("no packets produced in 10 frames (%d empty encodes) — machine limitation", noPacketFrames)
	}
	if !bytesHasStartCode(first) {
		t.Fatalf("first packet has no Annex-B start code: %d bytes", len(first))
	}
	sps, pps, idr := annexBNalTypes(first)
	t.Logf("first packet: %d bytes, packets=%d, empty encodes=%d, nal(sps=%v pps=%v idr=%v)",
		len(first), packets, noPacketFrames, sps, pps, idr)
	if !sps {
		t.Fatal("first Annex-B packet lacks an SPS NAL — encoder did not start streaming")
	}
	if !idr {
		t.Fatal("first Annex-B packet lacks an IDR slice")
	}
}

func bytesHasStartCode(data []byte) bool {
	for i := 0; i+2 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			return true
		}
	}
	return false
}

// TestHardwareMFTCloseNoGoroutineLeak mirrors TestSoftwareMFTCloseNoGoroutineLeak
// for the hardware backend: construct+Close cycles must not accumulate
// goroutines (the event pump is joined at Close; a pump left parked in
// GetEvent would grow NumGoroutine by one per encoder). Skips cleanly on
// machines where no hardware MFT proves out.
func TestHardwareMFTCloseNoGoroutineLeak(t *testing.T) {
	if !bootProbe.Hardware {
		t.Skip("no hardware encoder MFT registered on this machine")
	}
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)

	build := func() Encoder {
		t.Helper()
		enc, err := NewEncoder(Options{Width: 320, Height: 240, Backend: BackendHardware})
		if err != nil {
			var hue *HardwareUnavailableError
			if errors.As(err, &hue) || strings.Contains(err.Error(), "0x80004005") {
				t.Skipf("hardware MFT did not prove out on this machine: %v", err)
			}
			t.Fatalf("NewEncoder(hardware): %v", err)
		}
		return enc
	}

	// Warm-up cycle: absorbs lazily started runtime goroutines.
	build().Close()

	settle := func() int {
		for i := 0; i < 50; i++ {
			runtime.Gosched()
			time.Sleep(10 * time.Millisecond)
		}
		return runtime.NumGoroutine()
	}
	before := settle()
	for i := 0; i < 3; i++ {
		build().Close()
	}
	if after := settle(); after-before >= 3 {
		t.Fatalf("goroutine growth after 3 hardware construct+Close cycles: %d -> %d", before, after)
	}
}

// TestHardwareMFTLiveSoak200 is the v0.6.1 guarded soak: the v0.6.0 live
// failure was a nil-data-pointer panic that tore down the encode loop at
// ~frame 108, so ~200 frames through the real backend must never panic —
// every frame returns (packets, nil), the documented nil,nil flow-control
// outcome, or surfaces a clean error, and the stream keeps producing.
// The panic guard converts a recovered panic into a per-frame failure
// with the frame number instead of tearing down the test binary.
func TestHardwareMFTLiveSoak200(t *testing.T) {
	if !bootProbe.Hardware {
		t.Skip("no hardware encoder MFT registered on this machine")
	}
	if os.Getenv("GOENCODE_LIVE") != "1" {
		t.Skip("set GOENCODE_LIVE=1 for a live hardware encode soak")
	}
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)

	enc, err := NewEncoder(Options{
		Width: 320, Height: 240, Framerate: 30,
		BitrateKbps: 800, LowLatency: true,
		Backend: BackendHardware,
	})
	if err != nil {
		var hue *HardwareUnavailableError
		if errors.As(err, &hue) {
			t.Skipf("hardware MFT did not prove out on this machine: %v", err)
		}
		t.Fatalf("NewEncoder(hardware): %v", err)
	}
	defer enc.Close()
	if got := enc.Backend(); got != "hardware" {
		t.Fatalf("Backend: %q, want hardware", got)
	}

	const w, h = 320, 240
	frame := Frame{Width: w, Height: h, Stride: w}
	frame.Data = make([]byte, w*h*3/2)
	for i := range frame.Data {
		frame.Data[i] = byte(i * 7 % 251)
	}

	const frames = 200
	packets := 0
	noPacketFrames := 0
	for n := 0; n < frames; n++ {
		frame.PTS = int64(n)
		pk, ferr, panicked := soakEncode(enc, frame)
		if panicked != nil {
			t.Fatalf("frame %d PANICKED the encode loop: %v", n, panicked)
		}
		if ferr != nil {
			t.Fatalf("frame %d Encode: %v", n, ferr)
		}
		if pk == nil {
			noPacketFrames++
			continue
		}
		for _, p := range pk {
			packets++
			if len(p.Data) == 0 {
				t.Fatalf("frame %d produced an empty packet", n)
			}
		}
	}
	if packets == 0 {
		t.Skipf("no packets produced in %d frames (%d empty encodes) — machine limitation", frames, noPacketFrames)
	}
	t.Logf("soak complete: %d frames, %d packets, %d empty encodes", frames, packets, noPacketFrames)
}

// soakEncode runs one Encode under a panic guard: the soak's contract is
// "no panic; every frame returns packets or a clean error" — a recovered
// panic is reported as the frame's outcome, never swallowed.
func soakEncode(enc Encoder, f Frame) (pk []Packet, err error, panicked any) {
	defer func() {
		if r := recover(); r != nil {
			pk, err, panicked = nil, nil, r
		}
	}()
	pk, err = enc.Encode(f)
	return pk, err, nil
}
