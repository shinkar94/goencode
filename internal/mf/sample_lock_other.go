//go:build !386 && !amd64

package mf

// Non-matching architectures: the documented three-slot Lock.
const lockExtraSlot = false
