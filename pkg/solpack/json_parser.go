package solpack

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sync"
)

// =============================================================================
// 1. TOP-LEVEL ENTRY POINTS: FILE (ReadAt 31-pt), SLICE ([]byte), READER
// =============================================================================

// ParseArenasFromFile streams a JSON array of Solana blocks from f using 31-point
// parallel ReadAt seeking + single-pass stripe parsing (zero 1+ GiB raw JSON buffer).
func ParseArenasFromFile(f *os.File, workers int) ([]*StripeArena, Framing, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, Framing{}, err
	}
	fileSize := st.Size()
	w := resolveWorkers(workers)

	if fileSize >= 8<<20 && w >= 2 {
		if splits, ok := findStripeSplitOffsetsFile(f, fileSize, w); ok {
			arenas, framing, anyFB, err := parseFileStripes(f, fileSize, splits)
			if err != nil {
				return nil, Framing{}, err
			}
			if !anyFB {
				return arenas, framing, nil
			}
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, Framing{}, err
	}
	return parseArenasFromReaderBrace(f, w)
}

// ParseArenasFromReader streams blocks from r into parallel Flat-POD parsers.
func ParseArenasFromReader(r io.Reader, workers int) ([]*StripeArena, Framing, error) {
	if f, ok := r.(*os.File); ok {
		if off, err := f.Seek(0, io.SeekCurrent); err == nil && off == 0 {
			return ParseArenasFromFile(f, workers)
		}
	}
	return parseArenasFromReaderBrace(r, resolveWorkers(workers))
}

func parseRawJSONToArenas(raw []byte, workers int) ([]*StripeArena, Framing, error) {
	w := resolveWorkers(workers)
	if len(raw) >= 4<<20 && w >= 2 {
		if splits, ok := findStripeSplitOffsetsBytes(raw, w); ok {
			arenas, framing, anyFB, err := parseBytesStripes(raw, splits)
			if err != nil {
				return nil, Framing{}, err
			}
			if !anyFB {
				return arenas, framing, nil
			}
		}
	}
	blockSlices, framing, err := splitTopLevelBlocksSeq(raw)
	if err != nil {
		return nil, Framing{}, err
	}
	return parseBlockSlicesParallel(blockSlices, w), framing, nil
}

// =============================================================================
// 2. 31-POINT PARALLEL SEEK SPLITTER (KEY-ORDER AGNOSTIC, SINGLE/MULTI-LINE)
// =============================================================================

var parentSlotNeedle = []byte(`"parentSlot":`)

func resolveBoundaryInProbe(sl []byte, startAt, lastEnd int64) int64 {
	off := bytes.Index(sl, parentSlotNeedle)
	if off < 0 {
		return -1
	}
	// Walk backward from off to find '{' (block start) or ']' (end of transactions)
	inStr := false
	for p := off - 1; p >= 0; p-- {
		c := sl[p]
		if c == '"' {
			bs := 0
			for k := p - 1; k >= 0 && sl[k] == '\\'; k-- {
				bs++
			}
			if bs&1 == 0 {
				inStr = !inStr
			}
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			return startAt + int64(p)
		}
		if c == ']' {
			// parentSlot is AFTER transactions: walk forward to closing '}' then next '{'
			q, depth, _, _ := scanBraceChunk(sl, off+len(parentSlotNeedle), 1, false, false)
			if depth != 0 {
				return -1
			}
			if r := bytes.IndexByte(sl[q:], '{'); r >= 0 {
				return startAt + int64(q+r)
			}
			return lastEnd
		}
	}
	return -1
}

func findFirstLastBraces(head, tail []byte, tailOff int64) (firstStart, lastEnd int64) {
	firstStart, lastEnd = -1, -1
	if idx := bytes.IndexByte(head, '{'); idx >= 0 {
		firstStart = int64(idx)
	}
	if idx := bytes.LastIndexByte(tail, '}'); idx >= 0 {
		lastEnd = tailOff + int64(idx+1)
	}
	return
}

func findStripeSplits(firstStart, lastEnd int64, workers int, probe func(startAt int64) int64) ([]int64, bool) {
	if firstStart < 0 || lastEnd <= firstStart {
		return nil, false
	}
	rawSplits := make([]int64, workers+1)
	rawSplits[0], rawSplits[workers] = firstStart, lastEnd
	var wg sync.WaitGroup
	for wi := 1; wi < workers; wi++ {
		target := firstStart + (lastEnd-firstStart)*int64(wi)/int64(workers)
		wg.Add(1)
		go func(idx int, startAt int64) {
			defer wg.Done()
			rawSplits[idx] = probe(startAt)
		}(wi, target)
	}
	wg.Wait()
	out := make([]int64, 0, len(rawSplits))
	out = append(out, firstStart)
	for i := 1; i < len(rawSplits)-1; i++ {
		if rawSplits[i] > out[len(out)-1] && rawSplits[i] < lastEnd {
			out = append(out, rawSplits[i])
		}
	}
	out = append(out, lastEnd)
	return out, len(out) >= 3
}

func findStripeSplitOffsetsFile(f *os.File, fileSize int64, workers int) ([]int64, bool) {
	var head, tail [64]byte
	nh, _ := f.ReadAt(head[:], 0)
	tOff := max(int64(0), fileSize-64)
	nt, _ := f.ReadAt(tail[:], tOff)
	firstStart, lastEnd := findFirstLastBraces(head[:nh], tail[:nt], tOff)
	return findStripeSplits(firstStart, lastEnd, workers, func(startAt int64) int64 {
		// Progressive probe sizes (512 KiB -> 2 MiB -> 6 MiB) avoid allocating 97 MiB upfront.
		var buf []byte
		have := 0
		maxRem := int(min(int64(6<<20), lastEnd-startAt))
		for _, target := range [3]int{512 << 10, 2 << 20, 6 << 20} {
			sz := min(target, maxRem)
			if sz <= have {
				break
			}
			next := make([]byte, sz)
			if have > 0 {
				copy(next, buf[:have])
			}
			buf = next
			for have < sz {
				n, err := f.ReadAt(buf[have:sz], startAt+int64(have))
				if n > 0 {
					have += n
				}
				if err == io.EOF {
					break
				}
				if err != nil {
					return -1
				}
			}
			if pos := resolveBoundaryInProbe(buf[:have], startAt, lastEnd); pos >= 0 {
				return pos
			}
			if have < sz {
				break
			}
		}
		return -1
	})
}

func findStripeSplitOffsetsBytes(raw []byte, workers int) ([]int64, bool) {
	n := int64(len(raw))
	hEnd := min(int64(64), n)
	tOff := max(int64(0), n-64)
	firstStart, lastEnd := findFirstLastBraces(raw[:hEnd], raw[tOff:], tOff)
	return findStripeSplits(firstStart, lastEnd, workers, func(startAt int64) int64 {
		return resolveBoundaryInProbe(raw[startAt:min(startAt+(6<<20), lastEnd)], startAt, lastEnd)
	})
}

type framingAcc struct {
	uniform  bool
	firstSep []byte
	seps     [][]byte
	seen     int
}

func (fa *framingAcc) add(g []byte) {
	fa.seen++
	if fa.seen == 1 {
		fa.firstSep = g
	} else if fa.uniform && !bytes.Equal(g, fa.firstSep) {
		fa.uniform = false
		fa.seps = make([][]byte, 0, fa.seen+16)
		for k := 0; k < fa.seen-1; k++ {
			fa.seps = append(fa.seps, bytes.Clone(fa.firstSep))
		}
		fa.seps = append(fa.seps, g)
	} else if !fa.uniform {
		fa.seps = append(fa.seps, g)
	}
}

func (fa *framingAcc) finish(prefix, suffix []byte) Framing {
	f := Framing{Prefix: prefix, Suffix: suffix, UniformSep: fa.uniform}
	if fa.uniform {
		f.Sep = fa.firstSep
	} else {
		f.Seps = fa.seps
	}
	return f
}

type stripeResult struct {
	arena  *StripeArena
	seps   [][]byte
	tailSp []byte
	anyFB  bool
	err    error
}

func mergeStripeFraming(prefix, suffix []byte, res []stripeResult) Framing {
	fa := framingAcc{uniform: true}
	for i := range res {
		for _, g := range res[i].seps {
			fa.add(g)
		}
		if i+1 < len(res) && len(res[i].arena.Blocks) > 0 {
			fa.add(res[i].tailSp)
		}
	}
	return fa.finish(prefix, suffix)
}

func collectStripeResults(res []stripeResult) ([]*StripeArena, bool, error) {
	arenas := make([]*StripeArena, len(res))
	anyFB := false
	for i := range res {
		if res[i].err != nil {
			return nil, false, res[i].err
		}
		anyFB = anyFB || res[i].anyFB
		arenas[i] = res[i].arena
	}
	return arenas, anyFB, nil
}

func parseFileStripes(f *os.File, fileSize int64, splits []int64) ([]*StripeArena, Framing, bool, error) {
	nStripes := len(splits) - 1
	readRange := func(off, ln int64) ([]byte, error) {
		b := make([]byte, ln)
		if ln > 0 {
			_, err := io.ReadFull(io.NewSectionReader(f, off, ln), b)
			return b, err
		}
		return b, nil
	}
	prefix, err := readRange(0, splits[0])
	if err != nil {
		return nil, Framing{}, false, err
	}
	suffix, err := readRange(splits[nStripes], fileSize-splits[nStripes])
	if err != nil {
		return nil, Framing{}, false, err
	}
	res := make([]stripeResult, nStripes)
	var wg sync.WaitGroup
	for wi := 0; wi < nStripes; wi++ {
		wg.Add(1)
		go func(idx int, s, e int64) {
			defer wg.Done()
			res[idx] = parseOneFileStripe(f, s, e)
		}(wi, splits[wi], splits[wi+1])
	}
	wg.Wait()
	arenas, anyFB, err := collectStripeResults(res)
	if err != nil {
		return nil, Framing{}, false, err
	}
	return arenas, mergeStripeFraming(prefix, suffix, res), anyFB, nil
}

