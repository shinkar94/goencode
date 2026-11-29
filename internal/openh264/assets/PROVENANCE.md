# openh264 DLL provenance

The bundled binaries are the **Cisco-prebuilt openh264 2.4.0 Windows DLLs**,
unmodified. They are `go:embed`ed per architecture and re-hashed at every
extraction against the pinned constants in `../embed_windows_386.go` /
`../embed_windows_amd64.go`.

## Source

- Upstream: `https://ciscobinary.openh264.org/openh264-2.4.0-win32.dll.bz2`
  and `https://ciscobinary.openh264.org/openh264-2.4.0-win64.dll.bz2`
  (the URLs published in the openh264 repo `RELEASES` file).
- Capture path: **Internet Archive snapshots dated 2023-12-19** of the
  `ciscobinary.openh264.org` URLs above (both `openh264-2.4.0`).
- Verification baseline: `bench/openh264-lab/README.txt` in the ADANI
  workspace (hashes re-verified there on 2026-11-29) and re-computed at
  the copy into this package (2026-11-29).

## Hashes (recomputed 2026-11-29 at copy time)

| file | size (B) | SHA256 |
|---|---|---|
| `win32/openh264-2.4.0-win32.dll.bz2` | 388064 | `1d34b5e96255c1e2afdb2d0277a66e6adc7775303050e56153fa4e76db213b0f` |
| `win32/openh264-2.4.0-win32.dll` | 812128 | `0fbad42823290ba285f79cc79f9b435627aa3733943f246bdf571edf607a2183` |
| `win64/openh264-2.4.0-win64.dll.bz2` | 457138 | `3a67b4968617301ca6ff8f7d1e1679efafe362b0eff862127917dfbf68e830d6` |
| `win64/openh264-2.4.0-win64.dll` | 987232 | `fb18f5e4b912c9066b55b09fa558c5f5b0c3fb88e5add931ac3aac263d1a3ca0` |

Each `.bz2` decompresses to exactly the DLL hash listed next to it.

## Upgrade procedure

1. Download the new `openh264-<version>-win{32,64}.dll.bz2` (Cisco binary
   from `ciscobinary.openh264.org`; use an Internet Archive snapshot when
   reproducing an older capture).
2. Decompress and verify: `sha256sum` the bz2 and the decompressed DLL;
   record both in the table above.
3. Copy the decompressed DLLs into `win32/` / `win64/` keeping the
   `openh264-<version>-win{32,64}.dll` names.
4. Update the pinned constants: `dllBaseName`, `dllSHA256` and the
   `//go:embed` paths in `embed_windows_386.go` / `embed_windows_amd64.go`,
   plus the version assert in `../loader_windows.go` (expects 2.4.0
   today — bump it).
5. Re-run the ABI checks against the new headers before trusting a major
   upgrade: `go test ./internal/openh264` (pinned struct tables) and one
   live encode on both architectures.
6. Update `LICENSE.openh264-binary.txt` if Cisco republishes the binary
   license, and this file.

## Self-compilation is prohibited

Do **not** build openh264 from source to replace these binaries. The
MPEG LA royalty coverage and the patent grant cover **Cisco's binaries
only**; a self-built DLL would carry no patent license and shift the
H.264 licensing burden onto every consumer of this package.
