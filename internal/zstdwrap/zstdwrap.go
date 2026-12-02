package zstdwrap

/*
#include <stddef.h>
#include <stdint.h>

typedef struct ZSTD_CCtx_s ZSTD_CCtx;
typedef struct ZSTD_DCtx_s ZSTD_DCtx;

typedef struct { unsigned windowLog, chainLog, hashLog, searchLog, minMatch, targetLength; int strategy; } ZSTD_compressionParameters;
typedef enum { ZSTD_fast=1, ZSTD_dfast=2, ZSTD_greedy=3, ZSTD_lazy=4, ZSTD_lazy2=5, ZSTD_btlazy2=6, ZSTD_btopt=7, ZSTD_btultra=8, ZSTD_btultra2=9 } ZSTD_strategy;
typedef enum {
	ZSTD_c_compressionLevel=100, ZSTD_c_windowLog=101, ZSTD_c_hashLog=102, ZSTD_c_chainLog=103, ZSTD_c_searchLog=104,
	ZSTD_c_strategy=107, ZSTD_c_enableLongDistanceMatching=160, ZSTD_c_checksumFlag=201,
	ZSTD_c_nbWorkers=400, ZSTD_c_jobSize=401, ZSTD_c_overlapLog=402
} ZSTD_cParameter;
typedef enum { ZSTD_d_windowLogMax=100 } ZSTD_dParameter;
typedef enum { ZSTD_reset_session_only=1, ZSTD_reset_session_and_parameters=3 } ZSTD_ResetDirective;
typedef enum { ZSTD_e_continue=0, ZSTD_e_flush=1, ZSTD_e_end=2 } ZSTD_EndDirective;
typedef struct ZSTD_inBuffer_s  { const void* src; size_t size; size_t pos; } ZSTD_inBuffer;
typedef struct ZSTD_outBuffer_s { void* dst; size_t size; size_t pos; } ZSTD_outBuffer;
typedef struct { size_t ret; size_t consumed; size_t written; } zstdwrap_stream_res;

extern unsigned    ZSTD_versionNumber(void);
extern const char* ZSTD_versionString(void);
extern unsigned    ZSTD_isError(size_t code);
extern const char* ZSTD_getErrorName(size_t code);
extern size_t      ZSTD_compressBound(size_t srcSize);
extern unsigned long long ZSTD_getFrameContentSize(const void* src, size_t srcSize);
extern size_t      ZSTD_findFrameCompressedSize(const void* src, size_t srcSize);
extern ZSTD_CCtx*  ZSTD_createCCtx(void);
extern size_t      ZSTD_freeCCtx(ZSTD_CCtx* cctx);
extern size_t      ZSTD_sizeof_CCtx(const ZSTD_CCtx* cctx);
extern size_t      ZSTD_CCtx_reset(ZSTD_CCtx* cctx, ZSTD_ResetDirective reset);
extern size_t      ZSTD_CCtx_setParameter(ZSTD_CCtx* cctx, ZSTD_cParameter param, int value);
extern size_t      ZSTD_CCtx_getParameter(const ZSTD_CCtx* cctx, ZSTD_cParameter param, int* value);
extern size_t      ZSTD_CCtx_setPledgedSrcSize(ZSTD_CCtx* cctx, unsigned long long pledgedSrcSize);
extern size_t      ZSTD_compress2(ZSTD_CCtx* cctx, void* dst, size_t dstCapacity, const void* src, size_t srcSize);
extern size_t      ZSTD_compressStream2(ZSTD_CCtx* cctx, ZSTD_outBuffer* output, ZSTD_inBuffer* input, ZSTD_EndDirective endOp);
extern size_t      ZSTD_CStreamInSize(void);
extern size_t      ZSTD_CStreamOutSize(void);
extern ZSTD_DCtx*  ZSTD_createDCtx(void);
extern size_t      ZSTD_freeDCtx(ZSTD_DCtx* dctx);
extern size_t      ZSTD_DCtx_setParameter(ZSTD_DCtx* dctx, ZSTD_dParameter param, int value);
extern size_t      ZSTD_decompressDCtx(ZSTD_DCtx* dctx, void* dst, size_t dstCapacity, const void* src, size_t srcSize);
extern size_t      ZSTD_decompressStream(ZSTD_DCtx* dctx, ZSTD_outBuffer* output, ZSTD_inBuffer* input);
extern size_t      ZSTD_DStreamInSize(void);
extern ZSTD_compressionParameters ZSTD_getCParams(int compressionLevel, unsigned long long srcSizeHint, size_t dictSize);
extern ZSTD_compressionParameters ZSTD_adjustCParams(ZSTD_compressionParameters cPar, unsigned long long srcSize, size_t dictSize);

static zstdwrap_stream_res zstdwrap_compress_stream2(
	ZSTD_CCtx* cctx, void* dst, size_t dstCap, const void* src, size_t srcSize, ZSTD_EndDirective endOp) {
	ZSTD_outBuffer o = { dst, dstCap, 0 };
	ZSTD_inBuffer  i = { src, srcSize, 0 };
	size_t r = ZSTD_compressStream2(cctx, &o, &i, endOp);
	zstdwrap_stream_res res = { r, i.pos, o.pos };
	return res;
}

static zstdwrap_stream_res zstdwrap_decompress_stream(
	ZSTD_DCtx* dctx, void* dst, size_t dstCap, const void* src, size_t srcSize) {
	ZSTD_outBuffer o = { dst, dstCap, 0 };
	ZSTD_inBuffer  i = { src, srcSize, 0 };
	size_t r = ZSTD_decompressStream(dctx, &o, &i);
	zstdwrap_stream_res res = { r, i.pos, o.pos };
	return res;
}
*/
import "C"

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	ddzstd "github.com/DataDog/zstd"
)

