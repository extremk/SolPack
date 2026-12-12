package solpack

import (
	"fmt"
	"io"
	"os"
	"sync"

	"solpack/internal/zstdwrap"
)

// =============================================================================
// SLPK v11 ENCODE
// =============================================================================

type countingReader struct {
	r io.Reader
	n uint64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += uint64(n)
	return n, err
}

// Encode encodes raw Solana jsonParsed JSON bytes into the lossless SLPK v11 binary format.
// Parallelized across up to 32 goroutines; 100% bit-deterministic regardless of opts.Workers.
func Encode(rawJSON []byte, opts Options) ([]byte, error) {
	workers := resolveWorkers(opts.Workers)
	rawLen := len(rawJSON)
	arenas, framing, err := parseRawJSONToArenas(rawJSON, workers)
	if err != nil {
		return nil, err
	}
	rawJSON = nil
	return encodeArenas(arenas, framing, uint64(rawLen), workers)
}

// EncodeReader streams raw Solana jsonParsed JSON from r into parallel Flat-POD parsers
// without loading the full raw JSON into RAM, producing byte-identical SLPK v11 output to Encode.
func EncodeReader(r io.Reader, opts Options) ([]byte, error) {
	workers := resolveWorkers(opts.Workers)
	if f, ok := r.(*os.File); ok {
		if off, err := f.Seek(0, io.SeekCurrent); err == nil && off == 0 {
			st, err := f.Stat()
			if err != nil {
				return nil, err
			}
			arenas, framing, err := ParseArenasFromFile(f, workers)
			if err != nil {
				return nil, err
			}
			return encodeArenas(arenas, framing, uint64(st.Size()), workers)
		}
	}
	cr := &countingReader{r: r}
	arenas, framing, err := ParseArenasFromReader(cr, workers)
	if err != nil {
		return nil, err
	}
	return encodeArenas(arenas, framing, cr.n, workers)
}

// EncodeFile streams raw Solana jsonParsed JSON directly from path using 31-point parallel
// ReadAt seeking + single-pass stripe parsing, avoiding a 1+ GiB raw JSON heap allocation.
func EncodeFile(path string, opts Options) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	workers := resolveWorkers(opts.Workers)
	arenas, framing, err := ParseArenasFromFile(f, workers)
	if err != nil {
		return nil, err
	}
	return encodeArenas(arenas, framing, uint64(st.Size()), workers)
}

