package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"strings"
	"time"

	"solpack/internal/zstdwrap"
	"solpack/pkg/solpack"
)

type zstFileReadCloser struct {
	sr *zstdwrap.StreamReader
	f  *os.File
}

func (z *zstFileReadCloser) Read(p []byte) (int, error) {
	return z.sr.Read(p)
}

func (z *zstFileReadCloser) Close() error {
	err1 := z.sr.Close()
	err2 := z.f.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// isZstOrigFile returns true when path is a raw-JSON zstd archive (e.g. *.json.zst)
// rather than a plain .json file or a .slpk.zst solpack archive.
func isZstOrigFile(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".zst") && !strings.HasSuffix(lower, slpkZstExt)
}

// openOrigJSONStream opens origPath for sequential reading of raw JSON bytes.
// For plain JSON files it returns the *os.File as both reader and seeker; for
// legacy .json.zst archives it streams through zstdwrap.NewStreamReader (with
// full windowLogMax=31 and automatic RFC 8878 XXH64 verification) and returns
// origFile == nil.
func openOrigJSONStream(origPath string) (rc io.ReadCloser, origFile *os.File, err error) {
	f, err := os.Open(origPath)
	if err != nil {
		return nil, nil, err
	}
	if !isZstOrigFile(origPath) {
		return f, f, nil
	}
	sr, err := zstdwrap.NewStreamReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return &zstFileReadCloser{sr: sr, f: f}, nil, nil
}

// hashOrigJSONFile returns the XXH3-128 hex digest and exact raw JSON byte count
// for either a plain .json file or a legacy .json.zst archive.
func hashOrigJSONFile(origPath string) (string, int64, error) {
	if !isZstOrigFile(origPath) {
		return hashFile(origPath)
	}
	rc, _, err := openOrigJSONStream(origPath)
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()

	bp := hashFileBufPool.Get().(*[]byte)
	buf := *bp
	defer hashFileBufPool.Put(bp)

	h := newVerifyHasher()
	var total int64
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			total += int64(n)
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, rerr
		}
	}
	return formatXXH3(h.Sum128()), total, nil
}

const (
	diffSnippetBeforeBytes = 60
	diffSnippetAfterBytes  = 60
	maxSemanticBlockBytes  = 32 << 20 // 32 MiB cap to prevent OOM during diagnostic diff
)

// verifyResult summarizes a single compressed file verification pass.
type verifyResult struct {
	CompressedBytes int64
	SLPKBytes       int64
	DecodedBytes    int64
	OrigBytes       int64
	OrigHash        string
	DecodedHash     string
	NumFrames       int
	AllHaveChecksum bool
	MaxWindowSize   uint64
	NumBlocks       uint32
	NumTxs          uint32
	FallbackBytes   int64
	ComparedOrig    bool
	ZstdDur         time.Duration
	NewReaderDur    time.Duration
	DecodeDur       time.Duration
	Stage           ErrorStage
	Err             error
	Diff            *DiffDiagnostic
}

// fallbackDetails summarizes raw fallback entries in SecFraming for research logging.
type fallbackDetails struct {
	TotalBytes     int64
	Items          int
	BlockFallbacks int
	TxFallbacks    int
	AuxFallbacks   int
	Samples        []FallbackSample
}

var (
	knownBlockKeys = map[string]struct{}{
		"blockHeight": {}, "blockNumber": {}, "blockTime": {}, "blockhash": {},
		"parentSlot": {}, "previousBlockhash": {}, "transactions": {}, "numRewardPartitions": {},
	}
	knownTxKeys = map[string]struct{}{
		"meta": {}, "transaction": {}, "version": {},
	}
)

