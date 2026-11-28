//go:build windows

package goencode

// Staged 386 diagnostics for the real-386 MFT crash (tablet run of
// 2026-11-28: the process died inside mfplat!Lock of a fresh memory
// buffer, AV write into the Go text segment). Each stage is a separate
// test so a crash isolates exactly one stage per process run — the bat
// invokes them one -test.run at a time. Everything is printed with
// fmt.Println (unbuffered) so the dumps survive the crash.
// Gated behind GOENCODE_PROBE386=1: never runs in CI or by accident.

import (
	"fmt"
	"os"
	"runtime/debug"
	"testing"
	"unsafe"

	"github.com/shinkar94/goencode/internal/mf"
	"golang.org/x/sys/windows"
)

func probeGate(t *testing.T) {
	if os.Getenv("GOENCODE_PROBE386") != "1" {
		t.Skip("set GOENCODE_PROBE386=1 for the staged probe")
	}
}

// codeBytes reads n bytes at a code pointer (fault-safe via panic-on-fault).
func codeBytes(p unsafe.Pointer, n int) []byte {
	old := debug.SetPanicOnFault(true)
	defer func() {
		debug.SetPanicOnFault(old)
		if r := recover(); r != nil {
			// leave whatever was copied
		}
	}()
	out := make([]byte, n)
	src := (*[1 << 20]byte)(p)[:n:n]
	copy(out, src)
	return out
}

// dumpWords prints n uintptr-sized words at p (raw memory probe).
func dumpWords(label string, p unsafe.Pointer, words int) {
	old := debug.SetPanicOnFault(true)
	defer func() {
		debug.SetPanicOnFault(old)
		if r := recover(); r != nil {
			fmt.Printf("[%s] dump faulted: %v\n", label, r)
		}
	}()
	wordsSlice := (*[1 << 20]uintptr)(p)[:words:words]
	fmt.Printf("[%s] base=%#x:\n", label, uintptr(p))
	for i := 0; i < words; i++ {
		fmt.Printf("[%s] +%02x = %#08x\n", label, i*4, wordsSlice[i])
	}
}

// slot reads one vtable entry (typed array keeps vet happy and the object
// referenced).
func slot(vtable unsafe.Pointer, i int) unsafe.Pointer {
	return (*[16]unsafe.Pointer)(vtable)[i]
}

// TestP0_MFStartupOnly: platform start, nothing else.
func TestP0_MFStartupOnly(t *testing.T) {
	probeGate(t)
	mf.Startup()
	if !mf.Started() {
		t.Fatal("MFStartup failed")
	}
	fmt.Println("[P0] MFStartup ok")
}

// TestP1_BufferDumpLock: MFStartup -> CreateMemoryBuffer -> dump the raw
// object and its vtable -> Lock -> Unlock. On amd64 this exact sequence
// works; the dump lets the 386 object layout be compared word by word.
// Lock is intentionally the LAST action — a fault inside the callee kills
// the process, and every dump line is already on stdout.
func TestP1_BufferDumpLock(t *testing.T) {
	probeGate(t)
	mf.Startup()
	if !mf.Started() {
		t.Fatal("MFStartup failed")
	}
	fmt.Println("[P1] MFStartup ok")

	buf, hr := mf.CreateMemoryBuffer(115200)
	if hr != 0 || buf == nil {
		t.Fatalf("CreateMemoryBuffer: hr=0x%08x buf=%v", hr, buf)
	}
	fmt.Printf("[P1] buffer=%#x hr=0\n", uintptr(buf))

	vtbl := *(*unsafe.Pointer)(buf)
	fmt.Printf("[P1] vtable=%#x\n", uintptr(vtbl))
	dumpWords("obj", buf, 8)
	dumpWords("vtbl", vtbl, 10)

	fmt.Println("[P1] calling Lock (slot 3) — a crash here is THE finding")
	dst, maxLen, err := mf.LockBufferProbe(buf)
	fmt.Printf("[P1] Lock returned: dst=%#x maxLen=%d err=%v\n", uintptr(dst), maxLen, err)
	if err == nil {
		mf.UnlockBufferProbe(buf, dst)
		fmt.Println("[P1] Unlock ok")
	}
}