func encodeArenas(arenas []*StripeArena, framing Framing, origJSONSize uint64, workers int) ([]byte, error) {
	numBlocks := 0
	totalTxs := 0
	for _, a := range arenas {
		numBlocks += len(a.Blocks)
		totalTxs += len(a.Txs)
	}

	// Stage 2: Parallel 64-shard Global PubkeyDict & BlockhashDict + l2g remap
	d, l2g := BuildGlobalDict(arenas, workers)

	// Stage 3: Column-parallel section encoding (all arenas read-only, 100% deterministic!)
	var secBytes [maxSectionID][]byte
	tbMintDecCh := make(chan []uint8, 1)
	var wg sync.WaitGroup
	wg.Add(7)

	go func() {
		defer wg.Done()
		secBytes[SecPubkeyDict] = EncodePubkeyDict(d, workers)
		secBytes[SecBlockhashes] = EncodeBlockhashes(d)
	}()
	go func() {
		defer wg.Done()
		secBytes[SecSignatures] = EncodeSignatures(arenas, workers)
		secBytes[SecFraming] = EncodeFramingAndFallbacks(framing, arenas)
		secBytes[SecBlockHeaders] = EncodeBlockHeaders(arenas, d)
	}()
	go func() {
		defer wg.Done()
		secBytes[SecTxMetaAndAccounts] = EncodeTxMetaAndAccounts(arenas, l2g, d, totalTxs)
	}()
	go func() {
		defer wg.Done()
		secBytes[SecReturnDataAndKeyOrd] = EncodeReturnDataAndKeyOrder(arenas, l2g, d)
	}()
	go func() {
		defer wg.Done()
		balOrder := buildBalShapeOrderArenas(arenas, l2g, d, totalTxs)
		var balWG sync.WaitGroup
		balWG.Add(1)
		go func() {
			defer balWG.Done()
			secBytes[SecSolBalances] = encodeSolBalancesWithOrder(arenas, l2g, d, totalTxs, balOrder)
		}()
		tbBytes, mintDec := encodeTokenBalancesWithOrder(arenas, l2g, d, totalTxs, balOrder)
		secBytes[SecTokenBalances] = tbBytes
		tbMintDecCh <- mintDec
		balWG.Wait()
	}()
	go func() {
		defer wg.Done()
		mintDec, ok := tryFastMintDecArenas(arenas, l2g, d)
		if !ok {
			mintDec = <-tbMintDecCh
		}
		secBytes[SecParsedInstrs] = EncodeParsedInstrs(arenas, l2g, d, mintDec, totalTxs, workers)
	}()
	go func() {
		defer wg.Done()
		raIdx := BuildRawAccArenaIndex(arenas, l2g, d)
		var rawWG sync.WaitGroup
		rawWG.Add(1)
		go func() {
			defer rawWG.Done()
			secBytes[SecRawInstrAccounts] = EncodeRawInstrAccountsWithIndex(arenas, l2g, d, raIdx, workers)
		}()
		secBytes[SecRawInstrData] = EncodeRawInstrDataWithIndex(arenas, l2g, d, raIdx, workers)
		rawWG.Wait()
	}()
	wg.Wait()

	// Release Flat-POD arenas & global dicts BEFORE final container assembly
	arenas = nil
	l2g = nil
	d = nil

	// Stage 4: Assemble compact SLPK v11 binary container
	hdrW := NewByteWriter(96)
	hdrW.WriteBytesRaw([]byte(MagicHeader))
	hdrW.WriteUint16LE(FormatVersion)
	hdrW.WriteUint16LE(0) // flags
	hdrW.WriteUvarint(uint64(numBlocks))
	hdrW.WriteUvarint(uint64(totalTxs))
	hdrW.WriteUvarint(origJSONSize)
	hdrW.WriteUvarint(uint64(len(CanonicalSectionOrder)))
	totalPayload := 0
	for _, sid := range CanonicalSectionOrder {
		ln := len(secBytes[sid])
		hdrW.PutByte(byte(sid))
		hdrW.WriteUvarint(uint64(ln))
		totalPayload += ln
	}

	out := make([]byte, len(hdrW.Buf)+totalPayload)
	copy(out, hdrW.Buf)
	off := len(hdrW.Buf)
	for _, sid := range CanonicalSectionOrder {
		b := secBytes[sid]
		if len(b) > 0 {
			copy(out[off:], b)
			off += len(b)
			secBytes[sid] = nil
		}
	}
	return out, nil
}

// =============================================================================
// SLPK v11 INSPECT & DECODE
// =============================================================================