const (
	TargetLevel        = 15
	TargetStrategy     = StrategyLazy
	DefaultWindowLog   = 27 // 128 MiB (--long=27, matches ZSTD_WINDOWLOG_LIMIT_DEFAULT)
	MinWindowLog       = 10
	MaxWindowLog       = 31
	MaxDecodeWindowLog = 31 // allow decoding up to 2 GiB windows via custom DCtx
	ContentSizeUnknown = ^uint64(0)
	contentSizeError   = ^uint64(1)

	maxPoolWorkers        = 32
	streamBufSize         = 256 << 10 // 256 KiB buffers reduce cgo crossings while keeping RAM minimal
	ldmFrameThreshold     = 8 << 20   // disable LDM on <= 8 MiB frames (fits in small window)
	maxCompressMemBudget  = 300 << 20 // cap parallel CCtx + scratch memory (~6 workers on 8 MiB frames)
	ddReaderSafeTailBytes = 140 * 1024
)

type Strategy int

const (
	StrategyDefault  Strategy = 0
	StrategyFast     Strategy = C.ZSTD_fast
	StrategyDFast    Strategy = C.ZSTD_dfast
	StrategyGreedy   Strategy = C.ZSTD_greedy
	StrategyLazy     Strategy = C.ZSTD_lazy
	StrategyLazy2    Strategy = C.ZSTD_lazy2
	StrategyBTLazy2  Strategy = C.ZSTD_btlazy2
	StrategyBTOpt    Strategy = C.ZSTD_btopt
	StrategyBTUltra  Strategy = C.ZSTD_btultra
	StrategyBTUltra2 Strategy = C.ZSTD_btultra2
)

var strategyNames = [...]string{
	StrategyDefault: "default", StrategyFast: "fast", StrategyDFast: "dfast",
	StrategyGreedy: "greedy", StrategyLazy: "lazy", StrategyLazy2: "lazy2",
	StrategyBTLazy2: "btlazy2", StrategyBTOpt: "btopt", StrategyBTUltra: "btultra", StrategyBTUltra2: "btultra2",
}

func (s Strategy) String() string {
	if int(s) >= 0 && int(s) < len(strategyNames) && strategyNames[s] != "" {
		return strategyNames[s]
	}
	return fmt.Sprintf("unknown(%d)", int(s))
}

type Config struct {
	Level      int
	Strategy   Strategy
	NbWorkers  int
	OverlapLog int
	JobSize    int
	Checksum   bool
	Long       bool
	WindowLog  int
}

func DefaultLazy15Config() Config {
	return Config{Level: TargetLevel, Strategy: TargetStrategy, Checksum: true, Long: true, WindowLog: DefaultWindowLog}
}

type BenchResult struct {
	Config           Config
	RawBytes         int64
	CompressedBytes  int64
	Ratio            float64
	PercentOfRaw     float64
	CompressTime     time.Duration
	DecompressTime   time.Duration
	CompressMBps     float64
	DecompressMBps   float64
	RawSHA256        string
	RoundtripSHA256  string
	RoundtripMatched bool
}

type ResolvedParams struct {
	Level        int
	WindowLog    uint32
	WindowBytes  uint64
	ChainLog     uint32
	HashLog      uint32
	SearchLog    uint32
	MinMatch     uint32
	TargetLength uint32
	Strategy     Strategy
}

type RequestedParams struct {
	Level      int
	Strategy   Strategy
	NbWorkers  int
	OverlapLog int
	JobSize    int
	WindowLog  int
	HashLog    int
	ChainLog   int
	SearchLog  int
	Checksum   bool
	Long       bool
}

// FrameHeader holds RFC 8878 frame header fields parsed directly from a zstd frame.
type FrameHeader struct {
	SingleSegment    bool
	HasChecksum      bool
	DictIDFlag       uint8
	WindowSize       uint64
	ContentSizeKnown bool
	ContentSize      uint64
}

func resolveWorkers(w int) int {
	if w <= 0 {
		w = runtime.NumCPU()
	}
	return min(max(w, 1), maxPoolWorkers)
}

func bytesPtr(b []byte) unsafe.Pointer {
	if len(b) == 0 {
		return nil
	}
	return unsafe.Pointer(&b[0])
}

func zstdErr(code C.size_t, op string) error {
	if C.ZSTD_isError(code) != 0 {
		return fmt.Errorf("zstd %s: %s", op, C.GoString(C.ZSTD_getErrorName(code)))
	}
	return nil
}

func writeFull(w io.Writer, b []byte) (int64, error) {
	n, err := w.Write(b)
	if err != nil {
		return int64(n), err
	}
	if n != len(b) {
		return int64(n), io.ErrShortWrite
	}
	return int64(n), nil
}

