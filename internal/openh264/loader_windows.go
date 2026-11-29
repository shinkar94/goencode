//go:build windows && (386 || amd64)

package openh264

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// permanentError marks load failures that cannot change on retry: the
// DLL file is on disk and hash-valid but unusable (missing export,
// LoadLibrary refusal, wrong codec version). These are cached for the
// process lifetime; extraction-stage failures (locks, disk-full, lost
// rename races) are transient and retried on the next constructor call.
type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

func permanent(err error) bool {
	var pe *permanentError
	return errors.As(err, &pe)
}

// The bundled DLL is extracted once per process to
// %LOCALAPPDATA%\goencode\openh264\ (os.TempDir fallback when the
// variable is unset) and loaded from that absolute path only — never from
// the working directory or a PATH search. The extracted file carries the
// pinned SHA256 prefix in its name, so stale copies from older versions
// coexist instead of colliding. A successful load happens exactly once
// per process; a permanent failure is cached once; transient failures
// leave the state open for a retry.
var (
	loadMu                sync.Mutex
	loadDone              bool // final verdict recorded (success or permanent failure)
	loadedDLL             *syscall.LazyDLL
	procCreateSVCEncoder  *syscall.LazyProc // codec_api.h:545
	procDestroySVCEncoder *syscall.LazyProc // codec_api.h:552
	procGetCodecVersionEx *syscall.LazyProc // codec_api.h:586
	loadError             error
)

// dllPath is the extraction target:
// <dir>\goencode\openh264\openh264-2.4.0-win{32,64}-<sha256[0:12]>.dll.
func dllPath() string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	name := fmt.Sprintf("%s-%s.dll", strings.TrimSuffix(dllBaseName, ".dll"), dllSHA256[:12])
	return filepath.Join(base, "goencode", "openh264", name)
}

// ensureLoaded extracts, verifies and loads the bundled DLL once per
// process, resolving the three exports up front and asserting the codec
// version. Only success and permanentError are cached; transient
// failures (e.g. a rename losing to another process's lock) return and
// are retried by the next constructor call.
func ensureLoaded() error {
	loadMu.Lock()
	defer loadMu.Unlock()
	if loadDone {
		return loadError
	}
	err := loadBundled()
	if err != nil && !permanent(err) {
		return err // transient: keep retrying on later calls
	}
	loadDone = true
	loadError = err
	return err
}

func loadBundled() error {
	final := dllPath()
	if err := extractIfNeeded(final); err != nil {
		return fmt.Errorf("openh264: extract %s: %w", final, err)
	}

	// Absolute path with separators: NewLazyDLL hands it straight to
	// LoadLibrary, disabling the default PATH search.
	d := syscall.NewLazyDLL(final)
	procs := []*syscall.LazyProc{
		d.NewProc("WelsCreateSVCEncoder"),
		d.NewProc("WelsDestroySVCEncoder"),
		d.NewProc("WelsGetCodecVersionEx"),
	}
	for _, p := range procs {
		if err := p.Find(); err != nil {
			return &permanentError{fmt.Errorf("openh264: export %s: %w", p.Name, err)}
		}
	}
	if err := d.Load(); err != nil {
		return &permanentError{fmt.Errorf("openh264: LoadLibrary: %w", err)}
	}
	loadedDLL = d
	procCreateSVCEncoder, procDestroySVCEncoder, procGetCodecVersionEx = procs[0], procs[1], procs[2]

	var v openh264Version
	procGetCodecVersionEx.Call(uintptr(unsafe.Pointer(&v))) // void return
	runtime.KeepAlive(&v)
	if v.uMajor != 2 || v.uMinor != 4 || v.uRevision != 0 {
		return &permanentError{fmt.Errorf("openh264: codec version %d.%d.%d, want 2.4.0", v.uMajor, v.uMinor, v.uRevision)}
	}
	return nil
}

// extractIfNeeded materializes the embedded DLL at final. An existing file
// is hash-checked first; only a mismatch (corrupted or partially written
// cache) triggers a rewrite. The fresh copy goes to <final>.tmp.<pid>
// (O_CREATE|O_EXCL), is hashed against the pinned constant, and is moved
// over final with os.Rename — a failed run never leaves a hash-broken
// file in place of a good one.
func extractIfNeeded(final string) error {
	if data, err := os.ReadFile(final); err == nil && sha256.Sum256(data) == pinnedSum() {
		return nil // reuse: hash-valid
	}

	dir := filepath.Dir(final)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", final, os.Getpid())
	// TODO(v0.2.1): sweep stale .tmp.<pid> files left by crashed runs.
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		// A stale temp file from a crashed same-pid run must not wedge
		// extraction forever.
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		os.Remove(tmp)
		f, err = os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
	}
	_, werr := f.Write(dllBytes)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp)
		if werr != nil {
			return werr
		}
		return cerr
	}

	// Hash the written file (not the embedded bytes) against the pinned
	// constant before publishing it.
	data, err := os.ReadFile(tmp)
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if sha256.Sum256(data) != pinnedSum() {
		os.Remove(tmp)
		return errors.New("written DLL hash mismatch — refusing to rename")
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		// Rename races and locks are expected under concurrency: another
		// process may have published a valid file (and mapped it with
		// LoadLibrary) between our first check and this rename. Re-hash
		// whatever sits at final now and reuse it when it matches the
		// pin; only a genuinely missing/corrupt file turns this into a
		// transient error for the next constructor call.
		if data, rerr := os.ReadFile(final); rerr == nil && sha256.Sum256(data) == pinnedSum() {
			return nil
		}
		return err
	}
	log.Printf("[goencode] openh264: extracted %s (sha256 ok)", final)
	return nil
}

func pinnedSum() [32]byte {
	sum, err := hex.DecodeString(dllSHA256)
	if err != nil || len(sum) != 32 {
		panic("openh264: invalid pinned dllSHA256 constant")
	}
	var out [32]byte
	copy(out[:], sum)
	return out
}
