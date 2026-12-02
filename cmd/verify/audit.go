package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	ddzstd "github.com/DataDog/zstd"
	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

const (
	CanonicalDatasetPath   = `X:\Temp\Sol\测试\Solana_476497000-476497999.json`
	CanonicalDatasetBytes  = 1450472942
	CanonicalDatasetSHA256 = "126507cceffbb1449e01fcbec6f46e4ac339f963abb4e9ff7f7bdf53d4ee8ee4"
	BaselineLazy15STBytes  = 163044065
	BaselineV4STBytes      = 28344315
	MaxAllowedWindowBytes  = uint64(1 << zstdwrap.DefaultWindowLog) // 128 MiB = 1 << 27 (--long=27)
	MaxRFC8878BlockSize    = uint64(128 << 10)
)

type processMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

var (
	modPsapi   = syscall.NewLazyDLL("psapi.dll")
	modKernel  = syscall.NewLazyDLL("kernel32.dll")
	procGetMem = modPsapi.NewProc("GetProcessMemoryInfo")
	procGetCur = modKernel.NewProc("GetCurrentProcess")
)

func getRSSBytes() (peakRSS, curRSS, privateBytes uint64) {
	h, _, _ := procGetCur.Call()
	var pmc processMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r, _, _ := procGetMem.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r != 0 {
		return uint64(pmc.PeakWorkingSetSize), uint64(pmc.WorkingSetSize), uint64(pmc.PrivateUsage)
	}
	return 0, 0, 0
}

func updateMaxU64(dst *atomic.Uint64, v uint64) {
	for {
		cur := dst.Load()
		if v <= cur {
			return
		}
		if dst.CompareAndSwap(cur, v) {
			return
		}
	}
}

type memSampler struct {
	stop          atomic.Bool
	peakHeapAlloc atomic.Uint64
	peakRSS       atomic.Uint64
	done          chan struct{}
}

func startMemSampler() *memSampler {
	ms := &memSampler{done: make(chan struct{})}
	go func() {
		defer close(ms.done)
		var m runtime.MemStats
		sample := func() {
			runtime.ReadMemStats(&m)
			updateMaxU64(&ms.peakHeapAlloc, m.HeapAlloc)
			pRSS, _, _ := getRSSBytes()
			updateMaxU64(&ms.peakRSS, pRSS)
		}
		for !ms.stop.Load() {
			sample()
			time.Sleep(15 * time.Millisecond)
		}
		sample()
	}()
	return ms
}

func (ms *memSampler) Stop() (peakHeapAlloc, peakRSS uint64) {
	ms.stop.Store(true)
	<-ms.done
	return ms.peakHeapAlloc.Load(), ms.peakRSS.Load()
}

// ZstdFrameAudit captures RFC 8878 frame-header and block-walk properties parsed
// independently from raw compressed bytes to prove strict level-15 window compliance.
type ZstdFrameAudit struct {
	FrameIndex         int
	Offset             int
	CompressedSize     int
	Magic              uint32
	SingleSegment      bool
	WindowSize         uint64
	ContentSizeKnown   bool
	ContentSize        uint64
	HasChecksum        bool
	DictIDFlag         uint8
	NumBlocks          int
	RawBlocks          int
	RLEBlocks          int
	CompressedBlocks   int
	IsRawOnly          bool
	WindowCompliantL15 bool
}

// ZstdStreamAudit summarizes ALL concatenated RFC 8878 zstd frames in a byte stream.
type ZstdStreamAudit struct {
	TotalBytes          int
	FrameCount          int
	RawOnlyFrames       int
	CompressedFrames    int
	MaxWindowSize       uint64
	AllWindowCompliant  bool
	AllHaveChecksum     bool
	AllContentSizeKnown bool
	TotalContentSize    uint64
	Frames              []ZstdFrameAudit
}