func Version() (string, uint32) {
	_ = ddzstd.DefaultCompression
	return C.GoString(C.ZSTD_versionString()), uint32(C.ZSTD_versionNumber())
}

func SupportsMultithread() bool {
	cctx := C.ZSTD_createCCtx()
	if cctx == nil {
		return false
	}
	defer C.ZSTD_freeCCtx(cctx)
	return C.ZSTD_isError(C.ZSTD_CCtx_setParameter(cctx, C.ZSTD_c_nbWorkers, 1)) == 0
}

func ResolveParams(level int, strategy Strategy, srcSize uint64) ResolvedParams {
	cp := C.ZSTD_getCParams(C.int(level), C.ulonglong(srcSize), 0)
	if strategy != StrategyDefault {
		cp.strategy = C.int(strategy)
		cp = C.ZSTD_adjustCParams(cp, C.ulonglong(srcSize), 0)
	}
	return ResolvedParams{
		Level: level, WindowLog: uint32(cp.windowLog), WindowBytes: uint64(1) << uint32(cp.windowLog),
		ChainLog: uint32(cp.chainLog), HashLog: uint32(cp.hashLog), SearchLog: uint32(cp.searchLog),
		MinMatch: uint32(cp.minMatch), TargetLength: uint32(cp.targetLength), Strategy: Strategy(cp.strategy),
	}
}

// InspectFrameHeader parses the RFC 8878 header of the first zstd frame in src.
func InspectFrameHeader(src []byte) (FrameHeader, error) {
	if len(src) < 6 {
		return FrameHeader{}, errors.New("zstd: frame too short")
	}
	if magic := binary.LittleEndian.Uint32(src[0:4]); magic != 0xFD2FB528 {
		return FrameHeader{}, fmt.Errorf("zstd: invalid magic 0x%08X", magic)
	}
	fhd := src[4]
	fcsFlag, singleSeg, checksum, dictIDFlag := (fhd>>6)&0x03, (fhd&0x20) != 0, (fhd&0x04) != 0, fhd&0x03

	pos := 5
	var windowSize uint64
	if !singleSeg {
		if pos >= len(src) {
			return FrameHeader{}, errors.New("zstd: truncated window descriptor")
		}
		wd := src[pos]
		pos++
		base := uint64(1) << (10 + uint64(wd>>3))
		windowSize = base + (base/8)*uint64(wd&0x07)
	}
	pos += [4]int{0, 1, 2, 4}[dictIDFlag]
	if pos > len(src) {
		return FrameHeader{}, errors.New("zstd: truncated dict ID")
	}
	fcsBytes := [4]int{0, 2, 4, 8}[fcsFlag]
	if fcsFlag == 0 && singleSeg {
		fcsBytes = 1
	}
	if pos+fcsBytes > len(src) {
		return FrameHeader{}, fmt.Errorf("zstd: truncated %d-byte FCS", fcsBytes)
	}
	var contentSize uint64
	switch fcsBytes {
	case 1:
		contentSize = uint64(src[pos])
	case 2:
		contentSize = uint64(binary.LittleEndian.Uint16(src[pos:pos+2])) + 256
	case 4:
		contentSize = uint64(binary.LittleEndian.Uint32(src[pos : pos+4]))
	case 8:
		contentSize = binary.LittleEndian.Uint64(src[pos : pos+8])
	}
	if singleSeg {
		windowSize = contentSize
	}
	return FrameHeader{
		SingleSegment: singleSeg, HasChecksum: checksum, DictIDFlag: dictIDFlag,
		WindowSize: windowSize, ContentSizeKnown: fcsBytes > 0, ContentSize: contentSize,
	}, nil
}

func FindFrameCompressedSize(src []byte) (int, error) {
	if len(src) == 0 {
		return 0, ddzstd.ErrEmptySlice
	}
	csz := C.ZSTD_findFrameCompressedSize(unsafe.Pointer(&src[0]), C.size_t(len(src)))
	if err := zstdErr(csz, "findFrameCompressedSize"); err != nil {
		return 0, err
	}
	return int(csz), nil
}

func walkFrames(src []byte, fn func(idx, off, csz int) error) error {
	if len(src) == 0 {
		return ddzstd.ErrEmptySlice
	}
	for idx, off := 0, 0; off < len(src); idx++ {
		csz, err := FindFrameCompressedSize(src[off:])
		if err != nil {
			return err
		}
		if csz <= 0 || off+csz > len(src) {
			return fmt.Errorf("zstd: invalid frame size %d at offset %d", csz, off)
		}
		if err := fn(idx, off, csz); err != nil {
			return err
		}
		off += csz
	}
	return nil
}

// InspectAllFrameHeaders parses RFC 8878 frame headers for every concatenated zstd frame in src.
func InspectAllFrameHeaders(src []byte) ([]FrameHeader, error) {
	var headers []FrameHeader
	err := walkFrames(src, func(idx, off, csz int) error {
		hdr, err := InspectFrameHeader(src[off : off+csz])
		if err != nil {
			return fmt.Errorf("zstd: frame %d header at offset %d: %w", idx, off, err)
		}
		headers = append(headers, hdr)
		return nil
	})
	return headers, err
}