// InspectSections parses an SLPK v11 binary container header and returns zero-copy section slices.
func InspectSections(bin []byte) (*ContainerInfo, error) {
	if len(bin) < 11 {
		return nil, ErrTruncated
	}
	if string(bin[:4]) != MagicHeader {
		return nil, ErrInvalidMagic
	}
	r := NewByteReader(bin[4:])
	ver, err := r.ReadUint16LE()
	if err != nil {
		return nil, err
	}
	if ver != FormatVersion {
		return nil, fmt.Errorf("%w: got %d, want %d", ErrUnsupported, ver, FormatVersion)
	}
	flags, err := r.ReadUint16LE()
	if err != nil {
		return nil, err
	}
	numBlocksU, err := r.ReadUvarint()
	if err != nil {
		return nil, err
	}
	numTxsU, err := r.ReadUvarint()
	if err != nil {
		return nil, err
	}
	origJSONSize, err := r.ReadUvarint()
	if err != nil {
		return nil, err
	}
	numSecsU, err := r.ReadUvarint()
	if err != nil || numSecsU > 64 {
		return nil, ErrTruncated
	}

	type dirEntry struct {
		id  SectionID
		len uint64
	}
	entries := make([]dirEntry, int(numSecsU))
	for i := range entries {
		idB, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		ln, err := r.ReadUvarint()
		if err != nil {
			return nil, err
		}
		entries[i] = dirEntry{id: SectionID(idB), len: ln}
	}

	headerSize := 4 + r.Pos
	off := headerSize
	secs := make([]SectionInfo, len(entries))
	for i, e := range entries {
		end := off + int(e.len)
		if end > len(bin) || end < off {
			return nil, fmt.Errorf("solpack: section %s length %d overflows container (%d)", e.id.Name(), e.len, len(bin))
		}
		secs[i] = SectionInfo{
			ID:     e.id,
			Name:   e.id.Name(),
			Offset: off,
			Data:   bin[off:end],
		}
		off = end
	}

	return &ContainerInfo{
		Version:      ver,
		Flags:        flags,
		NumBlocks:    uint32(numBlocksU),
		NumTxs:       uint32(numTxsU),
		OrigJSONSize: origJSONSize,
		HeaderSize:   headerSize,
		Sections:     secs,
	}, nil
}

// Decode decodes an SLPK v11 binary container back into exact byte-for-byte original JSON.
func Decode(bin []byte, opts Options) ([]byte, error) {
	ci, err := InspectSections(bin)
	if err != nil {
		return nil, err
	}
	origSize := ci.OrigJSONSize
	workers := resolveWorkers(opts.Workers)
	arch, framing, err := decodeArchive(ci, workers)
	ci = nil
	if err != nil {
		return nil, err
	}
	return renderArchiveWorkStealingWithSize(arch, framing, origSize, workers), nil
}

// DecodeToWriter decodes an SLPK v11 binary container and streams exact byte-for-byte JSON
// directly to w via a sliding-window work-stealing render ring without allocating a contiguous output buffer.
func DecodeToWriter(bin []byte, w io.Writer, opts Options) error {
	ci, err := InspectSections(bin)
	if err != nil {
		return err
	}
	origSize := ci.OrigJSONSize
	workers := resolveWorkers(opts.Workers)
	arch, framing, err := decodeArchive(ci, workers)
	ci = nil
	if err != nil {
		return err
	}
	return renderArchiveToWriterWithSize(w, arch, framing, origSize, workers)
}