// parseZstdFrameAt parses one complete RFC 8878 standard zstd frame starting at stream[offset],
// walking every block header to find the exact end offset of the frame.
func parseZstdFrameAt(stream []byte, offset int, frameIdx int) (ZstdFrameAudit, int, error) {
	rem := stream[offset:]
	if len(rem) < 6 {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d at offset %d too short (%d bytes)", frameIdx, offset, len(rem))
	}
	magic := binary.LittleEndian.Uint32(rem[0:4])
	if magic >= 0x184D2A50 && magic <= 0x184D2A5F {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d at offset %d: RFC 8878 skippable frame (0x%08X) is forbidden by compliance policy", frameIdx, offset, magic)
	}
	if magic != 0xFD2FB528 {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d at offset %d: invalid zstd magic 0x%08X (want 0xFD2FB528)", frameIdx, offset, magic)
	}

	fhd := rem[4]
	fcsFlag := (fhd >> 6) & 0x03
	singleSeg := (fhd & 0x20) != 0
	unusedBit := (fhd & 0x10) != 0
	reservedBit := (fhd & 0x08) != 0
	checksum := (fhd & 0x04) != 0
	dictIDFlag := fhd & 0x03

	if unusedBit || reservedBit {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d at offset %d: non-zero unused/reserved bits in FHD (0x%02X)", frameIdx, offset, fhd)
	}
	if dictIDFlag != 0 {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d at offset %d: external zstd dictionary ID flag=%d forbidden", frameIdx, offset, dictIDFlag)
	}

	pos := 5
	var windowSize uint64
	if !singleSeg {
		if pos >= len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated window descriptor", frameIdx)
		}
		wd := rem[pos]
		pos++
		exp := uint64(wd >> 3)
		mant := uint64(wd & 0x07)
		base := uint64(1) << (10 + exp)
		windowSize = base + (base/8)*mant
	}

	// Skip Dictionary_ID (0 since dictIDFlag==0)
	dictIDBytes := []int{0, 1, 2, 4}[dictIDFlag]
	pos += dictIDBytes
	if pos > len(rem) {
		return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated dictID", frameIdx)
	}

	// Parse Frame_Content_Size
	var contentSize uint64
	var contentKnown bool
	switch fcsFlag {
	case 0:
		if singleSeg {
			if pos+1 > len(rem) {
				return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated 1-byte FCS", frameIdx)
			}
			contentSize = uint64(rem[pos])
			pos++
			contentKnown = true
		}
	case 1:
		if pos+2 > len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated 2-byte FCS", frameIdx)
		}
		contentSize = uint64(binary.LittleEndian.Uint16(rem[pos:pos+2])) + 256
		pos += 2
		contentKnown = true
	case 2:
		if pos+4 > len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated 4-byte FCS", frameIdx)
		}
		contentSize = uint64(binary.LittleEndian.Uint32(rem[pos : pos+4]))
		pos += 4
		contentKnown = true
	case 3:
		if pos+8 > len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated 8-byte FCS", frameIdx)
		}
		contentSize = binary.LittleEndian.Uint64(rem[pos : pos+8])
		pos += 8
		contentKnown = true
	}

	if singleSeg {
		windowSize = contentSize
	}

	// Walk all RFC 8878 data blocks until Last_Block == 1
	var numBlocks, rawBlocks, rleBlocks, compBlocks int
	for {
		if pos+3 > len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated block header at +%d", frameIdx, pos)
		}
		hdr := uint32(rem[pos]) | uint32(rem[pos+1])<<8 | uint32(rem[pos+2])<<16
		pos += 3
		lastBlock := (hdr & 1) != 0
		blockType := (hdr >> 1) & 3
		blockSize := uint64(hdr >> 3)

		var wireSize uint64
		switch blockType {
		case 0: // Raw_Block
			rawBlocks++
			wireSize = blockSize
		case 1: // RLE_Block
			rleBlocks++
			wireSize = 1
		case 2: // Compressed_Block
			compBlocks++
			wireSize = blockSize
		case 3: // Reserved
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: invalid reserved block type 3 at +%d", frameIdx, pos-3)
		}
		if blockSize > MaxRFC8878BlockSize {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: blockSize %d exceeds RFC 8878 max 128 KiB", frameIdx, blockSize)
		}
		if uint64(pos)+wireSize > uint64(len(rem)) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: block payload exceeds stream length (pos=%d wire=%d rem=%d)", frameIdx, pos, wireSize, len(rem))
		}
		pos += int(wireSize)
		numBlocks++
		if lastBlock {
			break
		}
	}

	if checksum {
		if pos+4 > len(rem) {
			return ZstdFrameAudit{}, 0, fmt.Errorf("frame %d: truncated 4-byte content checksum", frameIdx)
		}
		pos += 4
	}

	fa := ZstdFrameAudit{
		FrameIndex:         frameIdx,
		Offset:             offset,
		CompressedSize:     pos,
		Magic:              magic,
		SingleSegment:      singleSeg,
		WindowSize:         windowSize,
		ContentSizeKnown:   contentKnown,
		ContentSize:        contentSize,
		HasChecksum:        checksum,
		DictIDFlag:         dictIDFlag,
		NumBlocks:          numBlocks,
		RawBlocks:          rawBlocks,
		RLEBlocks:          rleBlocks,
		CompressedBlocks:   compBlocks,
		IsRawOnly:          compBlocks == 0 && rleBlocks == 0 && rawBlocks > 0,
		WindowCompliantL15: windowSize <= MaxAllowedWindowBytes,
	}
	return fa, offset + pos, nil
}

