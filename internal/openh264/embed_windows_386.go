//go:build windows && 386

package openh264

import _ "embed"

// dllBytes is the Cisco-built win32 openh264 2.4.0 DLL, embedded so each
// binary carries exactly its own architecture's blob (no Git LFS, no
// runtime download). See assets/PROVENANCE.md for the source, archive
// snapshots and the re-verified hashes.
//
//go:embed assets/win32/openh264-2.4.0-win32.dll
var dllBytes []byte

const (
	dllBaseName = "openh264-2.4.0-win32.dll"
	// dllSHA256 pins the exact DLL bytes; the extraction path re-hashes
	// against this constant on every process start.
	dllSHA256 = "0fbad42823290ba285f79cc79f9b435627aa3733943f246bdf571edf607a2183"
)