func parseOneFileStripe(f *os.File, lo, hi int64) stripeResult {
	stripeLen := hi - lo
	buf := make([]byte, max(int(min(stripeLen, int64(3584<<10))), 64<<10))
	filled, pos, curOff := 0, 0, lo

	growBuf := func() {
		nextCap := min(len(buf)*2, filled+int(hi-curOff))
		next := make([]byte, nextCap)
		copy(next, buf[:filled])
		buf = next
	}
	refill := func() error {
		if pos > 0 {
			rem := filled - pos
			if rem > 0 {
				copy(buf, buf[pos:filled])
			}
			filled, pos = rem, 0
		}
		if curOff >= hi {
			return nil
		}
		if filled == len(buf) {
			growBuf()
		}
		for filled < len(buf) && curOff < hi {
			want := int(min(int64(len(buf)-filled), hi-curOff))
			n, err := f.ReadAt(buf[filled:filled+want], curOff)
			filled, curOff = filled+n, curOff+int64(n)
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		return nil
	}

	ps := newStripeParserState(int(stripeLen))
	res := stripeResult{arena: ps.arena}
	if res.err = refill(); res.err != nil {
		return res
	}
	var cntBackup []uint32
	for pos < filled || curOff < hi {
		if pos < filled && buf[pos] != '{' {
			gapStart := pos
			for {
				for pos < filled && buf[pos] != '{' {
					pos++
				}
				if pos < filled || curOff >= hi {
					break
				}
				if gapStart > 0 {
					copy(buf, buf[gapStart:filled])
					filled, pos, gapStart = filled-gapStart, pos-gapStart, 0
				}
				if res.err = refill(); res.err != nil {
					return res
				}
			}
			gap := bytes.Clone(buf[gapStart:pos])
			if pos >= filled {
				res.tailSp = gap
				break
			}
			res.seps = append(res.seps, gap)
		}
		if pos >= filled {
			if curOff >= hi {
				break
			}
			if res.err = refill(); res.err != nil {
				return res
			}
			continue
		}
		// Only shift + ReadAt once at least half the buffer has been consumed.
		if curOff < hi && filled-pos < len(buf)/2 && pos > 0 {
			if res.err = refill(); res.err != nil {
				return res
			}
		}
		for {
			// Backup LocalPKCnt while more file bytes remain so mid-block truncation
			// rollbacks preserve 100% exact EncodeFile == Encode frequency counts.
			origPKLen := -1
			if curOff < hi {
				origPKLen = len(ps.arena.LocalPKCnt)
				if cap(cntBackup) < origPKLen {
					cntBackup = make([]uint32, origPKLen, origPKLen+origPKLen/2+64)
				} else {
					cntBackup = cntBackup[:origPKLen]
				}
				copy(cntBackup, ps.arena.LocalPKCnt)
			}
			if endPos, ok := ps.parseBlockAt(buf[:filled], pos); ok {
				pos = endPos
				break
			}
			if origPKLen >= 0 {
				copy(ps.arena.LocalPKCnt[:origPKLen], cntBackup)
				clear(ps.arena.LocalPKCnt[origPKLen:])
			}
			if curOff < hi {
				if pos == 0 {
					growBuf()
				}
				if res.err = refill(); res.err != nil {
					return res
				}
				continue
			}
			res.anyFB = true
			return res
		}
	}
	return res
}

func parseBytesStripes(raw []byte, splits []int64) ([]*StripeArena, Framing, bool, error) {
	nStripes := len(splits) - 1
	res := make([]stripeResult, nStripes)
	var wg sync.WaitGroup
	for wi := 0; wi < nStripes; wi++ {
		wg.Add(1)
		go func(idx, s, e int) {
			defer wg.Done()
			sl := raw[s:e]
			ps := newStripeParserState(e - s)
			r := stripeResult{arena: ps.arena}
			for pos := 0; pos < len(sl); {
				if sl[pos] != '{' {
					gapStart := pos
					for pos < len(sl) && sl[pos] != '{' {
						pos++
					}
					gap := bytes.Clone(sl[gapStart:pos])
					if pos >= len(sl) {
						r.tailSp = gap
						break
					}
					r.seps = append(r.seps, gap)
				}
				endPos, ok := ps.parseBlockAt(sl, pos)
				if !ok {
					r.anyFB = true
					break
				}
				pos = endPos
			}
			res[idx] = r
		}(wi, int(splits[wi]), int(splits[wi+1]))
	}
	wg.Wait()
	arenas, anyFB, _ := collectStripeResults(res)
	return arenas, mergeStripeFraming(bytes.Clone(raw[:splits[0]]), bytes.Clone(raw[splits[nStripes]:]), res), anyFB, nil
}

// =============================================================================
// 3. EXACT BRACE-DEPTH FALLBACK SPLITTERS (SEQUENTIAL & STREAMING READER)
// =============================================================================

// scanBraceChunk advances pos through buf tracking JSON object brace depth and string state.
func scanBraceChunk(buf []byte, pos, depth int, inStr, escaped bool) (int, int, bool, bool) {
	for pos < len(buf) && depth > 0 {
		c := buf[pos]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			pos++
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
		}
		pos++
	}
	return pos, depth, inStr, escaped
}

func splitTopLevelBlocksSeq(raw []byte) ([][]byte, Framing, error) {
	n := len(raw)
	pos := bytes.IndexByte(raw, '{')
	if pos < 0 {
		return nil, Framing{Prefix: bytes.Clone(raw), UniformSep: true}, nil
	}
	prefix := bytes.Clone(raw[:pos])
	var suffix []byte
	blocks := make([][]byte, 0, 1024)
	fa := framingAcc{uniform: true}

	for pos < n {
		if raw[pos] != '{' {
			return nil, Framing{}, fmt.Errorf("solpack: expected '{' at byte %d", pos)
		}
		start := pos
		var depth int
		pos, depth, _, _ = scanBraceChunk(raw, pos+1, 1, false, false)
		if depth != 0 {
			return nil, Framing{}, fmt.Errorf("solpack: unterminated block object starting at %d", start)
		}
		blocks = append(blocks, raw[start:pos])
		gapStart := pos
		for pos < n && raw[pos] != '{' {
			pos++
		}
		if pos < n {
			fa.add(bytes.Clone(raw[gapStart:pos]))
		} else {
			suffix = bytes.Clone(raw[gapStart:n])
		}
	}
	return blocks, fa.finish(prefix, suffix), nil
}

func parseBlockSlicesParallel(blockSlices [][]byte, workers int) []*StripeArena {
	n := len(blockSlices)
	if n == 0 {
		return nil
	}
	w := min(resolveWorkers(workers), n)
	chunk := (n + w - 1) / w
	nJobs := (n + chunk - 1) / chunk
	arenas := make([]*StripeArena, nJobs)
	var wg sync.WaitGroup
	for ji := 0; ji < nJobs; ji++ {
		lo, hi := ji*chunk, min((ji+1)*chunk, n)
		wg.Add(1)
		go func(idx, s, e int) {
			defer wg.Done()
			est := 0
			for i := s; i < e; i++ {
				est += len(blockSlices[i])
			}
			ps := newStripeParserState(est)
			for i := s; i < e; i++ {
				ps.parseSingleBlockOrFallback(blockSlices[i])
			}
			arenas[idx] = ps.arena
		}(ji, lo, hi)
	}
	wg.Wait()
	return arenas
}

func parseArenasFromReaderBrace(r io.Reader, workers int) ([]*StripeArena, Framing, error) {
	buf := make([]byte, 4<<20)
	filled, eof := 0, false
	refill := func(keepFrom int) (int, error) {
		if keepFrom > 0 {
			copy(buf, buf[keepFrom:filled])
			filled -= keepFrom
		}
		if filled == len(buf) {
			next := make([]byte, len(buf)*2)
			copy(next, buf[:filled])
			buf = next
		}
		for {
			n, err := r.Read(buf[filled:])
			filled += n
			if err == io.EOF {
				eof = true
				return keepFrom, nil
			}
			if n > 0 || err != nil {
				return keepFrom, err
			}
		}
	}

	pos := 0
	for {
		for pos < filled && buf[pos] != '{' {
			pos++
		}
		if pos < filled {
			break
		}
		if eof {
			return nil, Framing{Prefix: bytes.Clone(buf[:filled]), UniformSep: true}, nil
		}
		if _, err := refill(0); err != nil {
			return nil, Framing{}, err
		}
	}
	prefix := bytes.Clone(buf[:pos])
	var suffix []byte
	fa := framingAcc{uniform: true}

	const (
		readerBatchMaxBytes  = 16 << 20
		readerBatchMaxBlocks = 16
	)
	type blkBatchJob struct {
		idx    int
		blocks [][]byte
		bytes  int
	}
	w := resolveWorkers(workers)
	jobsCh := make(chan blkBatchJob, w)
	var mu sync.Mutex
	var results []*StripeArena
	var wg sync.WaitGroup
	for wi := 0; wi < w; wi++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobsCh {
				ps := newStripeParserState(j.bytes)
				for k, raw := range j.blocks {
					ps.parseSingleBlockOrFallback(raw)
					j.blocks[k] = nil
				}
				mu.Lock()
				if j.idx >= len(results) {
					need := j.idx + 1
					if cap(results) < need {
						g := make([]*StripeArena, need, max(cap(results)*2, need))
						copy(g, results)
						results = g
					} else {
						results = results[:need]
					}
				}
				results[j.idx] = ps.arena
				mu.Unlock()
			}
		}()
	}

	batchIdx := 0
	var curBlocks [][]byte
	curBytes := 0
	flushBatch := func() {
		if len(curBlocks) == 0 {
			return
		}
		jobsCh <- blkBatchJob{idx: batchIdx, blocks: curBlocks, bytes: curBytes}
		batchIdx++
		curBlocks = nil
		curBytes = 0
	}

	blkCount := 0
	var readErr error
	for {
		blockStart := pos
		pos++
		depth, inStr, escaped := 1, false, false
		for depth > 0 {
			pos, depth, inStr, escaped = scanBraceChunk(buf[:filled], pos, depth, inStr, escaped)
			if depth == 0 {
				break
			}
			if eof {
				readErr = fmt.Errorf("solpack: unterminated block #%d", blkCount)
				break
			}
			shift, err := refill(blockStart)
			if err != nil {
				readErr = err
				break
			}
			pos, blockStart = pos-shift, 0
		}
		if readErr != nil {
			break
		}
		rawBlk := bytes.Clone(buf[blockStart:pos])
		curBlocks = append(curBlocks, rawBlk)
		curBytes += len(rawBlk)
		if curBytes >= readerBatchMaxBytes || len(curBlocks) >= readerBatchMaxBlocks {
			flushBatch()
		}
		blkCount++

		gapStart := pos
		for {
			for pos < filled && buf[pos] != '{' {
				pos++
			}
			if pos < filled || eof {
				break
			}
			shift, err := refill(gapStart)
			if err != nil {
				readErr = err
				break
			}
			pos, gapStart = pos-shift, 0
		}
		if readErr != nil {
			break
		}
		if pos < filled {
			fa.add(bytes.Clone(buf[gapStart:pos]))
		} else {
			suffix = bytes.Clone(buf[gapStart:filled])
			break
		}
	}
	if readErr == nil {
		flushBatch()
	}
	close(jobsCh)
	wg.Wait()
	if readErr != nil {
		return nil, Framing{}, readErr
	}
	return results, fa.finish(prefix, suffix), nil
}