// extractTopLevelObjectKeys scans a JSON object byte slice at depth 1 and returns
// its top-level key names in appearance order (bounded, zero full-JSON unmarshaling).
func extractTopLevelObjectKeys(b []byte) []string {
	n := len(b)
	i := 0
	for i < n && (b[i] == ' ' || b[i] == '\t' || b[i] == '\r' || b[i] == '\n') {
		i++
	}
	if i >= n || b[i] != '{' {
		return nil
	}
	i++
	var keys []string
	depth := 1
	expectKey := true
	for i < n && depth > 0 {
		c := b[i]
		if c == '"' {
			start := i + 1
			i++
			for i < n {
				if b[i] == '\\' {
					i += 2
					continue
				}
				if b[i] == '"' {
					break
				}
				i++
			}
			if i >= n {
				break
			}
			if depth == 1 && expectKey {
				key := string(b[start:i])
				j := i + 1
				for j < n && (b[j] == ' ' || b[j] == '\t' || b[j] == '\r' || b[j] == '\n') {
					j++
				}
				if j < n && b[j] == ':' {
					keys = append(keys, key)
					expectKey = false
				}
			}
			i++
			continue
		}
		switch c {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		case ',':
			if depth == 1 {
				expectKey = true
			}
		}
		i++
	}
	return keys
}

func formatFallbackPreview(item []byte) (head, tail string) {
	const maxHead, maxTail = 300, 200
	var sb strings.Builder
	if len(item) <= maxHead {
		writeEscapedBytes(&sb, item)
		return sb.String(), ""
	}
	writeEscapedBytes(&sb, item[:maxHead])
	head = sb.String()
	sb.Reset()
	writeEscapedBytes(&sb, item[len(item)-maxTail:])
	tail = sb.String()
	return head, tail
}

func classifyFallbackItem(item []byte) (kind string, extraKeys []string) {
	keys := extractTopLevelObjectKeys(item)
	if len(keys) == 0 {
		return "aux", nil
	}
	hasBlockMarker, hasTxMarker := false, false
	for _, k := range keys {
		if k == "transactions" || k == "blockhash" || k == "parentSlot" {
			hasBlockMarker = true
		} else if k == "meta" || k == "transaction" {
			hasTxMarker = true
		}
	}
	if hasBlockMarker {
		for _, k := range keys {
			if _, ok := knownBlockKeys[k]; !ok {
				extraKeys = append(extraKeys, k)
			}
		}
		return "block", extraKeys
	}
	if hasTxMarker {
		for _, k := range keys {
			if _, ok := knownTxKeys[k]; !ok {
				extraKeys = append(extraKeys, k)
			}
		}
		return "tx", extraKeys
	}
	return "aux", nil
}

// inspectFallbackDetails extracts exact fallback byte size, item counts by kind,
// and up to 3 compact samples with unknown top-level keys from SecFraming.
// Zero extra work when no fallback bytes exist.
func inspectFallbackDetails(ci *solpack.ContainerInfo) fallbackDetails {
	var fd fallbackDetails
	if ci == nil {
		return fd
	}
	for _, s := range ci.Sections {
		if s.ID == solpack.SecFraming {
			_, rFB, err := solpack.DecodeFramingAndFallbacks(s.Data)
			if err != nil || rFB == nil || rFB.Remaining() == 0 {
				return fd
			}
			fd.TotalBytes = int64(rFB.Remaining())
			for rFB.Remaining() > 0 {
				item, err := rFB.ReadLenBytes()
				if err != nil {
					break
				}
				fd.Items++
				kind, extra := classifyFallbackItem(item)
				switch kind {
				case "block":
					fd.BlockFallbacks++
				case "tx":
					fd.TxFallbacks++
				default:
					fd.AuxFallbacks++
				}
				if len(fd.Samples) < 3 {
					head, tail := formatFallbackPreview(item)
					fd.Samples = append(fd.Samples, FallbackSample{
						Kind:      kind,
						Bytes:     len(item),
						ExtraKeys: extra,
						Head:      head,
						Tail:      tail,
					})
				}
			}
			return fd
		}
	}
	return fd
}

