# Changelog

## v0.0.1 (uncommitted — under review)

### Added
- `Encoder` contract: NV12 `Frame` in → Annex-B `Packet` out, `Backend()`
  truthful-stats tag, low-latency `Options`.
- `Probe()` / `ProbeResult`: real `MFTEnumEx` enumeration of H.264 encoder
  MFT classes (hardware / software), pure syscall, no cgo; safe zeros on
  missing Media Foundation.
- Windows amd64 + 386 build targets; tests run on both architectures
  (386 executes the probe under WOW64).
