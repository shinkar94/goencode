package goencode

import "testing"

// Never panics, String() consistent with the flags. On headless CI runners
// both flags may be false — logs instead of asserting presence.
func TestProbe(t *testing.T) {
	p := Probe()
	t.Logf("probe: %s (hardware=%v software=%v)", p, p.Hardware, p.Software)
	if got := p.String(); (p.Hardware || p.Software) && got == "none" {
		t.Fatalf("flags set but String()=%q", got)
	}
	if !p.Hardware && !p.Software && p.String() != "none" {
		t.Fatalf("flags empty but String()=%q", p.String())
	}
}