// inspectFallbackBytes returns the byte size of the raw fallback substream inside
// SecFraming (0 when all blocks and transactions used the structured binary path).
func inspectFallbackBytes(ci *solpack.ContainerInfo) int64 {
	if ci == nil {
		return 0
	}
	for _, s := range ci.Sections {
		if s.ID == solpack.SecFraming {
			_, rFB, err := solpack.DecodeFramingAndFallbacks(s.Data)
			if err == nil && rFB != nil {
				return int64(rFB.Remaining())
			}
		}
	}
	return 0
}

// validateZeroBlockJSON verifies that an encoded container with 0 parsed blocks
// actually represents valid JSON (e.g. "[]") rather than non-JSON garbage.
func validateZeroBlockJSON(ci *solpack.ContainerInfo) error {
	if ci == nil {
		return errors.New("nil container info")
	}
	if ci.NumBlocks > 0 {
		return nil
	}
	for _, s := range ci.Sections {
		if s.ID == solpack.SecFraming {
			framing, _, err := solpack.DecodeFramingAndFallbacks(s.Data)
			if err != nil {
				return fmt.Errorf("decode framing: %w", err)
			}
			combined := concatBytes(framing.Prefix, framing.Suffix)
			if len(bytes.TrimSpace(combined)) == 0 || !json.Valid(combined) {
				return errors.New("input is not valid JSON (0 blocks parsed)")
			}
			return nil
		}
	}
	return errors.New("missing framing section (0 blocks parsed)")
}

