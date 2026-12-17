//go:build windows && (386 || amd64)

package goencode

import "strings"

// Backend-backend pure helpers shared by both Windows architectures: the
// hardware backend (amd64) uses them during enumeration; the 386 build
// keeps them for the sentinel tests and the honest-unavailable path.

// PCI vendor IDs (dxgi adapter vendor / hw-mft-lab vendorFor).
const (
	pciVendorIntel  = 0x8086
	pciVendorNVIDIA = 0x10DE
	pciVendorAMD    = 0x1002
)

// vendorIDForName maps a hardware MFT's friendly name to its vendor's PCI
// ID so the device-manager adapter can be picked BEFORE any attach attempt
// (hw-mft-lab vendorFor). 0 = unknown vendor.
func vendorIDForName(name string) uint32 {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "intel"):
		return pciVendorIntel
	case strings.Contains(n, "nvidia"):
		return pciVendorNVIDIA
	case strings.Contains(n, "amd"), strings.Contains(n, "radeon"):
		return pciVendorAMD
	}
	return 0
}

// vendorTokenForID renders the PCI ID as the BackendInfo vendor token.
func vendorTokenForID(id uint32) string {
	switch id {
	case pciVendorIntel:
		return "intel"
	case pciVendorNVIDIA:
		return "nvidia"
	case pciVendorAMD:
		return "amd"
	}
	return ""
}

// isStoreCodecExtension reports whether an activation's friendly name
// must never be activated: Store codec extensions (e.g.
// VP9VideoExtensionEncoder, name contains "extension") and the
// Store-delivered DX12 encoder ("Microsoft AVC DX12 Encoder" — no
// "extension" substring, observed as a live enumeration candidate on the
// i7 bench) fail-fast natively inside their DLLs on some machines,
// killing the whole process — the only protection is not to activate them
// at all (hw-mft-lab dumpActivation guard, extended in the v0.4.0 review).
func isStoreCodecExtension(name string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "extension") || strings.Contains(n, "dx12")
}
