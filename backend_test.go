//go:build windows && (386 || amd64)

package goencode

import (
	"errors"
	"strings"
	"testing"
)

// injectHWFail replaces the hardware construction seam with a stub that
// always fails (the lab_probe injection precedent — no Media Foundation
// attach in the sentinel tests). Returns the call counter.
func injectHWFail(t *testing.T, probe ProbeResult) *int {
	t.Helper()
	calls := 0
	hwBuild = func(opts Options) (Encoder, error) {
		calls++
		return nil, &HardwareUnavailableError{Probe: probe, Detail: "injected: hardware always fails"}
	}
	t.Cleanup(func() { hwBuild = hwBuildCached })
	return &calls
}

// TestResolveBackendValues pins the Options.Backend knob semantics: the
// empty value defaults to software, PreferHardware aliases "auto" only
// from the empty value, an explicit Backend wins over PreferHardware, and
// unknown values error.
func TestResolveBackendValues(t *testing.T) {
	cases := []struct {
		backend string
		prefer  bool
		want    string
		wantErr bool
	}{
		{"", false, BackendSoftware, false},
		{"", true, BackendAuto, false},
		{BackendSoftware, false, BackendSoftware, false},
		{BackendSoftware, true, BackendSoftware, false}, // explicit wins
		{BackendAuto, false, BackendAuto, false},
		{BackendAuto, true, BackendAuto, false},
		{BackendHardware, false, BackendHardware, false},
		{BackendHardware, true, BackendHardware, false},
		{"gpu", false, "", true},
		{"Auto", false, "", true},
		{"HARDWARE", false, "", true},
		{"hardware ", false, "", true},
	}
	for _, c := range cases {
		got, err := resolveBackend(Options{Backend: c.backend, PreferHardware: c.prefer})
		if c.wantErr {
			if err == nil || !strings.Contains(err.Error(), "unknown Options.Backend") {
				t.Errorf("resolveBackend(%q, prefer=%v) err=%v, want an unknown-value error", c.backend, c.prefer, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolveBackend(%q, prefer=%v): %v", c.backend, c.prefer, err)
			continue
		}
		if got != c.want {
			t.Errorf("resolveBackend(%q, prefer=%v) = %q, want %q", c.backend, c.prefer, got, c.want)
		}
	}
}

// TestNewEncoderRejectsUnknownBackend: the unknown value fails before any
// Media Foundation work (dims and knob validate first).
func TestNewEncoderRejectsUnknownBackend(t *testing.T) {
	_, err := NewEncoder(Options{Width: 320, Height: 240, Backend: "gpu"})
	if err == nil || !strings.Contains(err.Error(), "unknown Options.Backend") {
		t.Fatalf("NewEncoder(Backend=%q) err=%v, want an unknown-value error", "gpu", err)
	}
}

// TestNewEncoderHardwareStrictInjected: Backend "hardware" never falls
// back — the injected unprovability surfaces as HardwareUnavailableError
// carrying the probe snapshot.
func TestNewEncoderHardwareStrictInjected(t *testing.T) {
	calls := injectHWFail(t, ProbeResult{Hardware: true, Software: true})
	enc, err := NewEncoder(Options{Width: 320, Height: 240, Backend: BackendHardware})
	if err == nil {
		enc.Close()
		t.Fatal("hardware mode unexpectedly built an encoder over an injected failure")
	}
	var hue *HardwareUnavailableError
	if !errors.As(err, &hue) {
		t.Fatalf("err = %T (%v), want *HardwareUnavailableError", err, err)
	}
	if !hue.Probe.Hardware || !hue.Probe.Software {
		t.Errorf("Probe = %+v, want the injected snapshot", hue.Probe)
	}
	if !strings.Contains(err.Error(), "injected") {
		t.Errorf("error text lost the injected detail: %v", err)
	}
	if *calls != 1 {
		t.Errorf("hwBuild calls = %d, want 1", *calls)
	}
}

// TestNewEncoderAutoFallsBackToSoftwareInjected: the ladder — an unprovable
// hardware attempt falls back to the software construction. Needs a real
// software encoder (machine-guarded like the other software tests).
func TestNewEncoderAutoFallsBackToSoftwareInjected(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	calls := injectHWFail(t, ProbeResult{})
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"Backend auto", Options{Width: 320, Height: 240, Backend: BackendAuto}},
		{"PreferHardware alias", Options{Width: 320, Height: 240, PreferHardware: true}},
	} {
		enc, err := NewEncoder(tc.opts)
		if err != nil {
			if strings.Contains(err.Error(), "0x80004005") {
				t.Skip("machine blocks MFT output production")
			}
			t.Fatalf("%s: NewEncoder: %v", tc.name, err)
		}
		if got := enc.Backend(); got != "software" {
			enc.Close()
			t.Fatalf("%s: backend = %q, want software (the fallback)", tc.name, got)
		}
		enc.Close()
	}
	if *calls != 2 {
		t.Errorf("hwBuild calls = %d, want 2 (one per construction)", *calls)
	}
}