func CountFrames(src []byte) (int, error) {
	count := 0
	err := walkFrames(src, func(_, _, _ int) error { count++; return nil })
	return count, err
}

func newDCtx() (*C.ZSTD_DCtx, error) {
	dctx := C.ZSTD_createDCtx()
	if dctx == nil {
		return nil, errors.New("zstd: failed to allocate DCtx")
	}
	if err := zstdErr(C.ZSTD_DCtx_setParameter(dctx, C.ZSTD_d_windowLogMax, C.int(MaxDecodeWindowLog)), "set windowLogMax"); err != nil {
		C.ZSTD_freeDCtx(dctx)
		return nil, err
	}
	return dctx, nil
}

func resolvedWindowLog(cfg Config) int {
	if cfg.Long && cfg.WindowLog == 0 {
		return DefaultWindowLog
	}
	return cfg.WindowLog
}

func applyCCtxParams(cctx *C.ZSTD_CCtx, cfg Config) error {
	if err := zstdErr(C.ZSTD_CCtx_reset(cctx, C.ZSTD_reset_session_and_parameters), "reset"); err != nil {
		return err
	}
	wlog, csum := resolvedWindowLog(cfg), 0
	if cfg.Checksum {
		csum = 1
	}
	for _, pv := range [...]struct {
		p   C.ZSTD_cParameter
		v   int
		set bool
	}{
		{C.ZSTD_c_compressionLevel, cfg.Level, true},
		{C.ZSTD_c_strategy, int(cfg.Strategy), cfg.Strategy != StrategyDefault},
		{C.ZSTD_c_enableLongDistanceMatching, 1, cfg.Long},
		{C.ZSTD_c_windowLog, wlog, wlog > 0},
		{C.ZSTD_c_nbWorkers, cfg.NbWorkers, cfg.NbWorkers > 0},
		{C.ZSTD_c_overlapLog, cfg.OverlapLog, cfg.OverlapLog > 0},
		{C.ZSTD_c_jobSize, cfg.JobSize, cfg.JobSize > 0},
		{C.ZSTD_c_checksumFlag, csum, true},
	} {
		if pv.set {
			if err := zstdErr(C.ZSTD_CCtx_setParameter(cctx, pv.p, C.int(pv.v)), "setParameter"); err != nil {
				return err
			}
		}
	}
	return nil
}

func newConfiguredCCtx(cfg Config) (*C.ZSTD_CCtx, error) {
	cctx := C.ZSTD_createCCtx()
	if cctx == nil {
		return nil, errors.New("zstd: failed to allocate CCtx")
	}
	if err := applyCCtxParams(cctx, cfg); err != nil {
		C.ZSTD_freeCCtx(cctx)
		return nil, err
	}
	return cctx, nil
}

func InspectConfiguredParams(cfg Config) (RequestedParams, error) {
	cctx, err := newConfiguredCCtx(cfg)
	if err != nil {
		return RequestedParams{}, err
	}
	defer C.ZSTD_freeCCtx(cctx)

	var out RequestedParams
	var strat, csum, ldm int
	for _, f := range [...]struct {
		p   C.ZSTD_cParameter
		dst *int
	}{
		{C.ZSTD_c_compressionLevel, &out.Level}, {C.ZSTD_c_strategy, &strat},
		{C.ZSTD_c_nbWorkers, &out.NbWorkers}, {C.ZSTD_c_overlapLog, &out.OverlapLog},
		{C.ZSTD_c_jobSize, &out.JobSize}, {C.ZSTD_c_windowLog, &out.WindowLog},
		{C.ZSTD_c_hashLog, &out.HashLog}, {C.ZSTD_c_chainLog, &out.ChainLog},
		{C.ZSTD_c_searchLog, &out.SearchLog}, {C.ZSTD_c_checksumFlag, &csum},
		{C.ZSTD_c_enableLongDistanceMatching, &ldm},
	} {
		var v C.int
		if err := zstdErr(C.ZSTD_CCtx_getParameter(cctx, f.p, &v), "getParameter"); err != nil {
			return out, err
		}
		*f.dst = int(v)
	}
	out.Strategy, out.Checksum, out.Long = Strategy(strat), csum != 0, ldm == 1

	wantWLog := resolvedWindowLog(cfg)
	if out.Level != cfg.Level ||
		(cfg.Strategy != StrategyDefault && out.Strategy != cfg.Strategy) ||
		out.NbWorkers != cfg.NbWorkers || out.Checksum != cfg.Checksum ||
		(cfg.Long && !out.Long) || (wantWLog > 0 && out.WindowLog != wantWLog) {
		return out, fmt.Errorf("zstd parameter mismatch: got level=%d strat=%s workers=%d checksum=%v long=%v wlog=%d",
			out.Level, out.Strategy, out.NbWorkers, out.Checksum, out.Long, out.WindowLog)
	}
	return out, nil
}

// =============================================================================
// STREAMING COMPRESSION (ZSTD_compressStream2) & DECOMPRESSION (ZSTD_decompressStream)
// =============================================================================

// StreamWriter is an io.WriteCloser that streams compressed zstd output via
// ZSTD_compressStream2 with full support for --long, --check (XXH64), and pledged source size.
type StreamWriter struct {
	dst             io.Writer
	cctx            *C.ZSTD_CCtx
	outBuf          []byte
	started, closed bool
	err             error
	written         int64
}

