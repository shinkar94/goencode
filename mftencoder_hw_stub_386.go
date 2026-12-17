//go:build windows && 386

package goencode

// hwProbeTarget is the windows/386 answer of the hardware seam: the
// hardware backend is amd64-only (the lab discipline and the syscall
// surface it needs were proven on 64-bit; the 386 tablet stays on the
// software path). "hardware" fails honestly with a
// HardwareUnavailableError; "auto" resolves to software in NewEncoder
// with one log line.
func hwProbeTarget(opts Options) (Encoder, error) {
	return nil, &HardwareUnavailableError{
		Probe:  Probe(),
		Detail: "the hardware encoder backend requires windows/amd64 (windows/386 keeps the software path)",
	}
}
