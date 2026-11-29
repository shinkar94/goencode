//go:build windows && (386 || amd64)

package goencode

// bootProbe records the machine's encoder capability before any test can
// run Media Foundation work: once an MF pipeline has run in the process,
// MFTEnumEx can come back empty (count=0, no error) on some machines and
// run-time probes become unreliable.
var bootProbe = Probe()