// =============================================================================
// 4. ZERO-ALLOC SIMD JSON CURSOR & FLAT OPEN-ADDRESSED PUBKEY INTERN TABLE
// =============================================================================

type jsonCursor struct {
	src []byte
	pos int
}

func (p *jsonCursor) skipWS() {
	src, pos, n := p.src, p.pos, len(p.src)
	for pos < n && (src[pos] == ' ' || src[pos] == '\t' || src[pos] == '\r' || src[pos] == '\n') {
		pos++
	}
	p.pos = pos
}

func (p *jsonCursor) expect(c byte) bool {
	if p.pos < len(p.src) && p.src[p.pos] == c {
		p.pos++
		return true
	}
	return false
}

// readRawStringInner uses AVX2-accelerated bytes.IndexByte to locate closing quotes
// in a single pass while handling arbitrary JSON backslash escape runs exactly.
func (p *jsonCursor) readRawStringInner() ([]byte, bool) {
	src, pos := p.src, p.pos
	if pos >= len(src) || src[pos] != '"' {
		return nil, false
	}
	pos++
	start := pos
	for {
		idx := bytes.IndexByte(src[pos:], '"')
		if idx < 0 {
			return nil, false
		}
		end := pos + idx
		if end > start && src[end-1] == '\\' {
			bs := 1
			for end-1-bs >= start && src[end-1-bs] == '\\' {
				bs++
			}
			if bs&1 != 0 {
				pos = end + 1
				continue
			}
		}
		p.pos = end + 1
		return src[start:end], true
	}
}

func (p *jsonCursor) skipPrimitive() ([]byte, bool) {
	src, pos, n := p.src, p.pos, len(p.src)
	start := pos
	for pos < n {
		switch src[pos] {
		case ',', '}', ']', ' ', '\t', '\r', '\n':
			p.pos = pos
			return src[start:pos], pos > start
		default:
			pos++
		}
	}
	p.pos = pos
	return src[start:pos], pos > start
}

