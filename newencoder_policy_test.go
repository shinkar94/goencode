//go:build windows && (386 || amd64)

package goencode

import (
	"errors"
	"strings"
	"testing"
)

// resetPolicySeams restores the constructor seams and the per-process
// verdict cache after a policy test.
func resetPolicySeams(t *testing.T) {
	origMFT, origOH := newMFTEncoder, newOpenH264Encoder
	t.Cleanup(func() {
		newMFTEncoder, newOpenH264Encoder = origMFT, origOH
		mftTrialFailed.Store(nil)
	})
}

// TestAutoFallsBackOnFailedTrial: a MFT that constructs but fails its
// trial encode is closed and replaced by openh264; the verdict is cached
// for the rest of the process.
func TestAutoFallsBackOnFailedTrial(t *testing.T) {
	resetPolicySeams(t)
	stub := &stubMFT{encodeErr: errors.New("stub: MFT produces no output")}
	calls := 0
	newMFTEncoder = func(o Options) (Encoder, error) {
		calls++
		return stub, nil
	}

	enc, err := NewEncoder(Options{Width: 320, Height: 240})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	defer enc.Close()
	if enc.Backend() != "openh264" {
		t.Fatalf("Backend %q after a failed MFT trial, want openh264", enc.Backend())
	}
	if calls != 1 {
		t.Fatalf("MFT constructor called %d times, want 1", calls)
	}
	if !stub.closed {
		t.Fatal("the unusable MFT was not closed")
	}

	// The verdict cache must skip the MFT on the next construction.
	enc2, err := NewEncoder(Options{Width: 320, Height: 240})
	if err != nil {
		t.Fatalf("second NewEncoder: %v", err)
	}
	defer enc2.Close()
	if enc2.Backend() != "openh264" {
		t.Fatalf("second Backend %q, want openh264", enc2.Backend())
	}
	if calls != 1 {
		t.Fatalf("MFT constructor called %d times after the cached failure, want 1", calls)
	}
}

// TestAutoFallsBackOnConstructError: a MFT construct error falls through
// to openh264 but is NOT cached — the MFT is retried on the next call.
func TestAutoFallsBackOnConstructError(t *testing.T) {
	resetPolicySeams(t)
	calls := 0
	newMFTEncoder = func(o Options) (Encoder, error) {
		calls++
		return nil, errors.New("stub: no MFT registered")
	}

	for i := 0; i < 2; i++ {
		enc, err := NewEncoder(Options{Width: 320, Height: 240})
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		defer enc.Close()
		if enc.Backend() != "openh264" {
			t.Fatalf("call %d: Backend %q, want openh264", i, enc.Backend())
		}
	}
	if calls != 2 {
		t.Fatalf("MFT constructor called %d times, want 2 (construct errors are not cached)", calls)
	}
}

// TestAutoBothFailMentionsBoth: with both backends failing, the error
// wraps ErrNoEncoder and names both failures.
func TestAutoBothFailMentionsBoth(t *testing.T) {
	resetPolicySeams(t)
	newMFTEncoder = func(o Options) (Encoder, error) {
		return nil, errors.New("stub: mft broke")
	}
	newOpenH264Encoder = func(o Options) (Encoder, error) {
		return nil, errors.New("stub: openh264 broke")
	}

	_, err := NewEncoder(Options{Width: 320, Height: 240})
	if err == nil {
		t.Fatal("NewEncoder succeeded with both backends stubbed to fail")
	}
	if !errors.Is(err, ErrNoEncoder) {
		t.Fatalf("error %v does not wrap ErrNoEncoder", err)
	}
	if !strings.Contains(err.Error(), "mft broke") || !strings.Contains(err.Error(), "openh264 broke") {
		t.Fatalf("error %v does not mention both backend failures", err)
	}
}

// TestForcedMFTKeepsSemantics: "mft" returns the software MFT or an error
// — never a silent openh264 fallback.
func TestForcedMFTKeepsSemantics(t *testing.T) {
	resetPolicySeams(t)

	if !bootProbe.Software {
		t.Skip("no software H.264 encoder MFT on this machine")
	}
	enc, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferMFT})
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}
	enc.Close()
	if _, ok := enc.(*softwareMFT); !ok {
		t.Fatalf("forced mft returned %T", enc)
	}

	// Forced mft semantics are construct-or-error (no trial encode): a
	// constructor failure must surface as ErrNoEncoder, not a fallback.
	newMFTEncoder = func(o Options) (Encoder, error) {
		return nil, errors.New("stub: mft broke")
	}
	_, err = NewEncoder(Options{Width: 320, Height: 240, PreferBackend: PreferMFT})
	if err == nil {
		t.Fatal("forced mft with a failing MFT returned no error")
	}
	if !errors.Is(err, ErrNoEncoder) {
		t.Fatalf("forced mft error %v does not wrap ErrNoEncoder", err)
	}
}

// TestUnknownPreferBackend: unknown values are rejected, not ignored.
func TestUnknownPreferBackend(t *testing.T) {
	_, err := NewEncoder(Options{Width: 320, Height: 240, PreferBackend: "gpu"})
	if err == nil {
		t.Fatal("unknown PreferBackend accepted")
	}
	if !strings.Contains(err.Error(), "gpu") {
		t.Fatalf("error %v does not name the bad value", err)
	}
}