func decodeArchive(ci *ContainerInfo, workers int) (*DecodedArchive, Framing, error) {
	var secData [maxSectionID][]byte
	for _, s := range ci.Sections {
		if int(s.ID) < len(secData) {
			secData[s.ID] = s.Data
		}
	}

	framing, rFallback, err := DecodeFramingAndFallbacks(secData[SecFraming])
	if err != nil {
		return nil, Framing{}, err
	}
	numBlocks := int(ci.NumBlocks)
	if numBlocks == 0 {
		return &DecodedArchive{}, framing, nil
	}

	// Stage 0 (Parallel): Global PubkeyDict core (without blocking on Base58) + Blockhashes + bg Signatures
	var (
		d          *GlobalDict
		pkErr      error
		bhStrs     []string
		numBlockBH uint32
		bhErr      error
		rawSigs    []byte
		sigErr     error
		s0WG       sync.WaitGroup
		sigWG      sync.WaitGroup
		pkStrWG    sync.WaitGroup
	)
	pkDictData := secData[SecPubkeyDict]
	bhData := secData[SecBlockhashes]
	sigData := secData[SecSignatures]
	secData[SecPubkeyDict] = nil
	secData[SecBlockhashes] = nil
	secData[SecSignatures] = nil

	s0WG.Add(2)
	go func() {
		defer s0WG.Done()
		d, pkErr = decodePubkeyDictCore(pkDictData, workers)
	}()
	go func() {
		defer s0WG.Done()
		bhStrs, numBlockBH, bhErr = DecodeBlockhashes(bhData, workers)
	}()
	sigWG.Add(1)
	go func() {
		defer sigWG.Done()
		rawSigs, sigErr = DecodeSignatures(sigData, workers)
	}()
	s0WG.Wait()
	if pkErr != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode pubkeyDict: %w", pkErr)
	}
	if bhErr != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode blockhashes: %w", bhErr)
	}
	d.NumBlockBH = numBlockBH

	out := &DecodedArchive{
		BHStrs: bhStrs,
		PKStrs: d.PubkeyStrs,
	}

	// Materialize PubkeyStrs Base58 strings in the background while Stage 1-2A run;
	// nothing reads d.PubkeyStrs elements until DecodeParsedInstrPayloads (PTGeneric).
	pkStrWG.Add(1)
	go func() {
		defer pkStrWG.Done()
		d.fillPubkeyStrs(workers)
	}()

	// Stage 1: Sequential fast headers, tx meta/accounts, instruction layout
	if err := DecodeBlockHeaders(secData[SecBlockHeaders], rFallback, numBlocks, bhStrs, out); err != nil {
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode blockHeaders: %w", err)
	}
	secData[SecBlockHeaders] = nil
	metaInfo, err := DecodeTxMetaAndAccounts(secData[SecTxMetaAndAccounts], rFallback, d, out)
	if err != nil {
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode txMetaAndAccounts: %w", err)
	}
	secData[SecTxMetaAndAccounts] = nil
	rFallback = nil
	parsedReader, err := DecodeInstrLayout(secData[SecParsedInstrs], d, out)
	if err != nil {
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode instrLayout: %w", err)
	}
	secData[SecParsedInstrs] = nil

	// Stage 2A (Race-free 4-way parallel):
	//   - DecodeRawInstrAccounts (touches only raw instr AuxStart/AuxCount + out.RawAccGIDs)
	//   - DecodeRawInstrDataCB + FinalizeTxFees (touches CB instr DataOff/DataLen, out.RawBytes, tx.Fee)
	//   - Shared balOrder -> DecodeSolBalances Pass 1 (touches PreBals/PostBals/tx.BalStart)
	//                     -> DecodeTokenBalances Pass 1 (local slabs only)
	// Then serialized handoffs: feesDone -> SolBal Pass 2 -> TokenBal Pass 2, and rawAccWG+pkStrWG
	// complete strictly BEFORE DecodeParsedInstrPayloads (eliminating the ATA-4-fold data race!).
	rawAccData := secData[SecRawInstrAccounts]
	rawDataSec := secData[SecRawInstrData]
	solBalData := secData[SecSolBalances]
	tbData := secData[SecTokenBalances]
	secData[SecRawInstrAccounts] = nil
	secData[SecRawInstrData] = nil
	secData[SecSolBalances] = nil
	secData[SecTokenBalances] = nil

	var (
		rawAccs       RawAccCSR
		rawAccErr     error
		rawAccWG      sync.WaitGroup
		rawDataReader *RawDataStageReader
		rawCBErr      error
		feesWG        sync.WaitGroup
		tbState       *tbDecState
		tbP1Err       error
		tbP1WG        sync.WaitGroup
	)
	rawAccWG.Add(1)
	go func() {
		defer rawAccWG.Done()
		rawAccs, rawAccErr = DecodeRawInstrAccounts(rawAccData, out, workers)
	}()
	feesWG.Add(1)
	go func() {
		defer feesWG.Done()
		rawDataReader, rawCBErr = DecodeRawInstrDataCB(rawDataSec, d, out)
		if rawCBErr == nil {
			FinalizeTxFees(out, metaInfo, d.ComputeBudgetGID)
		}
	}()

	balOrder := buildBalShapeOrderDecoded(d, out)
	tbP1WG.Add(1)
	go func() {
		defer tbP1WG.Done()
		tbState, tbP1Err = decodeTokenBalancesPass1(tbData, d, out, balOrder)
	}()

	solState, solErr := decodeSolBalancesPass1(solBalData, d, out, balOrder)
	feesWG.Wait()
	if rawCBErr != nil {
		tbP1WG.Wait()
		rawAccWG.Wait()
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode rawDataCB: %w", rawCBErr)
	}
	if solErr != nil {
		tbP1WG.Wait()
		rawAccWG.Wait()
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode solBalances: %w", solErr)
	}
	solErr = decodeSolBalancesPass2(solState, out)
	solState = nil
	tbP1WG.Wait()
	if solErr != nil {
		rawAccWG.Wait()
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode solBalances: %w", solErr)
	}
	if tbP1Err != nil {
		rawAccWG.Wait()
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode tokenBalances: %w", tbP1Err)
	}
	mintDec, tbErr := decodeTokenBalancesPass2(tbState, d, out)
	tbState = nil
	balOrder = nil
	if tbErr != nil {
		rawAccWG.Wait()
		pkStrWG.Wait()
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode tokenBalances: %w", tbErr)
	}

	// Wait for RawInstrAccounts & PubkeyStrs strictly before DecodeParsedInstrPayloads:
	// - RawInstrAccounts reads out.Instrs[idx].IsParsed() while ParsedPayloads overwrites folded ATA4 structs.
	// - ParsedPayloads reads d.PubkeyStrs when decoding PTGeneric payloads.
	rawAccWG.Wait()
	pkStrWG.Wait()
	if rawAccErr != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode rawInstrAccounts: %w", rawAccErr)
	}

	// Stage 2B: ParsedPayloads (parallel) -> ReturnData+KeyOrder
	if err := DecodeParsedInstrPayloads(parsedReader, d, mintDec, out, workers); err != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode parsedInstrs: %w", err)
	}
	parsedReader = nil
	mintDec = nil

	if err := DecodeReturnDataAndKeyOrder(secData[SecReturnDataAndKeyOrd], out); err != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode returnDataAndKeyOrder: %w", err)
	}
	secData[SecReturnDataAndKeyOrd] = nil

	// Stage 3: Decode RawInstrDataMain (32T parallel) & finalize CostUnits
	if err := DecodeRawInstrDataMain(rawDataReader, d, rawAccs, out, workers); err != nil {
		sigWG.Wait()
		return nil, Framing{}, fmt.Errorf("solpack: decode rawInstrDataMain: %w", err)
	}
	rawDataReader = nil
	rawAccs = RawAccCSR{}
	d = nil // release GlobalDict lookup maps/tables before rendering
	FinalizeTxCosts(out, metaInfo)
	metaInfo = nil

	sigWG.Wait()
	if sigErr != nil {
		return nil, Framing{}, fmt.Errorf("solpack: decode signatures: %w", sigErr)
	}
	out.Sigs = rawSigs
	return out, framing, nil
}