// TestStoreCodecExtensionSkip pins the activation guard: a friendly name
// containing "extension" (case-insensitive) must be skipped before any
// activation — Store codec extensions fail-fast natively in their DLL,
// killing the whole process (hw-mft-lab, msvpxenc.dll 0xc0000409). The
// Store-delivered DX12 encoder ("Microsoft AVC DX12 Encoder") carries the
// same fail-fast risk without an "extension" substring (observed as the
// 4th live candidate on the i7 bench) and is covered by the same guard.
func TestStoreCodecExtensionSkip(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"Microsoft VP9 Video Extension Encoder- MFT", true},
		{"HEVC Video Extension Encoder", true},
		{"extension", true},
		{"A EXTENSION encoder MFT", true},
		{"Microsoft AVC DX12 Encoder", true},
		{"AVC DX12 ENCODER", true},
		{"Intel(R) Quick Sync Video H.264 Encoder MFT", false},
		{"NVIDIA H.264 Encoder MFT", false},
		{"AMD MFT H264 Encoder", false},
		{"", false},
	}
	for _, c := range cases {
		if got := isStoreCodecExtension(c.name); got != c.want {
			t.Errorf("isStoreCodecExtension(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestVendorNameToPCI pins the friendly-name -> PCI vendor mapping (the
// hw-mft-lab vendorFor table) and its BackendInfo token rendering.
func TestVendorNameToPCI(t *testing.T) {
	cases := []struct {
		name  string
		want  uint32
		token string
	}{
		{"Intel(R) Quick Sync Video H.264 Encoder MFT", 0x8086, "intel"},
		{"intel", 0x8086, "intel"},
		{"NVIDIA H.264 Encoder MFT", 0x10DE, "nvidia"},
		{"nvidia", 0x10DE, "nvidia"},
		{"AMD MFT H264 Encoder", 0x1002, "amd"},
		{"AMD Radeon(TM) Graphics Encoder", 0x1002, "amd"},
		{"radeon", 0x1002, "amd"},
		{"", 0, ""},
		{"Qualcomm Encoder MFT", 0, ""},
	}
	for _, c := range cases {
		id := vendorIDForName(c.name)
		if id != c.want {
			t.Errorf("vendorIDForName(%q) = %#x, want %#x", c.name, id, c.want)
		}
		if tok := vendorTokenForID(id); tok != c.token {
			t.Errorf("vendorTokenForID(%#x) = %q, want %q", id, tok, c.token)
		}
	}
}

// TestHWProbeFailureCache: a failed hardware probe is cached per process —
// the second construction must not re-attempt (a wrong first attach can
// poison a vendor runtime for the rest of the process).
func TestHWProbeFailureCache(t *testing.T) {
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)
	calls := 0
	oldImpl := hwProbeImpl
	hwProbeImpl = func(opts Options) (Encoder, error) {
		calls++
		return nil, &HardwareUnavailableError{Probe: ProbeResult{}, Detail: "injected probe failure"}
	}
	t.Cleanup(func() { hwProbeImpl = oldImpl })

	_, first := hwBuild(Options{})
	_, second := hwBuild(Options{})
	if calls != 1 {
		t.Fatalf("hwProbeImpl calls = %d, want 1 (the second attempt must be cached)", calls)
	}
	var hue *HardwareUnavailableError
	if !errors.As(first, &hue) || !errors.As(second, &hue) {
		t.Fatalf("errors: %v / %v, want HardwareUnavailableError", first, second)
	}
	if !strings.Contains(second.Error(), "injected probe failure") || !strings.Contains(second.Error(), "earlier construction attempt") {
		t.Errorf("cached error lost the provenance: %v", second)
	}
	// The replay must not double up the rendered probe snapshot: the cache
	// stores the bare candidate Detail and re-wraps it with a fresh probe.
	if strings.Count(second.Error(), "probe:") != 1 {
		t.Errorf("cached error renders the probe snapshot %d times, want 1: %v", strings.Count(second.Error(), "probe:"), second)
	}
}

// TestNewEncoderAutoFallsBackOverCachedFailure: at NewEncoder level, the
// second "auto" construction over a cached hardware failure still lands on
// the software encoder — the cache skips the probe attempt, not the
// fallback (NewEncoder-level, P3-1 replay path).
func TestNewEncoderAutoFallsBackOverCachedFailure(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	resetHWFailCacheForTest()
	t.Cleanup(resetHWFailCacheForTest)
	calls := 0
	oldImpl := hwProbeImpl
	hwProbeImpl = func(opts Options) (Encoder, error) {
		calls++
		return nil, &HardwareUnavailableError{Probe: ProbeResult{}, Detail: "injected probe failure"}
	}
	t.Cleanup(func() { hwProbeImpl = oldImpl })

	for i := 0; i < 2; i++ {
		enc, err := NewEncoder(Options{Width: 320, Height: 240, Backend: BackendAuto})
		if err != nil {
			if strings.Contains(err.Error(), "0x80004005") {
				t.Skip("machine blocks MFT output production")
			}
			t.Fatalf("construction %d: NewEncoder(auto): %v", i+1, err)
		}
		if got := enc.Backend(); got != "software" {
			enc.Close()
			t.Fatalf("construction %d: backend = %q, want software (the fallback over the cached failure)", i+1, got)
		}
		enc.Close()
	}
	if calls != 1 {
		t.Fatalf("hwProbeImpl calls = %d, want 1 (the second construction must use the cache)", calls)
	}
}

// fakeInformer is the compile-time proof that Informer stays implementable
// by a plain Encoder implementation.
type fakeInformer struct{ fakeEncoder }

func (fakeInformer) BackendInfo() BackendInfo {
	return BackendInfo{Backend: "software", Vendor: "", Detail: "fake"}
}

var _ Informer = fakeInformer{}

// TestInformerOnSoftware asserts the software backend carries the
// diagnostics interface with truthful fields (machine-guarded).
func TestInformerOnSoftware(t *testing.T) {
	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	enc := newTestEncoder(t)
	defer enc.Close()

	var inf Informer = enc // compile-time: *softwareMFT implements Informer
	bi := inf.BackendInfo()
	if bi.Backend != "software" {
		t.Errorf("BackendInfo.Backend = %q, want software", bi.Backend)
	}
	if bi.Vendor != "" || bi.AdapterLUID != 0 {
		t.Errorf("BackendInfo vendor/LUID = %q/%#x, want empty (software has no adapter facts)", bi.Vendor, bi.AdapterLUID)
	}
	if bi.Detail == "" {
		t.Error("BackendInfo.Detail is empty")
	}
}
