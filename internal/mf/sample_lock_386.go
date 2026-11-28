//go:build windows && 386

package mf

// lockExtraSlot makes IMFMediaBuffer::Lock a four-stack-slot call: the
// 32-bit implementation pops four slots (ret 0x10) and faults on the
// documented three (п. 17 journal, real 386 hardware + WOW64 verified).
const lockExtraSlot = true