// =============================================================================
// SLPK v11 VANILLA RFC 8878 MULTI-FRAME ZSTD L15 LAZY COMPRESSION
// =============================================================================

// BuildSLPKFrames partitions an SLPK v11 binary into contiguous zero-copy byte spans
// along section boundaries (2-4 MiB target, strictly <= 4 MiB RFC 8878 windowLog=22).
// Pure vanilla ZSTD_compress2 (0 custom Raw_Block frames) -> 100% DataDog/zstd.NewReader safe,
// 100% W=1 == W=32 deterministic, and smaller + faster than custom Raw_Block framing.
func BuildSLPKFrames(bin []byte) ([][]byte, error) {
	if len(bin) < 256*1024 {
		return [][]byte{bin}, nil
	}
	ci, err := InspectSections(bin)
	if err != nil {
		return nil, err
	}
	if len(ci.Sections) == 0 {
		return [][]byte{bin}, nil
	}

	const (
		minFrameBytes   = 3 << 20 // merge consecutive small sections up to ~3-6 MiB
		maxFrameBytes   = 8 << 20 // keep homogeneous sections intact (libzstd L15 lazy still enforces windowLog <= 22 / 4 MiB!)
		splitTargetSize = 7 << 20
	)

	var frames [][]byte
	emit := func(lo, hi int, isSig bool) {
		if hi <= lo {
			return
		}
		n := hi - lo
		target := splitTargetSize
		limit := maxFrameBytes
		if isSig {
			// Incompressible signatures split cheaply into ~3 MiB frames for 32T parallel decompress
			limit = 4 << 20
			target = 3 << 20
		}
		if n <= limit {
			frames = append(frames, bin[lo:hi])
			return
		}
		parts := (n + target - 1) / target
		base := n / parts
		rem := n % parts
		cur := lo
		for i := 0; i < parts; i++ {
			sz := base
			if i < rem {
				sz++
			}
			frames = append(frames, bin[cur:cur+sz])
			cur += sz
		}
	}

	// Include container header [0, ci.Sections[0].Offset) in the first frame
	pendLo, pendHi := 0, ci.Sections[0].Offset
	pendSig := false
	for _, sec := range ci.Sections {
		sLo := sec.Offset
		sHi := sec.Offset + len(sec.Data)
		if sHi == sLo {
			continue
		}
		isSig := sec.ID == SecSignatures
		if pendHi > pendLo && (isSig || pendSig || (pendHi-pendLo)+(sHi-sLo) > maxFrameBytes || (pendHi-pendLo >= minFrameBytes && sHi-sLo >= minFrameBytes)) {
			emit(pendLo, pendHi, pendSig)
			pendLo = sLo
			pendHi = sHi
			pendSig = isSig
			continue
		}
		pendHi = sHi
		pendSig = pendSig || isSig
	}
	if pendHi < len(bin) {
		pendHi = len(bin)
	}
	if len(frames) > 0 && pendHi-pendLo < 64*1024 {
		prevStart := pendLo - len(frames[len(frames)-1])
		frames = frames[:len(frames)-1]
		emit(prevStart, pendHi, false)
	} else {
		emit(pendLo, pendHi, pendSig)
	}
	return frames, nil
}