// readUint64 parses a canonical non-negative uint64 in a single pass over digits.
func (p *jsonCursor) readUint64() (uint64, bool) {
	src, pos, n := p.src, p.pos, len(p.src)
	if pos >= n {
		return 0, false
	}
	c := src[pos]
	if c == '0' {
		pos++
		if !isValDelim(src, pos) {
			return 0, false
		}
		p.pos = pos
		return 0, true
	}
	if c < '1' || c > '9' {
		return 0, false
	}
	v := uint64(c - '0')
	start := pos
	for pos++; pos < n; pos++ {
		c = src[pos]
		if c < '0' || c > '9' {
			break
		}
		d := uint64(c - '0')
		if pos-start >= 19 && v > (18446744073709551615-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	if !isValDelim(src, pos) {
		return 0, false
	}
	p.pos = pos
	return v, true
}

func (p *jsonCursor) readInt64() (int64, bool) {
	tok, ok := p.skipPrimitive()
	if !ok {
		return 0, false
	}
	return parseCanonicalInt64Bytes(tok)
}

func (p *jsonCursor) readBool() (bool, bool) {
	src, pos := p.src, p.pos
	if pos+4 <= len(src) && string(src[pos:pos+4]) == "true" {
		p.pos = pos + 4
		return true, true
	}
	if pos+5 <= len(src) && string(src[pos:pos+5]) == "false" {
		p.pos = pos + 5
		return false, true
	}
	return false, false
}

func (p *jsonCursor) skipValue() error {
	p.skipWS()
	if p.pos >= len(p.src) {
		return ErrTruncated
	}
	switch p.src[p.pos] {
	case '"':
		if _, ok := p.readRawStringInner(); !ok {
			return ErrTruncated
		}
		return nil
	case '{', '[':
		open := p.src[p.pos]
		closeB := byte('}')
		if open == '[' {
			closeB = ']'
		}
		p.pos++
		depth, src, n := 1, p.src, len(p.src)
		for p.pos < n && depth > 0 {
			c := src[p.pos]
			if c == '"' {
				if _, ok := p.readRawStringInner(); !ok {
					return ErrTruncated
				}
				continue
			}
			if c == open {
				depth++
			} else if c == closeB {
				depth--
			}
			p.pos++
		}
		if depth != 0 {
			return ErrTruncated
		}
		return nil
	default:
		if _, ok := p.skipPrimitive(); !ok {
			return ErrTruncated
		}
		return nil
	}
}

func (p *jsonCursor) readRawVal() ([]byte, bool) {
	st := p.pos
	if err := p.skipValue(); err != nil {
		return nil, false
	}
	return p.src[st:p.pos], true
}

func (p *jsonCursor) readKey() ([]byte, bool) {
	k, ok := p.readRawStringInner()
	if !ok || !p.expect(':') {
		return nil, false
	}
	return k, true
}

func (p *jsonCursor) matchLit(lit string) bool {
	end := p.pos + len(lit)
	if end <= len(p.src) && string(p.src[p.pos:end]) == lit && isValDelim(p.src, end) {
		p.pos = end
		return true
	}
	return false
}

func (p *jsonCursor) readU32() (uint32, bool) {
	v, ok := p.readUint64()
	return uint32(v), ok && v <= 0xFFFFFFFF
}

func (p *jsonCursor) nextObjSep() (more, ok bool) {
	if p.expect(',') {
		return true, true
	}
	return false, p.expect('}')
}

func (p *jsonCursor) nextArrSep() (more, ok bool) {
	if p.expect(',') {
		return true, true
	}
	return false, p.expect(']')
}

// objKeys tracks seen key bitmask and order permutation for fixed-schema JSON objects.
// All methods are tiny value/pointer helpers that inline cleanly with zero heap escape.
type objKeys struct {
	seen  uint16
	n     int
	limit int
}

func (o *objKeys) next(p *jsonCursor) ([]byte, bool) {
	if o.n >= o.limit {
		return nil, false
	}
	return p.readKey()
}

func (o *objKeys) step(p *jsonCursor, valOK bool, fi uint8, perm []uint8) (more, ok bool) {
	if !valOK {
		return false, false
	}
	bit := uint16(1) << fi
	if o.seen&bit != 0 {
		return false, false
	}
	o.seen |= bit
	perm[o.n] = fi
	o.n++
	if p.expect(',') {
		return true, true
	}
	return false, p.expect('}')
}

func isValDelim(src []byte, pos int) bool {
	if pos >= len(src) {
		return true
	}
	c := src[pos]
	return c == ',' || c == '}' || c == ']' || c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// hashB58Key computes a fast 64-bit hash over any 32..44-byte Base58 pubkey/blockhash slice.
func hashB58Key(raw []byte) uint64 {
	n := len(raw)
	h := binary.LittleEndian.Uint64(raw[0:8]) * 0x9e3779b97f4a7c15
	h ^= binary.LittleEndian.Uint64(raw[8:16]) * 0xbf58476d1ce4e5b9
	h ^= binary.LittleEndian.Uint64(raw[16:24]) * 0x94d049bb133111eb
	h ^= binary.LittleEndian.Uint64(raw[n-8:n]) * 0x517cc1b727220a95
	h ^= uint64(n)
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	return h
}

// pkInternTable is a zero-GC-pointer open-addressed hash table mapping raw Base58
// pubkey slices directly to stripe-local pubkey IDs (replacing b58Cache + locStrMap + locPKMap).
type pkInternTable struct {
	slots  []uint32 // localIdx+1, 0 = empty; len is power of 2
	mask   uint64
	hashes []uint32 // per-entry 32-bit hash fingerprint
	strOff []uint32 // per-entry offset into strBuf
	strLen []uint8  // per-entry length (32..44)
	strBuf []byte   // contiguous Base58 bytes
}

func newPKInternTable(est int) pkInternTable {
	sz := uint64(256)
	need := uint64(est) * 2
	for sz < need {
		sz <<= 1
	}
	return pkInternTable{
		slots:  make([]uint32, sz),
		mask:   sz - 1,
		hashes: make([]uint32, 0, est),
		strOff: make([]uint32, 0, est),
		strLen: make([]uint8, 0, est),
		strBuf: make([]byte, 0, est*44),
	}
}

func (t *pkInternTable) grow() {
	newSz := uint64(len(t.slots)) << 1
	newMask := newSz - 1
	newSlots := make([]uint32, newSz)
	for id, h32 := range t.hashes {
		idx := uint64(h32) & newMask
		for newSlots[idx] != 0 {
			idx = (idx + 1) & newMask
		}
		newSlots[idx] = uint32(id + 1)
	}
	t.slots = newSlots
	t.mask = newMask
}

type bhCacheEntry struct {
	hash uint64
	raw  [44]byte
	rlen uint8
	pk   [32]byte
}

type stripeParserState struct {
	arena         *StripeArena
	pkTab         pkInternTable
	bhCache       [256]bhCacheEntry
	extraBHMap    map[[32]byte]struct{}
	decScratch    []byte
	b64EncScratch []byte
}

func newStripeParserState(byteHint int) *stripeParserState {
	byteHint = max(byteHint, 4096)
	// Calibrated against 1000-block Solana JSON density (~7 KB/tx, ~418 B/AK, ~1.2 KB/TB,
	// ~920 B/ins) with ~10-15% headroom so hot POD slices never trigger 2x growslice copies.
	txEst := byteHint/6000 + 16
	akEst := byteHint/380 + 64
	tbEst := byteHint/1050 + 32
	insEst := byteHint/850 + 64
	pkEst := min(max(byteHint/2400, 128), 24576)

	return &stripeParserState{
		arena: &StripeArena{
			Blocks:         make([]CompactBlock, 0, byteHint/1_200_000+4),
			Txs:            make([]CompactTx, 0, txEst),
			TxConfigs:      make([]CompactTxConfig, 0, 16),
			Sigs:           make([][64]byte, 0, txEst+txEst/6+4),
			AKs:            make([]CompactAK, 0, akEst),
			PreBals:        make([]uint64, 0, akEst),
			PostBals:       make([]uint64, 0, akEst),
			ATLs:           make([]CompactATL, 0, txEst/2+4),
			ATLU8s:         make([]uint8, 0, txEst*2+16),
			TBs:            make([]CompactTB, 0, tbEst),
			Instrs:         make([]CompactInstr, 0, insEst),
			ParsedPayloads: make([]CompactParsedPayload, 0, insEst/2+16),
			InGrps:         make([]CompactInnerGrp, 0, txEst/2+8),
			RawAccPKs:      make([]uint32, 0, byteHint/240+64),
			RawBytes:       make([]byte, 0, byteHint/12+1024),
			LocalPKs:       make([][32]byte, 0, pkEst),
			LocalPKCnt:     make([]uint32, 0, pkEst),
		},
		pkTab:         newPKInternTable(pkEst),
		extraBHMap:    make(map[[32]byte]struct{}, 64),
		decScratch:    make([]byte, 0, 512),
		b64EncScratch: make([]byte, 0, 512),
	}
}

func (ps *stripeParserState) appendRawBytes(b []byte) (uint32, uint32) {
	if len(b) == 0 {
		return 0, 0
	}
	off := uint32(len(ps.arena.RawBytes))
	ps.arena.RawBytes = append(ps.arena.RawBytes, b...)
	return off, uint32(len(b))
}

func (ps *stripeParserState) decodeBH32(raw []byte) ([32]byte, bool) {
	n := len(raw)
	if n < 32 || n > 44 {
		return [32]byte{}, false
	}
	h := hashB58Key(raw)
	e := &ps.bhCache[h&255]
	if e.hash == h && int(e.rlen) == n && bytes.Equal(e.raw[:n], raw) {
		return e.pk, true
	}
	pk, ok := DecodeBase5832(raw)
	if !ok {
		return pk, false
	}
	e.hash = h
	e.rlen = uint8(n)
	copy(e.raw[:n], raw)
	e.pk = pk
	return pk, true
}

func (ps *stripeParserState) internPK(raw []byte) (uint32, bool) {
	n := len(raw)
	if n < 32 || n > 44 {
		return InvalidLocalPK, false
	}
	h := hashB58Key(raw)
	h32 := uint32(h)
	t := &ps.pkTab
	mask := t.mask
	idx := uint64(h32) & mask
	for {
		s := t.slots[idx]
		if s == 0 {
			break
		}
		id := s - 1
		if t.hashes[id] == h32 && int(t.strLen[id]) == n {
			off := t.strOff[id]
			if bytes.Equal(t.strBuf[off:off+uint32(n)], raw) {
				ps.arena.LocalPKCnt[id]++
				return id, true
			}
		}
		idx = (idx + 1) & mask
	}

	pk, ok := DecodeBase5832(raw)
	if !ok {
		return InvalidLocalPK, false
	}
	id := uint32(len(ps.arena.LocalPKs))
	ps.arena.LocalPKs = append(ps.arena.LocalPKs, pk)
	ps.arena.LocalPKCnt = append(ps.arena.LocalPKCnt, 1)

	off := uint32(len(t.strBuf))
	t.strBuf = append(t.strBuf, raw...)
	t.hashes = append(t.hashes, h32)
	t.strOff = append(t.strOff, off)
	t.strLen = append(t.strLen, uint8(n))
	t.slots[idx] = id + 1
	if len(t.hashes)*10 >= len(t.slots)*7 {
		t.grow()
	}
	return id, true
}

func (ps *stripeParserState) readPK(p *jsonCursor) (uint32, bool) {
	s, ok := p.readRawStringInner()
	if !ok {
		return InvalidLocalPK, false
	}
	return ps.internPK(s)
}

func (ps *stripeParserState) readBH(p *jsonCursor) ([32]byte, bool) {
	s, ok := p.readRawStringInner()
	if !ok {
		return [32]byte{}, false
	}
	return ps.decodeBH32(s)
}

func (ps *stripeParserState) internPKBytes(pk [32]byte) uint32 {
	var b58Buf [44]byte
	b58 := AppendEncodeBase58(b58Buf[:0], pk[:])
	id, _ := ps.internPK(b58)
	return id
}

func (ps *stripeParserState) recordExtraBH(bh [32]byte) {
	if _, ok := ps.extraBHMap[bh]; !ok {
		ps.extraBHMap[bh] = struct{}{}
		ps.arena.ExtraBHs = append(ps.arena.ExtraBHs, bh)
	}
}

type arenaSnapshot struct {
	txs, txCfgs, txAux, sigs, aks, preB, postB, atls, atlU8, tbs, ins, pp, ext, grps, rawAcc, rawB, metaEsc int
}

func (ps *stripeParserState) snapshot() arenaSnapshot {
	a := ps.arena
	return arenaSnapshot{
		len(a.Txs), len(a.TxConfigs), len(a.TxAuxRaw), len(a.Sigs), len(a.AKs),
		len(a.PreBals), len(a.PostBals), len(a.ATLs), len(a.ATLU8s), len(a.TBs),
		len(a.Instrs), len(a.ParsedPayloads), len(a.ExtSpans), len(a.InGrps),
		len(a.RawAccPKs), len(a.RawBytes), len(a.MetaEsc),
	}
}

func (ps *stripeParserState) rollback(s arenaSnapshot) {
	a := ps.arena
	a.Txs, a.TxConfigs, a.TxAuxRaw = a.Txs[:s.txs], a.TxConfigs[:s.txCfgs], a.TxAuxRaw[:s.txAux]
	a.Sigs, a.AKs, a.PreBals, a.PostBals = a.Sigs[:s.sigs], a.AKs[:s.aks], a.PreBals[:s.preB], a.PostBals[:s.postB]
	a.ATLs, a.ATLU8s, a.TBs = a.ATLs[:s.atls], a.ATLU8s[:s.atlU8], a.TBs[:s.tbs]
	a.Instrs, a.ParsedPayloads, a.ExtSpans = a.Instrs[:s.ins], a.ParsedPayloads[:s.pp], a.ExtSpans[:s.ext]
	a.InGrps, a.RawAccPKs, a.RawBytes, a.MetaEsc = a.InGrps[:s.grps], a.RawAccPKs[:s.rawAcc], a.RawBytes[:s.rawB], a.MetaEsc[:s.metaEsc]
}

// =============================================================================
// 5. KEY-ORDER-AGNOSTIC BLOCK / TX / META / MESSAGE / INSTRUCTION PARSER
// =============================================================================

func (ps *stripeParserState) parseSingleBlockOrFallback(raw []byte) {
	snap := ps.snapshot()
	endPos, ok := ps.parseBlockAt(raw, 0)
	if ok && endPos == len(raw) {
		return
	}
	if ok {
		ps.arena.Blocks = ps.arena.Blocks[:len(ps.arena.Blocks)-1]
		ps.rollback(snap)
	}
	off, ln := ps.appendRawBytes(raw)
	ps.arena.Blocks = append(ps.arena.Blocks, CompactBlock{HasFallback: true, RawFallbackOff: off, RawFallbackLen: ln})
}

func (ps *stripeParserState) parseBlockAt(src []byte, start int) (int, bool) {
	snap := ps.snapshot()
	p := jsonCursor{src: src, pos: start}
	if !ps.parseBlockBody(&p) {
		ps.rollback(snap)
		return start, false
	}
	return p.pos, true
}

func (ps *stripeParserState) parseBlockBody(p *jsonCursor) bool {
	if !p.expect('{') {
		return false
	}
	blk := CompactBlock{TxStart: uint32(len(ps.arena.Txs))}
	ko := objKeys{limit: 8}
	var perm [8]uint8

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return false
		}
		var fi uint8
		switch string(k) {
		case "blockHeight":
			fi = 0
			blk.BlockHeight, ok = p.readUint64()
		case "blockNumber":
			fi = 1
			blk.BlockNumber, ok = p.readUint64()
		case "blockTime":
			fi = 2
			blk.BlockTime, ok = p.readInt64()
		case "blockhash":
			fi = 3
			blk.Blockhash, ok = ps.readBH(p)
		case "parentSlot":
			fi = 4
			blk.ParentSlot, ok = p.readUint64()
		case "previousBlockhash":
			fi = 5
			blk.PreviousBlockhash, ok = ps.readBH(p)
		case "transactions":
			fi = 6
			if !p.expect('[') {
				return false
			}
			if !p.expect(']') {
				for moreTx := true; moreTx; {
					txStart, txSnap := p.pos, ps.snapshot()
					if !ps.parseTx(p) {
						ps.rollback(txSnap)
						p.pos = txStart
						raw, okRaw := p.readRawVal()
						if !okRaw {
							return false
						}
						off, ln := ps.appendRawBytes(raw)
						ps.arena.Txs = append(ps.arena.Txs, CompactTx{Flags: TxFlagRawFallback, RawFallbackOff: off, RawFallbackLen: ln})
					}
					if moreTx, ok = p.nextArrSep(); !ok {
						return false
					}
				}
			}
		case "numRewardPartitions":
			fi = 7
			blk.NumRewardPartitions, ok = p.readUint64()
		default:
			return false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return false
		}
	}
	switch ko.seen {
	case 0x7F:
		blk.Order = EncodeKeyOrder(perm[:7], GoBaseBlock)
	case 0xFF:
		blk.HasNumRewardPartitions = true
		var perm7 [7]uint8
		j := 0
		for i := 0; i < 8; i++ {
			if perm[i] == 7 {
				blk.NumRewardPartitionsPos = uint8(i)
			} else {
				perm7[j] = perm[i]
				j++
			}
		}
		blk.Order = EncodeKeyOrder(perm7[:7], GoBaseBlock)
	default:
		return false
	}
	blk.TxCount = uint32(len(ps.arena.Txs)) - blk.TxStart
	ps.arena.Blocks = append(ps.arena.Blocks, blk)
	return true
}

func (ps *stripeParserState) parseTx(p *jsonCursor) bool {
	if !p.expect('{') {
		return false
	}
	var tx CompactTx
	var aux CompactTxAuxRaw
	ko := objKeys{limit: 3}
	var perm [3]uint8
	hasAux, preBalCnt, postBalCnt := false, 0, 0

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return false
		}
		var fi uint8
		switch string(k) {
		case "meta":
			fi, ok = 0, ps.parseMeta(p, &tx, &aux, &hasAux, &preBalCnt, &postBalCnt)
		case "transaction":
			fi, ok = 1, ps.parseTransaction(p, &tx)
		case "version":
			fi = 2
			vStart := p.pos
			if p.pos < len(p.src) && p.src[p.pos] == '"' {
				var vs []byte
				if vs, ok = p.readRawStringInner(); ok {
					if string(vs) == "legacy" {
						tx.VersionKind = VerLegacy
					} else {
						tx.VersionKind, hasAux = VerCustom, true
						aux.VersionOff, aux.VersionLen = ps.appendRawBytes(p.src[vStart:p.pos])
					}
				}
			} else if vt, okV := p.skipPrimitive(); okV {
				if len(vt) == 1 && (vt[0] == '0' || vt[0] == '1') {
					tx.VersionKind = Ver0 + (vt[0] - '0')
				} else {
					tx.VersionKind, hasAux = VerCustom, true
					aux.VersionOff, aux.VersionLen = ps.appendRawBytes(vt)
				}
			} else {
				ok = false
			}
		default:
			return false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return false
		}
	}
	if ko.seen != 0x07 || preBalCnt != int(tx.AKCount) || postBalCnt != int(tx.AKCount) {
		return false
	}
	if hasAux {
		tx.Flags |= TxFlagHasAuxRaw
		tx.AuxRawIdx = uint32(len(ps.arena.TxAuxRaw))
		ps.arena.TxAuxRaw = append(ps.arena.TxAuxRaw, aux)
	}
	if !canUnifyCompactTBs(
		ps.arena.TBs[tx.PreTBStart:tx.PreTBStart+uint32(tx.PreTBCount)],
		ps.arena.TBs[tx.PostTBStart:tx.PostTBStart+uint32(tx.PostTBCount)],
		int(tx.AKCount),
	) {
		tx.Flags |= TxFlagTBUnunified
	}
	tx.TxOrder = uint8(EncodeKeyOrder(perm[:3], GoBaseTx))
	ps.arena.Txs = append(ps.arena.Txs, tx)
	return true
}

