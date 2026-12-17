//go:build windows && 386

package goencode

import (
	"errors"
	"strings"
	"testing"
)

// TestHWStubUnavailableOn386: the hardware seam answers honestly on 386 —
// a HardwareUnavailableError, no attach attempt, no panic.
func TestHWStubUnavailableOn386(t *testing.T) {
	_, err := hwProbeImpl(Options{Width: 320, Height: 240})
	var hue *HardwareUnavailableError
	if !errors.As(err, &hue) {
		t.Fatalf("err = %T (%v), want *HardwareUnavailableError", err, err)
	}
	if !strings.Contains(hue.Detail, "amd64") {
		t.Errorf("Detail = %q, want the amd64-only explanation", hue.Detail)
	}
}

// TestHWAuto386BehavesAsSoftware: the ladder on 386 — "auto" (and the
// PreferHardware alias) resolve to the software construction with one
// fallback log line; Backend "hardware" surfaces HardwareUnavailableError.
func TestHWAuto386BehavesAsSoftware(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)

	enc, err := NewEncoder(Options{Width: 320, Height: 240, Backend: BackendAuto})
	if err != nil {
		if strings.Contains(err.Error(), "0x80004005") {
			t.Skip("machine blocks MFT output production")
		}
		t.Fatalf("NewEncoder(auto): %v", err)
	}
	if got := enc.Backend(); got != "software" {
		enc.Close()
		t.Fatalf("backend = %q, want software (386 has no hardware path)", got)
	}
	enc.Close()

	_, err = NewEncoder(Options{Width: 320, Height: 240, Backend: BackendHardware})
	var hue *HardwareUnavailableError
	if !errors.As(err, &hue) {
		t.Fatalf("NewEncoder(hardware) err = %v, want HardwareUnavailableError", err)
	}
}