func NewStreamWriter(w io.Writer, cfg Config) (*StreamWriter, error) {
	if w == nil {
		return nil, errors.New("zstd: nil destination writer")
	}
	cctx, err := newConfiguredCCtx(cfg)
	if err != nil {
		return nil, err
	}
	sw := &StreamWriter{dst: w, cctx: cctx, outBuf: make([]byte, max(int(C.ZSTD_CStreamOutSize()), streamBufSize))}
	runtime.SetFinalizer(sw, func(x *StreamWriter) {
		if x.cctx != nil {
			C.ZSTD_freeCCtx(x.cctx)
			x.cctx = nil
		}
	})
	return sw, nil
}

func (sw *StreamWriter) SetPledgedSrcSize(size uint64) error {
	if sw.closed || sw.cctx == nil {
		return errors.New("zstd: StreamWriter is closed")
	}
	if sw.started {
		return errors.New("zstd: SetPledgedSrcSize called after Write")
	}
	if err := zstdErr(C.ZSTD_CCtx_setPledgedSrcSize(sw.cctx, C.ulonglong(size)), "setPledgedSrcSize"); err != nil {
		sw.err = err
		return err
	}
	return nil
}

func (sw *StreamWriter) Written() int64 { return sw.written }

func (sw *StreamWriter) drive(p []byte, endOp C.ZSTD_EndDirective, op string) (int, error) {
	off := 0
	for {
		res := C.zstdwrap_compress_stream2(
			sw.cctx, unsafe.Pointer(&sw.outBuf[0]), C.size_t(len(sw.outBuf)),
			bytesPtr(p[off:]), C.size_t(len(p)-off), endOp,
		)
		if err := zstdErr(res.ret, op); err != nil {
			sw.err = err
			return off, err
		}
		if res.written > 0 {
			nw, err := writeFull(sw.dst, sw.outBuf[:res.written])
			sw.written += nw
			if err != nil {
				sw.err = err
				return off, err
			}
		}
		off += int(res.consumed)
		if endOp != C.ZSTD_e_continue {
			if res.ret == 0 {
				return off, nil
			}
			continue
		}
		if off >= len(p) {
			return off, nil
		}
		if res.consumed == 0 && res.written == 0 {
			sw.err = errors.New("zstd: compressStream2 made no progress")
			return off, sw.err
		}
	}
}

func (sw *StreamWriter) checkOpen(op string) error {
	if sw.closed || sw.cctx == nil {
		return fmt.Errorf("zstd: %s on closed StreamWriter", op)
	}
	return sw.err
}

func (sw *StreamWriter) Write(p []byte) (int, error) {
	if err := sw.checkOpen("write"); err != nil || len(p) == 0 {
		return 0, err
	}
	sw.started = true
	return sw.drive(p, C.ZSTD_e_continue, "compressStream2(continue)")
}

func (sw *StreamWriter) Flush() error {
	if err := sw.checkOpen("flush"); err != nil {
		return err
	}
	sw.started = true
	_, err := sw.drive(nil, C.ZSTD_e_flush, "compressStream2(flush)")
	return err
}

func (sw *StreamWriter) Close() error {
	if sw.closed {
		return sw.err
	}
	sw.closed = true
	defer func() {
		if sw.cctx != nil {
			C.ZSTD_freeCCtx(sw.cctx)
			sw.cctx = nil
			runtime.SetFinalizer(sw, nil)
		}
	}()
	if sw.err != nil {
		return sw.err
	}
	_, err := sw.drive(nil, C.ZSTD_e_end, "compressStream2(end)")
	return err
}

// CompressStream streams input from r through ZSTD_compressStream2 into w using cfg.
func CompressStream(w io.Writer, r io.Reader, cfg Config) (int64, error) {
	sw, err := NewStreamWriter(w, cfg)
	if err != nil {
		return 0, err
	}
	_, copyErr := io.CopyBuffer(sw, r, make([]byte, max(int(C.ZSTD_CStreamInSize()), streamBufSize)))
	closeErr := sw.Close()
	if copyErr != nil {
		return sw.Written(), copyErr
	}
	return sw.Written(), closeErr
}

// CompressBytesToWriter streams src directly into w via ZSTD_compressStream2 with
// pledged source size set to len(src), avoiding any full compressed []byte allocation.
func CompressBytesToWriter(w io.Writer, src []byte, cfg Config) (int64, error) {
	sw, err := NewStreamWriter(w, cfg)
	if err != nil {
		return 0, err
	}
	if err := sw.SetPledgedSrcSize(uint64(len(src))); err != nil {
		_ = sw.Close()
		return 0, err
	}
	if _, err := sw.Write(src); err != nil {
		_ = sw.Close()
		return sw.Written(), err
	}
	err = sw.Close()
	return sw.Written(), err
}

// StreamReader is an io.ReadCloser backed by ZSTD_decompressStream with
// ZSTD_d_windowLogMax = 31, automatic XXH64 checksum verification, and multi-frame support.
type StreamReader struct {
	src                  io.Reader
	dctx                 *C.ZSTD_DCtx
	inBuf                []byte
	inPos, inEnd         int
	eof, inFrame, closed bool
	err                  error
}

