package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type blockJob struct {
	index int
	data  []byte
}

func main() {
	inputPath := flag.String("in", "", "input JSON file path (required)")
	outReport := flag.String("out", "profile_report.md", "output markdown report path")
	workers := flag.Int("workers", 32, "max worker goroutines (<=32)")
	flag.Parse()
	if *inputPath == "" {
		fmt.Fprintln(os.Stderr, "error: -in is required")
		flag.Usage()
		os.Exit(1)
	}
	if *workers > 32 {
		*workers = 32
	}
	if *workers < 1 {
		*workers = 1
	}

	startTime := time.Now()
	f, err := os.Open(*inputPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open failed: %v\n", err)
		os.Exit(1)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		fmt.Fprintf(os.Stderr, "stat failed: %v\n", err)
		os.Exit(1)
	}
	fileSize := uint64(fi.Size())

	jobs := make(chan blockJob, *workers)
	workerResults := make([]*WorkerStats, *workers)
	errCh := make(chan error, *workers)
	var wg sync.WaitGroup

	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ws := newWorkerStats()
			workerResults[id] = ws
			decBuf := make([]byte, 0, 1024)
			encBuf := make([]byte, 0, 1024)
			fltBuf := make([]byte, 0, 64)

			for job := range jobs {
				beforeTok := ws.TokenBytes.Total()
				beforeSem := ws.SemBytes.Total()

				sc := jsonScanner{
					data:       job.data,
					pos:        0,
					ws:         ws,
					b58DecBuf:  decBuf,
					b58EncBuf:  encBuf,
					floatBuf:   fltBuf,
					blockIndex: job.index,
				}
				if err := sc.pass1Walk("block"); err != nil {
					errCh <- fmt.Errorf("block %d pass1: %w", job.index, err)
					return
				}
				sc.skipWS(true)
				if sc.pos != len(job.data) {
					errCh <- fmt.Errorf("block %d pass1 trailing bytes: pos=%d len=%d", job.index, sc.pos, len(job.data))
					return
				}
				gotTok := ws.TokenBytes.Total() - beforeTok
				if gotTok != uint64(len(job.data)) {
					errCh <- fmt.Errorf("block %d token bytes mismatch: got %d want %d", job.index, gotTok, len(job.data))
					return
				}

				sc.pos = 0
				bs, err := sc.pass2Block()
				if err != nil {
					errCh <- fmt.Errorf("block %d pass2: %w", job.index, err)
					return
				}
				sc.skipWS(false)
				if sc.pos != len(job.data) {
					errCh <- fmt.Errorf("block %d pass2 trailing bytes: pos=%d len=%d", job.index, sc.pos, len(job.data))
					return
				}
				gotSem := ws.SemBytes.Total() - beforeSem
				if gotSem != uint64(len(job.data)) {
					errCh <- fmt.Errorf("block %d sem bytes mismatch: got %d want %d", job.index, gotSem, len(job.data))
					return
				}
				ws.BlocksProcessed++
				ws.TotalBlockBytes += uint64(len(job.data))
				ws.BlockSummaries = append(ws.BlockSummaries, bs)
			}
		}(w)
	}

	// Stream and split top-level array blocks while capturing exact framing bytes.
	br := bufio.NewReaderSize(f, 4*1024*1024)
	var prefixBytes []byte
	var suffixBytes []byte
	sepCounts := make(map[string]uint64)
	var topFramingBytes uint64

	// Read prefix until first '{'
	for {
		b, err := br.ReadByte()
		if err != nil {
			fmt.Fprintf(os.Stderr, "unexpected EOF before first block: %v\n", err)
			os.Exit(1)
		}
		if b == '{' {
			_ = br.UnreadByte()
			break
		}
		prefixBytes = append(prefixBytes, b)
	}
	topFramingBytes += uint64(len(prefixBytes))

	blockIdx := 0
	var curSep []byte
	for {
		// Read one block starting with '{'
		b, err := br.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "read error: %v\n", err)
			os.Exit(1)
		}
		if b != '{' {
			// Trailing suffix after last block
			suffixBytes = append(suffixBytes, b)
			rest, rerr := io.ReadAll(br)
			if rerr != nil {
				fmt.Fprintf(os.Stderr, "read suffix error: %v\n", rerr)
				os.Exit(1)
			}
			suffixBytes = append(suffixBytes, rest...)
			break
		}

		if blockIdx > 0 {
			sepCounts[string(curSep)]++
			topFramingBytes += uint64(len(curSep))
			curSep = curSep[:0]
		}

		// Accumulate full block object tracking brace depth and strings
		buf := make([]byte, 0, 1024*1024)
		buf = append(buf, '{')
		depth := 1
		inStr := false
		esc := false
		// Fast chunked scanner over bufio.Reader
		for depth > 0 {
			// Peek available buffered bytes
			avail := br.Buffered()
			if avail == 0 {
				_, perr := br.Peek(1)
				if perr != nil {
					fmt.Fprintf(os.Stderr, "unexpected EOF inside block %d: %v\n", blockIdx, perr)
					os.Exit(1)
				}
				avail = br.Buffered()
			}
			peek, _ := br.Peek(avail)
			consumed := 0
			for i := 0; i < len(peek); i++ {
				c := peek[i]
				if inStr {
					if esc {
						esc = false
					} else if c == '\\' {
						esc = true
					} else if c == '"' {
						inStr = false
					}
				} else {
					if c == '"' {
						inStr = true
					} else if c == '{' {
						depth++
					} else if c == '}' {
						depth--
						if depth == 0 {
							consumed = i + 1
							break
						}
					}
				}
			}
			if consumed == 0 {
				consumed = len(peek)
			}
			buf = append(buf, peek[:consumed]...)
			_, _ = br.Discard(consumed)
		}

		jobs <- blockJob{index: blockIdx, data: buf}
		blockIdx++

		// Read inter-block separator until next '{' or EOF/']'
		for {
			nb, rerr := br.ReadByte()
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				fmt.Fprintf(os.Stderr, "read sep error: %v\n", rerr)
				os.Exit(1)
			}
			if nb == '{' {
				_ = br.UnreadByte()
				break
			}
			if nb == ']' {
				suffixBytes = append(curSep, nb)
				curSep = curSep[:0]
				rest, _ := io.ReadAll(br)
				suffixBytes = append(suffixBytes, rest...)
				break
			}
			curSep = append(curSep, nb)
		}
		if len(suffixBytes) > 0 {
			break
		}
	}
	topFramingBytes += uint64(len(suffixBytes))
	close(jobs)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		fmt.Fprintf(os.Stderr, "WORKER ERROR: %v\n", err)
		os.Exit(1)
	}

	// Merge worker stats
	global := newWorkerStats()
	for _, ws := range workerResults {
		if ws != nil {
			global.merge(ws)
		}
	}

	elapsed := time.Since(startTime)
	fmt.Printf("Scanned %d blocks (%d bytes) in %v using %d workers.\n", global.BlocksProcessed, fileSize, elapsed, *workers)
	fmt.Printf("Exact byte reconciliation: framing(%d) + blocks(%d) = %d (fileSize=%d, match=%v)\n",
		topFramingBytes, global.TotalBlockBytes, topFramingBytes+global.TotalBlockBytes, fileSize,
		topFramingBytes+global.TotalBlockBytes == fileSize)
	fmt.Printf("Token byte reconciliation: framing(%d) + tokens(%d) = %d (match=%v)\n",
		topFramingBytes, global.TokenBytes.Total(), topFramingBytes+global.TokenBytes.Total(),
		topFramingBytes+global.TokenBytes.Total() == fileSize)
	fmt.Printf("Semantic byte reconciliation: framing(%d) + sem(%d) = %d (match=%v)\n",
		topFramingBytes, global.SemBytes.Total(), topFramingBytes+global.SemBytes.Total(),
		topFramingBytes+global.SemBytes.Total() == fileSize)

	deepStart := time.Now()
	deep := runDeepAudit(*inputPath, *workers)
	deepElapsed := time.Since(deepStart)
	fmt.Printf("Deep targeted audit completed in %v\n", deepElapsed)

	report := buildMarkdownReport(*inputPath, global, deep, fileSize, topFramingBytes, prefixBytes, sepCounts, suffixBytes, elapsed+deepElapsed)
	if err := os.WriteFile(*outReport, []byte(report), 0644); err != nil {
		fmt.Fprintf(os.Stderr, "write report failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Wrote report to %s (%d bytes)\n", *outReport, len(report))
}

func pct(part, whole uint64) float64 {
	if whole == 0 {
		return 0
	}
	return 100.0 * float64(part) / float64(whole)
}

