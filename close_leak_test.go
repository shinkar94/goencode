//go:build windows && (386 || amd64)

package goencode

// Deterministic Close/Encode leak-contract tests for the software backend,
// run on fakes (no COM — the hwMFT flow-harness precedent): async mode
// with nil COM fields, the queueSentinel seam standing in for the Close
// sentinel QueueEvent, and shortened drainTTL/pumpJoinTTL so the timeout
// paths stay fast (the hwNeedInputTTL var-seam precedent). The pump is
// simulated by the pumpDone state: an OPEN channel means the pump never
// exited (the intentional-leak shape), a pre-closed channel means the
// pump has joined.

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

// leakFakeTTL is the shortened Close wait for the fakes.
const leakFakeTTL = 100 * time.Millisecond

// softwareLeakFrame is a contract-valid NV12 frame (the amd64-only
// flow-harness frame() helper is not visible under the 386 build).
func softwareLeakFrame() Frame {
	const w, h = 64, 32
	return Frame{Data: make([]byte, w*h*3/2), Width: w, Height: h, Stride: w, PTS: 1}
}

// newLeakFake builds an async softwareMFT with no COM behind it: the
// transform and event generator are nil (sentinelHR answers through the
// injected seam, Close nil-guards every transform touch), and the Close
// waits are shortened with restore.
func newLeakFake(t *testing.T, pumpDone chan struct{}) *softwareMFT {
	t.Helper()
	oldDrain, oldJoin := drainTTL, pumpJoinTTL
	drainTTL, pumpJoinTTL = leakFakeTTL, leakFakeTTL
	t.Cleanup(func() { drainTTL, pumpJoinTTL = oldDrain, oldJoin })
	return &softwareMFT{
		async:    true,
		fps:      30,
		backend:  "software",
		drained:  make(chan struct{}, 1),
		errCh:    make(chan error, 1),
		pumpDone: pumpDone,
	}
}

// captureLog swaps the standard logger output for a buffer (restored via
// cleanup) so a test can assert on the [goencode] log lines.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// TestSoftwareCloseLeakOnLivePump is case (a): the pump stays alive after
// the sentinel (pumpDone open) and the sentinel QueueEvent fails — Close
// must take the intentional-leak path (releasing under a live pump is a
// use-after-free), wrap ErrLeaked, log the leak line, and still leave the
// encoder closed (double Close nil, Encode "closed").
func TestSoftwareCloseLeakOnLivePump(t *testing.T) {
	e := newLeakFake(t, make(chan struct{})) // OPEN: the pump never exits
	e.queueSentinel = func() uintptr { return 0x80004005 }
	logBuf := captureLog(t)

	err := e.Close()
	if !errors.Is(err, ErrLeaked) {
		t.Fatalf("Close with a live pump: err=%v, want the ErrLeaked wrap", err)
	}
	if !strings.Contains(logBuf.String(), "leaking MFT references") {
		t.Fatalf("the leak path did not log the leak line: %q", logBuf.String())
	}
	// The encoder is still closed.
	if err := e.Close(); err != nil {
		t.Fatalf("double Close after the leak: %v, want nil", err)
	}
	if _, err := e.Encode(Frame{}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Encode after the leak: err=%v, want a 'closed' error", err)
	}
}

// TestSoftwareCloseJoinedPumpSurfacesPumpError is case (b): the pump has
// joined (pumpDone pre-closed) even though the sentinel QueueEvent failed
// and the pump recorded an error before dying. Close must return the pump
// error — NOT the leak path, NOT ErrLeaked.
func TestSoftwareCloseJoinedPumpSurfacesPumpError(t *testing.T) {
	pumpDone := make(chan struct{})
	close(pumpDone) // the pump has exited
	e := newLeakFake(t, pumpDone)
	e.queueSentinel = func() uintptr { return 0x80004005 } // failed sentinel: cosmetic once joined
	pumpErr := errors.New("mf: hr=0xdeadbeef (injected pump death)")
	e.errCh <- pumpErr

	err := e.Close()
	if err == nil || !errors.Is(err, pumpErr) || errors.Is(err, ErrLeaked) {
		t.Fatalf("Close with a joined pump: err=%v, want the wrapped pump error without ErrLeaked", err)
	}
}

// TestSoftwareCloseJoinedPumpCleanReturn is case (b2): dead pump, failing
// sentinel, no recorded pump error — the failed sentinel is cosmetic (the
// broken generator that killed the pump also fails the queue call), so
// Close must release (well, no-op on nil COM) and return nil WITHOUT the
// leak log line.
func TestSoftwareCloseJoinedPumpCleanReturn(t *testing.T) {
	pumpDone := make(chan struct{})
	close(pumpDone) // the pump has exited
	e := newLeakFake(t, pumpDone)
	e.queueSentinel = func() uintptr { return 0x80004005 } // failed sentinel: cosmetic once joined
	logBuf := captureLog(t)

	if err := e.Close(); err != nil {
		t.Fatalf("Close with a joined pump and no recorded error: %v, want nil", err)
	}
	if strings.Contains(logBuf.String(), "leaking MFT references") {
		t.Fatalf("Close logged the leak line on a healthy join: %q", logBuf.String())
	}
}

// TestSoftwareEncodeSurfacesPumpDeath is case (c): a pump error recorded
// in errCh must surface from Encode wrapped as "pump failed" — never a
// clean-looking zero-packet stream (the hardware
// TestHWFlowPumpDeathSurfaces mirror).
func TestSoftwareEncodeSurfacesPumpDeath(t *testing.T) {
	e := newLeakFake(t, make(chan struct{}))
	pumpErr := errors.New("mf: hr=0xdeadbeef (injected pump death)")
	e.errCh <- pumpErr

	_, err := e.Encode(softwareLeakFrame())
	if err == nil || !strings.Contains(err.Error(), "pump failed") || !errors.Is(err, pumpErr) {
		t.Fatalf("Encode with a dead pump: err=%v, want the wrapped 'pump failed' error", err)
	}
	// Persistent: the second call reports the stored error too.
	if _, err := e.Encode(softwareLeakFrame()); !errors.Is(err, pumpErr) {
		t.Fatalf("second Encode after pump death: err=%v, want the persistent pump error", err)
	}
}

// TestPumpJoinMustLeak pins the Close leak guard decision table: only an
// un-exited pump forces the leak; a failed sentinel QueueEvent alone
// never does.
func TestPumpJoinMustLeak(t *testing.T) {
	cases := []struct {
		name       string
		qhr        uintptr
		pumpExited bool
		want       bool
	}{
		{"pump alive, sentinel ok", 0, false, true},
		{"pump alive, sentinel failed", 0x80004005, false, true},
		{"pump joined, sentinel failed", 0x80004005, true, false},
		{"pump joined, sentinel ok", 0, true, false},
	}
	for _, tc := range cases {
		if got := pumpJoinMustLeak(tc.qhr, tc.pumpExited); got != tc.want {
			t.Errorf("%s: pumpJoinMustLeak(0x%08x, %v) = %v, want %v",
				tc.name, tc.qhr, tc.pumpExited, got, tc.want)
		}
	}
}
