//go:build windows && (386 || amd64)

package goencode

import (
	"fmt"
	"os"
	"testing"
)

// bootProbe records the machine's encoder capability before any test can
// run Media Foundation work: once an MF pipeline has run in the process,
// MFTEnumEx can come back empty (count=0, no error) on some machines and
// run-time probes become unreliable.
var bootProbe = Probe()

func TestMain(m *testing.M) {
	// Redirect openh264 DLL extraction to a throwaway dir: tests never
	// touch the user's real %LOCALAPPDATA% and start from a clean slate.
	dir, err := os.MkdirTemp("", "goencode-test-dll")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("LOCALAPPDATA", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