// CompressSLPK compresses an SLPK v11 binary into a 100% compliant concatenated RFC 8878
// strict vanilla zstd L15 lazy stream (--long=23, --check XXH64, LPT parallel <= 32T,
// W=32 == W=1 deterministic).
func CompressSLPK(bin []byte, workers int) ([]byte, error) {
	frames, err := BuildSLPKFrames(bin)
	if err != nil {
		return nil, err
	}
	return zstdwrap.CompressFrames(frames, resolveWorkers(workers))
}

// DefaultStreamZstdConfig returns the recommended streaming zstd configuration
// (L15 lazy, XXH64 checksum enabled by default, --long=23 by default).
// CompressSLPKToWriter uses cfg.NbWorkers as the CanonMF frame pool concurrency
// budget (bounded internally by zstdwrap's memory cap), while CompressSLPKStream
// caps libzstd ZSTDMT workers at 8 for single-stream io.Reader inputs.
func DefaultStreamZstdConfig(workers int, longWindowLog int, checksum bool) zstdwrap.Config {
	cfg := zstdwrap.Config{
		Level:    zstdwrap.TargetLevel,
		Strategy: zstdwrap.TargetStrategy,
		Checksum: checksum,
	}
	if longWindowLog > 0 {
		cfg.Long = true
		cfg.WindowLog = longWindowLog
	}
	if workers > 1 {
		cfg.NbWorkers = resolveWorkers(workers)
		cfg.OverlapLog = 9
		cfg.JobSize = 4 << 20
	}
	return cfg
}