// AuditZstdStream walks EVERY concatenated RFC 8878 zstd frame in stream, verifying
// strict frame structure, zero trailing garbage, no skippable/dict frames, and
// windowSize <= 128 MiB (--long=27) on every frame.
func AuditZstdStream(stream []byte) (ZstdStreamAudit, error) {
	if len(stream) == 0 {
		return ZstdStreamAudit{}, errors.New("empty zstd stream")
	}
	out := ZstdStreamAudit{
		TotalBytes:          len(stream),
		AllWindowCompliant:  true,
		AllHaveChecksum:     true,
		AllContentSizeKnown: true,
	}
	pos := 0
	for pos < len(stream) {
		fa, nextPos, err := parseZstdFrameAt(stream, pos, out.FrameCount)
		if err != nil {
			return out, err
		}
		out.Frames = append(out.Frames, fa)
		out.FrameCount++
		if fa.IsRawOnly {
			out.RawOnlyFrames++
		} else {
			out.CompressedFrames++
		}
		if fa.WindowSize > out.MaxWindowSize {
			out.MaxWindowSize = fa.WindowSize
		}
		if !fa.WindowCompliantL15 {
			out.AllWindowCompliant = false
		}
		if !fa.HasChecksum {
			out.AllHaveChecksum = false
		}
		if fa.ContentSizeKnown {
			out.TotalContentSize += fa.ContentSize
		} else {
			out.AllContentSizeKnown = false
		}
		pos = nextPos
	}
	return out, nil
}

// ParseZstdFrameHeader parses the first RFC 8878 zstd frame independently of libzstd.
func ParseZstdFrameHeader(frame []byte) (ZstdFrameAudit, error) {
	fa, _, err := parseZstdFrameAt(frame, 0, 0)
	return fa, err
}

// NestedCompressionFinding reports if any SLPK section begins with a known
// general-purpose compressor magic header (which would violate "zstd-only compression").
type NestedCompressionFinding struct {
	SectionID   solpack.SectionID
	SectionName string
	Format      string
}

var forbiddenCompressorMagics = []struct {
	name  string
	magic []byte
}{
	{"zstd", []byte{0x28, 0xB5, 0x2F, 0xFD}},
	{"gzip", []byte{0x1F, 0x8B, 0x08}},
	{"xz", []byte{0xFD, 0x37, 0x7A, 0x58, 0x5A, 0x00}},
	{"bzip2", []byte{'B', 'Z', 'h'}},
	{"lz4", []byte{0x04, 0x22, 0x4D, 0x18}},
	{"zstd-skippable", []byte{0x50, 0x2A, 0x4D, 0x18}},
}