func canUnifyCompactTBs(pre, post []CompactTB, akCount int) bool {
	for _, list := range [2][]CompactTB{pre, post} {
		prevIdx := -1
		for i := range list {
			if list[i].Flags&(TBFlagRawFallback|TBFlagNoProgramID) != 0 || int(list[i].AccountIndex) <= prevIdx || int(list[i].AccountIndex) >= akCount {
				return false
			}
			prevIdx = int(list[i].AccountIndex)
		}
	}
	for i, j := 0, 0; i < len(pre) && j < len(post); {
		if pre[i].AccountIndex < post[j].AccountIndex {
			i++
		} else if post[j].AccountIndex < pre[i].AccountIndex {
			j++
		} else {
			if pre[i].MintPK != post[j].MintPK || pre[i].OwnerPK != post[j].OwnerPK ||
				pre[i].ProgPK != post[j].ProgPK || pre[i].Decimals != post[j].Decimals {
				return false
			}
			i++
			j++
		}
	}
	return true
}

func (ps *stripeParserState) readMetaAux(p *jsonCursor, lit string, flags *uint16, bit uint16, off, ln *uint32, hasAux *bool) bool {
	if p.matchLit(lit) {
		*flags |= bit
		return true
	}
	raw, ok := p.readRawVal()
	if !ok {
		return false
	}
	*off, *ln = ps.appendRawBytes(raw)
	*hasAux = true
	return true
}

func (ps *stripeParserState) parseMeta(p *jsonCursor, tx *CompactTx, aux *CompactTxAuxRaw, hasAux *bool, preBalCnt, postBalCnt *int) bool {
	if !p.expect('{') {
		return false
	}
	ko := objKeys{limit: 12}
	var perm [12]uint8
	var preBStack, postBStack [64]uint64
	preB, postB := preBStack[:0], postBStack[:0]
	var preTBStack, postTBStack [8]CompactTB
	preTBs, postTBs := preTBStack[:0], postTBStack[:0]

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return false
		}
		var fi uint8
		switch string(k) {
		case "computeUnitsConsumed":
			fi = 0
			tx.ComputeUnitsConsumed, ok = p.readUint64()
		case "costUnits":
			fi = 1
			tx.CostUnits, ok = p.readUint64()
		case "err":
			fi, ok = 2, ps.readMetaAux(p, "null", &tx.Flags, TxFlagErrIsNull, &aux.ErrOff, &aux.ErrLen, hasAux)
		case "fee":
			fi = 3
			tx.Fee, ok = p.readUint64()
		case "innerInstructions":
			fi, ok = 4, ps.parseInnerInstructions(p, tx)
		case "postBalances":
			fi = 5
			postB, ok = parseUintArrayInto(p, postB, ^uint64(0))
		case "postTokenBalances":
			fi = 6
			postTBs, ok = ps.parseTokenBalancesInto(p, postTBs)
		case "preBalances":
			fi = 7
			preB, ok = parseUintArrayInto(p, preB, ^uint64(0))
		case "preTokenBalances":
			fi = 8
			preTBs, ok = ps.parseTokenBalancesInto(p, preTBs)
		case "returnData":
			fi, ok = 9, ps.parseReturnData(p, tx)
			tx.Flags |= TxFlagHasReturnData
		case "rewards":
			fi, ok = 10, ps.readMetaAux(p, "null", &tx.Flags, TxFlagRewardsIsNull, &aux.RewardsOff, &aux.RewardsLen, hasAux)
		case "status":
			fi, ok = 11, ps.readMetaAux(p, `{"Ok":null}`, &tx.Flags, TxFlagStatusIsOkNull, &aux.StatusOff, &aux.StatusLen, hasAux)
		default:
			return false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return false
		}
	}

	const reqNoRD uint16 = 0x0FFF &^ (1 << 9)
	if (ko.seen&reqNoRD) != reqNoRD || len(preB) != len(postB) {
		return false
	}
	tx.BalStart = uint32(len(ps.arena.PreBals))
	ps.arena.PreBals = append(ps.arena.PreBals, preB...)
	ps.arena.PostBals = append(ps.arena.PostBals, postB...)
	*preBalCnt, *postBalCnt = len(preB), len(postB)

	tx.PreTBStart = uint32(len(ps.arena.TBs))
	ps.arena.TBs = append(ps.arena.TBs, preTBs...)
	tx.PreTBCount = uint16(len(preTBs))

	tx.PostTBStart = uint32(len(ps.arena.TBs))
	ps.arena.TBs = append(ps.arena.TBs, postTBs...)
	tx.PostTBCount = uint16(len(postTBs))

	mo, isEsc := EncodeMetaOrder(perm[:ko.n], tx.Flags&TxFlagHasReturnData != 0)
	tx.MetaOrder = mo
	if isEsc {
		tx.MetaEscIdx = uint32(len(ps.arena.MetaEsc))
		var esc [12]uint8
		copy(esc[:], perm[:ko.n])
		ps.arena.MetaEsc = append(ps.arena.MetaEsc, esc)
	}
	return true
}

func parseUintArrayInto[T uint64 | uint8](p *jsonCursor, dst []T, maxVal uint64) ([]T, bool) {
	if !p.expect('[') {
		return dst, false
	}
	if p.expect(']') {
		return dst, true
	}
	for more := true; more; {
		v, ok := p.readUint64()
		if !ok || v > maxVal {
			return dst, false
		}
		dst = append(dst, T(v))
		if more, ok = p.nextArrSep(); !ok {
			return dst, false
		}
	}
	return dst, true
}

func (ps *stripeParserState) parseTokenBalancesInto(p *jsonCursor, dst []CompactTB) ([]CompactTB, bool) {
	if !p.expect('[') {
		return dst, false
	}
	if p.expect(']') {
		return dst, true
	}
	for more := true; more; {
		start := p.pos
		tb, ok := ps.parseOneTokenBalance(p)
		if !ok {
			p.pos = start
			raw, okRaw := p.readRawVal()
			if !okRaw {
				return dst, false
			}
			off, ln := ps.appendRawBytes(raw)
			tb = CompactTB{Flags: TBFlagRawFallback, RawOff: off, RawLen: ln}
		}
		dst = append(dst, tb)
		if more, ok = p.nextArrSep(); !ok {
			return dst, false
		}
	}
	return dst, true
}