// TestP2_QIMediaBuffer: the COM-contract check. MFCreateMemoryBuffer's
// returned pointer is supposed to BE IMFMediaBuffer; QueryInterface proves
// it and hands back the canonical interface pointer. On a multi-interface
// object QI can return an ADJUSTED pointer whose slot 3 differs from the
// primary's — and Lock via the QI'd pointer is the LAST action.
func TestP2_QIMediaBuffer(t *testing.T) {
	probeGate(t)
	mf.Startup()
	if !mf.Started() {
		t.Fatal("MFStartup failed")
	}
	buf, hr := mf.CreateMemoryBuffer(115200)
	if hr != 0 || buf == nil {
		t.Fatalf("CreateMemoryBuffer: hr=0x%08x buf=%v", hr, buf)
	}
	fmt.Printf("[P2] buffer=%#x\n", uintptr(buf))

	// QI mechanics sanity: IUnknown must always succeed.
	iidUnk := windows.GUID{
		Data1: 0x00000000, Data2: 0x0000, Data3: 0x0000,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	unk, uhr := mf.QueryInterface(buf, &iidUnk)
	fmt.Printf("[P2] QI(IUnknown): hr=0x%08x ptr=%#x\n", uhr, uintptr(unk))
	if unk != nil {
		mf.Release(unk)
	}

	qi, qhr := mf.QueryInterface(buf, &mf.IIDIMFMediaBuffer)
	fmt.Printf("[P2] QI(IMFMediaBuffer 0450D1A7): hr=0x%08x ptr=%#x\n", qhr, uintptr(qi))

	// Second candidate: the GUID this session initially guessed. On amd64
	// slot-3 Lock demonstrably works, so whichever candidate QIs S_OK there
	// is the real IID_IMFMediaBuffer.
	iidAlt := windows.GUID{
		Data1: 0x26a66301, Data2: 0xf38d, Data3: 0x4fc6,
		Data4: [8]byte{0x9a, 0x47, 0xe0, 0x3e, 0xd9, 0x31, 0xc3, 0x98},
	}
	qi2, qhr2 := mf.QueryInterface(buf, &iidAlt)
	fmt.Printf("[P2] QI(IMFMediaBuffer 26A66301): hr=0x%08x ptr=%#x\n", qhr2, uintptr(qi2))
	if qi2 != nil {
		qvt2 := *(*unsafe.Pointer)(qi2)
		fmt.Printf("[P2] alt qi vtable=%#x slot3=%#x prologue: % x\n",
			uintptr(qvt2), uintptr(slot(qvt2, 3)), codeBytes(slot(qvt2, 3), 16))
	}

	// Vtable comparison: primary slot 3 vs QI'd slot 3 (+ full code dump
	// of the primary Lock for offline disassembly).
	pri := *(*unsafe.Pointer)(buf)
	fmt.Printf("[P2] primary vtable=%#x\n", uintptr(pri))
	fmt.Printf("[P2] primary slot3=%#x full code:\n", uintptr(slot(pri, 3)))
	for i := 0; i < 128; i += 16 {
		fmt.Printf("[P2] +%03x: % x\n", i, codeBytes(unsafe.Pointer(uintptr(slot(pri, 3))+uintptr(i)), 16))
	}

	if qhr == 0 && qi != nil {
		qvt := *(*unsafe.Pointer)(qi)
		fmt.Printf("[P2] qi vtable=%#x (equal=%v)\n", uintptr(qvt), qvt == pri)
		fmt.Printf("[P2] qi slot3=%#x prologue: % x\n",
			uintptr(slot(qvt, 3)), codeBytes(slot(qvt, 3), 16))
		fmt.Println("[P2] calling Lock via the QI'd pointer — a crash here is THE finding")
		dst, maxLen, err := mf.LockBufferProbe4(qi)
		fmt.Printf("[P2] Lock(4-slot) returned: dst=%#x maxLen=%d err=%v\n", uintptr(dst), maxLen, err)
		if err == nil {
			mf.UnlockBufferProbe(qi, dst)
			fmt.Println("[P2] Unlock ok")
		}
		mf.Release(qi)
	} else {
		fmt.Println("[P2] QI(IMFMediaBuffer) failed — the primary interface is NOT IMFMediaBuffer")
	}
	mf.Release(buf)
	fmt.Println("[P2] done")
}