// ScanSectionsForNestedCompression checks all SLPK sections for hidden compressor magics
// at offset 0 (all magics) and within the first 64 bytes of non-crypto sections (4-6 byte magics).
func ScanSectionsForNestedCompression(ci *solpack.ContainerInfo) []NestedCompressionFinding {
	var findings []NestedCompressionFinding
	for _, sec := range ci.Sections {
		if len(sec.Data) < 4 {
			continue
		}
		matched := false
		for _, m := range forbiddenCompressorMagics {
			if bytes.HasPrefix(sec.Data, m.magic) {
				findings = append(findings, NestedCompressionFinding{
					SectionID:   sec.ID,
					SectionName: sec.Name,
					Format:      m.name,
				})
				matched = true
			}
		}
		if matched {
			continue
		}
		// Skip high-entropy crypto & white-noise bit-payload sections for offset>0 scanning to avoid random 4B collisions.
		switch sec.Name {
		case "signatures", "pubkey_dict", "blockhashes", "pubkey_dict_tail29", "pubkey_dict_head32", "blockhash_dict", "blockhash_raw", "raw_instr_crypto", "sol_bal_raw_pay", "token_bal_raw_pay":
			continue
		}
		scanLen := len(sec.Data)
		if scanLen > 64 {
			scanLen = 64
		}
		head := sec.Data[:scanLen]
		for _, m := range forbiddenCompressorMagics {
			if len(m.magic) < 4 {
				continue
			}
			if bytes.Contains(head[1:], m.magic) {
				findings = append(findings, NestedCompressionFinding{
					SectionID:   sec.ID,
					SectionName: sec.Name,
					Format:      m.name + "@offset>0",
				})
			}
		}
	}
	return findings
}

// AuditReport summarizes an independent compliance & lossless verification run.
type AuditReport struct {
	RawJSONBytes        int64
	RawJSONSHA256       string
	SLPKVersion         uint16
	SLPKBlocks          uint32
	SLPKTxs             uint32
	SLPKBinaryBytes     int64
	SLPKSectionCount    int
	NestedFindings      []NestedCompressionFinding
	InputZstBytes       int64 // >0 when auditing an existing .slpk.zst file
	InputFrameAudit     *ZstdFrameAudit
	InputStreamAudit    *ZstdStreamAudit
	CanonicalV5Bytes    int64
	CanonicalV5Stream   ZstdStreamAudit
	CanonicalV5Time     time.Duration
	CanonicalV5ParDecT  time.Duration
	CanonicalV5DDDecT   time.Duration
	CanonicalV5DetExact bool
	RecompSTBytes       int64
	RecompSTFrame       ZstdFrameAudit
	RecompSTStream      ZstdStreamAudit
	RecompSTTime        time.Duration
	RecompMT32OV9Bytes  int64
	RecompMT32OV9Frame  ZstdFrameAudit
	RecompMT32OV9Stream ZstdStreamAudit
	RecompMT32OV9Time   time.Duration
	InputMatchesRecomp  bool
	DecompIntoTime      time.Duration
	DecompStreamTime    time.Duration
	DecompBothMatch     bool
	EncodeTime          time.Duration
	DecodeTime          time.Duration
	DecodeWriterTime    time.Duration
	DecodeWriterMatched bool
	EncodePeakHeapBytes uint64
	EncodePeakRSSBytes  uint64
	DecodePeakHeapBytes uint64
	DecodePeakRSSBytes  uint64
	DecodedJSONBytes    int64
	DecodedJSONSHA256   string
	LosslessExactMatch  bool
	FirstDiffOffset     int // -1 when identical
	DeterminismChecked  bool
	DeterminismExact    bool
}

// FirstDiff returns the index of the first differing byte between a and b, or -1 if equal.
func FirstDiff(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return n
	}
	return -1
}