// CompressSLPKToWriter partitions an SLPK v11 binary into canonical section-aligned
// RFC 8878 frames via BuildSLPKFrames and streams them in order into w via
// zstdwrap.CompressFramesToWriter using a memory-bounded parallel worker pool.
// Output is 100% bit-identical to CompressSLPK under default settings.
func CompressSLPKToWriter(w io.Writer, bin []byte, cfg zstdwrap.Config) (int64, error) {
	workers := 1
	if cfg == (zstdwrap.Config{}) {
		cfg = zstdwrap.DefaultLazy15Config()
		workers = resolveWorkers(0)
	} else {
		if cfg.Level == 0 {
			cfg.Level = zstdwrap.TargetLevel
			if cfg.Strategy == zstdwrap.StrategyDefault {
				cfg.Strategy = zstdwrap.TargetStrategy
			}
		}
		if cfg.NbWorkers > 0 {
			workers = resolveWorkers(cfg.NbWorkers)
		}
	}
	frames, err := BuildSLPKFrames(bin)
	if err != nil {
		return 0, err
	}
	return zstdwrap.CompressFramesToWriter(w, frames, cfg, workers)
}

// CompressSLPKStream streams an SLPK v11 byte stream from r directly into w via
// ZSTD_compressStream2. If cfg is zero-valued, zstdwrap.DefaultLazy15Config() is used.
func CompressSLPKStream(w io.Writer, r io.Reader, cfg zstdwrap.Config) (int64, error) {
	if cfg == (zstdwrap.Config{}) {
		cfg = zstdwrap.DefaultLazy15Config()
	} else if cfg.Level == 0 {
		cfg.Level = zstdwrap.TargetLevel
		if cfg.Strategy == zstdwrap.StrategyDefault {
			cfg.Strategy = zstdwrap.TargetStrategy
		}
	}
	if cfg.NbWorkers > 0 {
		if !zstdwrap.SupportsMultithread() {
			cfg.NbWorkers, cfg.OverlapLog, cfg.JobSize = 0, 0, 0
		} else if cfg.NbWorkers > 8 {
			cfg.NbWorkers = 8
		}
	}
	return zstdwrap.CompressStream(w, r, cfg)
}

// Compress encodes rawJSON into SLPK v11 and compresses it via zstd L15 lazy.
func Compress(rawJSON []byte, opts Options, cfg zstdwrap.Config) ([]byte, error) {
	bin, err := Encode(rawJSON, opts)
	if err != nil {
		return nil, err
	}
	if cfg.Level == 0 {
		return CompressSLPK(bin, opts.Workers)
	}
	return zstdwrap.CompressWithConfig(nil, bin, cfg)
}

// Decompress decompresses a single-frame or multi-frame RFC 8878 zstd SLPK v11 stream
// and decodes it back to exact raw JSON.
func Decompress(compressed []byte, opts Options) ([]byte, error) {
	bin, err := zstdwrap.DecompressConcatParallel(nil, compressed, resolveWorkers(opts.Workers))
	if err != nil {
		return nil, err
	}
	return Decode(bin, opts)
}

// DecompressStreamToWriter decompresses a zstd SLPK v11 stream from r via
// ZSTD_decompressStream (with windowLogMax=31 and automatic XXH64 checksum
// validation) and streams exact byte-for-byte JSON to w.
func DecompressStreamToWriter(r io.Reader, w io.Writer, opts Options) error {
	sr, err := zstdwrap.NewStreamReader(r)
	if err != nil {
		return err
	}
	bin, readErr := io.ReadAll(sr)
	closeErr := sr.Close()
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	return DecodeToWriter(bin, w, opts)
}
