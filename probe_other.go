//go:build !windows || !(386 || amd64)

package goencode

// Media Foundation does not exist on this platform.
func Probe() ProbeResult { return ProbeResult{} }