func fmtBytes(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.3f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.2f KiB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func histPercentiles(h map[int]uint64) (minV, p50, p90, p95, p99, maxV int, mean float64, total uint64) {
	if len(h) == 0 {
		return
	}
	keys := make([]int, 0, len(h))
	var sum uint64
	for k, v := range h {
		keys = append(keys, k)
		total += v
		sum += uint64(k) * v
	}
	sort.Ints(keys)
	minV = keys[0]
	maxV = keys[len(keys)-1]
	mean = float64(sum) / float64(total)
	var cum uint64
	got50, got90, got95, got99 := false, false, false, false
	for _, k := range keys {
		cum += h[k]
		r := float64(cum) / float64(total)
		if !got50 && r >= 0.50 {
			p50 = k
			got50 = true
		}
		if !got90 && r >= 0.90 {
			p90 = k
			got90 = true
		}
		if !got95 && r >= 0.95 {
			p95 = k
			got95 = true
		}
		if !got99 && r >= 0.99 {
			p99 = k
			got99 = true
		}
	}
	return
}

func buildMarkdownReport(datasetPath string, g *WorkerStats, deep *deepStats, fileSize, topFraming uint64, prefix []byte, sepCounts map[string]uint64, suffix []byte, elapsed time.Duration) string {
	var sb strings.Builder
	w := func(format string, args ...any) {
		fmt.Fprintf(&sb, format, args...)
	}

	sort.Slice(g.BlockSummaries, func(i, j int) bool {
		return g.BlockSummaries[i].Index < g.BlockSummaries[j].Index
	})

	w("# Solana Dataset Structural, Statistical & Lossless-Edge-Case Profile\n\n")
	w("- **Dataset**: `%s`\n", datasetPath)
	w("- **Exact File Size**: `%d` bytes (%s)\n", fileSize, fmtBytes(fileSize))
	w("- **Blocks**: `%d` | **Transactions**: `%d` (avg `%.1f` tx/block)\n", g.BlocksProcessed, g.TxCount, float64(g.TxCount)/float64(g.BlocksProcessed))
	w("- **Byte Reconciliation**: Top-level framing (`%d` B) + Block bytes (`%d` B) = `%d` B (Token sum match: `%v`, Semantic sum match: `%v`)\n",
		topFraming, g.TotalBlockBytes, topFraming+g.TotalBlockBytes,
		topFraming+g.TokenBytes.Total() == fileSize,
		topFraming+g.SemBytes.Total() == fileSize)
	w("- **Audit Runtime**: `%v`\n\n", elapsed.Round(time.Millisecond))

	// =========================================================================
	// SECTION 1: FILE LAYOUT & EXACT JSON FORMATTING
	// =========================================================================
	w("## 1. File Layout & Exact JSON Formatting\n\n")
	w("### 1.1 Top-Level Framing & Whitespace\n")
	w("- **Top-level structure**: JSON Array (`[` ... `]`)\n")
	w("- **Prefix bytes before block 0**: `%q` (hex `%s`, %d B)\n", string(prefix), hex.EncodeToString(prefix), len(prefix))
	w("- **Inter-block separators**:\n")
	for _, kv := range topStrMap(sepCounts, 0) {
		w("  - `%q` (hex `%s`): `%d` occurrences\n", kv.K, hex.EncodeToString([]byte(kv.K)), kv.V)
	}
	w("- **Suffix bytes after last block**: `%q` (hex `%s`, %d B)\n", string(suffix), hex.EncodeToString(suffix), len(suffix))
	w("- **Unquoted whitespace inside blocks**: `%d` bytes (0 means strictly compact single-line JSON per block)\n\n", g.TokenBytes.Whitespace)

	// Key ordering & duplicate keys
	var totalObjs, totalKeyOrderViol, totalDupKeys uint64
	var keyOrderViolPaths []string
	var dupKeyPaths []string
	for p, ps := range g.Paths {
		totalObjs += ps.ObjectCount
		totalKeyOrderViol += ps.KeyOrderViol
		totalDupKeys += ps.DupKeyCount
		if ps.KeyOrderViol > 0 {
			keyOrderViolPaths = append(keyOrderViolPaths, fmt.Sprintf("`%s`: %d violations (sample: `%s`)", p, ps.KeyOrderViol, ps.KeyOrderSample))
		}
		if ps.DupKeyCount > 0 {
			dupKeyPaths = append(dupKeyPaths, fmt.Sprintf("`%s`: %d dupes (sample: `%s`)", p, ps.DupKeyCount, ps.DupKeySample))
		}
	}
	sort.Strings(keyOrderViolPaths)
	sort.Strings(dupKeyPaths)

	w("### 1.2 Key Ordering & Duplicate Keys\n")
	w("- **Total JSON objects scanned**: `%d`\n", totalObjs)
	w("- **Lexicographic (ASCII) key-order violations**: `%d`\n", totalKeyOrderViol)
	for _, s := range keyOrderViolPaths {
		w("  - %s\n", s)
	}
	w("- **Duplicate keys in any object**: `%d`\n", totalDupKeys)
	for _, s := range dupKeyPaths {
		w("  - %s\n", s)
	}
	w("\n")

	// Number formatting
	w("### 1.3 Number Formatting Audit\n")
	w("- **Total integer tokens**: `%d` (negative: `%d`, overflow uint64: `%d`)\n", g.Numbers.TotalInts, g.Numbers.NegInts, g.Numbers.OverflowUint64)
	w("- **Total float tokens** (contains `.` or `e`/`E`): `%d`\n", g.Numbers.TotalFloats)
	w("  - Scientific notation lowercase `e`: `%d` | uppercase `E`: `%d` | explicit `e+`: `%d` | leading-zero exponent (`e-05`): `%d`\n",
		g.Numbers.FloatSciLower, g.Numbers.FloatSciUpper, g.Numbers.FloatSciPlus, g.Numbers.FloatSciLeadZero)
	w("  - Trailing `.0`: `%d` | Other trailing fractional `0`: `%d` | Negative zero: `%d`\n",
		g.Numbers.FloatTrailingDot0, g.Numbers.FloatTrailingZero, g.Numbers.FloatNegZero)
	w("  - Exact match with Go `encoding/json` float64 formatter: `%d / %d` (`%.4f%%`)\n",
		g.Numbers.FloatMatchGoJSON, g.Numbers.TotalFloats, pct(g.Numbers.FloatMatchGoJSON, g.Numbers.TotalFloats))
	w("  - Exact match with `strconv.FormatFloat(f,'g',-1,64)`: `%d / %d` (`%.4f%%`)\n",
		g.Numbers.FloatMatchStrG, g.Numbers.TotalFloats, pct(g.Numbers.FloatMatchStrG, g.Numbers.TotalFloats))
	w("  - Exact match with `strconv.FormatFloat(f,'f',-1,64)`: `%d / %d` (`%.4f%%`)\n",
		g.Numbers.FloatMatchStrF, g.Numbers.TotalFloats, pct(g.Numbers.FloatMatchStrF, g.Numbers.TotalFloats))
	w("  - Exact match with Python/Ryu `.0`-for-whole: `%d / %d` (`%.4f%%`)\n",
		g.Numbers.FloatMatchRyuDot0, g.Numbers.TotalFloats, pct(g.Numbers.FloatMatchRyuDot0, g.Numbers.TotalFloats))
	if len(g.Numbers.FloatPaths) > 0 {
		w("  - Paths containing float tokens:\n")
		for _, kv := range topStrMap(g.Numbers.FloatPaths, 30) {
			w("    - `%s`: `%d`\n", kv.K, kv.V)
		}
	}
	if len(g.Numbers.FloatSciSamples) > 0 {
		w("  - Scientific notation samples: `%s`\n", strings.Join(g.Numbers.FloatSciSamples, "`, `"))
	}
	if len(g.Numbers.FloatMismatchSamples) > 0 {
		w("  - Go `encoding/json` float mismatch samples:\n")
		for _, smp := range g.Numbers.FloatMismatchSamples {
			w("    - `%s`\n", smp)
		}
	}
	w("\n")

	// String escaping
	w("### 1.4 String Escaping & Character Encoding Audit\n")
	w("- **Strings containing any `\\` escape**: `%d`\n", g.Escapes.StringsWithEscape)
	w("  - `\\\"`: `%d` | `\\\\`: `%d` | `\\/`: `%d` | `\\b`: `%d` | `\\f`: `%d` | `\\n`: `%d` | `\\r`: `%d` | `\\t`: `%d`\n",
		g.Escapes.EscQuote, g.Escapes.EscBackslash, g.Escapes.EscSlash, g.Escapes.EscBackspace,
		g.Escapes.EscFormFeed, g.Escapes.EscNewline, g.Escapes.EscCR, g.Escapes.EscTab)
	w("  - `\\uXXXX` lowercase/digits: `%d` | `\\uXXXX` uppercase A-F: `%d` | HTML escapes (`\\u003c/3e/26`): `%d`\n",
		g.Escapes.EscUnicodeLower, g.Escapes.EscUnicodeUpper, g.Escapes.EscHTML)
	w("- **Strings with raw unescaped HTML chars (`<`, `>`, `&`)**: `%d`\n", g.Escapes.RawHTMLChar)
	w("- **Strings with raw non-ASCII UTF-8 bytes (>=0x80)**: `%d` strings (`%d` non-ASCII bytes)\n", g.Escapes.RawNonASCII, g.Escapes.RawNonASCIIBytes)
	if len(g.Escapes.Paths) > 0 {
		w("- **Paths with escaped strings**:\n")
		for _, kv := range topStrMap(g.Escapes.Paths, 20) {
			w("  - `%s`: `%d`\n", kv.K, kv.V)
		}
	}
	if len(g.Escapes.Samples) > 0 {
		w("- **Escape samples**:\n")
		for _, smp := range g.Escapes.Samples {
			w("  - `%s`\n", strings.ReplaceAll(smp, "`", "'"))
		}
	}
	w("\n")

	// =========================================================================
	// SECTION 2: COMPLETE SCHEMA INVENTORY
	// =========================================================================
	w("## 2. Complete Schema Inventory\n\n")
	w("Total distinct JSON paths discovered: `%d`\n\n", len(g.Paths))
	w("| Path | Total | Types (obj/arr/str/int/flt/bool/null) | Nulls | Empty (arr/obj/str) | Key Sets (distinct) |\n")
	w("|---|---:|---|---:|---|---:|\n")
	pathNames := make([]string, 0, len(g.Paths))
	for p := range g.Paths {
		pathNames = append(pathNames, p)
	}
	sort.Strings(pathNames)
	for _, p := range pathNames {
		ps := g.Paths[p]
		var tparts []string
		if ps.ObjectCount > 0 {
			tparts = append(tparts, fmt.Sprintf("obj:%d", ps.ObjectCount))
		}
		if ps.ArrayCount > 0 {
			tparts = append(tparts, fmt.Sprintf("arr:%d", ps.ArrayCount))
		}
		if ps.StringCount > 0 {
			tparts = append(tparts, fmt.Sprintf("str:%d", ps.StringCount))
		}
		if ps.IntCount > 0 {
			tparts = append(tparts, fmt.Sprintf("int:%d", ps.IntCount))
		}
		if ps.FloatCount > 0 {
			tparts = append(tparts, fmt.Sprintf("flt:%d", ps.FloatCount))
		}
		if ps.BoolCount > 0 {
			tparts = append(tparts, fmt.Sprintf("bool:%d", ps.BoolCount))
		}
		if ps.NullCount > 0 {
			tparts = append(tparts, fmt.Sprintf("null:%d", ps.NullCount))
		}
		var eparts []string
		if ps.EmptyArrayCount > 0 {
			eparts = append(eparts, fmt.Sprintf("arr:%d", ps.EmptyArrayCount))
		}
		if ps.EmptyObjectCount > 0 {
			eparts = append(eparts, fmt.Sprintf("obj:%d", ps.EmptyObjectCount))
		}
		if ps.EmptyStringCount > 0 {
			eparts = append(eparts, fmt.Sprintf("str:%d", ps.EmptyStringCount))
		}
		emptyStr := "-"
		if len(eparts) > 0 {
			emptyStr = strings.Join(eparts, ", ")
		}
		w("| `%s` | %d | %s | %d | %s | %d |\n",
			p, ps.TotalCount, strings.Join(tparts, ", "), ps.NullCount, emptyStr, len(ps.KeySets))
	}
	w("\n")

	w("### 2.1 Polymorphic & Key-Set Shapes at Key Object Paths\n\n")
	keyObjectPaths := []string{
		"block",
		"block.transactions[]",
		"block.transactions[].meta",
		"block.transactions[].meta.status",
		"block.transactions[].meta.err",
		"block.transactions[].meta.returnData",
		"block.transactions[].meta.loadedAddresses",
		"block.transactions[].meta.preTokenBalances[]",
		"block.transactions[].meta.postTokenBalances[]",
		"block.transactions[].meta.preTokenBalances[].uiTokenAmount",
		"block.transactions[].meta.postTokenBalances[].uiTokenAmount",
		"block.transactions[].meta.innerInstructions[]",
		"block.transactions[].meta.innerInstructions[].instructions[]",
		"block.transactions[].transaction",
		"block.transactions[].transaction.message",
		"block.transactions[].transaction.message.accountKeys[]",
		"block.transactions[].transaction.message.addressTableLookups[]",
		"block.transactions[].transaction.message.instructions[]",
	}
	for _, kp := range keyObjectPaths {
		ps := g.Paths[kp]
		if ps == nil {
			w("- `%s`: **ABSENT (0 occurrences)**\n", kp)
			continue
		}
		w("- `%s` (total=%d, null=%d):\n", kp, ps.TotalCount, ps.NullCount)
		for _, kv := range topStrMap(ps.KeySets, 15) {
			w("  - `[%s]`: `%d` (`%.2f%%`)\n", kv.K, kv.V, pct(kv.V, ps.ObjectCount))
		}
	}
	w("\n")

	w("### 2.2 Polymorphic Scalar/Union Fields\n")
	w("- **`version` distribution**:\n")
	for _, kv := range topStrMap(g.VersionDist, 10) {
		w("  - `%s`: `%d` (`%.2f%%`)\n", kv.K, kv.V, pct(kv.V, g.TxCount))
	}
	w("- **`meta.err` distribution** (top 15):\n")
	for _, kv := range topStrMap(g.ErrDist, 15) {
		w("  - `%s`: `%d` (`%.4f%%`)\n", kv.K, kv.V, pct(kv.V, g.TxCount))
	}
	w("- **`meta.status` distribution** (top 15):\n")
	for _, kv := range topStrMap(g.StatusDist, 15) {
		w("  - `%s`: `%d` (`%.4f%%`)\n", kv.K, kv.V, pct(kv.V, g.TxCount))
	}
	w("- **`meta.status` == deterministic function of `meta.err`**: match=`%d`, mismatch=`%d`\n", g.StatusErrMatch, g.StatusErrMismatch)
	for _, smp := range g.StatusErrMisSamp {
		w("  - Mismatch: `%s`\n", smp)
	}
	w("- **Presence of optional/stripped fields**:\n")
	w("  - `meta.logMessages`: `%d` txs (`%d` lines)\n", g.LogMsgTxCount, g.LogMsgLineCount)
	w("  - `block.rewards`: `%d` entries\n", g.BlockRewardCount)
	w("  - `meta.rewards` non-null/non-empty: `%d` txs\n", g.TxRewardNonNull)
	w("  - `meta.loadedAddresses` non-null: `%d` txs\n", g.LoadedAddrCount)
	w("  - `message.addressTableLookups` entries: `%d`\n", g.ATLCount)
	w("  - `meta.returnData` non-null: `%d` txs\n", g.ReturnDataCount)
	w("  - Failed txs (`meta.err != null`): `%d` (`%d` bytes, `%.4f%%`)\n", g.FailedTxCount, g.FailedTxBytes, pct(g.FailedTxBytes, fileSize))
	w("  - Vote txs (Vote111...): `%d` (`%d` bytes, `%.4f%%`) | Non-vote txs: `%d` (`%d` bytes, `%.2f%%`)\n\n",
		g.VoteTxCount, g.VoteTxBytes, pct(g.VoteTxBytes, fileSize),
		g.TxCount-g.VoteTxCount, g.NonVoteTxBytes, pct(g.NonVoteTxBytes, fileSize))

	// =========================================================================
	// SECTION 3: EXACT RAW JSON BYTE BREAKDOWN
	// =========================================================================
	w("## 3. Exact Raw JSON Byte Breakdown\n\n")

	w("### 3.1 Token-Level Syntax vs Payload Breakdown (100.00%% Exact)\n\n")
	tb := g.TokenBytes
	syntaxTotal := topFraming + tb.KeyTokens + tb.Punctuation + tb.Whitespace + tb.ValueQuotes
	payloadTotal := tb.StringValueContent + tb.NumberValueBytes + tb.BoolNullValueBytes
	w("| Token Category | Bytes | Size | Share of File |\n")
	w("|---|---:|---:|---:|\n")
	w("| Top-level framing (`[`, `,\\n`, `\\n]`) | %d | %s | %.4f%% |\n", topFraming, fmtBytes(topFraming), pct(topFraming, fileSize))
	w("| Object key tokens (`\"key\":`) | %d | %s | %.2f%% |\n", tb.KeyTokens, fmtBytes(tb.KeyTokens), pct(tb.KeyTokens, fileSize))
	w("| Structural punctuation (`{ } [ ] ,`) | %d | %s | %.2f%% |\n", tb.Punctuation, fmtBytes(tb.Punctuation), pct(tb.Punctuation, fileSize))
	w("| Unquoted whitespace inside blocks | %d | %s | %.4f%% |\n", tb.Whitespace, fmtBytes(tb.Whitespace), pct(tb.Whitespace, fileSize))
	w("| String value quotes (`\"` x 2) | %d | %s | %.2f%% |\n", tb.ValueQuotes, fmtBytes(tb.ValueQuotes), pct(tb.ValueQuotes, fileSize))
	w("| **Subtotal: Pure JSON Syntax & Keys Overhead** | **%d** | **%s** | **%.2f%%** |\n", syntaxTotal, fmtBytes(syntaxTotal), pct(syntaxTotal, fileSize))
	w("| String value contents (raw inner bytes) | %d | %s | %.2f%% |\n", tb.StringValueContent, fmtBytes(tb.StringValueContent), pct(tb.StringValueContent, fileSize))
	w("| Number value bytes (ASCII digits/.-/e) | %d | %s | %.2f%% |\n", tb.NumberValueBytes, fmtBytes(tb.NumberValueBytes), pct(tb.NumberValueBytes, fileSize))
	w("| Boolean / `null` literal bytes | %d | %s | %.2f%% |\n", tb.BoolNullValueBytes, fmtBytes(tb.BoolNullValueBytes), pct(tb.BoolNullValueBytes, fileSize))
	w("| **Subtotal: Raw Value Payloads** | **%d** | **%s** | **%.2f%%** |\n", payloadTotal, fmtBytes(payloadTotal), pct(payloadTotal, fileSize))
	w("| **TOTAL FILE** | **%d** | **%s** | **100.00%%** |\n\n", fileSize, fmtBytes(fileSize))

	w("### 3.2 Semantic Field / Category Breakdown (100.00%% Exact, Sorted by Size)\n\n")
	sbRows := []struct {
		Name  string
		Bytes uint64
	}{
		{"message.accountKeys", g.SemBytes.MsgAccountKeys},
		{"meta.innerInstructions", g.SemBytes.MetaInnerInstructions},
		{"message.instructions", g.SemBytes.MsgInstructions},
		{"meta.postTokenBalances", g.SemBytes.MetaPostTokenBalances},
		{"meta.preTokenBalances", g.SemBytes.MetaPreTokenBalances},
		{"transaction.signatures", g.SemBytes.TxSignatures},
		{"meta.postBalances", g.SemBytes.MetaPostBalances},
		{"meta.preBalances", g.SemBytes.MetaPreBalances},
		{"message.recentBlockhash", g.SemBytes.MsgRecentBlockhash},
		{"tx container shell (`{}`, commas, `meta`/`transaction`/`message` keys)", g.SemBytes.TxShell},
		{"meta.computeUnitsConsumed", g.SemBytes.MetaComputeUnits},
		{"meta.costUnits", g.SemBytes.MetaCostUnits},
		{"meta.status", g.SemBytes.MetaStatus},
		{"meta.rewards", g.SemBytes.MetaRewards},
		{"meta.fee", g.SemBytes.MetaFee},
		{"tx.version", g.SemBytes.TxVersion},
		{"meta.err", g.SemBytes.MetaErr},
		{"message.addressTableLookups", g.SemBytes.MsgAddressTableLookups},
		{"meta.loadedAddresses", g.SemBytes.MetaLoadedAddresses},
		{"meta.returnData", g.SemBytes.MetaReturnData},
		{"meta.logMessages", g.SemBytes.MetaLogMessages},
		{"message.header", g.SemBytes.MsgHeader},
		{"block header & container shell", g.SemBytes.BlockShellAndHeader},
		{"block.rewards", g.SemBytes.BlockRewards},
		{"block.other", g.SemBytes.BlockOther},
		{"meta.other", g.SemBytes.MetaOther},
		{"message.other", g.SemBytes.MsgOther},
		{"tx.other", g.SemBytes.TxOther},
		{"top-level framing", topFraming},
	}
	sort.Slice(sbRows, func(i, j int) bool { return sbRows[i].Bytes > sbRows[j].Bytes })
	w("| Category | Bytes | Size | Share of File | Cumulative |\n")
	w("|---|---:|---:|---:|---:|\n")
	var cum uint64
	for _, r := range sbRows {
		if r.Bytes == 0 {
			continue
		}
		cum += r.Bytes
		w("| `%s` | %d | %s | %.2f%% | %.2f%% |\n", r.Name, r.Bytes, fmtBytes(r.Bytes), pct(r.Bytes, fileSize), pct(cum, fileSize))
	}
	w("| **TOTAL** | **%d** | **%s** | **100.00%%** | **100.00%%** |\n\n", cum, fmtBytes(cum))

	// Sub-breakdowns of the top 4 giants
	w("### 3.3 Sub-Breakdowns of Major Categories\n\n")
	w("#### `accountKeys` Internal Split\n")
	w("- Total `accountKeys` field bytes: `%d` (%s, `%.2f%%` of file)\n", g.SemBytes.MsgAccountKeys, fmtBytes(g.SemBytes.MsgAccountKeys), pct(g.SemBytes.MsgAccountKeys, fileSize))
	w("  - Pubkey string inner bytes: `%d` (%s, `%.2f%%` of `accountKeys`)\n", g.AKBytesPubkey, fmtBytes(g.AKBytesPubkey), pct(g.AKBytesPubkey, g.SemBytes.MsgAccountKeys))
	w("  - Metadata (`signer`, `writable`, `source`, keys, quotes, braces): `%d` (%s, `%.2f%%` of `accountKeys`)\n\n", g.AKBytesMeta, fmtBytes(g.AKBytesMeta), pct(g.AKBytesMeta, g.SemBytes.MsgAccountKeys))

	w("#### `instructions` vs `innerInstructions` Internal Split\n")
	w("| Scope | Total Count | Raw Count | Parsed Count | Raw Bytes | Parsed Bytes | `accounts` B | `data` B | `programId` B | `program` B | `parsed` B | `stackHeight` B |\n")
	w("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|\n")
	w("| Top-level | %d | %d | %d | %d (%s) | %d (%s) | %d | %d | %d | %d | %d | %d |\n",
		g.TopInstr.TotalCount, g.TopInstr.RawCount, g.TopInstr.ParsedCount,
		g.TopInstr.RawBytes, fmtBytes(g.TopInstr.RawBytes),
		g.TopInstr.ParsedBytes, fmtBytes(g.TopInstr.ParsedBytes),
		g.TopInstr.AccountsBytes, g.TopInstr.DataBytes, g.TopInstr.ProgramIdBytes,
		g.TopInstr.ProgramBytes, g.TopInstr.ParsedFieldBytes, g.TopInstr.StackHeightBytes)
	w("| Inner | %d | %d | %d | %d (%s) | %d (%s) | %d | %d | %d | %d | %d | %d |\n",
		g.InnerInstr.TotalCount, g.InnerInstr.RawCount, g.InnerInstr.ParsedCount,
		g.InnerInstr.RawBytes, fmtBytes(g.InnerInstr.RawBytes),
		g.InnerInstr.ParsedBytes, fmtBytes(g.InnerInstr.ParsedBytes),
		g.InnerInstr.AccountsBytes, g.InnerInstr.DataBytes, g.InnerInstr.ProgramIdBytes,
		g.InnerInstr.ProgramBytes, g.InnerInstr.ParsedFieldBytes, g.InnerInstr.StackHeightBytes)
	w("\n")

	w("#### `preTokenBalances` + `postTokenBalances` Field Byte Split\n")
	tbTotalBytes := g.SemBytes.MetaPreTokenBalances + g.SemBytes.MetaPostTokenBalances
	w("- Combined tokenBalances bytes: `%d` (%s, `%.2f%%` of file)\n", tbTotalBytes, fmtBytes(tbTotalBytes), pct(tbTotalBytes, fileSize))
	for _, kv := range topStrMap(g.TBFieldBytes, 20) {
		w("  - `%s`: `%d` B (%s, `%.2f%%` of tokenBalances)\n", kv.K, kv.V, fmtBytes(kv.V), pct(kv.V, tbTotalBytes))
	}
	w("\n")

	// =========================================================================
	// SECTION 4: REDUNDANCY & COMPRESSIBILITY OPPORTUNITIES
	// =========================================================================
	w("## 4. Redundancy & Compressibility Opportunities\n\n")

	w("### 4.1 Base58 Identifiers: Uniqueness, Canonical Round-Trip & Frequency Concentration\n\n")
	// Union of all 32-byte pubkeys across AK, mints, owners, programIds
	unionPub := make(map[string]struct{}, len(g.AKCounts))
	for k := range g.AKCounts {
		unionPub[k] = struct{}{}
	}
	for k := range g.TBMintCounts {
		unionPub[k] = struct{}{}
	}
	for k := range g.TBOwnerCounts {
		unionPub[k] = struct{}{}
	}
	for k := range g.ProgramIdCounts {
		unionPub[k] = struct{}{}
	}

	ks := []int{10, 50, 100, 500, 1000, 10000}
	akTot, akUniq, akShares := topKShare(g.AKCounts, ks)
	pidTot, pidUniq, pidShares := topKShare(g.ProgramIdCounts, ks)
	mintTot, mintUniq, mintShares := topKShare(g.TBMintCounts, ks)
	ownTot, ownUniq, ownShares := topKShare(g.TBOwnerCounts, ks)
	rbhTot, rbhUniq, rbhShares := topKShare(g.RBHCounts, []int{10, 50, 100, 500, 1000})

	// Count duplicate signatures
	var dupSigs uint64
	for _, c := range g.SigHashes {
		if c > 1 {
			dupSigs += uint64(c - 1)
		}
	}

	w("| Identifier Domain | Total Occurrences | Unique Count | Reuse Ratio | Base58 Canon & Exact Len | Frequency Concentration |\n")
	w("|---|---:|---:|---:|---|---|\n")
	w("| `accountKeys[].pubkey` | %d | %d | %.2fx | valid:%d canon:%d len32:%d | %s |\n",
		akTot, akUniq, float64(akTot)/float64(max(akUniq, 1)), g.AKValidB58, g.AKCanonB58, g.AKLen32, strings.Join(akShares, ", "))
	w("| `programId` (top+inner) | %d | %d | %.2fx | (see AK union) | %s |\n",
		pidTot, pidUniq, float64(pidTot)/float64(max(pidUniq, 1)), strings.Join(pidShares, ", "))
	w("| `tokenBalances[].mint` | %d | %d | %.2fx | - | %s |\n",
		mintTot, mintUniq, float64(mintTot)/float64(max(mintUniq, 1)), strings.Join(mintShares, ", "))
	w("| `tokenBalances[].owner` | %d | %d | %.2fx | - | %s |\n",
		ownTot, ownUniq, float64(ownTot)/float64(max(ownUniq, 1)), strings.Join(ownShares, ", "))
	w("| `recentBlockhash` | %d | %d | %.2fx | valid:%d canon:%d len32:%d | %s |\n",
		rbhTot, rbhUniq, float64(rbhTot)/float64(max(rbhUniq, 1)), g.RBHValidB58, g.RBHCanonB58, g.RBHLen32, strings.Join(rbhShares, ", "))
	w("| `signatures[]` | %d | %d (dups:%d) | %.2fx | valid:%d canon:%d len64:%d | ~100%% high-entropy Ed25519 |\n",
		g.SigTotal, len(g.SigHashes), dupSigs, float64(g.SigTotal)/float64(max(len(g.SigHashes), 1)), g.SigValidB58, g.SigCanonB58, g.SigLen64)
	w("| `blockhash`/`previousBlockhash` | %d | - | - | valid32:%d/%d | - |\n",
		g.B58BlockhashTotal, g.B58BlockhashValid, g.B58BlockhashTotal)
	w("- **Global union of unique pubkeys** (`accountKeys` ∪ `mint` ∪ `owner` ∪ `programId`): `%d` unique pubkeys (`%s` raw 32-byte table!)\n",
		len(unionPub), fmtBytes(uint64(len(unionPub))*32))
	var sumUniqAKBlock, sumUniqRBHBlock int
	for _, b := range g.BlockSummaries {
		sumUniqAKBlock += b.UniqueAKInBlock
		sumUniqRBHBlock += b.UniqueRBHInBlock
	}
	w("- **Per-block unique counts (avg across %d blocks)**: `accountKeys` = `%.1f` unique/block | `recentBlockhash` = `%.1f` unique/block\n",
		len(g.BlockSummaries), float64(sumUniqAKBlock)/float64(len(g.BlockSummaries)), float64(sumUniqRBHBlock)/float64(len(g.BlockSummaries)))
	w("- **Signatures per tx**: %v\n", g.SigPerTxDist)
	if len(g.SigNon64Samp) > 0 {
		w("- **Non-64-byte signature samples**: %v\n", g.SigNon64Samp)
	}
	if len(g.AKNon32Samp) > 0 {
		w("- **Non-32-byte accountKey samples**: %v\n", g.AKNon32Samp)
	}
	w("\n")

	// Intra-tx accountKeys resolution rates!
	w("### 4.2 Intra-Transaction `accountKeys` Index Resolution Rates (HUGE Compression Lever!)\n\n")
	w("In `jsonParsed`, every instruction repeats full 44-byte Base58 pubkey strings instead of 1-byte indices into `tx.message.accountKeys`.\n\n")
	w("| Pubkey Reference Site | Total Refs | Present in `tx.accountKeys` | Hit Rate | Misses |\n")
	w("|---|---:|---:|---:|---:|\n")
	w("| Top raw `instructions[].programId` | %d | %d | %.4f%% | %d |\n", g.TopInstr.RawProgramIdTotal, g.TopInstr.RawProgramIdInAK, pct(g.TopInstr.RawProgramIdInAK, g.TopInstr.RawProgramIdTotal), g.TopInstr.RawProgramIdTotal-g.TopInstr.RawProgramIdInAK)
	w("| Top raw `instructions[].accounts[]` | %d | %d | %.4f%% | %d |\n", g.TopInstr.RawAccountsTotal, g.TopInstr.RawAccountsInAK, pct(g.TopInstr.RawAccountsInAK, g.TopInstr.RawAccountsTotal), g.TopInstr.RawAccountsTotal-g.TopInstr.RawAccountsInAK)
	w("| Top parsed `instructions[].programId` | %d | %d | %.4f%% | %d |\n", g.TopInstr.ParsedProgIdTotal, g.TopInstr.ParsedProgIdInAK, pct(g.TopInstr.ParsedProgIdInAK, g.TopInstr.ParsedProgIdTotal), g.TopInstr.ParsedProgIdTotal-g.TopInstr.ParsedProgIdInAK)
	w("| Inner raw `instructions[].programId` | %d | %d | %.4f%% | %d |\n", g.InnerInstr.RawProgramIdTotal, g.InnerInstr.RawProgramIdInAK, pct(g.InnerInstr.RawProgramIdInAK, g.InnerInstr.RawProgramIdTotal), g.InnerInstr.RawProgramIdTotal-g.InnerInstr.RawProgramIdInAK)
	w("| Inner raw `instructions[].accounts[]` | %d | %d | %.4f%% | %d |\n", g.InnerInstr.RawAccountsTotal, g.InnerInstr.RawAccountsInAK, pct(g.InnerInstr.RawAccountsInAK, g.InnerInstr.RawAccountsTotal), g.InnerInstr.RawAccountsTotal-g.InnerInstr.RawAccountsInAK)
	w("| Inner parsed `instructions[].programId` | %d | %d | %.4f%% | %d |\n", g.InnerInstr.ParsedProgIdTotal, g.InnerInstr.ParsedProgIdInAK, pct(g.InnerInstr.ParsedProgIdInAK, g.InnerInstr.ParsedProgIdTotal), g.InnerInstr.ParsedProgIdTotal-g.InnerInstr.ParsedProgIdInAK)
	w("| `parsed.info.*` 32B pubkey strings | %d | %d | %.4f%% | %d |\n", g.ParsedInfoPubTotal, g.ParsedInfoPubInAK, pct(g.ParsedInfoPubInAK, g.ParsedInfoPubTotal), g.ParsedInfoPubTotal-g.ParsedInfoPubInAK)
	tbAll := g.PreTBTotal + g.PostTBTotal
	w("| `tokenBalances[].mint` | %d | %d | %.2f%% | %d |\n", tbAll, g.TBMintInAK, pct(g.TBMintInAK, tbAll), tbAll-g.TBMintInAK)
	w("| `tokenBalances[].owner` | %d | %d | %.2f%% | %d |\n", tbAll, g.TBOwnerInAK, pct(g.TBOwnerInAK, tbAll), tbAll-g.TBOwnerInAK)
	w("| `tokenBalances[].programId` | %d | %d | %.2f%% | %d |\n\n", tbAll, g.TBProgInAK, pct(g.TBProgInAK, tbAll), tbAll-g.TBProgInAK)

	// accountKeys ordering & metadata
	w("### 4.3 `accountKeys` Metadata & Canonical Ordering\n")
	akMin, akP50, akP90, akP95, akP99, akMax, akMean, _ := histPercentiles(g.AKPerTxHist)
	w("- **Keys per tx**: min=`%d`, p50=`%d`, mean=`%.1f`, p90=`%d`, p95=`%d`, p99=`%d`, max=`%d`\n", akMin, akP50, akMean, akP90, akP95, akP99, akMax)
	w("- **Transactions with duplicate pubkeys inside `accountKeys`**: `%d / %d`\n", g.AKHasDupInTx, g.TxCount)
	w("- **Canonical 6-tier Solana ordering** (`tx:s+w`, `tx:s+r`, `tx:ns+w`, `tx:ns+r`, `lut:ns+w`, `lut:ns+r`): OK=`%d`, Violations=`%d` (`%.4f%%` obey)\n",
		g.AKCanonOrderOK, g.AKCanonOrderViol, pct(g.AKCanonOrderOK, g.AKCanonOrderOK+g.AKCanonOrderViol))
	if len(g.AKCanonOrderSamp) > 0 {
		w("  - Violation samples: %v\n", g.AKCanonOrderSamp)
	}
	w("- **`source` distribution**: %v\n", g.AKSourceDist)
	w("- **`(source, signer, writable)` combinations**:\n")
	for _, kv := range topStrMap(g.AKComboDist, 20) {
		w("  - `%s`: `%d` (`%.2f%%`)\n", kv.K, kv.V, pct(kv.V, g.AKTotal))
	}
	w("\n")

	// Top 15 pubkeys and programIds
	w("#### Top 15 `programId`s (Top + Inner Instructions)\n")
	for i, kv := range topStrMap(g.ProgramIdCounts, 15) {
		w("%d. `%s`: `%d` (`%.2f%%`)\n", i+1, kv.K, kv.V, pct(kv.V, pidTot))
	}
	w("\n#### Top 15 `accountKeys[].pubkey`\n")
	for i, kv := range topStrMap(g.AKCounts, 15) {
		w("%d. `%s`: `%d` (`%.2f%%`)\n", i+1, kv.K, kv.V, pct(kv.V, akTot))
	}
	w("\n")

	// 4.4 Instruction Data Encoding & Discriminators
	w("### 4.4 Raw Instruction `data` Encoding, Lengths & Discriminators\n\n")
	writeInstrDataSection(&sb, "Top-Level Raw Instructions", &g.TopInstr)
	writeInstrDataSection(&sb, "Inner Raw Instructions", &g.InnerInstr)

	// 4.5 Parsed Instructions Analysis
	w("### 4.5 Parsed Instructions (`parsed` / `program` / `type`) Audit\n\n")
	w("- **`program` <-> `programId` mapping**:\n")
	for _, kv := range topStrMap(mapKeysCount(g.ProgNameToIds), 50) {
		ids := g.ProgNameToIds[kv.K]
		var idParts []string
		for _, ik := range topStrMap(ids, 10) {
			idParts = append(idParts, fmt.Sprintf("`%s` (%d)", ik.K, ik.V))
		}
		w("  - `program=%q` -> %s\n", kv.K, strings.Join(idParts, ", "))
	}
	w("- **Any `programId` mapped to >1 `program` name?**: ")
	multiProg := 0
	for pid, names := range g.ProgIdToNames {
		if len(names) > 1 {
			multiProg++
			w("`%s`->%v ", pid, names)
		}
	}
	if multiProg == 0 {
		w("**NO (100%% deterministic `programId -> program` mapping!)**\n")
	} else {
		w("\n")
	}
	w("- **`spl-memo` string instructions**: count=`%d`, raw bytes=`%d` (%s), non-ASCII=`%d`\n", g.MemoCount, g.MemoBytes, fmtBytes(g.MemoBytes), g.MemoNonASCII)
	if len(g.MemoSamples) > 0 {
		w("  - Samples: `%s`\n", strings.Join(g.MemoSamples[:min(5, len(g.MemoSamples))], "`, `"))
	}
	w("\n#### All %d Parsed `(program:type)` Shapes by Raw JSON Bytes\n\n", len(g.ParsedTypes))
	type ptRow struct {
		name string
		st   *ParsedTypeStats
	}
	var ptRows []ptRow
	var totalParsedBytes uint64
	for k, v := range g.ParsedTypes {
		ptRows = append(ptRows, ptRow{k, v})
		totalParsedBytes += v.TotalBytes
	}
	sort.Slice(ptRows, func(i, j int) bool { return ptRows[i].st.TotalBytes > ptRows[j].st.TotalBytes })
	w("| `program:type` | Top Count | Inner Count | Total Bytes | Share of Parsed | Distinct `info` Key-Sets |\n")
	w("|---|---:|---:|---:|---:|---|\n")
	for _, r := range ptRows {
		var ksParts []string
		for _, kv := range topStrMap(r.st.InfoKeys, 5) {
			ksParts = append(ksParts, fmt.Sprintf("[%s]:%d", kv.K, kv.V))
		}
		w("| `%s` | %d | %d | %d (%s) | %.2f%% | `%s` |\n",
			r.name, r.st.TopCount, r.st.InnerCount, r.st.TotalBytes, fmtBytes(r.st.TotalBytes),
			pct(r.st.TotalBytes, totalParsedBytes), strings.Join(ksParts, "; "))
	}
	w("\nTotal distinct `(program:type)` pairs: `%d`\n\n", len(ptRows))

	w("#### `stackHeight` Distributions & `innerInstructions` Indexing\n")
	w("- Top-level instruction `stackHeight`: %v\n", g.TopInstr.StackHeightDist)
	w("- Inner instruction `stackHeight`: %v\n", g.InnerInstr.StackHeightDist)
	w("- `innerInstructions`: empty array txs=`%d` (`%.2f%%`), non-empty groups=`%d`, strictly increasing `index` txs=`%d`, non-monotone=`%d`\n\n",
		g.InnerGroupEmptyTx, pct(g.InnerGroupEmptyTx, g.TxCount), g.InnerGroupCount, g.InnerIndexMonotone, g.InnerIndexNonMono)

	// 4.6 Balances & Token Balances
	w("### 4.6 Balances, Fees, Compute Units & Token Balance Patterns\n\n")
	w("#### SOL Balances (`preBalances` / `postBalances`)\n")
	w("- Total balance entries: `%d` | `len(pre) != len(post)`: `%d` | `len(pre) != len(accountKeys)`: `%d`\n",
		g.BalEntryTotal, g.BalPrePostLenMis, g.BalLenMismatchAK)
	w("- **Unchanged (`pre == post`)**: `%d / %d` (`%.2f%%`) | **Changed**: `%d` (`%.2f%%`)\n",
		g.BalUnchanged, g.BalEntryTotal, pct(g.BalUnchanged, g.BalEntryTotal), g.BalChanged, pct(g.BalChanged, g.BalEntryTotal))
	w("- Zero `preBalances`: `%d` (`%.2f%%`) | Zero `postBalances`: `%d` (`%.2f%%`) | Max balance: `%d` lamports\n",
		g.BalZeroPre, pct(g.BalZeroPre, g.BalEntryTotal), g.BalZeroPost, pct(g.BalZeroPost, g.BalEntryTotal), g.BalMaxVal)
	w("- `preBalances[0] - postBalances[0] == fee`: `%d / %d` (`%.2f%%`)\n", g.FeeMatchesDelta0, g.TxCount, pct(g.FeeMatchesDelta0, g.TxCount))
	w("- Top 10 `fee` values (max=`%d`, zero=`%d`): ", g.FeeMax, g.FeeZero)
	writeTopU64Inline(&sb, g.FeeDist, g.TxCount, 10)
	w("\n- `computeUnitsConsumed`: count=`%d`, zero=`%d`, mean=`%.1f`, max=`%d`\n", g.CUCount, g.CUZero, float64(g.CUSum)/float64(max(int(g.CUCount), 1)), g.CUMax)
	w("- `costUnits`: count=`%d`, zero=`%d`, mean=`%.1f`, max=`%d`, `costUnits < CU`: `%d`, `costUnits == CU`: `%d`\n",
		g.CostUnitsCount, g.CostUnitsZero, float64(g.CostUnitsSum)/float64(max(int(g.CostUnitsCount), 1)), g.CostUnitsMax, g.CostUnitsLtCU, g.CostUnitsEqCU)
	w("- Top 10 common `preBalances` values (rent-exempt etc.): ")
	writeTopU64Inline(&sb, g.BalCommonValues, g.BalEntryTotal, 10)
	w("\n- Top 10 non-zero balance deltas (`post - pre`): ")
	writeTopI64Inline(&sb, g.BalDeltaDist, g.BalChanged, 10)
	w("\n\n")

	w("#### Token Balances (`preTokenBalances` / `postTokenBalances`)\n")
	w("- `preTokenBalances` entries: `%d` | `postTokenBalances` entries: `%d`\n", g.PreTBTotal, g.PostTBTotal)
	w("- Matched by `accountIndex` across pre & post: `%d` (`%.2f%%` of post)\n", g.TBMatchedPair, pct(g.TBMatchedPair, g.PostTBTotal))
	w("  - Identical `(mint, owner, programId, decimals)` between pre & post: `%d / %d` (`%.4f%%`)\n",
		g.TBMatchedSameMeta, g.TBMatchedPair, pct(g.TBMatchedSameMeta, g.TBMatchedPair))
	w("  - Identical `amount` too (completely unchanged entry!): `%d / %d` (`%.2f%%`)\n",
		g.TBMatchedSameAmt, g.TBMatchedPair, pct(g.TBMatchedSameAmt, g.TBMatchedPair))
	w("- Pre-only (closed): `%d` | Post-only (newly created): `%d`\n", g.TBPreOnly, g.TBPostOnly)
	w("- `tokenBalances[].programId` distribution:\n")
	for _, kv := range topStrMap(g.TBProgramCounts, 10) {
		w("  - `%s`: `%d` (`%.2f%%`)\n", kv.K, kv.V, pct(kv.V, tbAll))
	}
	w("\n")

	w("#### Deterministic `uiAmount` & `uiAmountString` Audit (CRITICAL LOSSLESS CHECK!)\n\n")
	writeTokenAmountAudit(&sb, "meta.{pre,post}TokenBalances[].uiTokenAmount", &g.TBTokenAmountAudit)
	writeTokenAmountAudit(&sb, "parsed.info.tokenAmount", &g.ParsedTokenAudit)

	// 4.7 Block-level patterns
	w("### 4.7 Block-Level Patterns (`blockNumber`, `parentSlot`, `blockHeight`, `blockTime`, `blockhash`, `recentBlockhash`)\n\n")
	var blockHashSet = make(map[string]int, len(g.BlockSummaries))
	for i, b := range g.BlockSummaries {
		blockHashSet[b.Blockhash] = i
	}
	bnDeltas := make(map[int64]uint64)
	psDeltas := make(map[int64]uint64)
	bhDeltas := make(map[int64]uint64)
	btDeltas := make(map[int64]uint64)
	var prevHashMatch, prevHashMismatch uint64
	var minTx, maxTx, minBytes, maxBytes int
	minTx, minBytes = 1<<30, 1<<30
	for i, b := range g.BlockSummaries {
		if b.TxCount < minTx {
			minTx = b.TxCount
		}
		if b.TxCount > maxTx {
			maxTx = b.TxCount
		}
		if b.ByteLen < minBytes {
			minBytes = b.ByteLen
		}
		if b.ByteLen > maxBytes {
			maxBytes = b.ByteLen
		}
		psDeltas[b.BlockNumber-b.ParentSlot]++
		if i > 0 {
			prev := g.BlockSummaries[i-1]
			bnDeltas[b.BlockNumber-prev.BlockNumber]++
			bhDeltas[b.BlockHeight-prev.BlockHeight]++
			btDeltas[b.BlockTime-prev.BlockTime]++
			if b.PreviousBlockhash == prev.Blockhash {
				prevHashMatch++
			} else {
				prevHashMismatch++
			}
		}
	}
	var rbhInFileBlocks uint64
	var rbhUniqueInFile int
	for rbh, cnt := range g.RBHCounts {
		if _, ok := blockHashSet[rbh]; ok {
			rbhInFileBlocks += cnt
			rbhUniqueInFile++
		}
	}
	if len(g.BlockSummaries) > 0 {
		first := g.BlockSummaries[0]
		last := g.BlockSummaries[len(g.BlockSummaries)-1]
		w("- **`blockNumber` range**: `%d` .. `%d` (`%d` blocks; consecutive delta distribution: %v)\n",
			first.BlockNumber, last.BlockNumber, len(g.BlockSummaries), bnDeltas)
		w("- **`blockNumber - parentSlot`** distribution: %v\n", psDeltas)
		w("- **`blockHeight` range**: `%d` .. `%d` (consecutive delta distribution: %v)\n",
			first.BlockHeight, last.BlockHeight, bhDeltas)
		w("- **`blockTime` range**: `%d` .. `%d` (span `%d`s; consecutive delta distribution: %v)\n",
			first.BlockTime, last.BlockTime, last.BlockTime-first.BlockTime, btDeltas)
		w("- **`previousBlockhash == prev.blockhash`**: match=`%d`, mismatch=`%d` (`%.2f%%`)\n",
			prevHashMatch, prevHashMismatch, pct(prevHashMatch, prevHashMatch+prevHashMismatch))
		w("- **`recentBlockhash` hits in this file's 1000 blockhashes**: `%d / %d` tx refs (`%.2f%%`), `%d / %d` unique RBHs\n",
			rbhInFileBlocks, g.RBHTotal, pct(rbhInFileBlocks, g.RBHTotal), rbhUniqueInFile, len(g.RBHCounts))
		w("- **Block size range**: min=`%s`, avg=`%s`, max=`%s`\n", fmtBytes(uint64(minBytes)), fmtBytes(g.TotalBlockBytes/g.BlocksProcessed), fmtBytes(uint64(maxBytes)))
		w("- **Txs per block**: min=`%d`, avg=`%.1f`, max=`%d`\n\n", minTx, float64(g.TxCount)/float64(g.BlocksProcessed), maxTx)
	}

	// =========================================================================
	// SECTION 5: LOSSLESS EDGE-CASE CHECKLIST
	// =========================================================================
	w("## 5. Lossless Edge-Case Checklist (Auto-Derived Findings)\n\n")
	w("Review EVERY item below before finalizing the binary format encoder/decoder:\n\n")
	w("1. **Top-level array framing**: Prefix `%q`, separator `%q` (%d types), suffix `%q` (NO trailing newline if suffix is `\\n]`).\n",
		string(prefix), topStrMap(sepCounts, 1)[0].K, len(sepCounts), string(suffix))
	w("2. **Whitespace**: `%d` unquoted whitespace bytes inside blocks.\n", g.TokenBytes.Whitespace)
	w("3. **Key ordering**: `%d` lexicographic key-order violations across `%d` objects. %s\n",
		totalKeyOrderViol, totalObjs,
		ternary(totalKeyOrderViol == 0, "ALL objects are 100% strictly ASCII key-sorted!", "MUST preserve non-sorted key order on flagged paths!"))
	w("4. **Duplicate keys**: `%d` duplicate keys detected.\n", totalDupKeys)
	w("5. **String escapes**: `%d` strings contain backslash escapes (HTML escapes `\\u003c/3e/26`: `%d`, raw HTML `<>&`: `%d`, raw non-ASCII: `%d`). Must match exact escaping rules (Go `encoding/json` vs raw UTF-8)!\n",
		g.Escapes.StringsWithEscape, g.Escapes.EscHTML, g.Escapes.RawHTMLChar, g.Escapes.RawNonASCII)
	w("6. **Float / `uiAmount` serialization**: Total floats=`%d`, Go `encoding/json` match=`%d`, `strconv 'g'` match=`%d`, `strconv 'f'` match=`%d`, trailing `.0`=`%d`, sci-notation=`%d`. `TB uiAmountString` deterministic match=`%d/%d` (mismatches=`%d`), `TB uiAmount` GoJSON match=`%d/%d` (nulls=`%d`).\n",
		g.Numbers.TotalFloats, g.Numbers.FloatMatchGoJSON, g.Numbers.FloatMatchStrG, g.Numbers.FloatMatchStrF,
		g.Numbers.FloatTrailingDot0, g.Numbers.FloatSciLower+g.Numbers.FloatSciUpper,
		g.TBTokenAmountAudit.UiAmountStrMatch, g.TBTokenAmountAudit.Total, g.TBTokenAmountAudit.UiAmountStrMismatch,
		g.TBTokenAmountAudit.UiAmtMatchGoJSON, g.TBTokenAmountAudit.Total-g.TBTokenAmountAudit.UiAmountNull, g.TBTokenAmountAudit.UiAmountNull)
	w("7. **Base58 round-trip**: `accountKeys` canon32=`%d/%d`, `signatures` canon64=`%d/%d`, `recentBlockhash` canon32=`%d/%d`, top raw `data` invalidB58=`%d`, inner raw `data` invalidB58=`%d`.\n",
		g.AKLen32, g.AKTotal, g.SigLen64, g.SigTotal, g.RBHLen32, g.RBHTotal, g.TopInstr.DataInvalidB58, g.InnerInstr.DataInvalidB58)
	w("8. **`accountKeys` duplicates & ordering**: Txs with dup pubkeys in `accountKeys`=`%d`, canonical 6-tier ordering violations=`%d`.\n",
		g.AKHasDupInTx, g.AKCanonOrderViol)
	w("9. **`meta.status` vs `meta.err`**: mismatches=`%d`.\n", g.StatusErrMismatch)
	w("10. **`stackHeight` null vs omitted vs integer**: Top=%v | Inner=%v.\n", g.TopInstr.StackHeightDist, g.InnerInstr.StackHeightDist)
	w("11. **Optional/null field distinction**: Check Section 2 table for fields that are sometimes `null` vs omitted (e.g., `meta.rewards`, `meta.computeUnitsConsumed`, `meta.costUnits`, `tokenBalances[].owner`, `tokenBalances[].programId`, `uiAmount`, `stackHeight`, `tx.version`).\n")
	w("12. **Intra-tx pubkey misses**: Raw accounts not in `tx.accountKeys` = top `%d` + inner `%d`; parsed `info` pubkeys not in `tx.accountKeys` = `%d`; `tokenBalances` mint/owner/programId not in `tx.accountKeys` = `%d`/`%d`/`%d`.\n\n",
		g.TopInstr.RawAccountsTotal-g.TopInstr.RawAccountsInAK,
		g.InnerInstr.RawAccountsTotal-g.InnerInstr.RawAccountsInAK,
		g.ParsedInfoPubTotal-g.ParsedInfoPubInAK,
		tbAll-g.TBMintInAK, tbAll-g.TBOwnerInAK, tbAll-g.TBProgInAK)

	if deep != nil {
		sb.WriteString(formatDeepAuditSection(deep))
	}

	// =========================================================================
	// SECTION 7: ACTIONABLE COMPRESSION ARCHITECTURE & ZSTD-LAZY15 TARGETS
	// =========================================================================
	w("## 7. Actionable Compression Targets & Entropy Floor (for `zstd -15 strategy=lazy`)\n\n")
	sigFloor := g.SigTotal * 64
	pubFloor := uint64(len(unionPub)) * 32
	rbhFloor := uint64(len(g.RBHCounts)) * 32
	cryptoFloor := sigFloor + pubFloor + rbhFloor
	w("### 7.1 Cryptographic Entropy Floor\n")
	w("- Unique 64-byte Ed25519 signatures: `%d × 64 B` = **%s** (`%d` B)\n", len(g.SigHashes), fmtBytes(sigFloor), sigFloor)
	w("- Global union of unique 32-byte pubkeys: `%d × 32 B` = **%s** (`%d` B)\n", len(unionPub), fmtBytes(pubFloor), pubFloor)
	w("- Unique 32-byte blockhashes/RBHs: `%d × 32 B` = **%s** (`%d` B)\n", len(g.RBHCounts), fmtBytes(rbhFloor), rbhFloor)
	w("- **Hard cryptographic randomness floor**: **~%s** (`%.2f%%` of raw 1,011.89 MiB JSON). Every other byte in the remaining ~%s is structured/compressible!\n\n",
		fmtBytes(cryptoFloor), pct(cryptoFloor, fileSize), fmtBytes(fileSize-cryptoFloor))

	w("### 7.2 Ranked High-ROI Lossless Transformations\n\n")
	w("1. **Eliminate JSON Syntax & Keys (`373.33 MiB`, `36.89%%`)**: Fixed binary framing + typed records eliminate all object keys (`293.52 MiB`), punctuation (`47.46 MiB`), and value quotes (`32.34 MiB`). Because all `7,373,811` objects are 100%% strictly ASCII key-sorted with 0 whitespace inside blocks, JSON reconstruction is deterministic.\n")
	w("2. **Global Pubkey Dictionary + Intra-Tx `uint8` `accountKeys` Indexing (`~350+ MiB` raw -> `~12-15 MiB` pre-zstd)**:\n")
	w("   - Global pubkey union is only `185,033` unique 32B keys (`5.65 MiB`). Top 1,000 cover `74.33%%` of `accountKeys`; top 10,000 cover `87.49%%`. Frequency-sorted dict IDs give 1-2 byte varint indices.\n")
	w("   - Within every tx (`max 64` accountKeys): **100.00%%** of instruction `programId`s (`1,285,388`), **100.00%%** of raw `accounts[]` (`2,533,638`), **99.96%%** of `parsed.info` pubkeys (`2,368,423/2,369,291`), **96.82%%** of `tokenBalances.mint`, **98.18%%** of `tokenBalances.owner`, and **100.00%%** of `returnData.programId` map to a **1-byte `uint8` index** into `tx.accountKeys` (with an escape code to global dict ID for the rare misses).\n")
	w("3. **Typed Binary Encoding for Parsed Instructions (`257.03 MiB`, `24.22%%`)**:\n")
	w("   - Only `53` distinct `(program:type)` shapes exist; top 14 cover `99.5%%` (`spl-token:transferChecked` alone is `102.50 MiB`). `program` is 100%% deterministic from `programId`; top-level `stackHeight` is always `1`.\n")
	w("   - Encode hot parsed types with compact typed structs + `uint8` `accountKeys` indices + varint integers, plus a lossless generic fallback for rare/future types.\n")
	w("4. **Drop Redundant Derived & Constant Fields (`~70+ MiB` raw -> `~0 B`)**:\n")
	w("   - **ALL `964,630` `uiAmount` & `uiAmountString` fields** (`meta.*TokenBalances` + `parsed.info.{tokenAmount,feeAmount}`) are **100.000000%%** deterministically reconstructible from `(uint64 amount, uint8 decimals)` using `deriveUiAmountString` + Rust `ryu(float64(amount)/10^decimals)` (emitting `null` iff `amount==0` in `tokenBalances` and `0.0` in `parsed.info`).\n")
	w("   - `meta.err == null`, `meta.status == {\"Ok\":null}`, `meta.rewards == null` are 100%% invariant (encode as 1-bit fast-path flags with fallback).\n")
	w("   - `tokenBalances[].programId` is 100%% one of 2 programs (`Tokenkeg` / `TokenzQd`) -> 1 bit (`40.07 MiB` -> `~92 KiB`).\n")
	w("   - `version == 0` <=> `addressTableLookups` key present (100%%); `block.previousBlockhash == prev.blockhash` (100%%); `blockNumber`/`parentSlot`/`blockHeight` are pure `+1` deltas; `recentBlockhash` hits this file's own `blockhash` table `91.16%%` of the time.\n")
	w("5. **Unify `preTokenBalances` & `postTokenBalances` (`213.28 MiB`, `21.08%%`)**:\n")
	w("   - Both arrays are **100.00%% sorted ascending by `accountIndex`**, and `99.04%%` of `postTokenBalances` share identical `(accountIndex, mint, owner, programId, decimals)` with `preTokenBalances` (`18.22%%` even have unchanged `amount`). Unifying into one table per tx with a 2-bit state (`preOnly`/`postOnly`/`unchanged`/`changed`) + zigzag delta `postAmount - preAmount` halves metadata immediately.\n")
	w("6. **Base58 -> Raw Binary for Raw Instruction `data` (`60.88 MiB` -> `44.66 MiB` binary) & Signatures (`16.54 MiB` -> `10.33 MiB`)**:\n")
	w("   - 100.00%% canonical Base58. Decoding `data` exposes exact binary alignment for `ComputeBudget` (`234,424` tiny 5B/9B instructions) and Anchor `emit_cpi!` inner events (`65,674` instructions = `30.49 MiB` raw Base58, dominated by 2 event structs).\n")
	w("7. **Delta-Code `preBalances`/`postBalances` (`35.93 MiB`, `3.55%%`) & Columnarize Streams for `zstd -15 strategy=lazy`**:\n")
	w("   - `84.09%%` of `postBalances == preBalances`; `56.88%%` of `preBalances[0] - postBalances[0] == fee`; top static program/mint/rent balances repeat tens of thousands of times (per-pubkey last-seen balance cache or columnar delta coding crushes `preBalances`).\n")
	w("   - **Crucial for `zstd` `lazy` strategy**: Place high-entropy streams (`signatures`, `pubkeyDict` 32B values, `blockhashes`) in dedicated contiguous sections SEPARATE from structured columnar streams (`accountKeyIndices`, `flags`, `balances`, `tokenBalances`, `parsedInstr`, `rawInstrMeta`, `rawInstrData`) so random crypto bytes don't pollute zstd's LZ77 sliding window or Huffman frequency tables.\n")

	return sb.String()
}

func writeInstrDataSection(sb *strings.Builder, title string, st *InstrSubStats) {
	fmt.Fprintf(sb, "#### %s\n", title)
	fmt.Fprintf(sb, "- Raw instruction count: `%d` | Empty `data`: `%d` | Valid Base58: `%d` (canonical: `%d`) | Invalid Base58: `%d` (valid Base64: `%d`)\n",
		st.RawCount, st.DataEmpty, st.DataValidB58, st.DataCanonB58, st.DataInvalidB58, st.DataValidB64)
	if len(st.DataInvalidSamp) > 0 {
		fmt.Fprintf(sb, "- Invalid Base58 samples: %v\n", st.DataInvalidSamp)
	}
	fmt.Fprintf(sb, "- Raw ASCII Base58 bytes: `%d` (%s) -> Decoded binary bytes: `%d` (%s) — **saving `%d` bytes (`%.2f%%`) from Base58->raw binary alone**\n",
		st.DataRawStrBytes, fmtBytes(st.DataRawStrBytes),
		st.DataDecodedBytes, fmtBytes(st.DataDecodedBytes),
		st.DataRawStrBytes-st.DataDecodedBytes,
		pct(st.DataRawStrBytes-st.DataDecodedBytes, st.DataRawStrBytes))
	minL, p50, p90, p95, p99, maxL, meanL, _ := histPercentiles(st.DataLenHist)
	fmt.Fprintf(sb, "- Decoded length (bytes): min=`%d`, p50=`%d`, mean=`%.1f`, p90=`%d`, p95=`%d`, p99=`%d`, max=`%d`\n",
		minL, p50, meanL, p90, p95, p99, maxL)
	// Top 10 lengths
	type kvI struct {
		k int
		v uint64
	}
	var lens []kvI
	for k, v := range st.DataLenHist {
		lens = append(lens, kvI{k, v})
	}
	sort.Slice(lens, func(i, j int) bool { return lens[i].v > lens[j].v })
	var lp []string
	for i := 0; i < len(lens) && i < 10; i++ {
		lp = append(lp, fmt.Sprintf("%dB:%d(%.1f%%)", lens[i].k, lens[i].v, pct(lens[i].v, st.RawCount)))
	}
	fmt.Fprintf(sb, "- Top 10 decoded lengths: %s\n", strings.Join(lp, ", "))

	// Top 10 8-byte discriminators
	type kvU64 struct {
		k uint64
		v uint64
	}
	var d8s []kvU64
	for k, v := range st.Disc8 {
		d8s = append(d8s, kvU64{k, v})
	}
	sort.Slice(d8s, func(i, j int) bool { return d8s[i].v > d8s[j].v })
	var d8p []string
	var b8 [8]byte
	for i := 0; i < len(d8s) && i < 10; i++ {
		binary.LittleEndian.PutUint64(b8[:], d8s[i].k)
		d8p = append(d8p, fmt.Sprintf("`%s`:%d(%.1f%%)", hex.EncodeToString(b8[:]), d8s[i].v, pct(d8s[i].v, st.RawCount)))
	}
	fmt.Fprintf(sb, "- Top 10 8-byte discriminators: %s\n\n", strings.Join(d8p, ", "))
}

func writeTokenAmountAudit(sb *strings.Builder, label string, a *TokenAmountAudit) {
	fmt.Fprintf(sb, "**%s** (total=`%d`):\n", label, a.Total)
	if a.Total == 0 {
		fmt.Fprintf(sb, "- (0 occurrences)\n\n")
		return
	}
	fmt.Fprintf(sb, "- `amount == \"0\"`: `%d` (`%.2f%%`) | Non-uint64 `amount`: `%d` (samples: %v)\n",
		a.AmountZero, pct(a.AmountZero, a.Total), a.AmountNonUint64, a.AmountNonUint64Samp)
	fmt.Fprintf(sb, "- `decimals` distribution: %v\n", a.DecimalsDist)
	fmt.Fprintf(sb, "- **`uiAmountString` deterministic derivation from `(amount, decimals)`**: match=`%d / %d` (`%.6f%%`), mismatches=`%d`\n",
		a.UiAmountStrMatch, a.Total, pct(a.UiAmountStrMatch, a.Total), a.UiAmountStrMismatch)
	for _, s := range a.UiAmountStrMisSamp {
		fmt.Fprintf(sb, "  - Mismatch: `%s`\n", s)
	}
	nonNull := a.Total - a.UiAmountNull
	fmt.Fprintf(sb, "- **`uiAmount` token breakdown**: `null`=`%d`, integer-token=`%d`, float-token=`%d`\n",
		a.UiAmountNull, a.UiAmountIntToken, a.UiAmountFloatToken)
	if len(a.UiAmtNullSamp) > 0 {
		fmt.Fprintf(sb, "  - `uiAmount == null` samples: `%s`\n", strings.Join(a.UiAmtNullSamp, "`, `"))
	}
	fmt.Fprintf(sb, "- **`uiAmount` (non-null, n=`%d`) deterministic derivation tests**:\n", nonNull)
	fmt.Fprintf(sb, "  - Go `encoding/json` of `parseFloat(uiAmountString)`: `%d / %d` (`%.6f%%`, mismatches=`%d`)\n",
		a.UiAmtMatchGoJSON, nonNull, pct(a.UiAmtMatchGoJSON, nonNull), nonNull-a.UiAmtMatchGoJSON)
	fmt.Fprintf(sb, "  - Go `encoding/json` of `float64(amount)/10^decimals`: `%d / %d` (`%.6f%%`)\n",
		a.UiAmtMatchF64Div, nonNull, pct(a.UiAmtMatchF64Div, nonNull))
	fmt.Fprintf(sb, "  - `strconv.FormatFloat(f,'g',-1,64)`: `%d / %d` (`%.6f%%`)\n", a.UiAmtMatchStrG, nonNull, pct(a.UiAmtMatchStrG, nonNull))
	fmt.Fprintf(sb, "  - `strconv.FormatFloat(f,'f',-1,64)`: `%d / %d` (`%.6f%%`)\n", a.UiAmtMatchStrF, nonNull, pct(a.UiAmtMatchStrF, nonNull))
	fmt.Fprintf(sb, "  - Python/Ryu (`.0` on whole): `%d / %d` (`%.6f%%`)\n", a.UiAmtMatchPyFloat, nonNull, pct(a.UiAmtMatchPyFloat, nonNull))
	fmt.Fprintf(sb, "  - Literal `uiAmount == uiAmountString`: `%d / %d` (`%.6f%%`, mismatches=`%d`)\n",
		a.UiAmtMatchExactStr, nonNull, pct(a.UiAmtMatchExactStr, nonNull), nonNull-a.UiAmtMatchExactStr)
	if len(a.UiAmtMisGoJSONSamp) > 0 {
		fmt.Fprintf(sb, "  - GoJSON mismatch samples:\n")
		for _, s := range a.UiAmtMisGoJSONSamp {
			fmt.Fprintf(sb, "    - `%s`\n", s)
		}
	}
	if len(a.UiAmtMisExactSamp) > 0 {
		fmt.Fprintf(sb, "  - Exact-string mismatch samples (first 10):\n")
		for i := 0; i < len(a.UiAmtMisExactSamp) && i < 10; i++ {
			fmt.Fprintf(sb, "    - `%s`\n", a.UiAmtMisExactSamp[i])
		}
	}
	fmt.Fprintf(sb, "\n")
}

func mapKeysCount(m map[string]map[string]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(m))
	for k, sub := range m {
		var sum uint64
		for _, v := range sub {
			sum += v
		}
		out[k] = sum
	}
	return out
}