func concatBytes(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// verifyCompressedFile reads zstPath from disk, inspects RFC 8878 frame headers
// (asserting XXH64 checksum presence when requireChecksum is true), verifies
// parallel/streaming decompression (plus DataDog/zstd.NewReader parity when
// window <= 128 MiB), decodes via solpack.DecodeToWriter, and verifies 100%
// byte-exact XXH3-128 + length equality against origPath (when provided).
func verifyCompressedFile(zstPath, origPath, origHash string, origSize int64, workers int, requireChecksum bool, failedDir, relPath string) verifyResult {
	res := verifyResult{OrigHash: origHash, OrigBytes: origSize}
	fail := func(stage ErrorStage, err error) verifyResult {
		res.Stage, res.Err = stage, err
		return res
	}

	if origPath != "" && origHash == "" {
		st, err := os.Stat(origPath)
		if err != nil {
			return fail(StageStat, fmt.Errorf("stat original %s: %w", origPath, err))
		}
		if st.IsDir() {
			return fail(StageStat, fmt.Errorf("original path %s is a directory", origPath))
		}
		h, sz, err := hashOrigJSONFile(origPath)
		if err != nil {
			if isZstOrigFile(origPath) {
				return fail(StageSourceZstd, fmt.Errorf("decompress/hash original %s: %w", origPath, err))
			}
			return fail(StageHash, fmt.Errorf("hash original %s: %w", origPath, err))
		}
		origHash, origSize, res.OrigHash, res.OrigBytes = h, sz, h, sz
	}

	zstBytes, err := os.ReadFile(zstPath)
	if err != nil {
		return fail(StageZstdDecompress, fmt.Errorf("read compressed file %s: %w", zstPath, err))
	}
	res.CompressedBytes = int64(len(zstBytes))
	if len(zstBytes) == 0 {
		return fail(StageZstdDecompress, fmt.Errorf("compressed file %s is empty", zstPath))
	}

	// 0. Inspect RFC 8878 frame header(s) for checksum flag & window size.
	headers, err := zstdwrap.InspectAllFrameHeaders(zstBytes)
	if err != nil {
		return fail(StageZstdDecompress, fmt.Errorf("inspect zstd frame headers: %w", err))
	}
	res.NumFrames = len(headers)
	res.AllHaveChecksum = true
	for i, h := range headers {
		res.MaxWindowSize = max(res.MaxWindowSize, h.WindowSize)
		if !h.HasChecksum {
			res.AllHaveChecksum = false
			if requireChecksum {
				return fail(StageZstdDecompress, fmt.Errorf("zstd frame %d missing XXH64 content checksum (--check required)", i))
			}
		}
	}

	// 1. Decompress via DecompressConcatParallel (handles both single-frame and
	// multi-frame with windowLogMax=31, automatic XXH64 validation, and streaming fallback).
	tZ := time.Now()
	bin, err := zstdwrap.DecompressConcatParallel(nil, zstBytes, workers)
	res.ZstdDur = time.Since(tZ)
	if err != nil {
		return fail(StageZstdDecompress, fmt.Errorf("zstd decompress: %w", err))
	}
	res.SLPKBytes = int64(len(bin))

	// 2. Streaming compatibility cross-check (O(1) extra RAM):
	// DataDog/zstd.NewReader for window <= 128 MiB, or StreamReader (windowLogMax=31) for > 128 MiB.
	parSum := hashBytesXXH3(bin)
	tDD := time.Now()
	const ddMaxWindow = uint64(1) << 27 // DataDog/zstd.NewReader default 128 MiB limit
	var crossR io.ReadCloser
	crossName := "DataDog/zstd NewReader"
	if res.MaxWindowSize <= ddMaxWindow {
		crossR = zstdwrap.NewReader(bytes.NewReader(zstBytes))
	} else {
		crossName = "zstd StreamReader"
		var srErr error
		crossR, srErr = zstdwrap.NewStreamReader(bytes.NewReader(zstBytes))
		if srErr != nil {
			res.NewReaderDur = time.Since(tDD)
			return fail(StageZstdNewReader, fmt.Errorf("%s init failed: %w", crossName, srErr))
		}
	}
	crossHash := newVerifyHasher()
	crossLen, crossReadErr := io.CopyBuffer(crossHash, crossR, make([]byte, 256<<10))
	crossCloseErr := crossR.Close()
	res.NewReaderDur = time.Since(tDD)
	zstBytes = nil

	if crossReadErr != nil {
		return fail(StageZstdNewReader, fmt.Errorf("%s read failed: %w", crossName, crossReadErr))
	}
	if crossCloseErr != nil {
		return fail(StageZstdNewReader, fmt.Errorf("%s close failed: %w", crossName, crossCloseErr))
	}
	if crossSum := crossHash.Sum128().Bytes(); crossLen != int64(len(bin)) || crossSum != parSum {
		return fail(StageZstdNewReader, fmt.Errorf("%s mismatch vs primary decompress: len %d vs %d, xxh3 %x vs %x",
			crossName, crossLen, len(bin), crossSum, parSum))
	}

	// 3. Inspect container sections (also extracts fallback bytes & expected OrigJSONSize).
	ci, err := solpack.InspectSections(bin)
	if err != nil {
		return fail(StageDecode, fmt.Errorf("inspect SLPK sections: %w", err))
	}
	res.NumBlocks, res.NumTxs, res.FallbackBytes = ci.NumBlocks, ci.NumTxs, inspectFallbackBytes(ci)
	headerOrigSize := int64(ci.OrigJSONSize)
	ci = nil

	// 4. Streaming DecodeToWriter directly into XXH3-128 hasher (no full JSON allocation).
	hW := newVerifyHasher()
	cw := &countingWriter{w: hW}
	tDec := time.Now()
	decErr := solpack.DecodeToWriter(bin, cw, solpack.Options{Workers: workers})
	res.DecodeDur = time.Since(tDec)
	if decErr != nil {
		return fail(StageDecode, fmt.Errorf("solpack DecodeToWriter: %w", decErr))
	}
	res.DecodedBytes, res.DecodedHash = cw.n, formatXXH3(hW.Sum128())

	// 5. Compare against original JSON if available, or container header OrigJSONSize otherwise.
	if origPath != "" {
		res.ComparedOrig = true
		if res.DecodedBytes != origSize || res.DecodedHash != origHash {
			res.Diff = diagnoseVerifyMismatch(origPath, bin, origSize, res.DecodedBytes, failedDir, relPath)
			return fail(StageVerifyMismatch, fmt.Errorf("roundtrip mismatch: decoded=%d B (%s) != orig=%d B (%s)",
				res.DecodedBytes, res.DecodedHash, origSize, origHash))
		}
	} else if res.DecodedBytes != headerOrigSize {
		return fail(StageVerifyMismatch, fmt.Errorf("decoded size %d B != container header OrigJSONSize %d B",
			res.DecodedBytes, headerOrigSize))
	}
	return res
}

// braceTracker tracks line numbers and top-level JSON object block boundaries in O(1) memory
// (or captures bounded block/file prefixes when diffing non-seekable .json.zst streams).
type braceTracker struct {
	line             int64
	depth            int
	inStr            bool
	escaped          bool
	blockIndex       int
	blockStart       int64
	captureStream    bool
	captureFull      bool
	curBlock         []byte
	curBlockOverflow bool
	fullPrefix       []byte
}

func newBraceTracker() *braceTracker {
	return &braceTracker{line: 1, blockIndex: -1, blockStart: -1}
}

// step advances state by one byte and returns true if a top-level block just closed (depth -> 0).
func (t *braceTracker) step(c byte, absOffset int64) bool {
	if c == '\n' {
		t.line++
	}
	if t.captureFull && len(t.fullPrefix) < maxSemanticBlockBytes {
		t.fullPrefix = append(t.fullPrefix, c)
	}
	if t.inStr {
		if t.escaped {
			t.escaped = false
		} else if c == '\\' {
			t.escaped = true
		} else if c == '"' {
			t.inStr = false
		}
		if t.captureStream && t.depth > 0 && !t.curBlockOverflow {
			if len(t.curBlock) >= maxSemanticBlockBytes {
				t.curBlockOverflow = true
				t.curBlock = nil
			} else {
				t.curBlock = append(t.curBlock, c)
			}
		}
		return false
	}
	switch c {
	case '"':
		t.inStr = true
		if t.captureStream && t.depth > 0 && !t.curBlockOverflow {
			if len(t.curBlock) >= maxSemanticBlockBytes {
				t.curBlockOverflow = true
				t.curBlock = nil
			} else {
				t.curBlock = append(t.curBlock, c)
			}
		}
	case '{':
		if t.depth == 0 {
			t.blockIndex++
			t.blockStart = absOffset
			if t.captureStream {
				t.curBlock = t.curBlock[:0]
				t.curBlockOverflow = false
			}
		}
		t.depth++
		if t.captureStream && !t.curBlockOverflow {
			if len(t.curBlock) >= maxSemanticBlockBytes {
				t.curBlockOverflow = true
				t.curBlock = nil
			} else {
				t.curBlock = append(t.curBlock, c)
			}
		}
	case '}':
		if t.depth > 0 {
			t.depth--
			if t.depth == 0 {
				if t.captureStream {
					t.curBlock = t.curBlock[:0]
					t.curBlockOverflow = false
				}
				return true
			}
			if t.captureStream && !t.curBlockOverflow {
				if len(t.curBlock) >= maxSemanticBlockBytes {
					t.curBlockOverflow = true
					t.curBlock = nil
				} else {
					t.curBlock = append(t.curBlock, c)
				}
			}
		}
	default:
		if t.captureStream && t.depth > 0 && !t.curBlockOverflow {
			if len(t.curBlock) >= maxSemanticBlockBytes {
				t.curBlockOverflow = true
				t.curBlock = nil
			} else {
				t.curBlock = append(t.curBlock, c)
			}
		}
	}
	return false
}

func (t *braceTracker) feed(p []byte, baseOffset int64) {
	for i, c := range p {
		t.step(c, baseOffset+int64(i))
	}
}

// diagnoseVerifyMismatch streams origPath against solpack.DecodeToWriter(bin) via
// an io.Pipe so even 1.5+ GB files are diffed in bounded memory without OOM.
func diagnoseVerifyMismatch(origPath string, bin []byte, expectedLen, actualLen int64, failedDir, relPath string) *DiffDiagnostic {
	diag := &DiffDiagnostic{
		FirstDiffOffset: -1,
		LineNumber:      1,
		BlockIndex:      -1,
		ExpectedLen:     expectedLen,
		ActualLen:       actualLen,
	}

	origRC, origFile, err := openOrigJSONStream(origPath)
	if err != nil {
		diag.SemanticNote = fmt.Sprintf("open orig for diff: %v", err)
		return diag
	}
	defer origRC.Close()

	pr, pw := io.Pipe()
	decDone := make(chan struct{})
	go func() {
		defer close(decDone)
		_ = pw.CloseWithError(solpack.DecodeToWriter(bin, pw, solpack.Options{Workers: 1}))
	}()
	defer func() {
		_ = pr.Close()
		<-decDone
	}()

	origR := bufio.NewReaderSize(origRC, 256<<10)
	actR := bufio.NewReaderSize(pr, 256<<10)
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	prevTail := make([]byte, 0, diffSnippetBeforeBytes)

	tracker := newBraceTracker()
	if origFile == nil {
		tracker.captureStream = true
		tracker.captureFull = expectedLen > 0 && expectedLen <= maxSemanticBlockBytes
	}
	var offset int64
	var remA, remB []byte
	var eofA, eofB, found bool

	for {
		nA, errA := io.ReadFull(origR, bufA)
		if errA == io.EOF || errA == io.ErrUnexpectedEOF {
			eofA = true
		} else if errA != nil {
			diag.SemanticNote = fmt.Sprintf("read orig during diff: %v", errA)
			return diag
		}
		nB, errB := io.ReadFull(actR, bufB)
		if errB == io.EOF || errB == io.ErrUnexpectedEOF {
			eofB = true
		} else if errB != nil {
			diag.SemanticNote = fmt.Sprintf("read decoded during diff: %v", errB)
			return diag
		}
		if nA == 0 && nB == 0 {
			break
		}

		minN := min(nA, nB)
		diffIdx := -1
		if !bytes.Equal(bufA[:minN], bufB[:minN]) {
			for i := 0; i < minN; i++ {
				if bufA[i] != bufB[i] {
					diffIdx = i
					break
				}
			}
		} else if nA != nB {
			diffIdx = minN
		}

		if diffIdx >= 0 {
			if diffIdx > 0 {
				tracker.feed(bufA[:diffIdx], offset)
				prevTail = appendRollingTail(prevTail, bufA[:diffIdx], diffSnippetBeforeBytes)
				offset += int64(diffIdx)
			}
			diag.FirstDiffOffset, diag.LineNumber, diag.BlockIndex = offset, tracker.line, tracker.blockIndex
			remA = append([]byte(nil), bufA[diffIdx:nA]...)
			remB = append([]byte(nil), bufB[diffIdx:nB]...)
			found = true
			break
		}

		tracker.feed(bufA[:minN], offset)
		prevTail = appendRollingTail(prevTail, bufA[:minN], diffSnippetBeforeBytes)
		offset += int64(minN)
		if eofA && eofB {
			break
		}
	}

	if !found {
		diag.FirstDiffOffset, diag.LineNumber, diag.BlockIndex = offset, tracker.line, tracker.blockIndex
		return diag
	}

	remA = ensureBuffered(origR, remA, diffSnippetAfterBytes, eofA)
	remB = ensureBuffered(actR, remB, diffSnippetAfterBytes, eofB)
	diag.ExpectedSnippet = formatSnippet(prevTail, remA[:min(len(remA), diffSnippetAfterBytes)])
	diag.ActualSnippet = formatSnippet(prevTail, remB[:min(len(remB), diffSnippetAfterBytes)])

	checkSemanticDiff(diag, origFile, origR, actR, remA, remB, tracker, offset, expectedLen, actualLen, failedDir, relPath, origPath)
	return diag
}

func appendRollingTail(tail, chunk []byte, maxLen int) []byte {
	if len(chunk) >= maxLen {
		return append(tail[:0], chunk[len(chunk)-maxLen:]...)
	}
	if drop := len(tail) + len(chunk) - maxLen; drop > 0 {
		copy(tail, tail[drop:])
		tail = tail[:len(tail)-drop]
	}
	return append(tail, chunk...)
}

func ensureBuffered(r io.Reader, cur []byte, target int, atEOF bool) []byte {
	if atEOF || len(cur) >= target {
		return cur
	}
	extra := make([]byte, target-len(cur))
	n, _ := io.ReadFull(r, extra)
	return append(cur, extra[:n]...)
}

func formatSnippet(before, after []byte) string {
	var sb strings.Builder
	sb.Grow(len(before) + len(after) + 16)
	writeEscapedBytes(&sb, before)
	sb.WriteString("<<DIFF>>")
	writeEscapedBytes(&sb, after)
	return sb.String()
}

func writeEscapedBytes(sb *strings.Builder, b []byte) {
	for _, c := range b {
		switch {
		case c == '\n':
			sb.WriteString(`\n`)
		case c == '\r':
			sb.WriteString(`\r`)
		case c == '\t':
			sb.WriteString(`\t`)
		case c >= 0x20 && c < 0x7f:
			sb.WriteByte(c)
		default:
			fmt.Fprintf(sb, `\x%02x`, c)
		}
	}
}

func checkSemanticDiff(
	diag *DiffDiagnostic,
	origFile *os.File,
	origR, actR io.Reader,
	remA, remB []byte,
	tracker *braceTracker,
	diffOffset, expectedLen, actualLen int64,
	failedDir, relPath, origPath string,
) {
	saveRepro := func(blockTag string, expected, actual []byte) {
		if failedDir == "" {
			return
		}
		expPath, actPath, err := writeReproBlockPair(failedDir, relPath, origPath, blockTag, expected, actual)
		if err != nil {
			if diag.SemanticNote != "" {
				diag.SemanticNote += "; "
			}
			diag.SemanticNote += fmt.Sprintf("save reproducer failed: %v", err)
			return
		}
		diag.ReproExpectedPath, diag.ReproActualPath = expPath, actPath
	}

	// Case 1: Diff happened inside a top-level block object { ... }.
	if tracker.blockIndex >= 0 && tracker.blockStart >= 0 && tracker.depth > 0 {
		prefixLen := diffOffset - tracker.blockStart
		if prefixLen < 0 || prefixLen > maxSemanticBlockBytes || tracker.curBlockOverflow {
			diag.SemanticNote = fmt.Sprintf("differing block prefix (%d B) exceeds %d MiB diagnostic cap", prefixLen, maxSemanticBlockBytes>>20)
			return
		}
		var prefix []byte
		if origFile != nil {
			prefix = make([]byte, prefixLen)
			if prefixLen > 0 {
				if _, err := origFile.ReadAt(prefix, tracker.blockStart); err != nil && err != io.EOF {
					diag.SemanticNote = fmt.Sprintf("read block prefix: %v", err)
					return
				}
			}
		} else {
			prefix = bytes.Clone(tracker.curBlock)
		}

		maxTail := maxSemanticBlockBytes - int(prefixLen)
		// Clear stream-capture flags on value copy before scanning block tail.
		tailTracker := *tracker
		tailTracker.captureStream, tailTracker.captureFull, tailTracker.curBlock, tailTracker.fullPrefix = false, false, nil, nil
		tailA, okA := readUntilBlockClose(origR, remA, tailTracker, maxTail)
		tailB, okB := readUntilBlockClose(actR, remB, tailTracker, maxTail)
		blockTag := fmt.Sprintf("block%d", tracker.blockIndex)
		if !okA || !okB {
			diag.SemanticNote = "could not isolate complete differing block within 32 MiB cap"
			if tailA != nil && tailB != nil {
				saveRepro(blockTag, concatBytes(prefix, tailA), concatBytes(prefix, tailB))
			}
			return
		}
		blockA, blockB := concatBytes(prefix, tailA), concatBytes(prefix, tailB)
		eq, note := compareJSONSemantic(blockA, blockB)
		diag.JSONSemanticallyEqual, diag.SemanticNote = &eq, note
		saveRepro(blockTag, blockA, blockB)
		return
	}

	// Case 2: Diff outside a block (framing/whitespace/array boundaries).
	if expectedLen <= maxSemanticBlockBytes && actualLen <= maxSemanticBlockBytes {
		var prefix []byte
		if origFile != nil {
			prefix = make([]byte, diffOffset)
			if diffOffset > 0 {
				if _, err := origFile.ReadAt(prefix, 0); err != nil && err != io.EOF {
					diag.SemanticNote = fmt.Sprintf("read full prefix: %v", err)
					return
				}
			}
		} else {
			prefix = bytes.Clone(tracker.fullPrefix)
		}
		restA, errA := io.ReadAll(io.LimitReader(origR, maxSemanticBlockBytes-diffOffset+1))
		restB, errB := io.ReadAll(io.LimitReader(actR, maxSemanticBlockBytes-diffOffset+1))
		if errA != nil || errB != nil {
			diag.SemanticNote = "failed reading remaining bytes for semantic check"
			return
		}
		fullA, fullB := concatBytes(prefix, remA, restA), concatBytes(prefix, remB, restB)
		if len(fullA) <= maxSemanticBlockBytes && len(fullB) <= maxSemanticBlockBytes {
			eq, note := compareJSONSemantic(fullA, fullB)
			diag.JSONSemanticallyEqual, diag.SemanticNote = &eq, note
			saveRepro("framing", fullA, fullB)
			return
		}
	}
	diag.SemanticNote = "diff occurred in top-level framing on large file; semantic check skipped to avoid OOM"
}

func readUntilBlockClose(r io.Reader, initial []byte, st braceTracker, maxBytes int) ([]byte, bool) {
	out := make([]byte, 0, min(len(initial)+4096, maxBytes))
	scan := func(chunk []byte) (done, over bool) {
		for _, c := range chunk {
			if len(out) >= maxBytes {
				return false, true
			}
			out = append(out, c)
			if st.step(c, 0) {
				return true, false
			}
		}
		return false, false
	}
	if done, over := scan(initial); done {
		return out, true
	} else if over {
		return nil, false
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if done, over := scan(buf[:n]); done {
				return out, true
			} else if over {
				return nil, false
			}
		}
		if err != nil {
			if err == io.EOF {
				return out, false
			}
			return nil, false
		}
	}
}

