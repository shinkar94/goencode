//go:build amd64

package mf

// lockExtraSlot is false on amd64: the 64-bit IMFMediaBuffer::Lock uses the
// documented three-slot calling convention (this, ppbBuffer, pcbMaxLength).
const lockExtraSlot = false
