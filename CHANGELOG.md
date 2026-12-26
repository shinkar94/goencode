# Changelog

## v0.6.1 - 2026-12-25 (draft - working tree, unreleased)

### Fixed

- A hardware/driver edge case no longer crashes the encode loop: in some
  driver states (observed live on QSV under AVLowLatency at ~frame 108)
  the encoder MFT hands back a buffer whose memory Lock succeeds but
  points at no data — the encode loop panicked instead of reporting
  anything. That now surfaces as a clean, descriptive error from `Encode`
  (the caller's existing error handling applies); the error text and the
  hardware backend's log line carry the full buffer classification
  (2D-lock attempt result, lock length) so a recurrence leaves a
  driver-behavior record instead of a bare panic value.

## v0.6.0 - 2026-12-22

### Added

- `ErrLeaked` sentinel (`encode.go`): `Close` on every async backend
  (software, hardware system-memory, GPU zero-copy) now returns an error
  wrapping `ErrLeaked` when the intentional-leak path fires — the event
  pump did not exit after the Close sentinel, so the COM references are
  deliberately left unreleased (releasing them under a live pump is a
  use-after-free; the v0.3.2 leak-not-crash discipline is unchanged).
  Distinguish with `errors.Is(err, ErrLeaked)`; when the pump recorded an
  error before dying, the returned error wraps that too. Previously the
  leak path returned a silent `nil` — indistinguishable from success.
  The encoder is still closed: `Encode` fails with "closed", a double
  `Close` stays a nil no-op.

### Fixed

- Close on a joined pump no longer leaks the references: the leak guard
  moved into the shared `pumpJoinMustLeak` helper (single source of truth
  for both backends' Close) — the only condition that makes releasing
  unsafe is a pump that was NOT observed to exit. A failed sentinel
  `QueueEvent` no longer forces the leak once the pump has joined: the
  pump died on its own, and the failed sentinel is then cosmetic (the
  broken generator that killed the pump also fails the queue call).
- Close nil-guards the transform touches (`ProcessMessage` drain/
  end-streaming, `Release`) on the software backend — a never-attached
  encoder closes cleanly, mirroring the hardware precedent.
- The GPU zero-copy path inherits both fixes through the embedded hwMFT;
  the VP stage release stays unconditional and runs after the hardware
  wind-down even on the leak path.

### Changed

- software `drainTTL` / `pumpJoinTTL` are package vars (the
  `hwNeedInputTTL` var-seam precedent) so tests can shorten the Close
  waits; values unchanged.
- The software backend adopts the hardware pump-failure discipline:
  `Encode` surfaces a recorded pump error ("software encoder event pump
  failed") instead of a clean-looking zero-packet stream, and `Close`
  reports it after the releases. Test seams: the `queueSentinel` Close
  sentinel seam and new deterministic no-COM leak tests pin the contract
  (negative control: with the leak guard disabled the new cases fail).

## v0.5.0 - 2026-12-18

### Added

- **GPU zero-copy backend (Phase B, windows/amd64)**: `NewGPUEncoder(opts,
  device)` builds a hardware H.264 encoder MFT bound to the CALLER's D3D11
  device (the capture device), fed per-frame GPU-converted NV12 textures —
  the CPU BGRA→NV12 conversion, the DDA staging readback and the NV12
  upload disappear. The device flows as an opaque `unsafe.Pointer` (no
  capture-package imports; goencode never releases the caller's device).
  The `GPUEncoder` interface embeds `Encoder` and adds
  `EncodeTexture(TextureFrame{Tex, Width, Height, PTS})`: the resident BGRA
  texture is read-only, converts to NV12 on the GPU (VideoProcessor),
  wraps via `MFCreateDXGISurfaceBuffer` and submits into the D3D-bound MFT;
  packets flow as `[]Packet` like `Encoder.Encode`. Ported from the proven
  hw-mft-lab dxgi input mode:
  - the device's adapter is PROBED (`IDXGIDevice::GetAdapter` →
    `GetDesc1`) and the hardware encoder MFT is chosen by vendor match
    with that adapter — the adapter is fixed, so there is no LUID shopping
    and no foreign attach (the Intel-QSV poisoning discipline); no
    vendor-matched MFT proves out → `HardwareUnavailableError` (fall back
    to the `NewEncoder` system-memory hardware path or software);
  - ownership (decision В4, release-after-submit — the B0 lab legs: zero
    faults, VRAM plateauing over 21000 frames on both vendors): every
    frame converts into a FRESH NV12 texture — nothing the MFT has seen is
    ever rewritten; the encoder drops its own texture/buffer/sample
    references right after `ProcessInput` returns (the MFT holds its own
    chain, D3D11 defers destruction until queued GPU work completes), so
    nothing is held to Close; the wind-down is drain →
    `NOTIFY_END_STREAMING` → pump sentinel/join → transform → device
    manager → VP stage, and the caller's device is never released;
  - flow control reuses the hardware pump discipline: the NeedInput gate
    before submit and the drain-until-packet HaveOutput loop (the shared
    drain loop was factored out of the v0.4.0 `Encode` — behavior
    unchanged there);
  - the frame carries NO cursor (decision В3 — GPU frames are cursor-less;
    the cursor overlay belongs to the client).
- `Options.ColorSpace` / `ColorSpaceBT601Studio` — the VideoProcessor
  color-space parameterization seam (decision В5): BT.601 studio range
  (16..235) is the zero-value, proven default — byte-parity with the CPU
  conversion path is lab-proven; any other value fails the
  `NewGPUEncoder` constructor (honest failure — the HDR/BT.2020 branch is
  a planned Phase B+ hook, not a silent substitution). The field is
  ignored by the system-memory hardware and software backends (their input
  contract is already-converted NV12 — the conversion belongs to the
  caller there).
- windows/386: `NewGPUEncoder` validates its arguments, then answers
  honestly with `HardwareUnavailableError` ("requires windows/amd64") —
  the 386 tablet keeps the software path (the hardware stub precedent).

### Changed

- `internal/mf` gains the `MFCreateDXGISurfaceBuffer` wrapper and
  `internal/d3d` gains the VideoProcessor stage and the device→adapter
  probe — additive; the v0.4.0 system-memory hardware backend and the
  software backend are untouched. Recorded finding: the hw-mft-lab notes
  carry a constant NAMED `iidIDXGIDevice1` whose VALUE
  ({54ec77fa-1377-4426-8d32-0a2c0e5d3c8e}) matches NEITHER
  `IID_IDXGIDevice` ({54ec77fa-1377-44e6-8c32-88fd5f44c84c}, dxgi.h:3118)
  NOR `IID_IDXGIDevice1` ({77db970f-6276-48ba-ba28-070143b4392c}) — the
  lab QI'd for IDXGIDevice1 with a value matching no interface, which
  fully explains the recorded E_NOINTERFACE/"broken interface resolution"
  bench quirk. goencode uses the SDK-true `IID_IDXGIDevice` value, proven
  live on both adapters of the i7 bench, and pinned by tests.
- GPU-path device-removal diagnostics: the hardware backend's
  `deviceRemovedReason` read moved behind a `removedReason` hook on the
  shared hwMFT — the system-memory path keeps reading its owned device,
  and the GPU path overrides the hook to read the CALLER's device
  (`ID3D11Device::GetDeviceRemovedReason`, slot 39). Without the hook a
  caller-device removal was reported as 0x00000000 (alive) exactly when
  the truth mattered.
- GPU-path VideoProcessor frame-rate pinning documented: the VP
  enumerator content-desc input/output rates are pinned to 30/1 (the
  lab's proven pass-through shape) regardless of `Options.Framerate` —
  inert by construction (rate hints only; the MFT media types carry the
  configured fps, and frame-at-a-time progressive Blt has no rate
  semantics; PTS/duration flow from the frame).

## v0.4.0 - 2026-12-17

### Added

- **hardware MFT backend (Phase A, windows/amd64)**: `Options.Backend` is
  a new additive knob — `""` / `"software"` keep today's behavior
  unchanged, `"auto"` attempts a hardware H.264 encoder MFT with
  unconditional software fallback, `"hardware"` fails honestly instead of
  falling back. The hardware path is fed per-frame **system-memory NV12**
  (the `Frame` contract is unchanged — no capture-side change, no DXGI
  textures yet). Every handshake step is ported from the proven
  hw-mft-lab discipline:
  - enumeration with `MFT_ENUM_FLAG_HARDWARE|ASYNCMFT`, NV12 → H264, on
    the correct video-encoder category;
  - Store codec extensions are skipped by friendly name (contains
    "extension", case-insensitive) — their activation fail-fasts natively
    in msvpxenc.dll (0xc0000409), uncapturable in-process;
  - the D3D device is created on the adapter matching the MFT's PCI vendor
    (intel 0x8086 / nvidia 0x10DE / amd 0x1002) BEFORE any other attach: a
    failed foreign-adapter attach poisons the Intel QSV runtime
    per-process; unmatched adapters fall back foreign-first, primary last
    (the documented caveat);
  - probe = throwaway activation + `UnlockAsync` +
    `MFT_MESSAGE_SET_D3D_MANAGER` + `SetOutputType(H264)` +
    `SetInputType(NV12)` before committing; the final activation is
    retried (driver activations can return S_OK with a nil object right
    after a probe cycle);
  - dual `UnlockAsync`, async event pump with NeedInput flow control, and
    an output drain loop (a hardware MFT can signal HaveOutput ahead of a
    ready access unit and will not re-arm NeedInput until every signaled
    output has been pulled);
  - input ownership: one fresh `MFCreateMemoryBuffer` copy per frame
    (never rewritten), the encoder's Go-side reference is released when
    the pump announces the NEXT NeedInput (live set bounded to in-flight
    frames), and any outstanding reference dies in Close after drain +
    `NOTIFY_END_STREAMING` + transform release;
  - output read IMF2DBuffer::Lock2D-first with the contiguous Lock
    fallback; stream-change (`MF_E_TRANSFORM_STREAM_CHANGE` 0xC00D6D61)
    handling requeries the stream info, reapplies the output type and
    keeps going.
- `HardwareUnavailableError` — returned by `NewEncoder` for
  `Backend:"hardware"` (and cached `"auto"` failures) when no hardware
  encoder MFT proves out: carries the `ProbeResult` snapshot and
  per-candidate failure lines (name, HRESULT, adapter LUID). Probe
  failures are cached per process (a wrong first attach can poison a
  vendor runtime for the whole process life).
- `BackendInfo` / `Informer` — optional diagnostics interface on
  `Encoder` (type-assert to read): backend, vendor token ("intel" /
  "nvidia" / "amd"), the matched adapter's DXGI LUID and a detail line;
  the software backend reports itself with empty vendor/LUID.

### Changed

- `Options.PreferHardware` now does what its documentation always
  promised: when `Backend` is empty it acts as the alias of `"auto"`
  (probe-gated hardware first, software fallback). An explicit `Backend`
  value takes precedence. The default (`""` without `PreferHardware`)
  stays software.
- `Options.LowLatency` applies to both backends (documented as
  software-only before); a hardware MFT without ICodecAPI keeps the
  default buffered pipeline.
- windows/386: the hardware backend is build-tag excluded (amd64-only).
  `Backend:"auto"` / `PreferHardware` behave as software with one fallback
  log line; `Backend:"hardware"` returns the honest
  `HardwareUnavailableError`. 386 behavior is otherwise unchanged.
- New internal packages (`internal/mf` extensions and `internal/d3d`) —
  the public API change is additive only; existing signatures and the
  software construction path are untouched.

## v0.3.3 - 2026-12-16

### Fixed

- **probe category GUID**: `MFTEnumEx` was called with a mistyped
  `MF_CATEGORY_VIDEO_ENCODER` value (`{F79EAC7D-E545-438D-B8B3-728F0338821B}`
  instead of the SDK literal `{F79EAC7D-E545-4387-BDEE-D647D7BDE42A}`). The
  wrong GUID matches no registered category, so every enumeration silently
  came back empty: `Probe()` never reported hardware encoders — probe
  results were uninformative on all machines, and hardware answers were
  always false. The probe now references `mf.CategoryVideoEncoder`, the
  correct constant already used by the encoder path (single source of
  truth). With the fix, machines with registered hardware encoder MFTs
  report `Hardware=true` and `NewEncoder` stays on the software path (v1
  semantics unchanged).

- **`IMFMediaEvent::GetType` slot**: the event wrapper called vtable slot 3
  — which on `IMFMediaEvent` is `IMFAttributes::GetItem` (the interface
  derives `IMFAttributes`, whose 30 methods occupy slots 3-32), not
  `IMFMediaEvent::GetType` (slot 33). The misrouted call passed a 4-byte
  value as the 12-byte GUID key (stack overread), its HRESULT was
  discarded, and the event type stayed 0 — the async event pump's
  `switch typ` never dispatched, so the async path was dead code masked by
  the sync fallback. The slot constant is now 33.

- **`IMFMediaEvent::GetStatus` slot**: the same discarded-HRESULT pattern
  called slot 5 (`IMFAttributes::CompareItem`) instead of
  `IMFMediaEvent::GetStatus` (slot 35). The SDK block is GetType=33,
  GetExtendedType=34, GetStatus=35, GetValue=36. Both slot values are now
  pinned by `TestEventSlotConstantsPinned`, and the probe GUID by
  `TestCategoryVideoEncoderPinned`.

## v0.3.2 - 2026-12-15

### Fixed

- **software MFT teardown**: the async event-pump channels (`needInput`,
  `haveOutput`, `drained`, `errCh`, `pumpDone`) were never initialized —
  nil since v0.1.0. On machines where the encoder MFT engages async mode,
  `Encode` burned a 2 s timeout per frame and pump exit panicked on
  `close(nil)`; worse, `Close` released the `IMFTransform` and
  `IMFMediaEventGenerator` references (two AddRefs of one COM object)
  while the pump goroutine was still parked inside
  `IMFMediaEventGenerator::GetEvent` — a use-after-free. The channels are
  now allocated when async mode engages, and `Close` stops the pump with
  a sentinel (a `stopping` flag plus a synthetic `MEError` posted through
  `QueueEvent`) and joins it (2 s bound) before any reference is
  released; if the pump does not exit, both references are deliberately
  leaked instead of released under a live pump. Sync-mode machines are
  behavior-identical to before.

- **H.264 output profile attribute**: `MF_MT_MPEG2_PROFILE` was written
  with a packed `SetUINT64` (a UI8 idiom miscopied onto an enum
  attribute), so the encoder MFT — which reads it as VT_UI4 — silently
  ignored it and produced its default profile (SPS `profile_idc`
  77/Main on the dev bench; 0x64/High in the captured v0.3.1 sample)
  instead of Baseline. It is now a plain `SetUINT32(..., 66)`
  (`eAVEncH264VProfile_Base`), proven by readback of the committed output
  type and by the live SPS `profile_idc == 66` assertion.

## v0.3.1 - 2026-12-02

### Fixed

- `Options.LowLatency` was accepted but ignored (a documented no-op). It
  now wires `CODECAPI_AVLowLatencyMode` on the software encoder MFT via
  ICodecAPI before streaming starts; a MFT without ICodecAPI keeps the
  default buffered behavior. Measured on the lab bench: the encoder
  pipeline queue drops from 13 frames (~433 ms at 30 FPS) to 0, warm-up
  from 14 frames to 1.

## v0.3.0 - 2026-11-29

### Removed

- **openh264 fallback backend**: `NewEncoder` returns to the v0.1.2
  MFT-only semantics (`Probe()` → software MFT → `ErrNoEncoder`); the
  auto/trial construction policy introduced in v0.2.0 is gone with it.
- `Options.PreferBackend` and the `PreferAuto` / `PreferMFT` /
  `PreferOpenH264` constants (introduced in v0.2.0). `PreferHardware`
  stays reserved for v2.
- The bundled Cisco openh264 binaries (win32 and win64 DLLs) and their
  license/provenance files; the `internal/openh264` package is deleted
  entirely.

Removed by owner decision after a licensing review: the Cisco binary
patent grant conditions are incompatible with the embedded distribution
model. If your setup needs the fallback backend, pin v0.2.0.

## v0.2.0 - 2026-11-29

### Added

- **openh264 fallback backend**: `NewEncoder` (auto policy, the default)
  now falls back to a bundled Cisco openh264 2.4.0 DLL when Media
  Foundation is absent or the software encoder MFT is unusable;
  `Backend()` reports `"openh264"` for it. The DLLs are embedded per
  architecture, extracted to `%LOCALAPPDATA%\goencode\openh264\` (with a
  pinned-SHA256 file name and hash verification of the written file) and
  loaded by absolute path only. See
  `internal/openh264/assets/PROVENANCE.md` and
  `internal/openh264/assets/LICENSE.openh264-binary.txt`.
- `Options.PreferBackend` (`"auto"` / `"mft"` / `"openh264"`, "" = auto;
  unknown values fail the constructor). `PreferHardware` stays reserved
  for v2, no effect today.
- Auto-policy construction: the software MFT is trial-encoded with up to
  5 synthetic gray frames (2s budget); a failure closes the MFT, logs
  `[goencode] MFT unusable (<err>) — falling back to openh264` and builds
  the openh264 encoder instead. The trial failure is cached per process,
  so later constructors skip the MFT entirely.
- NV12→I420 conversion kernel for the openh264 path: scalar, zero-alloc
  (persistent planes sized at construction; Y aliases `Frame.Data` when
  `Stride == Width`, UV always split into w/2 × h/2 planes). Steady-state
  encoding allocates only the returned `Packet.Data`.
- windows/386 support for the openh264 backend: per-arch struct layouts
  with over-allocated tail padding, `uiTimeStamp` pinned to 0 on 386, and
  a pinned per-arch layout table checked by
  `TestOpenH264StructLayout`. Tests execute the win32 DLL under WOW64.

### Fixed

- Machines that accept encoder input but never produce output
  (E_INVALIDARG, the known broken-MFT case) now get a working stream via
  the fallback instead of a silent no-output encoder.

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
