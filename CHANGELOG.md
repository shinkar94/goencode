# Changelog

## v0.1.2 - 2026-11-29

### Fixed

- Software encoder MFT input media type declared as NV12 (was IYUV). The
  `Frame` contract hands the encoder a packed NV12 buffer; the MFT read it
  as planar IYUV — luma survived, chroma scrambled (monochrome/green
  artifacts). Regression test `TestSoftwareMFTInputSubtypeNV12` asserts the
  declared input subtype.

## v0.1.1 - 2026-11-28

Validated on real windows/386 hardware (Atom Z3735F, Windows 10 1803 x86):
the isolated encoder test passed three runs in a row (SPS/keyframe/Annex-B
verified), and the full streaming bench (capture → NV12 → H264) ran all
scenarios with zero crashes, `encoderBackend=software`.

### Fixed

- windows/386: every COM vtable call is padded with four zero stack slots
  (`syscall.SyscallN`). Some 32-bit mfplat methods read hidden slots beyond
  their declared signatures and write through them when non-null — the
  reads now see zeros and stay harmless (crashes on real 386 hardware and
  under WOW64: `IMFMediaBuffer::Lock`, `ConvertToContiguousBuffer`).
  amd64 behavior is unchanged.
- Removed the custom windows/386 call assembly: its declared stack frame
  was never allocated, so all frame-pointer references read with an 8-byte
  shift. `syscall.SyscallN` handles the stdcall callee-pops safely.
- Removed per-arch `lockExtraSlot` / `sampleBytesDirect` helpers — the
  padding covers both quirks with one mechanism.
- Corrected `IID_IMFMediaBuffer` to the SDK value (045FA593-8799-42B8-...).

### Added

- First-encode stage markers (`stage sample/input/output/bytes`, once per
  encoder, stderr) for crash localization on target hardware.

## v0.1.0 - 2026-11-26

### Added

- Software H.264 encoder MFT backend: dual-mode `IMFTransform` driver —
  async mode via `IMFMediaEventGenerator` event pump, sync mode via
  ProcessInput + ProcessOutput polling.
- `internal/mf` syscall layer: COM vtable dispatch, wrappers for
  IMFMediaType / IMFSample / IMFTransform / IMFMediaEventGenerator, per-arch
  `MFTEnumEx` (16-byte GUIDs by value on 386), MFStartup with
  MFSTARTUP_NOSOCKET, media type / sample / buffer factories.
- `Encoder` contract: NV12 `Frame` in → Annex-B `Packet` out, `Backend()`
  truthful-stats tag, low-latency `Options`.
- `Probe()` / `ProbeResult`: real `MFTEnumEx` enumeration of H.264 encoder
  MFT classes (hardware / software), pure syscall, no cgo; safe zeros on
  missing Media Foundation.
- Windows amd64 + 386 build targets; tests run on both architectures
  (386 executes the probe under WOW64).
- Output media type sets `MF_MT_AVG_BITRATE` explicitly: the software MFT
  fails `SetOutputType` without it.
