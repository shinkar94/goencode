//go:build windows && amd64

package openh264

import _ "embed"

// dllBytes is the Cisco-built win64 openh264 2.4.0 DLL, embedded so each
// binary carries exactly its own architecture's blob (no Git LFS, no
// runtime download). See assets/PROVENANCE.md for the source, archive
// snapshots and the re-verified hashes.
//
//go:embed assets/win64/openh264-2.4.0-win64.dll
var dllBytes []byte

const (
	dllBaseName = "openh264-2.4.0-win64.dll"
	// dllSHA256 pins the exact DLL bytes; the extraction path re-hashes
	// against this constant on every process start.
	dllSHA256 = "fb18f5e4b912c9066b55b09fa558c5f5b0c3fb88e5add931ac3aac263d1a3ca0"
)