func NewStreamReader(r io.Reader) (*StreamReader, error) {
	if r == nil {
		return nil, errors.New("zstd: nil source reader")
	}
	dctx, err := newDCtx()
	if err != nil {
		return nil, err
	}
	sr := &StreamReader{src: r, dctx: dctx, inBuf: make([]byte, max(int(C.ZSTD_DStreamInSize()), streamBufSize))}
	runtime.SetFinalizer(sr, func(x *StreamReader) {
		if x.dctx != nil {
			C.ZSTD_freeDCtx(x.dctx)
			x.dctx = nil
		}
	})
	return sr, nil
}

func (sr *StreamReader) Read(p []byte) (int, error) {
	if sr.closed || sr.dctx == nil {
		return 0, errors.New("zstd: read on closed StreamReader")
	}
	if sr.err != nil || len(p) == 0 {
		return 0, sr.err
	}
	for {
		if sr.inPos == sr.inEnd && !sr.eof {
			n, rerr := sr.src.Read(sr.inBuf)
			if n > 0 {
				sr.inPos, sr.inEnd = 0, n
			}
			if rerr == io.EOF {
				sr.eof = true
			} else if rerr != nil {
				sr.err = rerr
				return 0, rerr
			} else if n == 0 {
				continue
			}
		}

		src := sr.inBuf[sr.inPos:sr.inEnd]
		if len(src) == 0 && sr.eof && !sr.inFrame {
			sr.err = io.EOF
			return 0, io.EOF
		}
		res := C.zstdwrap_decompress_stream(sr.dctx, unsafe.Pointer(&p[0]), C.size_t(len(p)), bytesPtr(src), C.size_t(len(src)))
		if err := zstdErr(res.ret, "decompressStream"); err != nil {
			sr.err = err
			return 0, err
		}
		sr.inPos += int(res.consumed)
		sr.inFrame = res.ret != 0
		if res.written > 0 {
			return int(res.written), nil
		}
		if len(src) == 0 && sr.eof {
			sr.err = io.EOF
			if res.ret != 0 {
				sr.err = io.ErrUnexpectedEOF
			}
			return 0, sr.err
		}
		if res.consumed == 0 && res.ret != 0 {
			sr.err = errors.New("zstd: decompressStream made no progress")
			return 0, sr.err
		}
	}
}

func (sr *StreamReader) Close() error {
	if sr.closed {
		return nil
	}
	sr.closed = true
	if sr.dctx != nil {
		C.ZSTD_freeDCtx(sr.dctx)
		sr.dctx = nil
		runtime.SetFinalizer(sr, nil)
	}
	return nil
}

// =============================================================================
// ONE-SHOT & MULTI-FRAME COMPRESSION / DECOMPRESSION
// =============================================================================

func compressOneWithCCtx(cctx *C.ZSTD_CCtx, dst, src []byte, scratch *[]byte) ([]byte, error) {
	bound := int(C.ZSTD_compressBound(C.size_t(len(src))))
	callerSupplied := dst != nil && cap(dst) >= bound
	var work []byte
	useScratch := false
	switch {
	case callerSupplied:
		work = dst[:bound]
	case scratch != nil:
		if cap(*scratch) < bound {
			*scratch = make([]byte, bound)
		}
		work, useScratch = (*scratch)[:bound], true
	default:
		work = make([]byte, bound)
	}

	ret := C.ZSTD_compress2(cctx, bytesPtr(work), C.size_t(len(work)), bytesPtr(src), C.size_t(len(src)))
	if err := zstdErr(ret, "compress2"); err != nil {
		return nil, err
	}
	n := int(ret)
	if !callerSupplied && (useScratch || (len(work)-n > 64*1024 && n < (len(work)*7)/8)) {
		exact := make([]byte, n)
		copy(exact, work[:n])
		return exact, nil
	}
	return work[:n], nil
}

func CompressLazy15(dst, src []byte) ([]byte, error) {
	return CompressWithConfig(dst, src, DefaultLazy15Config())
}

func CompressWithConfig(dst, src []byte, cfg Config) ([]byte, error) {
	cctx, err := newConfiguredCCtx(cfg)
	if err != nil {
		return nil, err
	}
	defer C.ZSTD_freeCCtx(cctx)
	return compressOneWithCCtx(cctx, dst, src, nil)
}

// frameConfig computes optimal per-frame parameters: clamps WindowLog to
// ceil(log2(n)) within [MinWindowLog, maxWLog] and disables LDM on <= 8 MiB
// frames where the entire frame fits in a standard small window.
func frameConfig(base Config, n int) Config {
	f := base
	if maxWLog := resolvedWindowLog(f); maxWLog > 0 {
		w := MinWindowLog
		if n > 1<<MinWindowLog {
			w = bits.Len(uint(n - 1))
		}
		f.WindowLog = min(max(w, MinWindowLog), maxWLog)
	}
	if n <= ldmFrameThreshold {
		f.Long = false
	}
	return f
}