func (ps *stripeParserState) parseOneTokenBalance(p *jsonCursor) (CompactTB, bool) {
	var tb CompactTB
	if !p.expect('{') {
		return tb, false
	}
	// ASCII: 0:accountIndex, 1:mint, 2:owner, 3:programId (optional!), 4:uiTokenAmount
	ko := objKeys{limit: 5}
	var perm [5]uint8
	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return tb, false
		}
		var fi uint8
		switch string(k) {
		case "accountIndex":
			fi = 0
			tb.AccountIndex, ok = p.readU32()
		case "mint":
			fi = 1
			tb.MintPK, ok = ps.readPK(p)
		case "owner":
			fi = 2
			tb.OwnerPK, ok = ps.readPK(p)
		case "programId":
			fi = 3
			tb.ProgPK, ok = ps.readPK(p)
		case "uiTokenAmount":
			fi = 4
			tb.Amount, tb.Decimals, tb.UITOrder, ok = parseExactUiTokenAmount(p, true)
		default:
			return tb, false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return tb, false
		}
	}
	if ko.seen == 0x1F {
		tb.TBOrder = uint8(EncodeKeyOrder(perm[:5], GoBaseTB5))
		return tb, true
	}
	if ko.seen == 0x17 {
		tb.Flags |= TBFlagNoProgramID
		for i := 0; i < 4; i++ {
			if perm[i] == 4 {
				perm[i] = 3
			}
		}
		tb.TBOrder = uint8(EncodeKeyOrder(perm[:4], GoBaseTB4))
		return tb, true
	}
	return tb, false
}

func parseExactUiTokenAmount(p *jsonCursor, isTokenBalance bool) (uint64, uint8, uint8, bool) {
	if !p.expect('{') {
		return 0, 0, 0, false
	}
	ko := objKeys{limit: 4}
	var perm [4]uint8
	var amt uint64
	var dec uint8
	var amtRaw, uiAmtRaw, uiStrRaw []byte

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return 0, 0, 0, false
		}
		var fi uint8
		switch string(k) {
		case "amount":
			fi = 0
			if amtRaw, ok = p.readRawStringInner(); ok {
				amt, ok = parseCanonicalUint64Bytes(amtRaw)
			}
		case "decimals":
			fi = 1
			var v uint64
			if v, ok = p.readUint64(); ok && v <= 255 {
				dec = uint8(v)
			} else {
				ok = false
			}
		case "uiAmount":
			fi = 2
			uiAmtRaw, ok = p.skipPrimitive()
		case "uiAmountString":
			fi = 3
			uiStrRaw, ok = p.readRawStringInner()
		default:
			return 0, 0, 0, false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return 0, 0, 0, false
		}
	}
	if ko.seen != 0x0F {
		return 0, 0, 0, false
	}
	// Fast exact paths avoiding strconv.AppendFloat on zero and small whole-integer token amounts.
	if amt == 0 {
		if len(uiStrRaw) != 1 || uiStrRaw[0] != '0' {
			return 0, 0, 0, false
		}
		if (isTokenBalance && string(uiAmtRaw) != "null") || (!isTokenBalance && string(uiAmtRaw) != "0.0") {
			return 0, 0, 0, false
		}
		return 0, dec, uint8(EncodeKeyOrder(perm[:4], GoBaseUIT)), true
	}
	if dec == 0 && amt < 9007199254740992 {
		// Whole number < 2^53 (<= 16 digits): exact float64, Ryu always emits "<digits>.0".
		if !bytes.Equal(uiStrRaw, amtRaw) || len(uiAmtRaw) != len(amtRaw)+2 ||
			!bytes.Equal(uiAmtRaw[:len(amtRaw)], amtRaw) || uiAmtRaw[len(amtRaw)] != '.' || uiAmtRaw[len(amtRaw)+1] != '0' {
			return 0, 0, 0, false
		}
		return amt, 0, uint8(EncodeKeyOrder(perm[:4], GoBaseUIT)), true
	}
	var chk [64]byte
	if !bytes.Equal(AppendUiAmountString(chk[:0], amt, dec), uiStrRaw) ||
		!bytes.Equal(AppendUiAmount(chk[:0], amt, dec, isTokenBalance), uiAmtRaw) {
		return 0, 0, 0, false
	}
	return amt, dec, uint8(EncodeKeyOrder(perm[:4], GoBaseUIT)), true
}

func (ps *stripeParserState) parseReturnData(p *jsonCursor, tx *CompactTx) bool {
	start := p.pos
	if !p.expect('{') {
		return false
	}
	fallbackRD := func() bool {
		p.pos = start
		raw, ok := p.readRawVal()
		if !ok {
			return false
		}
		tx.Flags |= TxFlagRetDataRaw
		tx.RetDataOff, tx.RetDataLen = ps.appendRawBytes(raw)
		return true
	}

	ko := objKeys{limit: 2}
	var perm [2]uint8
	var b64Raw, encTag, progRaw []byte

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return fallbackRD()
		}
		var fi uint8
		switch string(k) {
		case "data":
			fi = 0
			if !p.expect('[') {
				return fallbackRD()
			}
			var ok2 bool
			b64Raw, ok = p.readRawStringInner()
			if !ok || !p.expect(',') {
				return fallbackRD()
			}
			encTag, ok2 = p.readRawStringInner()
			ok = ok2 && p.expect(']')
		case "programId":
			fi = 1
			progRaw, ok = p.readRawStringInner()
		default:
			return fallbackRD()
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return fallbackRD()
		}
	}
	if ko.seen != 0x03 {
		return fallbackRD()
	}
	if pIdx, okPK := ps.internPK(progRaw); okPK && string(encTag) == "base64" {
		decNeed := base64.StdEncoding.DecodedLen(len(b64Raw))
		if cap(ps.decScratch) < decNeed {
			ps.decScratch = make([]byte, decNeed)
		}
		if n, err := base64.StdEncoding.Decode(ps.decScratch[:decNeed], b64Raw); err == nil {
			dec := ps.decScratch[:n]
			encNeed := base64.StdEncoding.EncodedLen(n)
			if cap(ps.b64EncScratch) < encNeed {
				ps.b64EncScratch = make([]byte, encNeed)
			}
			enc := ps.b64EncScratch[:encNeed]
			base64.StdEncoding.Encode(enc, dec)
			if bytes.Equal(enc, b64Raw) {
				tx.RetDataProg = pIdx
				tx.RetDataOff, tx.RetDataLen = ps.appendRawBytes(dec)
				tx.RDOrder = uint8(EncodeKeyOrder(perm[:2], GoBaseRD))
				return true
			}
		}
	}
	return fallbackRD()
}

func (ps *stripeParserState) parseInnerInstructions(p *jsonCursor, tx *CompactTx) bool {
	if !p.expect('[') {
		return false
	}
	if p.expect(']') {
		return true
	}
	var grpStack [8]CompactInnerGrp
	grps := grpStack[:0]
	for moreArr := true; moreArr; {
		if !p.expect('{') {
			return false
		}
		var grp CompactInnerGrp
		ko := objKeys{limit: 2}
		var perm [2]uint8
		for more := true; more; {
			k, ok := ko.next(p)
			if !ok {
				return false
			}
			var fi uint8
			switch string(k) {
			case "index":
				fi = 0
				grp.TopIndex, ok = p.readU32()
			case "instructions":
				fi = 1
				grp.InsStart, grp.InsCount, ok = ps.parseInstructionArray(p)
			default:
				return false
			}
			if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
				return false
			}
		}
		if ko.seen != 0x03 {
			return false
		}
		grp.Order = uint8(EncodeKeyOrder(perm[:2], GoBaseInnerG))
		grps = append(grps, grp)
		var okArr bool
		if moreArr, okArr = p.nextArrSep(); !okArr {
			return false
		}
	}
	tx.InGrpStart = uint32(len(ps.arena.InGrps))
	ps.arena.InGrps = append(ps.arena.InGrps, grps...)
	tx.InGrpCount = uint16(len(grps))
	return true
}

func (ps *stripeParserState) parseTransaction(p *jsonCursor, tx *CompactTx) bool {
	if !p.expect('{') {
		return false
	}
	ko := objKeys{limit: 2}
	var perm [2]uint8
	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return false
		}
		var fi uint8
		switch string(k) {
		case "message":
			fi, ok = 0, ps.parseMessage(p, tx)
		case "signatures":
			fi = 1
			if !p.expect('[') {
				return false
			}
			tx.SigStart = uint32(len(ps.arena.Sigs))
			if !p.expect(']') {
				for moreSig := true; moreSig; {
					s, okS := p.readRawStringInner()
					if !okS {
						return false
					}
					sig, okB := DecodeBase5864(s)
					if !okB {
						return false
					}
					ps.arena.Sigs = append(ps.arena.Sigs, sig)
					if moreSig, ok = p.nextArrSep(); !ok {
						return false
					}
				}
			}
			tx.SigCount = uint16(uint32(len(ps.arena.Sigs)) - tx.SigStart)
		default:
			return false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return false
		}
	}
	if ko.seen != 0x03 {
		return false
	}
	tx.TrOrder = uint8(EncodeKeyOrder(perm[:2], GoBaseTr))
	return true
}

func (ps *stripeParserState) parseMessage(p *jsonCursor, tx *CompactTx) bool {
	if !p.expect('{') {
		return false
	}
	ko := objKeys{limit: 5}
	var rawPerm [5]uint8
	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return false
		}
		var fi uint8
		switch string(k) {
		case "accountKeys":
			fi, ok = 0, ps.parseAccountKeys(p, tx)
		case "addressTableLookups":
			tx.Flags |= TxFlagHasATLs
			fi, ok = 1, ps.parseATLs(p, tx)
		case "instructions":
			fi = 2
			tx.TopInsStart, tx.TopInsCount, ok = ps.parseInstructionArray(p)
		case "recentBlockhash":
			fi = 3
			if tx.RecentBlockhash, ok = ps.readBH(p); ok {
				ps.recordExtraBH(tx.RecentBlockhash)
			}
		case "transactionConfig":
			tx.Flags |= TxFlagHasTxCfg
			fi, ok = 4, ps.parseTxConfig(p, tx)
		default:
			return false
		}
		if more, ok = ko.step(p, ok, fi, rawPerm[:]); !ok {
			return false
		}
	}
	if (ko.seen & 0x0D) != 0x0D {
		return false
	}
	hasATL, hasCfg := (ko.seen&(1<<1)) != 0, (ko.seen&(1<<4)) != 0
	var perm [5]uint8
	if !hasATL {
		for i := 0; i < ko.n; i++ {
			v := rawPerm[i]
			if v > 0 {
				v--
			}
			perm[i] = v
		}
	} else {
		copy(perm[:ko.n], rawPerm[:ko.n])
	}
	msgBases := [4][]uint8{GoBaseMsg3, GoBaseMsg4Cfg, GoBaseMsg4ATL, GoBaseMsg5}
	bIdx := 0
	if hasCfg {
		bIdx |= 1
	}
	if hasATL {
		bIdx |= 2
	}
	tx.MsgOrder = uint8(EncodeKeyOrder(perm[:ko.n], msgBases[bIdx]))
	return true
}