func compareJSONSemantic(a, b []byte) (bool, string) {
	va, errA := decodeJSONValue(a)
	if errA != nil {
		return false, fmt.Sprintf("expected JSON invalid: %v", errA)
	}
	vb, errB := decodeJSONValue(b)
	if errB != nil {
		return false, fmt.Sprintf("actual JSON invalid: %v", errB)
	}
	if jsonValuesEqual(va, vb) {
		return true, "differing bytes are semantically equal JSON (formatting/key-order/number representation difference)"
	}
	return false, "JSON values diverge semantically"
}

func decodeJSONValue(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing data after JSON value")
	}
	return v, nil
}

func jsonValuesEqual(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch va := a.(type) {
	case map[string]any:
		vb, ok := b.(map[string]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for k, v := range va {
			if ov, exists := vb[k]; !exists || !jsonValuesEqual(v, ov) {
				return false
			}
		}
		return true
	case []any:
		vb, ok := b.([]any)
		if !ok || len(va) != len(vb) {
			return false
		}
		for i := range va {
			if !jsonValuesEqual(va[i], vb[i]) {
				return false
			}
		}
		return true
	case json.Number:
		vb, ok := b.(json.Number)
		return ok && jsonNumbersEqual(va, vb)
	default:
		return a == b
	}
}

func jsonNumbersEqual(a, b json.Number) bool {
	sa, sb := a.String(), b.String()
	if sa == sb {
		return true
	}
	ra, okA := new(big.Rat).SetString(sa)
	rb, okB := new(big.Rat).SetString(sb)
	return okA && okB && ra.Cmp(rb) == 0
}