func framePoolWorkers(chunks [][]byte, requested int) int {
	w := min(resolveWorkers(requested), len(chunks))
	if w <= 1 {
		return w
	}
	maxChunk := 0
	for _, ch := range chunks {
		maxChunk = max(maxChunk, len(ch))
	}
	cctxBytes := int64(41 << 20)
	switch {
	case maxChunk <= 128<<10:
		cctxBytes = 2 << 20
	case maxChunk <= 256<<10:
		cctxBytes = 4 << 20
	case maxChunk <= 1<<20:
		cctxBytes = 11 << 20
	case maxChunk <= 2<<20:
		cctxBytes = 21 << 20
	}
	perWorker := cctxBytes + int64(maxChunk) + (64 << 10)
	return min(w, max(int(maxCompressMemBudget/perWorker), 1))
}

type frameCompressor struct {
	cctx    *C.ZSTD_CCtx
	curCfg  Config
	scratch []byte
}

func (fc *frameCompressor) close() {
	if fc.cctx != nil {
		C.ZSTD_freeCCtx(fc.cctx)
		fc.cctx = nil
	}
}

func (fc *frameCompressor) compress(baseCfg Config, src []byte) ([]byte, error) {
	fcfg := frameConfig(baseCfg, len(src))
	if fc.cctx == nil {
		cctx, err := newConfiguredCCtx(fcfg)
		if err != nil {
			return nil, err
		}
		fc.cctx, fc.curCfg = cctx, fcfg
	} else if fcfg != fc.curCfg {
		if err := applyCCtxParams(fc.cctx, fcfg); err != nil {
			return nil, err
		}
		fc.curCfg = fcfg
	}
	return compressOneWithCCtx(fc.cctx, nil, src, &fc.scratch)
}

// mergeTailFrames works around an upstream bug in github.com/DataDog/zstd@v1.5.7
// NewReader where a small trailing frame (<= 140 KiB) can trigger io.ErrUnexpectedEOF.
// Guaranteeing len(lastFrame) > 140 KiB (or single-frame) preserves W=1 == W=32 determinism.
func mergeTailFrames(baseCfg Config, chunks, encoded [][]byte) ([][]byte, error) {
	if len(encoded) <= 1 || len(encoded[len(encoded)-1]) > ddReaderSafeTailBytes {
		return encoded, nil
	}
	var fc frameCompressor
	defer fc.close()

	mergeStart := len(chunks) - 1
	for sum := len(encoded[mergeStart]); mergeStart > 0 && sum <= ddReaderSafeTailBytes; {
		mergeStart--
		sum += len(encoded[mergeStart])
	}
	for {
		zTail, err := fc.compress(baseCfg, bytes.Join(chunks[mergeStart:], nil))
		if err != nil {
			return nil, err
		}
		encoded[mergeStart] = zTail
		encoded = encoded[:mergeStart+1]
		if len(encoded) <= 1 || len(zTail) > ddReaderSafeTailBytes {
			return encoded, nil
		}
		mergeStart--
	}
}

func compressFramesCore(chunks [][]byte, cfg Config, workers int, w io.Writer) ([]byte, int64, error) {
	if cfg == (Config{}) {
		cfg = DefaultLazy15Config()
	} else if cfg.Level == 0 {
		cfg.Level = TargetLevel
		if cfg.Strategy == StrategyDefault {
			cfg.Strategy = TargetStrategy
		}
	}
	cfg.NbWorkers, cfg.OverlapLog, cfg.JobSize = 0, 0, 0

	if len(chunks) <= 1 {
		var src []byte
		if len(chunks) == 1 {
			src = chunks[0]
		}
		z, err := CompressWithConfig(nil, src, frameConfig(cfg, len(src)))
		if err != nil {
			return nil, 0, err
		}
		if w != nil {
			nw, werr := writeFull(w, z)
			return nil, nw, werr
		}
		return z, int64(len(z)), nil
	}

	n := len(chunks)
	nw := framePoolWorkers(chunks, workers)
	encoded := make([][]byte, n)
	var written int64

	// Schedule the tail frame first so streaming callers confirm tail-safety
	// immediately. Use ascending order for W=1 (O(1) RAM streaming) and LPT
	// (largest-first) order for W>1 (optimal parallel makespan).
	order := make([]int, n)
	order[0] = n - 1
	for i := 0; i < n-1; i++ {
		order[i+1] = i
	}
	if nw > 1 {
		slices.SortFunc(order[1:], func(a, b int) int { return cmp.Compare(len(chunks[b]), len(chunks[a])) })
	}

	jobs := make(chan int, n)
	for _, idx := range order {
		jobs <- idx
	}
	close(jobs)

	type frameRes struct {
		idx  int
		data []byte
		err  error
	}
	results := make(chan frameRes, n)
	var cancelled atomic.Bool
	var wg sync.WaitGroup
	for range nw {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var fc frameCompressor
			defer fc.close()
			for idx := range jobs {
				if cancelled.Load() {
					return
				}
				z, err := fc.compress(cfg, chunks[idx])
				results <- frameRes{idx, z, err}
				if err != nil {
					return
				}
			}
		}()
	}
	go func() { wg.Wait(); close(results) }()

	var firstErr error
	tailSafe, nextWrite := false, 0
	for res := range results {
		if res.err != nil {
			if firstErr == nil {
				firstErr = res.err
				cancelled.Store(true)
			}
			continue
		}
		if firstErr != nil {
			continue
		}
		encoded[res.idx] = res.data
		if w != nil {
			if res.idx == n-1 && len(res.data) > ddReaderSafeTailBytes {
				tailSafe = true
			}
			for tailSafe && nextWrite < n && encoded[nextWrite] != nil {
				nn, werr := writeFull(w, encoded[nextWrite])
				written += nn
				encoded[nextWrite] = nil
				nextWrite++
				if werr != nil {
					firstErr = werr
					cancelled.Store(true)
					break
				}
			}
		}
	}
	if firstErr != nil {
		return nil, written, firstErr
	}
	if w != nil && tailSafe {
		return nil, written, nil
	}
	var err error
	if encoded, err = mergeTailFrames(cfg, chunks, encoded); err != nil {
		return nil, written, err
	}

	if w != nil {
		for i, b := range encoded {
			nn, werr := writeFull(w, b)
			written += nn
			encoded[i] = nil
			if werr != nil {
				return nil, written, werr
			}
		}
		return nil, written, nil
	}
	out := bytes.Join(encoded, nil)
	return out, int64(len(out)), nil
}