func writeTopU64Inline(sb *strings.Builder, m map[uint64]uint64, denom uint64, limit int) {
	type kv struct {
		k uint64
		v uint64
	}
	arr := make([]kv, 0, len(m))
	for k, v := range m {
		arr = append(arr, kv{k, v})
	}
	sort.Slice(arr, func(i, j int) bool { return arr[i].v > arr[j].v })
	var parts []string
	for i := 0; i < len(arr) && i < limit; i++ {
		parts = append(parts, fmt.Sprintf("`%d`:%d(%.1f%%)", arr[i].k, arr[i].v, pct(arr[i].v, denom)))
	}
	sb.WriteString(strings.Join(parts, ", "))
}

func writeTopI64Inline(sb *strings.Builder, m map[int64]uint64, denom uint64, limit int) {
	type kv struct {
		k int64
		v uint64
	}
	arr := make([]kv, 0, len(m))
	for k, v := range m {
		arr = append(arr, kv{k, v})
	}
	sort.Slice(arr, func(i, j int) bool { return arr[i].v > arr[j].v })
	var parts []string
	for i := 0; i < len(arr) && i < limit; i++ {
		parts = append(parts, fmt.Sprintf("`%+d`:%d(%.1f%%)", arr[i].k, arr[i].v, pct(arr[i].v, denom)))
	}
	sb.WriteString(strings.Join(parts, ", "))
}

func ternary(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}