func (ps *stripeParserState) parseTxConfig(p *jsonCursor, tx *CompactTx) bool {
	start := p.pos
	if !p.expect('{') {
		return false
	}
	fallbackCfg := func() bool {
		p.pos = start
		raw, ok := p.readRawVal()
		if !ok {
			return false
		}
		off, ln := ps.appendRawBytes(raw)
		tx.TxCfgIdx = uint32(len(ps.arena.TxConfigs))
		ps.arena.TxConfigs = append(ps.arena.TxConfigs, CompactTxConfig{NullMask: TxCfgRawFallback, RawOff: off, RawLen: ln})
		return true
	}

	var cfg CompactTxConfig
	ko := objKeys{limit: 4}
	var perm [4]uint8
	readNullableU64 := func(nullBit uint8) (uint64, bool) {
		if p.matchLit("null") {
			cfg.NullMask |= nullBit
			return 0, true
		}
		return p.readUint64()
	}

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return fallbackCfg()
		}
		var fi uint8
		switch string(k) {
		case "computeUnitLimit":
			fi = 0
			cfg.ComputeUnitLimit, ok = readNullableU64(TxCfgNullCU)
		case "heapSize":
			fi = 1
			cfg.HeapSize, ok = readNullableU64(TxCfgNullHeap)
		case "loadedAccountsDataSizeLimit":
			fi = 2
			cfg.LoadedAccountsDataSizeLimit, ok = readNullableU64(TxCfgNullLoaded)
		case "priorityFee":
			fi = 3
			cfg.PriorityFee, ok = readNullableU64(TxCfgNullPrio)
		default:
			return fallbackCfg()
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return fallbackCfg()
		}
	}
	if ko.seen != 0x0F {
		return fallbackCfg()
	}
	cfg.Order = uint8(EncodeKeyOrder(perm[:4], GoBaseTxCfg))
	tx.TxCfgIdx = uint32(len(ps.arena.TxConfigs))
	ps.arena.TxConfigs = append(ps.arena.TxConfigs, cfg)
	return true
}

func (ps *stripeParserState) parseAccountKeys(p *jsonCursor, tx *CompactTx) bool {
	if !p.expect('[') {
		return false
	}
	tx.AKStart = uint32(len(ps.arena.AKs))
	if p.expect(']') {
		return true
	}
	for moreArr := true; moreArr; {
		if !p.expect('{') {
			return false
		}
		ko := objKeys{limit: 4}
		var perm [4]uint8
		var pkIdx uint32
		var signer, isLUT, writable bool
		for more := true; more; {
			k, ok := ko.next(p)
			if !ok {
				return false
			}
			var fi uint8
			switch string(k) {
			case "pubkey":
				fi = 0
				pkIdx, ok = ps.readPK(p)
			case "signer":
				fi = 1
				signer, ok = p.readBool()
			case "source":
				fi = 2
				var s []byte
				if s, ok = p.readRawStringInner(); ok {
					if string(s) == "transaction" {
						isLUT = false
					} else if string(s) == "lookupTable" {
						isLUT = true
					} else {
						ok = false
					}
				}
			case "writable":
				fi = 3
				writable, ok = p.readBool()
			default:
				return false
			}
			if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
				return false
			}
		}
		if ko.seen != 0x0F {
			return false
		}
		var flags uint8
		if isLUT {
			flags = 4
			if signer {
				flags = 6
			}
		} else if !signer {
			flags = 2
		}
		if !writable {
			flags |= 1
		}
		ps.arena.AKs = append(ps.arena.AKs, CompactAK{PK: pkIdx, Flags: flags, Order: uint8(EncodeKeyOrder(perm[:4], GoBaseAK))})
		var okArr bool
		if moreArr, okArr = p.nextArrSep(); !okArr {
			return false
		}
	}
	tx.AKCount = uint16(uint32(len(ps.arena.AKs)) - tx.AKStart)
	return true
}

func (ps *stripeParserState) parseATLs(p *jsonCursor, tx *CompactTx) bool {
	if !p.expect('[') {
		return false
	}
	tx.ATLStart = uint32(len(ps.arena.ATLs))
	if p.expect(']') {
		return true
	}
	var roStack, woStack [32]uint8
	for moreArr := true; moreArr; {
		if !p.expect('{') {
			return false
		}
		ko := objKeys{limit: 3}
		var perm [3]uint8
		var akIdx uint32
		ro, wo := roStack[:0], woStack[:0]
		for more := true; more; {
			k, ok := ko.next(p)
			if !ok {
				return false
			}
			var fi uint8
			switch string(k) {
			case "accountKey":
				fi = 0
				akIdx, ok = ps.readPK(p)
			case "readonlyIndexes":
				fi = 1
				ro, ok = parseUintArrayInto(p, ro, 255)
			case "writableIndexes":
				fi = 2
				wo, ok = parseUintArrayInto(p, wo, 255)
			default:
				return false
			}
			if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
				return false
			}
		}
		if ko.seen != 0x07 {
			return false
		}
		roStart := uint32(len(ps.arena.ATLU8s))
		ps.arena.ATLU8s = append(ps.arena.ATLU8s, ro...)
		woStart := uint32(len(ps.arena.ATLU8s))
		ps.arena.ATLU8s = append(ps.arena.ATLU8s, wo...)
		ps.arena.ATLs = append(ps.arena.ATLs, CompactATL{
			AccountKeyPK: akIdx, ROStart: roStart, ROLen: uint16(len(ro)),
			WOStart: woStart, WOLen: uint16(len(wo)), Order: uint8(EncodeKeyOrder(perm[:3], GoBaseATL)),
		})
		var okArr bool
		if moreArr, okArr = p.nextArrSep(); !okArr {
			return false
		}
	}
	tx.ATLCount = uint16(uint32(len(ps.arena.ATLs)) - tx.ATLStart)
	return true
}

func (ps *stripeParserState) parseInstructionArray(p *jsonCursor) (uint32, uint16, bool) {
	if !p.expect('[') {
		return 0, 0, false
	}
	start := uint32(len(ps.arena.Instrs))
	if p.expect(']') {
		return start, 0, true
	}
	for more := true; more; {
		ins, ok := ps.parseOneInstruction(p)
		if !ok {
			return 0, 0, false
		}
		ps.arena.Instrs = append(ps.arena.Instrs, ins)
		if more, ok = p.nextArrSep(); !ok {
			return 0, 0, false
		}
	}
	return start, uint16(uint32(len(ps.arena.Instrs)) - start), true
}

// =============================================================================
// 6. SINGLE-PASS TOP-13 PARSED INSTRUCTION PARSER (ZERO DOUBLE-SCAN / ZERO ALLOC)
// =============================================================================

type parsedInfoToken struct {
	key []byte
	val []byte // string inner (for 'P'/'S'), or raw token
	u64 uint64
	dec uint8
	uit uint8
	typ byte // 's'=string, 'u'=uint64, 't'=uiTokenAmount, 'e'=extArr, 'x'=other
}

type parsedSpecResult struct {
	tag     ParsedTag
	reqProg string
	pp      CompactParsedPayload
	pkRaw   [6][]byte
	pkSlots [6]uint8
	nPKs    int
	extRaw  [8][]byte
	extDyn  [][]byte
	nExts   int
	ok      bool
}