// DecompressViaDataDogStream independently decompresses src using github.com/DataDog/zstd's
// streaming Reader (io.ReadCloser) to verify standard DataDog/zstd compatibility.
func DecompressViaDataDogStream(src []byte) ([]byte, error) {
	r := ddzstd.NewReader(bytes.NewReader(src))
	defer r.Close()
	return io.ReadAll(r)
}

// AuditEndToEnd runs a complete independent compliance & lossless verification
// on rawJSON (and optionally an existing .slpk.zst artifact).
func AuditEndToEnd(rawJSON []byte, existingZst []byte, workers int, checkDeterminism bool) (*AuditReport, error) {
	if workers <= 0 || workers > solpack.MaxWorkers {
		workers = solpack.MaxWorkers
	}
	rep := &AuditReport{
		RawJSONBytes:    int64(len(rawJSON)),
		RawJSONSHA256:   zstdwrap.SHA256Hex(rawJSON),
		FirstDiffOffset: -1,
	}

	// Verify zstdwrap parameters independently
	reqST, err := zstdwrap.InspectConfiguredParams(zstdwrap.DefaultLazy15Config())
	if err != nil {
		return rep, fmt.Errorf("inspect zstdwrap ST params: %w", err)
	}
	if reqST.Level != 15 || reqST.Strategy != zstdwrap.StrategyLazy || reqST.NbWorkers != 0 ||
		!reqST.Checksum || !reqST.Long || reqST.WindowLog != zstdwrap.DefaultWindowLog {
		return rep, fmt.Errorf("non-compliant zstdwrap ST config: %+v", reqST)
	}

	var slpkBin []byte

	if len(existingZst) > 0 {
		rep.InputZstBytes = int64(len(existingZst))
		sa, err := AuditZstdStream(existingZst)
		if err != nil {
			return rep, fmt.Errorf("audit input zstd stream: %w", err)
		}
		rep.InputStreamAudit = &sa
		if len(sa.Frames) > 0 {
			fa := sa.Frames[0]
			rep.InputFrameAudit = &fa
		}
		if !sa.AllWindowCompliant {
			return rep, fmt.Errorf("COMPLIANCE FAILURE: input zstd stream maxWindowSize=%d exceeds --long=27 limit %d (128 MiB)",
				sa.MaxWindowSize, MaxAllowedWindowBytes)
		}

		// Decompress via both zstdwrap.Decompress and DataDog/zstd NewReader
		t0 := time.Now()
		binA, err := zstdwrap.Decompress(nil, existingZst)
		rep.DecompIntoTime = time.Since(t0)
		if err != nil {
			return rep, fmt.Errorf("DataDog/zstd Decompress failed: %w", err)
		}
		t1 := time.Now()
		binB, err := DecompressViaDataDogStream(existingZst)
		rep.DecompStreamTime = time.Since(t1)
		if err != nil {
			return rep, fmt.Errorf("DataDog/zstd NewReader stream decompress failed: %w", err)
		}
		rep.DecompBothMatch = bytes.Equal(binA, binB)
		if !rep.DecompBothMatch {
			return rep, errors.New("DataDog/zstd Decompress vs NewReader mismatch")
		}
		slpkBin = binA
	} else {
		msEnc := startMemSampler()
		tEnc := time.Now()
		bin, err := solpack.Encode(rawJSON, solpack.Options{Workers: workers})
		rep.EncodeTime = time.Since(tEnc)
		rep.EncodePeakHeapBytes, rep.EncodePeakRSSBytes = msEnc.Stop()
		if err != nil {
			return rep, fmt.Errorf("solpack.Encode(workers=%d): %w", workers, err)
		}
		slpkBin = bin

		if checkDeterminism {
			rep.DeterminismChecked = true
			bin1, err := solpack.Encode(rawJSON, solpack.Options{Workers: 1})
			if err != nil {
				return rep, fmt.Errorf("solpack.Encode(workers=1) determinism check: %w", err)
			}
			rep.DeterminismExact = bytes.Equal(slpkBin, bin1)
			if !rep.DeterminismExact {
				return rep, fmt.Errorf("DETERMINISM FAILURE: workers=%d (%d B) != workers=1 (%d B) at offset %d",
					workers, len(slpkBin), len(bin1), FirstDiff(slpkBin, bin1))
			}
		}
	}

	// Inspect SLPK container & scan for hidden nested compression
	if len(slpkBin) < 4 || string(slpkBin[:4]) != solpack.MagicHeader {
		return rep, fmt.Errorf("invalid SLPK magic header")
	}
	ci, err := solpack.InspectSections(slpkBin)
	if err != nil {
		return rep, fmt.Errorf("solpack.InspectSections: %w", err)
	}
	if ci.Version != solpack.FormatVersion {
		return rep, fmt.Errorf("unexpected SLPK version %d, want %d", ci.Version, solpack.FormatVersion)
	}
	rep.SLPKVersion = ci.Version
	rep.SLPKBlocks = ci.NumBlocks
	rep.SLPKTxs = ci.NumTxs
	rep.SLPKBinaryBytes = int64(len(slpkBin))
	rep.SLPKSectionCount = len(ci.Sections)
	rep.NestedFindings = ScanSectionsForNestedCompression(ci)
	if len(rep.NestedFindings) > 0 {
		return rep, fmt.Errorf("COMPLIANCE FAILURE: nested compressor magic detected in %+v", rep.NestedFindings)
	}

	// Canonical V5 RFC 8878 multi-frame L15 lazy compression (CompressSLPK)
	tV5 := time.Now()
	zstV5, err := solpack.CompressSLPK(slpkBin, workers)
	rep.CanonicalV5Time = time.Since(tV5)
	if err != nil {
		return rep, fmt.Errorf("solpack.CompressSLPK(W=%d): %w", workers, err)
	}
	rep.CanonicalV5Bytes = int64(len(zstV5))
	rep.CanonicalV5Stream, err = AuditZstdStream(zstV5)
	if err != nil {
		return rep, fmt.Errorf("audit canonical V5 RFC 8878 stream: %w", err)
	}
	if !rep.CanonicalV5Stream.AllWindowCompliant {
		return rep, fmt.Errorf("COMPLIANCE FAILURE: canonical V5 maxWindowSize=%d > 128 MiB", rep.CanonicalV5Stream.MaxWindowSize)
	}
	if !rep.CanonicalV5Stream.AllHaveChecksum {
		return rep, fmt.Errorf("COMPLIANCE FAILURE: canonical V5 stream missing XXH64 checksum")
	}
	if !rep.CanonicalV5Stream.AllContentSizeKnown || rep.CanonicalV5Stream.TotalContentSize != uint64(len(slpkBin)) {
		return rep, fmt.Errorf("canonical V5 FCS sum mismatch: known=%v sum=%d want=%d",
			rep.CanonicalV5Stream.AllContentSizeKnown, rep.CanonicalV5Stream.TotalContentSize, len(slpkBin))
	}
	if checkDeterminism {
		zstV5W1, err := solpack.CompressSLPK(slpkBin, 1)
		if err != nil {
			return rep, fmt.Errorf("solpack.CompressSLPK(W=1) determinism check: %w", err)
		}
		rep.CanonicalV5DetExact = bytes.Equal(zstV5, zstV5W1)
		if !rep.CanonicalV5DetExact {
			return rep, fmt.Errorf("DETERMINISM FAILURE: CompressSLPK W=%d (%d B) != W=1 (%d B) at offset %d",
				workers, len(zstV5), len(zstV5W1), FirstDiff(zstV5, zstV5W1))
		}
		var streamBuf bytes.Buffer
		streamCfg := solpack.DefaultStreamZstdConfig(workers, zstdwrap.DefaultWindowLog, true)
		if _, err := solpack.CompressSLPKToWriter(&streamBuf, slpkBin, streamCfg); err != nil {
			return rep, fmt.Errorf("solpack.CompressSLPKToWriter(W=%d) parity check: %w", workers, err)
		}
		if !bytes.Equal(zstV5, streamBuf.Bytes()) {
			return rep, fmt.Errorf("DETERMINISM FAILURE: CompressSLPKToWriter (%d B) != CompressSLPK (%d B) at offset %d",
				streamBuf.Len(), len(zstV5), FirstDiff(zstV5, streamBuf.Bytes()))
		}
	}
	tV5Par := time.Now()
	v5ParBin, err := zstdwrap.DecompressConcatParallel(nil, zstV5, workers)
	rep.CanonicalV5ParDecT = time.Since(tV5Par)
	if err != nil || !bytes.Equal(v5ParBin, slpkBin) {
		return rep, fmt.Errorf("DecompressConcatParallel(V5) failed: err=%v diff=%d", err, FirstDiff(slpkBin, v5ParBin))
	}
	tV5DD := time.Now()
	v5DDBin, err := DecompressViaDataDogStream(zstV5)
	rep.CanonicalV5DDDecT = time.Since(tV5DD)
	if err != nil || !bytes.Equal(v5DDBin, slpkBin) {
		return rep, fmt.Errorf("DataDog NewReader(V5) failed: err=%v diff=%d", err, FirstDiff(slpkBin, v5DDBin))
	}
	v5ParBin, v5DDBin = nil, nil

	// Independent strict L15 lazy ST compression (single frame)
	tST := time.Now()
	zstST, err := zstdwrap.CompressLazy15(nil, slpkBin)
	rep.RecompSTTime = time.Since(tST)
	if err != nil {
		return rep, fmt.Errorf("CompressLazy15 ST: %w", err)
	}
	rep.RecompSTBytes = int64(len(zstST))
	rep.RecompSTStream, err = AuditZstdStream(zstST)
	if err != nil {
		return rep, fmt.Errorf("audit recompressed ST stream: %w", err)
	}
	if len(rep.RecompSTStream.Frames) > 0 {
		rep.RecompSTFrame = rep.RecompSTStream.Frames[0]
	}
	if !rep.RecompSTStream.AllWindowCompliant {
		return rep, fmt.Errorf("recompressed ST maxWindowSize=%d > 128 MiB", rep.RecompSTStream.MaxWindowSize)
	}
	if !rep.RecompSTStream.AllHaveChecksum {
		return rep, fmt.Errorf("recompressed ST stream missing XXH64 checksum")
	}

	// Independent L15 lazy MT (W=workers, OV=9, --long=27, --check) compression
	cfgMT := zstdwrap.Config{
		Level:      zstdwrap.TargetLevel,
		Strategy:   zstdwrap.StrategyLazy,
		NbWorkers:  workers,
		OverlapLog: 9,
		Checksum:   true,
		Long:       true,
		WindowLog:  zstdwrap.DefaultWindowLog,
	}
	tMT := time.Now()
	zstMT, err := zstdwrap.CompressWithConfig(nil, slpkBin, cfgMT)
	rep.RecompMT32OV9Time = time.Since(tMT)
	if err != nil {
		return rep, fmt.Errorf("CompressWithConfig MT(W=%d,OV=9): %w", workers, err)
	}
	rep.RecompMT32OV9Bytes = int64(len(zstMT))
	rep.RecompMT32OV9Stream, err = AuditZstdStream(zstMT)
	if err != nil {
		return rep, fmt.Errorf("audit recompressed MT stream: %w", err)
	}
	if len(rep.RecompMT32OV9Stream.Frames) > 0 {
		rep.RecompMT32OV9Frame = rep.RecompMT32OV9Stream.Frames[0]
	}
	if !rep.RecompMT32OV9Stream.AllWindowCompliant {
		return rep, fmt.Errorf("recompressed MT maxWindowSize=%d > 128 MiB", rep.RecompMT32OV9Stream.MaxWindowSize)
	}
	if !rep.RecompMT32OV9Stream.AllHaveChecksum {
		return rep, fmt.Errorf("recompressed MT stream missing XXH64 checksum")
	}

	if len(existingZst) > 0 {
		rep.InputMatchesRecomp = (rep.InputZstBytes == rep.CanonicalV5Bytes) ||
			(rep.InputZstBytes == rep.RecompSTBytes) ||
			(rep.InputZstBytes == rep.RecompMT32OV9Bytes)
	} else {
		// Verify standard DataDog/zstd decompression on our ST frame via both DecompressInto and NewReader
		t0 := time.Now()
		buf := make([]byte, len(slpkBin))
		n, err := ddzstd.DecompressInto(buf, zstST)
		rep.DecompIntoTime = time.Since(t0)
		if err != nil {
			return rep, fmt.Errorf("DataDog/zstd DecompressInto(ST): %w", err)
		}
		if n != len(slpkBin) {
			return rep, fmt.Errorf("DataDog/zstd DecompressInto length mismatch: got %d want %d", n, len(slpkBin))
		}

		t1 := time.Now()
		binStream, err := DecompressViaDataDogStream(zstST)
		rep.DecompStreamTime = time.Since(t1)
		if err != nil {
			return rep, fmt.Errorf("DataDog/zstd NewReader(ST): %w", err)
		}
		rep.DecompBothMatch = bytes.Equal(buf[:n], slpkBin) && bytes.Equal(binStream, slpkBin)
		if !rep.DecompBothMatch {
			return rep, errors.New("DataDog/zstd decompression output did not match SLPK binary")
		}
		// Also verify MT frame decompresses cleanly via DataDog/zstd
		mtDecomp, err := ddzstd.DecompressInto(buf, zstMT)
		if err != nil || mtDecomp != len(slpkBin) || !bytes.Equal(buf[:mtDecomp], slpkBin) {
			return rep, fmt.Errorf("DataDog/zstd DecompressInto(MT) failed: n=%d err=%v", mtDecomp, err)
		}
	}

	// Release intermediate zstd test buffers before timing/measuring Decode
	zstV5, zstST, zstMT = nil, nil, nil
	runtime.GC()

	// Decode SLPK binary -> JSON and verify byte-exact SHA-256 identity
	msDec := startMemSampler()
	tDec := time.Now()
	decoded, err := solpack.Decode(slpkBin, solpack.Options{Workers: workers})
	rep.DecodeTime = time.Since(tDec)
	rep.DecodePeakHeapBytes, rep.DecodePeakRSSBytes = msDec.Stop()
	if err != nil {
		return rep, fmt.Errorf("solpack.Decode(workers=%d): %w", workers, err)
	}
	rep.DecodedJSONBytes = int64(len(decoded))
	sum := sha256.Sum256(decoded)
	rep.DecodedJSONSHA256 = hex.EncodeToString(sum[:])
	rep.FirstDiffOffset = FirstDiff(rawJSON, decoded)
	rep.LosslessExactMatch = rep.FirstDiffOffset == -1 && rep.DecodedJSONSHA256 == rep.RawJSONSHA256
	if !rep.LosslessExactMatch {
		return rep, fmt.Errorf("LOSSLESS FAILURE: raw=%d B (%s) decoded=%d B (%s) firstDiff=%d",
			len(rawJSON), rep.RawJSONSHA256, len(decoded), rep.DecodedJSONSHA256, rep.FirstDiffOffset)
	}

	// Also verify streaming DecodeToWriter produces byte-exact SHA-256
	hW := sha256.New()
	tDW := time.Now()
	if err := solpack.DecodeToWriter(slpkBin, hW, solpack.Options{Workers: workers}); err != nil {
		return rep, fmt.Errorf("solpack.DecodeToWriter(workers=%d): %w", workers, err)
	}
	rep.DecodeWriterTime = time.Since(tDW)
	rep.DecodeWriterMatched = hex.EncodeToString(hW.Sum(nil)) == rep.RawJSONSHA256
	if !rep.DecodeWriterMatched {
		return rep, fmt.Errorf("LOSSLESS FAILURE: DecodeToWriter SHA-256 mismatch")
	}

	return rep, nil
}