// CompressFrames compresses byte spans in parallel into a single concatenated
// RFC 8878 .zst stream using DefaultLazy15Config() with per-frame optimal
// WindowLog/LDM sizing and bounded memory concurrency. 100% bit-deterministic
// across worker counts and natively decodable by DataDog/zstd.NewReader & DecompressConcatParallel.
func CompressFrames(chunks [][]byte, workers int) ([]byte, error) {
	out, _, err := compressFramesCore(chunks, DefaultLazy15Config(), workers, nil)
	return out, err
}

// CompressFramesToWriter compresses byte spans in parallel using a memory-bounded
// worker pool and streams completed RFC 8878 zstd frames strictly in order to w.
// Output is 100% bit-identical to CompressFrames when cfg is zero-valued or DefaultLazy15Config().
func CompressFramesToWriter(w io.Writer, chunks [][]byte, cfg Config, workers int) (int64, error) {
	if w == nil {
		return 0, errors.New("zstd: nil destination writer")
	}
	_, n, err := compressFramesCore(chunks, cfg, workers, w)
	return n, err
}

func decompressViaStreamReader(src []byte) ([]byte, error) {
	sr, err := NewStreamReader(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	return io.ReadAll(sr)
}

func decompressFrameDCtx(dctx *C.ZSTD_DCtx, dst, src []byte) error {
	ret := C.ZSTD_decompressDCtx(dctx, bytesPtr(dst), C.size_t(len(dst)), bytesPtr(src), C.size_t(len(src)))
	if err := zstdErr(ret, "decompressDCtx"); err != nil {
		return err
	}
	if int(ret) != len(dst) {
		return fmt.Errorf("zstd: frame size %d != %d", int(ret), len(dst))
	}
	return nil
}

func DecompressConcatParallel(dst, src []byte, workers int) ([]byte, error) {
	type frameSpan struct{ compOff, compLen, rawOff, rawLen int }
	var frames []frameSpan
	var totalRaw uint64
	maxInt := uint64(int(^uint(0) >> 1))
	needStream := false

	err := walkFrames(src, func(_, off, csz int) error {
		fcs := uint64(C.ZSTD_getFrameContentSize(unsafe.Pointer(&src[off]), C.size_t(csz)))
		if fcs == contentSizeError {
			return errors.New("zstd: invalid frame header")
		}
		if fcs == ContentSizeUnknown || fcs > maxInt || totalRaw+fcs > maxInt {
			needStream = true
			return errUseStream
		}
		frames = append(frames, frameSpan{off, csz, int(totalRaw), int(fcs)})
		totalRaw += fcs
		return nil
	})
	if needStream {
		return decompressViaStreamReader(src)
	}
	if err != nil {
		return nil, err
	}

	need := int(totalRaw)
	if need == 0 {
		return decompressViaStreamReader(src)
	}
	var out []byte
	if cap(dst) >= need {
		out = dst[:need]
	} else {
		out = make([]byte, need)
	}

	w := min(resolveWorkers(workers), len(frames))
	if w > 1 {
		slices.SortFunc(frames, func(a, b frameSpan) int { return cmp.Compare(b.rawLen, a.rawLen) })
	}
	jobs := make(chan frameSpan, len(frames))
	for _, f := range frames {
		jobs <- f
	}
	close(jobs)

	var firstErr error
	var errOnce sync.Once
	var wg sync.WaitGroup
	for range w {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dctx, err := newDCtx()
			if err != nil {
				errOnce.Do(func() { firstErr = err })
				return
			}
			defer C.ZSTD_freeDCtx(dctx)
			for f := range jobs {
				if err := decompressFrameDCtx(dctx, out[f.rawOff:f.rawOff+f.rawLen], src[f.compOff:f.compOff+f.compLen]); err != nil {
					errOnce.Do(func() { firstErr = err })
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

var errUseStream = errors.New("use stream")

func Decompress(dst, src []byte) ([]byte, error) {
	return DecompressConcatParallel(dst, src, 0)
}

func NewReader(r io.Reader) io.ReadCloser {
	return ddzstd.NewReader(r)
}

func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func cctxSizeof(cctx *C.ZSTD_CCtx) uint64 {
	return uint64(C.ZSTD_sizeof_CCtx(cctx))
}