// parseSpecializedParsedDirect parses a `{"info":{...},"type":"..."}` value directly
// from p in a single pass without touching ps.arena or LocalPKCnt (preserving 100%
// bit-identical frequency counts on fallback/rejection).
func parseSpecializedParsedDirect(p *jsonCursor) (parsedSpecResult, bool) {
	var res parsedSpecResult
	if !p.expect('{') {
		return res, false
	}
	ko := objKeys{limit: 2}
	var perm [2]uint8
	var typeRaw []byte
	var infoToks [6]parsedInfoToken
	nInfo := 0
	var extArr [8][]byte
	var extDyn [][]byte
	nExts := 0

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return res, false
		}
		var fi uint8
		switch string(k) {
		case "type":
			fi = 1
			typeRaw, ok = p.readRawStringInner()
		case "info":
			fi = 0
			if !p.expect('{') {
				return res, false
			}
			for moreInfo := true; moreInfo; {
				fk, okK := p.readKey()
				if !okK || nInfo >= 6 || p.pos >= len(p.src) {
					return res, false
				}
				tk := parsedInfoToken{key: fk}
				switch p.src[p.pos] {
				case '"':
					tk.val, ok = p.readRawStringInner()
					tk.typ = 's'
				case '{':
					tk.u64, tk.dec, tk.uit, ok = parseExactUiTokenAmount(p, false)
					tk.typ = 't'
				case '[':
					p.pos++
					tk.typ = 'e'
					if !p.expect(']') {
						for moreE := true; moreE; {
							es, okE := p.readRawStringInner()
							if !okE {
								return res, false
							}
							if nExts < len(extArr) {
								extArr[nExts] = es
							} else {
								if extDyn == nil {
									extDyn = append(make([][]byte, 0, 16), extArr[:]...)
								}
								extDyn = append(extDyn, es)
							}
							nExts++
							if moreE, ok = p.nextArrSep(); !ok {
								return res, false
							}
						}
					}
				default:
					tk.u64, ok = p.readUint64()
					tk.typ = 'u'
				}
				if !ok {
					return res, false
				}
				infoToks[nInfo] = tk
				nInfo++
				if moreInfo, ok = p.nextObjSep(); !ok {
					return res, false
				}
			}
		default:
			return res, false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return res, false
		}
	}
	if ko.seen != 0x03 {
		return res, false
	}

	var tag ParsedTag
	var reqProg string
	switch string(typeRaw) {
	case "transferChecked":
		tag, reqProg = PTTransferChecked, "spl-token"
	case "createIdempotent":
		tag, reqProg = PTATACreateIdempotent, "spl-associated-token-account"
	case "create":
		tag, reqProg = PTATACreate, "spl-associated-token-account"
	case "closeAccount":
		tag, reqProg = PTCloseAccount, "spl-token"
	case "initializeAccount3":
		tag, reqProg = PTInitAccount3, "spl-token"
	case "createAccount":
		tag, reqProg = PTSysCreateAccount, "system"
	case "transfer":
		if nInfo == 3 {
			tag, reqProg = PTSysTransfer, "system"
		} else {
			tag, reqProg = PTTransfer, "spl-token"
		}
	case "getAccountDataSize":
		tag, reqProg = PTGetAccountDataSizeExt, "spl-token"
	case "initializeImmutableOwner":
		tag, reqProg = PTInitImmutableOwner, "spl-token"
	case "burn":
		tag, reqProg = PTBurn, "spl-token"
	case "syncNative":
		tag, reqProg = PTSyncNative, "spl-token"
	default:
		return res, false
	}

	fields := parsedTagSchemas[tag].fields
	kLen := len(fields)
	if nInfo != kLen {
		return res, false
	}

	var iSeen uint8
	var iPerm [6]uint8
	for ti := 0; ti < nInfo; ti++ {
		tk := &infoToks[ti]
		fi := -1
		for idx := range fields {
			kp := fields[idx].keyPrefix
			if len(kp)-3 == len(tk.key) && kp[1:len(kp)-2] == string(tk.key) {
				fi = idx
				break
			}
		}
		if fi < 0 || iSeen&(1<<uint(fi)) != 0 {
			return res, false
		}
		f := fields[fi]
		switch f.kind {
		case 'P':
			if tk.typ != 's' || len(tk.val) < 32 || len(tk.val) > 44 {
				return res, false
			}
			res.pkRaw[res.nPKs], res.pkSlots[res.nPKs] = tk.val, f.slot
			res.nPKs++
		case 'S':
			v, ok := parseCanonicalUint64Bytes(tk.val)
			if tk.typ != 's' || !ok {
				return res, false
			}
			res.pp.U64A = v
		case 'A':
			if tk.typ != 'u' {
				return res, false
			}
			res.pp.U64A = tk.u64
		case 'B':
			if tk.typ != 'u' {
				return res, false
			}
			res.pp.U64B = tk.u64
		case 'T':
			if tk.typ != 't' {
				return res, false
			}
			res.pp.U64A, res.pp.Decimals, res.pp.UITOrder = tk.u64, tk.dec, tk.uit
		case 'E':
			if tk.typ != 'e' {
				return res, false
			}
			res.extRaw, res.extDyn, res.nExts = extArr, extDyn, nExts
		}
		iSeen |= 1 << uint(fi)
		iPerm[ti] = uint8(fi)
	}

	res.tag, res.reqProg, res.ok = tag, reqProg, true
	res.pp.ParsedOrder = uint8(EncodeKeyOrder(perm[:2], GoBaseParsed))
	res.pp.InfoOrder = EncodeKeyOrder(iPerm[:kLen], nil)
	return res, true
}

func (ps *stripeParserState) parseOneInstruction(p *jsonCursor) (CompactInstr, bool) {
	var ins CompactInstr
	ins.SetSHMode(SHOmitted)
	if !p.expect('{') {
		return ins, false
	}
	ko := objKeys{limit: 4}
	var perm [4]uint8
	isRaw, isPar, isMemoStr := false, false, false
	var dataRaw, parsedRaw, memoInner, progNameRaw []byte
	var specRes parsedSpecResult
	var accStack [32]uint32
	accs := accStack[:0]

	for more := true; more; {
		k, ok := ko.next(p)
		if !ok {
			return ins, false
		}
		var fi uint8
		switch string(k) {
		case "accounts":
			if isPar || !p.expect('[') {
				return ins, false
			}
			isRaw, fi = true, 0
			if !p.expect(']') {
				for moreA := true; moreA; {
					idx, okP := ps.readPK(p)
					if !okP {
						return ins, false
					}
					accs = append(accs, idx)
					if moreA, ok = p.nextArrSep(); !ok {
						return ins, false
					}
				}
			}
		case "data":
			if isPar {
				return ins, false
			}
			isRaw, fi = true, 1
			dataRaw, ok = p.readRawStringInner()
		case "parsed":
			if isRaw || p.pos >= len(p.src) {
				return ins, false
			}
			isPar, fi = true, 0
			pStart := p.pos
			switch p.src[pStart] {
			case '{':
				if sr, okSpec := parseSpecializedParsedDirect(p); okSpec {
					specRes, parsedRaw = sr, p.src[pStart:p.pos]
				} else {
					p.pos = pStart
					parsedRaw, ok = p.readRawVal()
				}
			case '"':
				if memoInner, ok = p.readRawStringInner(); ok {
					isMemoStr, parsedRaw = true, p.src[pStart:p.pos]
				}
			default:
				parsedRaw, ok = p.readRawVal()
			}
		case "program":
			if isRaw {
				return ins, false
			}
			isPar, fi = true, 1
			progNameRaw, ok = p.readRawStringInner()
		case "programId":
			fi = 2
			ins.ProgPK, ok = ps.readPK(p)
		case "stackHeight":
			fi = 3
			if p.matchLit("null") {
				ins.SetSHMode(SHNull)
			} else {
				var v uint64
				if v, ok = p.readUint64(); ok && v <= 65535 {
					ins.SetSHMode(SHInt)
					ins.StackHeight = uint16(v)
				} else {
					ok = false
				}
			}
		default:
			return ins, false
		}
		if more, ok = ko.step(p, ok, fi, perm[:]); !ok {
			return ins, false
		}
	}
	if (ko.seen & 0x07) != 0x07 {
		return ins, false
	}
	kOrd := 3
	if (ko.seen & (1 << 3)) != 0 {
		kOrd = 4
	}

	if isRaw {
		if len(accs) > 0 {
			ins.AuxStart = uint32(len(ps.arena.RawAccPKs))
			ps.arena.RawAccPKs = append(ps.arena.RawAccPKs, accs...)
			ins.AuxCount = uint16(len(accs))
		}
		if len(dataRaw) > 0 {
			if dec, okB58 := DecodeBase58(dataRaw, ps.decScratch); okB58 {
				if cap(dec) > cap(ps.decScratch) {
					ps.decScratch = dec
				}
				ins.DataOff, ins.DataLen = ps.appendRawBytes(dec)
			} else {
				ins.Flags |= InstrFlagRawIsRaw
				ins.DataOff, ins.DataLen = ps.appendRawBytes(dataRaw)
			}
		}
		base := GoBaseIxRaw3
		if kOrd == 4 {
			base = GoBaseIxRaw4
		}
		ins.IxOrder = uint8(EncodeKeyOrder(perm[:kOrd], base))
		return ins, true
	}

	ins.Flags |= InstrFlagIsParsed
	base := GoBaseIxPar3
	if kOrd == 4 {
		base = GoBaseIxPar4
	}
	ins.IxOrder = uint8(EncodeKeyOrder(perm[:kOrd], base))

	defProg, hasDef := DefaultProgramNameByPK[ps.arena.LocalPKs[ins.ProgPK]]
	progMatchesDef := hasDef && string(progNameRaw) == defProg

	if progMatchesDef && specRes.ok && defProg == specRes.reqProg {
		// Commit specialized parsed instruction pubkeys in exact JSON order.
		allPKOK := true
		for i := 0; i < specRes.nPKs; i++ {
			id, ok := ps.internPK(specRes.pkRaw[i])
			if !ok {
				allPKOK = false
				break
			}
			specRes.pp.Pubkeys[specRes.pkSlots[i]] = id
		}
		if allPKOK {
			if specRes.tag == PTGetAccountDataSizeExt {
				specRes.pp.ExtStart = uint32(len(ps.arena.ExtSpans))
				specRes.pp.ExtCount = uint16(specRes.nExts)
				exts := specRes.extDyn
				if exts == nil {
					exts = specRes.extRaw[:specRes.nExts]
				}
				for _, es := range exts {
					off, ln := ps.appendRawBytes(es)
					ps.arena.ExtSpans = append(ps.arena.ExtSpans, CompactExtSpan{Off: off, Len: ln})
				}
			}
			ins.Tag = specRes.tag
			ins.AuxStart = uint32(len(ps.arena.ParsedPayloads))
			ps.arena.ParsedPayloads = append(ps.arena.ParsedPayloads, specRes.pp)
			return ins, true
		}
	}

	if progMatchesDef && defProg == "spl-memo" && isMemoStr {
		ins.Tag = PTMemoString
		ins.DataOff, ins.DataLen = ps.appendRawBytes(memoInner)
		ins.AuxStart = uint32(len(ps.arena.ParsedPayloads))
		ps.arena.ParsedPayloads = append(ps.arena.ParsedPayloads, CompactParsedPayload{})
		return ins, true
	}

	var pp CompactParsedPayload
	ins.Tag = PTGeneric
	ins.DataOff, ins.DataLen = ps.appendRawBytes(parsedRaw)
	if !progMatchesDef {
		ins.Flags |= InstrFlagProgramOvr
		off, ln := ps.appendRawBytes(progNameRaw)
		pp.ExtStart, pp.ExtCount = off, uint16(ln)
	}
	ins.AuxStart = uint32(len(ps.arena.ParsedPayloads))
	ps.arena.ParsedPayloads = append(ps.arena.ParsedPayloads, pp)
	ScanGenericJSONPubkeys(parsedRaw, func(foundPK [32]byte) {
		ps.internPKBytes(foundPK)
	})
	return ins, true
}
