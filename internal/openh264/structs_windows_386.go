//go:build windows && 386

package openh264

import "unsafe"

// Struct layouts for windows/386. Pointers are 4 bytes; Go aligns int64
// fields to 4 while the MSVC x86 ABI aligns long long to 8, so uiTimeStamp
// fields may sit one dword off the DLL's view of the same struct. The
// defense is total zeroing (fresh Go values are already zero) plus
// uiTimeStamp pinned to 0 on 386 (newSourcePicture): every byte the DLL
// may read at either offset is 0. Tail padding keeps every field the DLL
// may write inside the Go allocation even if its struct is the larger
// variant. Offsets are pinned by TestOpenH264StructLayout.

// SSourcePicture, codec_app_def.h:655-662. Natural size 52; padded to 72
// (>= the 64 B required headroom).
type sourcePicture struct {
	iColorFormat int32             // off 0,  codec_app_def.h:656 (EVideoFormatType)
	iStride      [4]int32          // off 4,  codec_app_def.h:657
	pData        [4]unsafe.Pointer // off 20, codec_app_def.h:658
	iPicWidth    int32             // off 36, codec_app_def.h:659
	iPicHeight   int32             // off 40, codec_app_def.h:660
	uiTimeStamp  int64             // off 44 (Go); MSVC x86 reads 48 — always 0 on 386
	_            [20]byte          // tail padding: size 72 >= 64
}

// SLayerBSInfo, codec_app_def.h:623-638. Size 28.
type layerBSInfo struct {
	uiTemporalId     uint8          // off 0,  codec_app_def.h:624
	uiSpatialId      uint8          // off 1,  codec_app_def.h:625
	uiQualityId      uint8          // off 2,  codec_app_def.h:626
	_                [1]byte        // pad off 3 (EVideoFrameType aligns 4)
	eFrameType       int32          // off 4,  codec_app_def.h:627
	uiLayerType      uint8          // off 8,  codec_app_def.h:628
	_                [3]byte        // pad off 9-11
	iSubSeqId        int32          // off 12, codec_app_def.h:634
	iNalCount        int32          // off 16, codec_app_def.h:635
	pNalLengthInByte unsafe.Pointer // off 20, codec_app_def.h:636 (int* per-NAL lengths)
	pBsBuf           unsafe.Pointer // off 24, codec_app_def.h:637
}

// SFrameBSInfo, codec_app_def.h:643-650. Natural size 3604; padded to 4128
// (>= the required headroom) so the DLL's larger 8-aligned variant still
// fits.
type frameBSInfo struct {
	iLayerNum         int32                           // off 0,    codec_app_def.h:644
	sLayerInfo        [maxLayerNumOfFrame]layerBSInfo // off 4,    codec_app_def.h:645
	eFrameType        int32                           // off 3588, codec_app_def.h:647
	iFrameSizeInBytes int32                           // off 3592, codec_app_def.h:648
	uiTimeStamp       int64                           // off 3596 (Go, 4-aligned; never read back)
	_                 [524]byte                       // tail padding: size 4128
}
