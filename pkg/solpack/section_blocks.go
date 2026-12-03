package solpack

import (
	"encoding/binary"
	"fmt"
	"slices"
)

func scanLenBytes(s *binScanner) []byte {
	n := s.uvarint()
	if s.err != nil {
		return nil
	}
	return s.bytes(int(n))
}

func scanFB(r *ByteReader, out *DecodedArchive, errp *error) (uint32, uint32) {
	if *errp != nil {
		return 0, 0
	}
	b, err := r.ReadLenBytes()
	if err != nil {
		*errp = err
		return 0, 0
	}
	off := uint32(len(out.RawBytes))
	out.RawBytes = append(out.RawBytes, b...)
	return off, uint32(len(b))
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func b2u64(v bool) uint64 {
	if v {
		return 1
	}
	return 0
}

func bflag(cond bool, bit byte) byte {
	if cond {
		return bit
	}
	return 0
}

func u16flag(cond bool, bit uint16) uint16 {
	if cond {
		return bit
	}
	return 0
}

func concatByteSlices(parts [][]byte) []byte {
	if len(parts) == 1 {
		return parts[0]
	}
	tot := 0
	for _, p := range parts {
		tot += len(p)
	}
	out := make([]byte, tot)
	off := 0
	for _, p := range parts {
		off += copy(out[off:], p)
	}
	return out
}

func forEachArenaTx(arenas []*StripeArena, fn func(ai int, a *StripeArena, ti uint32, tx *CompactTx)) {
	for ai, a := range arenas {
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				if tx := &a.Txs[ti]; tx.Flags&TxFlagRawFallback == 0 {
					fn(ai, a, ti, tx)
				}
			}
		}
	}
}

func buildStatOrder(aks []CompactAK, useLUTCache bool, dst []int) []int {
	dst = dst[:0]
	for pass := 0; pass < 2; pass++ {
		wantW := pass == 1
		for i := 1; i < len(aks); i++ {
			fl := aks[i].Flags
			if !(useLUTCache && fl >= 4) && (fl == AKTxNonSignerWritable) == wantW {
				dst = append(dst, i)
			}
		}
	}
	return dst
}

func radixSortLSD[T ~int | ~uint32, K ~uint32 | ~uint64](ord []T, keys []K, passes int, tmpOrd []T, tmpKey []K) {
	n := len(ord)
	if n < 2 {
		return
	}
	var hist [8][256]int
	for i := 0; i < n; i++ {
		k := keys[i]
		for p := 0; p < passes; p++ {
			hist[p][byte(k>>uint(p*8))]++
		}
	}
	srcIdx, dstIdx := ord, tmpOrd[:n]
	srcKey, dstKey := keys, tmpKey[:n]
	for pass := 0; pass < passes; pass++ {
		shift := uint(pass * 8)
		h := &hist[pass]
		if h[byte(srcKey[0]>>shift)] == n {
			continue
		}
		var off [256]int
		sum := 0
		for b := 0; b < 256; b++ {
			off[b] = sum
			sum += h[b]
		}
		for i := 0; i < n; i++ {
			k := srcKey[i]
			b := byte(k >> shift)
			p := off[b]
			off[b] = p + 1
			dstIdx[p] = srcIdx[i]
			dstKey[p] = k
		}
		srcIdx, dstIdx = dstIdx, srcIdx
		srcKey, dstKey = dstKey, srcKey
	}
	if &srcIdx[0] != &ord[0] {
		copy(ord, srcIdx)
	}
}

// radixSortByU64 stably sorts ord in ascending order of keys[i] via O(N) 8-bit LSD radix sort.
func radixSortByU64[T ~int | ~uint32](ord []T, keys []uint64) {
	if len(ord) < 2 {
		return
	}
	radixSortLSD(ord, keys, 8, make([]T, len(ord)), make([]uint64, len(ord)))
}

func sortRunU32(ord, keys, tmpOrd, tmpKey []uint32) {
	n := len(ord)
	if n < 2 {
		return
	}
	if n <= 32 {
		for i := 1; i < n; i++ {
			k, o := keys[i], ord[i]
			j := i - 1
			for j >= 0 && keys[j] > k {
				keys[j+1], ord[j+1] = keys[j], ord[j]
				j--
			}
			keys[j+1], ord[j+1] = k, o
		}
		return
	}
	radixSortLSD(ord, keys, 4, tmpOrd, tmpKey)
}

func buildOrderA(n int, ak0Cnt []uint32, ak0At, valAt func(i int) uint32) (orderA []uint32, multiTot int) {
	ak0Off := make([]uint32, len(ak0Cnt))
	var mt uint32
	for g, c := range ak0Cnt {
		if c >= 2 {
			ak0Off[g] = mt
			mt += c
		}
	}
	orderA = make([]uint32, n)
	singlePos := mt
	for i := 0; i < n; i++ {
		if g := ak0At(i); g != InvalidGID && ak0Cnt[g] >= 2 {
			p := ak0Off[g]
			orderA[p] = valAt(i)
			ak0Off[g] = p + 1
		} else {
			orderA[singlePos] = valAt(i)
			singlePos++
		}
	}
	return orderA, int(mt)
}

func sortOrderB(orderA, shapeKeys, ak0Cnt []uint32, multiTot int) {
	maxRadix := 0
	for _, c := range ak0Cnt {
		if int(c) > 32 && int(c) > maxRadix {
			maxRadix = int(c)
		}
	}
	if tail := len(orderA) - multiTot; tail > 32 && tail > maxRadix {
		maxRadix = tail
	}
	var tmpOrd, tmpKey []uint32
	if maxRadix > 0 {
		tmpOrd, tmpKey = make([]uint32, maxRadix), make([]uint32, maxRadix)
	}
	pos := 0
	for _, c := range ak0Cnt {
		if c >= 2 {
			ci := int(c)
			sortRunU32(orderA[pos:pos+ci], shapeKeys[pos:pos+ci], tmpOrd, tmpKey)
			pos += ci
		}
	}
	if multiTot < len(orderA) {
		sortRunU32(orderA[multiTot:], shapeKeys[multiTot:], tmpOrd, tmpKey)
	}
}

// =============================================================================
// SECTION 1: FRAMING + RAW FALLBACKS (BLOCK FALLBACKS PRECEDE TX FALLBACKS)
// =============================================================================

func EncodeFramingAndFallbacks(f Framing, arenas []*StripeArena) []byte {
	wF := NewByteWriter(len(f.Prefix) + len(f.Suffix) + 64)
	wF.PutByte(bflag(f.UniformSep, 1))
	wF.WriteLenBytes(f.Prefix)
	if f.UniformSep {
		wF.WriteLenBytes(f.Sep)
	} else {
		wF.WriteUvarint(uint64(len(f.Seps)))
		for _, s := range f.Seps {
			wF.WriteLenBytes(s)
		}
	}
	wF.WriteLenBytes(f.Suffix)

	wFB := NewByteWriter(64)
	emitFB := func(cond bool, raw []byte, off, ln uint32) {
		if cond {
			wFB.WriteLenBytes(raw[off : off+ln])
		}
	}
	for _, a := range arenas {
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			emitFB(blk.HasFallback, a.RawBytes, blk.RawFallbackOff, blk.RawFallbackLen)
		}
	}
	for _, a := range arenas {
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					emitFB(true, a.RawBytes, tx.RawFallbackOff, tx.RawFallbackLen)
					continue
				}
				if tx.Flags&TxFlagHasAuxRaw != 0 {
					aux := &a.TxAuxRaw[tx.AuxRawIdx]
					emitFB(tx.VersionKind == VerCustom, a.RawBytes, aux.VersionOff, aux.VersionLen)
					emitFB(tx.Flags&TxFlagErrIsNull == 0, a.RawBytes, aux.ErrOff, aux.ErrLen)
					emitFB(tx.Flags&TxFlagStatusIsOkNull == 0, a.RawBytes, aux.StatusOff, aux.StatusLen)
					emitFB(tx.Flags&TxFlagRewardsIsNull == 0, a.RawBytes, aux.RewardsOff, aux.RewardsLen)
				}
				if tx.Flags&TxFlagHasTxCfg != 0 {
					cfg := &a.TxConfigs[tx.TxCfgIdx]
					emitFB(cfg.NullMask&TxCfgRawFallback != 0, a.RawBytes, cfg.RawOff, cfg.RawLen)
				}
			}
		}
	}
	return PackSubStreams(wF.Buf, wFB.Buf)
}

func DecodeFramingAndFallbacks(data []byte) (Framing, *ByteReader, error) {
	subs, err := UnpackSubStreams(data, 2)
	if err != nil {
		return Framing{}, nil, err
	}
	sc := newBinScanner(subs[0])
	f := Framing{UniformSep: (sc.u8() & 1) != 0, Prefix: scanLenBytes(&sc)}
	if f.UniformSep {
		f.Sep = scanLenBytes(&sc)
	} else if n := int(sc.uvarint()); sc.err == nil {
		f.Seps = make([][]byte, n)
		for i := range f.Seps {
			f.Seps[i] = scanLenBytes(&sc)
		}
	}
	f.Suffix = scanLenBytes(&sc)
	if sc.err != nil {
		return Framing{}, nil, sc.err
	}
	return f, NewByteReader(subs[1]), nil
}

// =============================================================================
// SECTION 2: BLOCK HEADERS (DELTA-CODED)
// =============================================================================

func EncodeBlockHeaders(arenas []*StripeArena, d *GlobalDict) []byte {
	nBlks := 0
	for _, a := range arenas {
		nBlks += len(a.Blocks)
	}
	w := NewByteWriter(nBlks*20 + 32)
	var prevBlk *CompactBlock
	var prevBHID uint32
	for _, a := range arenas {
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				w.PutByte(1)
				prevBlk = blk
				continue
			}
			bhID, pBHID := d.BlockhashID[blk.Blockhash], d.BlockhashID[blk.PreviousBlockhash]
			fl := bflag(prevBlk != nil && !prevBlk.HasFallback && blk.PreviousBlockhash == prevBlk.Blockhash, 2) |
				bflag(blk.BlockNumber > 0 && blk.ParentSlot == blk.BlockNumber-1, 4) |
				bflag(blk.HasNumRewardPartitions, 8)
			w.PutByte(fl)
			if prevBlk == nil || prevBlk.HasFallback {
				w.WriteUvarint(blk.BlockNumber)
				w.WriteUvarint(blk.BlockHeight)
				w.WriteSvarint(blk.BlockTime)
				w.WriteUvarint(uint64(bhID))
			} else {
				w.WriteSvarint(int64(blk.BlockNumber) - int64(prevBlk.BlockNumber))
				w.WriteSvarint(int64(blk.BlockHeight) - int64(prevBlk.BlockHeight))
				w.WriteSvarint(blk.BlockTime - prevBlk.BlockTime)
				w.WriteSvarint(int64(bhID) - int64(prevBHID))
			}
			if fl&4 == 0 {
				w.WriteSvarint(int64(blk.BlockNumber) - int64(blk.ParentSlot))
			}
			if fl&2 == 0 {
				w.WriteUvarint(uint64(pBHID))
			}
			w.WriteUvarint(uint64(blk.TxCount))
			if blk.HasNumRewardPartitions {
				w.PutByte(blk.NumRewardPartitionsPos)
				w.WriteUvarint(blk.NumRewardPartitions)
			}
			prevBlk, prevBHID = blk, bhID
		}
	}
	return w.Buf
}

func DecodeBlockHeaders(data []byte, rFallback *ByteReader, numBlocks int, bhStrs []string, out *DecodedArchive) error {
	sc := newBinScanner(data)
	out.Blocks, out.BHStrs = make([]CompactBlock, numBlocks), bhStrs
	numBH := len(bhStrs)
	var totalTxs uint32
	var prev *CompactBlock
	for bi := 0; bi < numBlocks; bi++ {
		blk := &out.Blocks[bi]
		fl := sc.u8()
		if sc.err != nil {
			return fmt.Errorf("solpack: block %d header: %w", bi, sc.err)
		}
		if fl&1 != 0 {
			blk.HasFallback = true
			blk.RawFallbackOff, blk.RawFallbackLen = scanFB(rFallback, out, &sc.err)
			if sc.err != nil {
				return fmt.Errorf("solpack: block %d fallback: %w", bi, sc.err)
			}
			prev = blk
			continue
		}
		var bhID uint32
		if prev == nil || prev.HasFallback {
			blk.BlockNumber, blk.BlockHeight, blk.BlockTime, bhID = sc.uvarint(), sc.uvarint(), sc.svarint(), uint32(sc.uvarint())
		} else {
			blk.BlockNumber = uint64(int64(prev.BlockNumber) + sc.svarint())
			blk.BlockHeight = uint64(int64(prev.BlockHeight) + sc.svarint())
			blk.BlockTime = prev.BlockTime + sc.svarint()
			bhID = uint32(int64(prev.BlockhashID) + sc.svarint())
		}
		blk.BlockhashID = bhID
		if fl&4 != 0 {
			blk.ParentSlot = blk.BlockNumber - 1
		} else {
			blk.ParentSlot = uint64(int64(blk.BlockNumber) - sc.svarint())
		}
		prevBHID := uint32(0)
		if fl&2 != 0 {
			prevBHID = prev.BlockhashID
		} else {
			prevBHID = uint32(sc.uvarint())
		}
		txCnt := sc.uvarint()
		if fl&8 != 0 {
			blk.HasNumRewardPartitions = true
			blk.NumRewardPartitionsPos = sc.u8()
			blk.NumRewardPartitions = sc.uvarint()
		}
		if sc.err != nil {
			return sc.err
		}
		if blk.HasNumRewardPartitions && blk.NumRewardPartitionsPos > 7 {
			return fmt.Errorf("solpack: block %d invalid numRewardPartitions pos %d", bi, blk.NumRewardPartitionsPos)
		}
		if int(bhID) >= numBH || int(prevBHID) >= numBH {
			return fmt.Errorf("solpack: block %d blockhash id out of range (%d,%d >= %d)", bi, bhID, prevBHID, numBH)
		}
		blk.PrevBlockhashID, blk.TxStart, blk.TxCount = prevBHID, totalTxs, uint32(txCnt)
		totalTxs += uint32(txCnt)
		prev = blk
	}
	out.Txs = make([]CompactTx, totalTxs)
	return nil
}

// =============================================================================
// SECTION 6: TX META, TXCONFIG, LUT CACHE, STATIC ACCOUNTS, FEE/CU/COST/RBH
// =============================================================================

const (
	wireTxFlagVerShift = 0 // 2 bits: VersionKind (0..3)
	wireTxFlagHasATLs  = 1 << 2
	wireTxFlagHasTxCfg = 1 << 3
	wireTxFlagHasRD    = 1 << 4
	wireTxFlagHasTB    = 1 << 5
	wireTxFlagFeeExact = 1 << 6
	wireTxFlagNonStd   = 1 << 7 // followed by subFlags byte

	wireSubRawFallback   uint8 = 1 << 0
	wireSubSigNotOne     uint8 = 1 << 1
	wireSubErrNonNull    uint8 = 1 << 2
	wireSubStatusNonOk   uint8 = 1 << 3
	wireSubRewardsNonNul uint8 = 1 << 4
	wireSubTBUnunified   uint8 = 1 << 5
	wireSubFlagsExc      uint8 = 1 << 6
	wireSubRDRaw         uint8 = 1 << 7

	wstatLitOffset = uint64(3 + numPDA1Rules) // 0=ak0 WSOL ATA, 1=ak0 USDC ATA, 2=tx-local ATA, 3..3+numPDA1Rules-1=ak0 PDA1, >=offset => gid+offset
)

func lutKey(lutGID uint32, slot uint8) uint64 { return (uint64(lutGID) << 8) | uint64(slot) }

func predictTxFee(numSigs, topCount int, hasLim bool, lim uint32, hasPrice bool, price uint64, hasCfg bool, cfg *CompactTxConfig) uint64 {
	base := uint64(numSigs) * 5000
	if hasPrice {
		effLim := uint64(lim)
		if !hasLim {
			effLim = min(uint64(topCount)*200000, 1400000)
		}
		return base + (effLim*price+999999)/1000000
	}
	if hasCfg && cfg != nil && cfg.NullMask&(TxCfgRawFallback|TxCfgNullPrio) == 0 {
		return base + cfg.PriorityFee
	}
	return base
}

func extractCBTx(instrs []CompactInstr, raw []byte, start uint32, cnt uint16, l2g []uint32, cbGID uint32, calcDB bool) (hasLim bool, lim uint32, hasPrice bool, price uint64, allDB uint32) {
	for j := uint32(0); j < uint32(cnt); j++ {
		ins := &instrs[start+j]
		if calcDB {
			allDB += uint32(InstrWireDataSize(ins))
		}
		if cbGID == InvalidGID || ins.IsParsed() || ins.RawIsRaw() {
			continue
		}
		prog := ins.ProgPK
		if l2g != nil {
			prog = l2g[prog]
		}
		if prog != cbGID {
			continue
		}
		d := raw[ins.DataOff : ins.DataOff+ins.DataLen]
		switch {
		case len(d) == 5 && d[0] == 2, (len(d) == 37 || len(d) == 69) && d[0] == 2:
			hasLim, lim = true, binary.LittleEndian.Uint32(d[1:5])
		case len(d) == 9 && d[0] == 3:
			hasPrice, price = true, binary.LittleEndian.Uint64(d[1:9])
		case len(d) == 9 && d[0] == 2 && binary.LittleEndian.Uint32(d[5:9]) == 0:
			hasLim, lim = true, binary.LittleEndian.Uint32(d[1:5])
		}
	}
	return
}

func makeMetaShapeLo(ver uint8, hasATLs, hasCfg, hasTB bool, statAK, statNW int) uint32 {
	return (uint32(ver&3) << 28) |
		(uint32(b2u64(hasATLs)) << 27) | (uint32(b2u64(hasCfg)) << 26) | (uint32(b2u64(hasTB)) << 25) |
		(uint32(statAK&0x1FFF) << 12) | uint32(statNW&0xFFF)
}

func EncodeTxMetaAndAccounts(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int) []byte {
	if totalTxs < 16 {
		totalTxs = 16
	}
	nPK := len(d.Pubkeys)
	wAK0, wRbh := NewByteWriter(totalTxs*3), NewByteWriter(totalTxs+64)
	wCfgMask, wCfgCU, wCfgHeap := NewByteWriter(totalTxs/2), NewByteWriter(totalTxs), NewByteWriter(totalTxs/4)
	wCfgLoad, wCfgPrio := NewByteWriter(totalTxs), NewByteWriter(totalTxs)
	wLUT, wLUTHit, wLUTMiss, wStat := NewByteWriter(totalTxs*6), NewBitWriter(totalTxs/4), NewByteWriter(totalTxs*2), NewByteWriter(totalTxs*20)
	wFee, wCU, wCost, wCostNonMod8 := NewByteWriter(totalTxs/2), NewByteWriter(totalTxs*2), NewByteWriter(totalTxs*2), NewBitWriter(totalTxs/8+16)
	wRbh.WriteUvarint(uint64(d.NumBlockBH))

	// Pass 1 (chronological): emit ak0 + block-relative rbhAge, count ak0 multiplicity
	type txRef struct {
		predFee        uint64
		ti, ak0, allDB uint32
		ai             int32
		nW, numLUT     uint16
		feeExact       bool
	}
	refs := make([]txRef, 0, totalTxs)
	ak0Cnt := make([]uint32, nPK)

	var lastRBH [32]byte
	var hasLastRBH, lastRBHInBlk, lastRBHHasID bool
	var lastRBHSIdx int
	var lastRBHID uint32

	blkIdx := 0
	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				blkIdx++
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					wAK0.WriteUvarint(0)
					continue
				}
				ak0 := InvalidGID
				if tx.AKCount == 0 {
					wAK0.WriteUvarint(1)
				} else {
					ak0 = l2gA[a.AKs[tx.AKStart].PK]
					wAK0.WriteUvarint(uint64(ak0) + 2)
					ak0Cnt[ak0]++
				}
				if !hasLastRBH || tx.RecentBlockhash != lastRBH {
					lastRBH, hasLastRBH = tx.RecentBlockhash, true
					if sIdx, ok := d.BlockToBHIdx[lastRBH]; ok {
						lastRBHInBlk, lastRBHSIdx, lastRBHHasID = true, int(sIdx), false
					} else {
						lastRBHInBlk, lastRBHID = false, d.ExtBHID[lastRBH]
					}
				}
				if lastRBHInBlk {
					if lastRBHSIdx < blkIdx && blkIdx-lastRBHSIdx <= 254 {
						wRbh.PutByte(byte(blkIdx - lastRBHSIdx))
					} else {
						if !lastRBHHasID {
							lastRBHID, lastRBHHasID = d.BlockhashID[lastRBH], true
						}
						wRbh.PutByte(255)
						wRbh.WriteUvarint(uint64(lastRBHID))
					}
				} else {
					wRbh.PutByte(0)
					wRbh.WriteUvarint(uint64(lastRBHID))
				}
				refs = append(refs, txRef{ai: int32(ai), ti: ti, ak0: ak0})
			}
			blkIdx++
		}
	}

	// Order A: stable counting sort grouping multi-tx ak0s together, single-tx chronological
	orderA, multiTot := buildOrderA(len(refs), ak0Cnt,
		func(i int) uint32 { return refs[i].ak0 },
		func(i int) uint32 { return uint32(i) },
	)

	// Pass 2a (Order A): deterministic parallel emission of wFlags & wAKFlags + shapeKeys + allDB
	nOrd := len(orderA)
	shapeKeys := make([]uint32, nOrd)
	cbGID := d.ComputeBudgetGID
	nChunks := 1
	if nOrd >= 4096 {
		nChunks = 8
	}
	flagChunks, akfChunks := make([][]byte, nChunks), make([][]byte, nChunks)
	runPar(nChunks, nChunks, func(cLo, cHi int) {
		for ci := cLo; ci < cHi; ci++ {
			lo, hi := ci*nOrd/nChunks, (ci+1)*nOrd/nChunks
			wFl, wAKF := NewByteWriter((hi-lo)*2+16), NewByteWriter((hi-lo)*3+16)
			for oi := lo; oi < hi; oi++ {
				ref := &refs[orderA[oi]]
				a, l2gA := arenas[ref.ai], l2g[ref.ai]
				tx := &a.Txs[ref.ti]

				atlW, atlR := 0, 0
				hasATLs := tx.Flags&TxFlagHasATLs != 0
				if hasATLs {
					for k := uint32(0); k < uint32(tx.ATLCount); k++ {
						atl := &a.ATLs[tx.ATLStart+k]
						atlW, atlR = atlW+int(atl.WOLen), atlR+int(atl.ROLen)
					}
				}

				aks := a.AKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)]
				akCount := len(aks)
				var cnt [6]uint8
				canCompact := akCount <= 255
				if canCompact {
					var prev uint8
					for i := range aks {
						fl := aks[i].Flags
						if fl > 5 || (i > 0 && fl < prev) {
							canCompact = false
							break
						}
						prev = fl
						cnt[fl]++
					}
				}
				var nW, numLUT, statAK, statNW int
				if canCompact {
					statNW = int(cnt[0]) + int(cnt[2])
					statAK = statNW + int(cnt[1]) + int(cnt[3])
					numLUT = int(cnt[4]) + int(cnt[5])
					nW = statNW + int(cnt[4])
					if !hasATLs && numLUT != 0 {
						canCompact = false
					}
				} else {
					for i := range aks {
						fl := aks[i].Flags
						if IsAccountKeyWritable(fl) {
							nW++
							if fl < 4 {
								statNW++
							}
						}
						if fl >= 4 {
							numLUT++
						} else {
							statAK++
						}
					}
				}
				stdFlags := canCompact &&
					(!hasATLs || (int(cnt[4]) == atlW && int(cnt[5]) == atlR)) &&
					int(cnt[0]) == int(tx.SigCount) && cnt[1] == 0

				var cfg *CompactTxConfig
				hasCfg := tx.Flags&TxFlagHasTxCfg != 0
				if hasCfg {
					cfg = &a.TxConfigs[tx.TxCfgIdx]
				}
				hasLim, lim, hasPrice, price, allDB := extractCBTx(a.Instrs, a.RawBytes, tx.TopInsStart, tx.TopInsCount, l2gA, cbGID, true)
				predFee := predictTxFee(int(tx.SigCount), int(tx.TopInsCount), hasLim, lim, hasPrice, price, hasCfg, cfg)
				feeExact := tx.Fee == predFee
				hasTB := tx.PreTBCount > 0 || tx.PostTBCount > 0

				fl := ((tx.VersionKind & 3) << wireTxFlagVerShift) |
					bflag(hasATLs, wireTxFlagHasATLs) | bflag(hasCfg, wireTxFlagHasTxCfg) |
					bflag(tx.Flags&TxFlagHasReturnData != 0, wireTxFlagHasRD) |
					bflag(hasTB, wireTxFlagHasTB) | bflag(feeExact, wireTxFlagFeeExact)
				sub := bflag(tx.SigCount != 1, wireSubSigNotOne) |
					bflag(tx.Flags&TxFlagErrIsNull == 0, wireSubErrNonNull) |
					bflag(tx.Flags&TxFlagStatusIsOkNull == 0, wireSubStatusNonOk) |
					bflag(tx.Flags&TxFlagRewardsIsNull == 0, wireSubRewardsNonNul) |
					bflag(tx.Flags&TxFlagTBUnunified != 0, wireSubTBUnunified) |
					bflag(!stdFlags, wireSubFlagsExc) |
					bflag(tx.Flags&TxFlagRetDataRaw != 0, wireSubRDRaw)
				if sub != 0 {
					wFl.PutByte(fl | wireTxFlagNonStd)
					wFl.PutByte(sub)
					if sub&wireSubSigNotOne != 0 {
						wFl.WriteUvarint(uint64(tx.SigCount))
					}
				} else {
					wFl.PutByte(fl)
				}

				if stdFlags {
					wAKF.PutByte(cnt[2])
					wAKF.PutByte(cnt[3])
				} else if canCompact {
					wAKF.PutByte(0)
					wAKF.WriteBytesRaw(cnt[:4])
					if hasATLs {
						wAKF.PutByte(cnt[4])
						wAKF.PutByte(cnt[5])
					}
				} else {
					wAKF.PutByte(1)
					wAKF.WriteUvarint(uint64(akCount))
					for i := range aks {
						wAKF.PutByte(aks[i].Flags)
					}
				}

				ref.predFee, ref.feeExact, ref.allDB, ref.nW, ref.numLUT = predFee, feeExact, allDB, uint16(nW), uint16(numLUT)
				shapeKeys[oi] = makeMetaShapeLo(tx.VersionKind, hasATLs, hasCfg, hasTB, statAK, statNW)
			}
			flagChunks[ci], akfChunks[ci] = wFl.Buf, wAKF.Buf
		}
	})
	flagsBuf, akFlagsBuf := concatByteSlices(flagChunks), concatByteSlices(akfChunks)

	// Order B: fast per-ak0 stable sort + tail radix sort on 32-bit shapeKeys
	sortOrderB(orderA, shapeKeys, ak0Cnt, multiTot)
	orderB := orderA

	// Pass 2b (Order B): emit LUTs, TxConfig, static AKs[1..], Fee, CU, Cost
	lutCache := make(map[uint64]uint32, 32768)
	lastCU, seenCU := make([]uint64, nPK), make([]bool, nPK)
	hasWSOL, hasUSDC := d.WSOLGID != InvalidGID, d.USDCGID != InvalidGID
	// Pigeonhole fast-path: skip reverse map verification when ATAByTriple / PDA1ByKey are bijective (100% of real archives).
	ataBijective := len(d.ATAByTriple) == len(d.EncATA)
	pda1Bijective := len(d.PDA1ByKey) == len(d.EncPDA1)
	ataMatches := func(g, oG, mG uint32, pb uint8) bool {
		if ataBijective {
			return true
		}
		rev, ok := d.LookupATAByTriple(oG, mG, pb)
		return ok && rev == g
	}

	var slots []uint64
	var txGIDs []uint32
	var statOrder []int
	var knownGID [256]uint32
	var knownIdx [256]uint8

	for _, rIdx := range orderB {
		ref := &refs[rIdx]
		a, l2gA := arenas[ref.ai], l2g[ref.ai]
		tx := &a.Txs[ref.ti]

		// 1. LUTs
		slots = slots[:0]
		if tx.Flags&TxFlagHasATLs != 0 {
			wLUT.WriteUvarint(uint64(tx.ATLCount))
			for k := uint32(0); k < uint32(tx.ATLCount); k++ {
				atl := &a.ATLs[tx.ATLStart+k]
				lutG := l2gA[atl.AccountKeyPK]
				wLUT.WriteUvarint(uint64(lutG))
				wLUT.WriteUvarint(uint64(atl.ROLen))
				wLUT.WriteBytesRaw(a.ATLU8s[atl.ROStart : atl.ROStart+uint32(atl.ROLen)])
				wLUT.WriteUvarint(uint64(atl.WOLen))
				wo := a.ATLU8s[atl.WOStart : atl.WOStart+uint32(atl.WOLen)]
				wLUT.WriteBytesRaw(wo)
				for _, wi := range wo {
					slots = append(slots, lutKey(lutG, wi))
				}
			}
			for k := uint32(0); k < uint32(tx.ATLCount); k++ {
				atl := &a.ATLs[tx.ATLStart+k]
				lutG := l2gA[atl.AccountKeyPK]
				for _, ri := range a.ATLU8s[atl.ROStart : atl.ROStart+uint32(atl.ROLen)] {
					slots = append(slots, lutKey(lutG, ri))
				}
			}
		}

		// 2. TxConfig
		if tx.Flags&TxFlagHasTxCfg != 0 {
			cfg := &a.TxConfigs[tx.TxCfgIdx]
			nm := cfg.NullMask
			wCfgMask.PutByte(nm)
			if nm&TxCfgRawFallback == 0 {
				cfgW := [4]*ByteWriter{wCfgCU, wCfgHeap, wCfgLoad, wCfgPrio}
				cfgV := [4]uint64{cfg.ComputeUnitLimit, cfg.HeapSize, cfg.LoadedAccountsDataSizeLimit, cfg.PriorityFee}
				cfgB := [4]uint8{TxCfgNullCU, TxCfgNullHeap, TxCfgNullLoaded, TxCfgNullPrio}
				for i, b := range cfgB {
					if nm&b == 0 {
						cfgW[i].WriteUvarint(cfgV[i])
					}
				}
			}
		}

		// 3. AccountKey GIDs (ak0 already emitted; LUT cache + static AKs[1..] with ATA/PDA1 shortcuts)
		aks := a.AKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)]
		akCount := len(aks)
		if cap(txGIDs) < akCount {
			txGIDs = make([]uint32, akCount)
		} else {
			txGIDs = txGIDs[:akCount]
		}
		for i := range aks {
			txGIDs[i] = l2gA[aks[i].PK]
		}
		nKnown, ak0, ak0Known := 0, ref.ak0, false
		if akCount > 0 {
			knownGID[0], knownIdx[0], nKnown, ak0Known = ak0, 0, 1, true
		}

		useLUTCache := int(ref.numLUT) > 0 && len(slots) == int(ref.numLUT)
		if useLUTCache {
			sIdx := 0
			for i := range aks {
				if aks[i].Flags < 4 {
					continue
				}
				sk, g := slots[sIdx], txGIDs[i]
				sIdx++
				if prevG, hit := lutCache[sk]; !hit || prevG != g {
					if hit {
						wLUTHit.WriteBit(1)
					}
					wLUTMiss.WriteUvarint(uint64(g))
					lutCache[sk] = g
				} else {
					wLUTHit.WriteBit(0)
				}
				if i > 0 && i < 255 {
					knownGID[nKnown], knownIdx[nKnown] = g, uint8(i)
					nKnown++
				}
			}
		}

		statOrder = buildStatOrder(aks, useLUTCache, statOrder)
		for _, j := range statOrder {
			g := txGIDs[j]
			encoded := false
			if oG, mG, pb, ok := d.LookupATA(g); ok {
				if ak0Known && hasWSOL && oG == ak0 && mG == d.WSOLGID && pb == 0 && ataMatches(g, ak0, d.WSOLGID, 0) {
					wStat.WriteUvarint(0)
					encoded = true
				} else if ak0Known && hasUSDC && oG == ak0 && mG == d.USDCGID && pb == 0 && ataMatches(g, ak0, d.USDCGID, 0) {
					wStat.WriteUvarint(1)
					encoded = true
				}
				if !encoded {
					oIdx, mIdx := -1, -1
					for k := 0; k < nKnown && (oIdx < 0 || mIdx < 0); k++ {
						if oIdx < 0 && knownGID[k] == oG && knownIdx[k] < 128 {
							oIdx = int(knownIdx[k])
						}
						if mIdx < 0 && knownGID[k] == mG {
							mIdx = int(knownIdx[k])
						}
					}
					if oIdx >= 0 && mIdx >= 0 && ataMatches(g, oG, mG, pb) {
						wStat.WriteUvarint(2)
						wStat.PutByte((uint8(oIdx) << 1) | (pb & 1))
						wStat.PutByte(uint8(mIdx))
						encoded = true
					}
				}
			} else if ak0Known {
				if rl, sG, ok := d.LookupPDA1(g); ok && sG == ak0 && rl < numPDA1Rules && (pda1Bijective || d.PDA1ByKey[PDA1SeedKey{SeedGID: ak0, Rule: rl}] == g) {
					wStat.WriteUvarint(3 + uint64(rl))
					encoded = true
				}
			}
			if !encoded {
				wStat.WriteUvarint(uint64(g) + wstatLitOffset)
			}
			if j < 255 {
				knownGID[nKnown], knownIdx[nKnown] = g, uint8(j)
				nKnown++
			}
		}

		// 4. Fee residual, CU ak0-delta, CostUnits mod-8
		if !ref.feeExact {
			wFee.WriteSvarint(int64(tx.Fee - ref.predFee))
		}
		cuVal := int64(tx.ComputeUnitsConsumed)
		if ak0 != InvalidGID && int(ak0) < nPK {
			if seenCU[ak0] {
				cuVal -= int64(lastCU[ak0])
			} else {
				seenCU[ak0] = true
			}
			lastCU[ak0] = tx.ComputeUnitsConsumed
		}
		wCU.WriteSvarint(cuVal)
		baseEst := int64(tx.ComputeUnitsConsumed) + int64(720*int(tx.SigCount)) + int64(300*int(ref.nW)) + int64(ref.allDB/4)
		remCost := int64(tx.CostUnits) - baseEst
		if remCost%8 == 0 {
			wCostNonMod8.WriteBit(0)
			wCost.WriteSvarint(remCost / 8)
		} else {
			wCostNonMod8.WriteBit(1)
			wCost.WriteSvarint(remCost)
		}
	}

	return PackSubStreams(
		wAK0.Buf, flagsBuf, akFlagsBuf,
		wCfgMask.Buf, wCfgCU.Buf, wCfgHeap.Buf, wCfgLoad.Buf, wCfgPrio.Buf,
		wLUT.Buf, wLUTHit.Finish(), wLUTMiss.Buf, wStat.Buf,
		wFee.Buf, wCU.Buf, wCost.Buf, wCostNonMod8.Finish(), wRbh.Buf,
	)
}

func fillAKFlags(aks []CompactAK, pos, n int, fl uint8) int {
	for end := pos + n; pos < end; pos++ {
		aks[pos].Flags = fl
	}
	return pos
}

func DecodeTxMetaAndAccounts(data []byte, rFallback *ByteReader, d *GlobalDict, out *DecodedArchive) ([]TxDecodeMetaInfo, error) {
	subs, err := UnpackSubStreams(data, 17)
	if err != nil {
		return nil, err
	}
	sAK0, sFlags, sAKFlags := newBinScanner(subs[0]), newBinScanner(subs[1]), newBinScanner(subs[2])
	sCfgMask, sCfgCU, sCfgHeap, sCfgLoad, sCfgPrio := newBinScanner(subs[3]), newBinScanner(subs[4]), newBinScanner(subs[5]), newBinScanner(subs[6]), newBinScanner(subs[7])
	sLUT, rLUTHit, sLUTMiss, sStat := newBinScanner(subs[8]), NewBitReader(subs[9]), newBinScanner(subs[10]), newBinScanner(subs[11])
	sFee, sCU, sCost, rCostNonMod8, sRbh := newBinScanner(subs[12]), newBinScanner(subs[13]), newBinScanner(subs[14]), NewBitReader(subs[15]), newBinScanner(subs[16])

	nPK, numBH, totalTxs := len(d.Pubkeys), len(out.BHStrs), len(out.Txs)
	metaInfo := make([]TxDecodeMetaInfo, totalTxs)
	out.AKs = make([]CompactAK, 0, totalTxs*22)
	out.ATLs, out.ATLU8s, out.TxConfigs = make([]CompactATL, 0, totalTxs/2+16), make([]uint8, 0, totalTxs*2+16), make([]CompactTxConfig, 0, totalTxs/2+16)
	var numBlockBH uint32
	if len(subs[16]) > 0 {
		numBlockBH = uint32(sRbh.uvarint())
	}

	// Pass 1 (chronological): decode ak0 + rbhAge and count ak0 multiplicity
	txAK0, nonFB, ak0Cnt := make([]uint32, totalTxs), make([]uint32, 0, totalTxs), make([]uint32, nPK)
	for bi := range out.Blocks {
		blk := &out.Blocks[bi]
		if blk.HasFallback {
			continue
		}
		for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
			tx := &out.Txs[ti]
			tok := sAK0.uvarint()
			if sAK0.err != nil {
				return nil, fmt.Errorf("solpack: tx %d ak0: %w", ti, sAK0.err)
			}
			if tok == 0 {
				tx.Flags = TxFlagRawFallback
				continue
			}
			if tok == 1 {
				txAK0[ti] = InvalidGID
			} else if g := uint32(tok - 2); int(g) >= nPK {
				return nil, fmt.Errorf("solpack: tx %d ak0 %d >= %d", ti, g, nPK)
			} else {
				txAK0[ti] = g
				ak0Cnt[g]++
			}
			switch rbhB := sRbh.u8(); rbhB {
			case 0, 255:
				bhID := uint32(sRbh.uvarint())
				if rbhB == 0 {
					bhID += numBlockBH
				}
				if sRbh.err == nil && int(bhID) >= numBH {
					return nil, ErrTruncated
				}
				tx.RecentBlockhashID = bhID
			default:
				srcBlk := bi - int(rbhB)
				if srcBlk < 0 || srcBlk >= len(out.Blocks) || out.Blocks[srcBlk].HasFallback {
					return nil, fmt.Errorf("solpack: invalid rbh age %d at block %d", rbhB, bi)
				}
				tx.RecentBlockhashID = out.Blocks[srcBlk].BlockhashID
			}
			if sRbh.err != nil {
				return nil, sRbh.err
			}
			nonFB = append(nonFB, ti)
		}
	}

	// Order A: stable counting sort by ak0
	orderA, multiTot := buildOrderA(len(nonFB), ak0Cnt,
		func(i int) uint32 { return txAK0[nonFB[i]] },
		func(i int) uint32 { return nonFB[i] },
	)

	// Pass 2a (Order A): decode wFlags & wAKFlags and compute Pass-2b 32-bit shape keys
	type tx2aDec struct {
		rawOff   uint32
		rawLen   uint16
		flagMode uint8 // 0=std, 1=compact, 2=raw
		cnt      [6]byte
	}
	dec2a, shapeKeys := make([]tx2aDec, totalTxs), make([]uint32, len(orderA))
	var rawFlagSlab []byte

	for oi, ti := range orderA {
		tx, mi := &out.Txs[ti], &metaInfo[ti]
		fl := sFlags.u8()
		var sub byte
		if fl&wireTxFlagNonStd != 0 {
			sub = sFlags.u8()
		}
		tx.VersionKind = (fl >> wireTxFlagVerShift) & 3
		hasATLs, hasCfg, hasTB := fl&wireTxFlagHasATLs != 0, fl&wireTxFlagHasTxCfg != 0, fl&wireTxFlagHasTB != 0
		tx.Flags = u16flag(hasATLs, TxFlagHasATLs) | u16flag(hasCfg, TxFlagHasTxCfg) |
			u16flag(fl&wireTxFlagHasRD != 0, TxFlagHasReturnData) | u16flag(sub&wireSubRDRaw != 0, TxFlagRetDataRaw) |
			u16flag(sub&wireSubErrNonNull == 0, TxFlagErrIsNull) | u16flag(sub&wireSubStatusNonOk == 0, TxFlagStatusIsOkNull) |
			u16flag(sub&wireSubRewardsNonNul == 0, TxFlagRewardsIsNull) | u16flag(sub&wireSubTBUnunified != 0, TxFlagTBUnunified) |
			u16flag(tx.VersionKind == VerCustom || sub&(wireSubErrNonNull|wireSubStatusNonOk|wireSubRewardsNonNul) != 0, TxFlagHasAuxRaw)
		mi.HasTB, mi.FeeExactPred = hasTB, fl&wireTxFlagFeeExact != 0

		sigCnt := uint16(1)
		if sub&wireSubSigNotOne != 0 {
			sigCnt = uint16(sFlags.uvarint())
		}
		tx.SigCount = sigCnt

		d2 := &dec2a[ti]
		statAK, statNW := 0, 0
		if sub&wireSubFlagsExc == 0 {
			d2.flagMode = 0
			d2.cnt[2], d2.cnt[3] = sAKFlags.u8(), sAKFlags.u8()
			statNW = int(sigCnt) + int(d2.cnt[2])
			statAK = statNW + int(d2.cnt[3])
		} else if sAKFlags.u8() == 0 {
			d2.flagMode = 1
			for k := 0; k < 4; k++ {
				d2.cnt[k] = sAKFlags.u8()
			}
			if hasATLs {
				d2.cnt[4], d2.cnt[5] = sAKFlags.u8(), sAKFlags.u8()
			}
			statNW = int(d2.cnt[0]) + int(d2.cnt[2])
			statAK = statNW + int(d2.cnt[1]) + int(d2.cnt[3])
		} else {
			d2.flagMode = 2
			rawF := sAKFlags.bytes(int(sAKFlags.uvarint()))
			d2.rawOff, d2.rawLen = uint32(len(rawFlagSlab)), uint16(len(rawF))
			rawFlagSlab = append(rawFlagSlab, rawF...)
			for _, f := range rawF {
				if f < 4 {
					statAK++
					if IsAccountKeyWritable(f) {
						statNW++
					}
				}
			}
		}
		if err := firstErr(sFlags.err, sAKFlags.err); err != nil {
			return nil, err
		}
		shapeKeys[oi] = makeMetaShapeLo(tx.VersionKind, hasATLs, hasCfg, hasTB, statAK, statNW)
	}

	// Order B: identical stable shape sub-grouping
	sortOrderB(orderA, shapeKeys, ak0Cnt, multiTot)
	orderB := orderA

	// Pass 2b (Order B): decode LUTs, TxConfig, static AKs[1..], Fee, CU, Cost
	lutCache := make(map[uint64]uint32, 32768)
	lastCU, seenCU := make([]uint64, nPK), make([]bool, nPK)
	var slots []uint64
	var statOrder []int
	var bitErr error

	for _, ti := range orderB {
		tx, mi, d2 := &out.Txs[ti], &metaInfo[ti], &dec2a[ti]

		// 1. LUTs
		slots = slots[:0]
		atlW, atlR := 0, 0
		if tx.Flags&TxFlagHasATLs != 0 {
			nATL := sLUT.uvarint()
			tx.ATLStart, tx.ATLCount = uint32(len(out.ATLs)), uint16(nATL)
			for k := uint64(0); k < nATL && sLUT.err == nil; k++ {
				lgU := sLUT.uvarint()
				if sLUT.err == nil && int(lgU) >= nPK {
					return nil, ErrTruncated
				}
				roLen := int(sLUT.uvarint())
				roBytes := sLUT.bytes(roLen)
				roStart := uint32(len(out.ATLU8s))
				out.ATLU8s = append(out.ATLU8s, roBytes...)

				woLen := int(sLUT.uvarint())
				woBytes := sLUT.bytes(woLen)
				woStart := uint32(len(out.ATLU8s))
				out.ATLU8s = append(out.ATLU8s, woBytes...)

				out.ATLs = append(out.ATLs, CompactATL{
					AccountKeyPK: uint32(lgU), ROStart: roStart, WOStart: woStart,
					ROLen: uint16(roLen), WOLen: uint16(woLen),
				})
				atlW, atlR = atlW+woLen, atlR+roLen
				for _, wi := range woBytes {
					slots = append(slots, lutKey(uint32(lgU), wi))
				}
			}
			for k := uint32(0); k < uint32(tx.ATLCount); k++ {
				atl := &out.ATLs[tx.ATLStart+k]
				for _, ri := range out.ATLU8s[atl.ROStart : atl.ROStart+uint32(atl.ROLen)] {
					slots = append(slots, lutKey(atl.AccountKeyPK, ri))
				}
			}
		}

		// 2. TxConfig
		if tx.Flags&TxFlagHasTxCfg != 0 {
			nm := sCfgMask.u8()
			cfg := CompactTxConfig{NullMask: nm}
			if nm&TxCfgRawFallback == 0 {
				cfgS := [4]*binScanner{&sCfgCU, &sCfgHeap, &sCfgLoad, &sCfgPrio}
				cfgP := [4]*uint64{&cfg.ComputeUnitLimit, &cfg.HeapSize, &cfg.LoadedAccountsDataSizeLimit, &cfg.PriorityFee}
				cfgB := [4]uint8{TxCfgNullCU, TxCfgNullHeap, TxCfgNullLoaded, TxCfgNullPrio}
				for i, b := range cfgB {
					if nm&b == 0 {
						*cfgP[i] = cfgS[i].uvarint()
					}
				}
			}
			tx.TxCfgIdx = uint32(len(out.TxConfigs))
			out.TxConfigs = append(out.TxConfigs, cfg)
		}

		// 3. Reconstruct AK flags directly into out.AKs & decode GIDs
		var akCount, numLUT int
		switch d2.flagMode {
		case 0:
			akCount, numLUT = int(tx.SigCount)+int(d2.cnt[2])+int(d2.cnt[3])+atlW+atlR, atlW+atlR
		case 1:
			for k := 0; k < 6; k++ {
				akCount += int(d2.cnt[k])
			}
			numLUT = int(d2.cnt[4]) + int(d2.cnt[5])
		default:
			akCount = int(d2.rawLen)
		}
		akStart := uint32(len(out.AKs))
		tx.AKStart, tx.AKCount = akStart, uint16(akCount)
		out.AKs = slices.Grow(out.AKs, akCount)
		out.AKs = out.AKs[:int(akStart)+akCount]
		aks := out.AKs[akStart : akStart+uint32(akCount)]
		switch d2.flagMode {
		case 0:
			p := fillAKFlags(aks, 0, int(tx.SigCount), AKTxSignerWritable)
			p = fillAKFlags(aks, p, int(d2.cnt[2]), AKTxNonSignerWritable)
			p = fillAKFlags(aks, p, int(d2.cnt[3]), AKTxNonSignerReadonly)
			p = fillAKFlags(aks, p, atlW, AKLUTNonSignerWritable)
			fillAKFlags(aks, p, atlR, AKLUTNonSignerReadonly)
		case 1:
			p := 0
			for k := uint8(0); k < 6; k++ {
				p = fillAKFlags(aks, p, int(d2.cnt[k]), k)
			}
		default:
			for i, f := range rawFlagSlab[d2.rawOff : d2.rawOff+uint32(d2.rawLen)] {
				aks[i].Flags = f
				if f >= 4 {
					numLUT++
				}
			}
		}

		if akCount > 0 {
			aks[0].PK = txAK0[ti]
		}
		useLUTCache := numLUT > 0 && len(slots) == numLUT
		if useLUTCache {
			sIdx := 0
			for i := 0; i < akCount; i++ {
				if aks[i].Flags < 4 {
					continue
				}
				sk := slots[sIdx]
				sIdx++
				if prevG, hit := lutCache[sk]; hit {
					b, berr := rLUTHit.ReadBit()
					if berr != nil {
						return nil, berr
					}
					if b == 0 {
						aks[i].PK = prevG
						continue
					}
				}
				gv := sLUTMiss.uvarint()
				if sLUTMiss.err == nil && int(gv) >= nPK {
					return nil, ErrTruncated
				}
				lutCache[sk], aks[i].PK = uint32(gv), uint32(gv)
			}
		}

		statOrder = buildStatOrder(aks, useLUTCache, statOrder)
		for _, j := range statOrder {
			tok := sStat.uvarint()
			if sStat.err != nil {
				return nil, sStat.err
			}
			var g uint32
			var ok bool
			switch {
			case tok == 0:
				g, ok = d.LookupATAByTriple(aks[0].PK, d.WSOLGID, 0)
			case tok == 1:
				g, ok = d.LookupATAByTriple(aks[0].PK, d.USDCGID, 0)
			case tok == 2:
				b0, b1 := sStat.u8(), sStat.u8()
				oIdx, pb, mIdx := int(b0>>1), b0&1, int(b1)
				if sStat.err != nil || oIdx >= akCount || mIdx >= akCount {
					return nil, ErrTruncated
				}
				g, ok = d.LookupATAByTriple(aks[oIdx].PK, aks[mIdx].PK, pb)
			case tok >= 3 && tok < wstatLitOffset:
				g, ok = d.PDA1ByKey[PDA1SeedKey{SeedGID: aks[0].PK, Rule: uint8(tok - 3)}]
			default:
				gv := tok - wstatLitOffset
				if int(gv) >= nPK {
					return nil, fmt.Errorf("solpack: static AK gid %d >= %d", gv, nPK)
				}
				g, ok = uint32(gv), true
			}
			if !ok {
				return nil, fmt.Errorf("solpack: missing static AK shortcut tok=%d", tok)
			}
			aks[j].PK = g
		}

		// 4. Fee residual, CU, CostEncoded
		if !mi.FeeExactPred {
			mi.FeeResid = sFee.svarint()
		}
		cuVal := uint64(sCU.svarint())
		if akCount > 0 {
			ak0 := aks[0].PK
			if seenCU[ak0] {
				cuVal += lastCU[ak0]
			} else {
				seenCU[ak0] = true
			}
			lastCU[ak0] = cuVal
		}
		tx.ComputeUnitsConsumed = cuVal
		cb, berr := rCostNonMod8.ReadBit()
		if berr != nil {
			bitErr = berr
			break
		}
		mi.CostNonMod8, mi.CostEncoded = cb != 0, sCost.svarint()
	}
	if err := firstErr(bitErr, sLUT.err, sLUTMiss.err, sCfgMask.err, sCfgCU.err, sCfgHeap.err, sCfgLoad.err, sCfgPrio.err, sStat.err, sFee.err, sCU.err, sCost.err); err != nil {
		return nil, err
	}

	// Pass 3 (chronological): assign SigStart and consume all rFallback slices in exact EncodeFramingAndFallbacks order
	var fbErr error
	var sigCursor uint32
	fbIf := func(cond bool, off, ln *uint32) {
		if cond {
			*off, *ln = scanFB(rFallback, out, &fbErr)
		}
	}
	for bi := range out.Blocks {
		blk := &out.Blocks[bi]
		if blk.HasFallback {
			continue
		}
		for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
			tx := &out.Txs[ti]
			if tx.Flags&TxFlagRawFallback != 0 {
				fbIf(true, &tx.RawFallbackOff, &tx.RawFallbackLen)
				continue
			}
			tx.SigStart = sigCursor
			sigCursor += uint32(tx.SigCount)
			if tx.Flags&TxFlagHasAuxRaw != 0 {
				tx.AuxRawIdx = uint32(len(out.TxAuxRaw))
				var aux CompactTxAuxRaw
				fbIf(tx.VersionKind == VerCustom, &aux.VersionOff, &aux.VersionLen)
				fbIf(tx.Flags&TxFlagErrIsNull == 0, &aux.ErrOff, &aux.ErrLen)
				fbIf(tx.Flags&TxFlagStatusIsOkNull == 0, &aux.StatusOff, &aux.StatusLen)
				fbIf(tx.Flags&TxFlagRewardsIsNull == 0, &aux.RewardsOff, &aux.RewardsLen)
				out.TxAuxRaw = append(out.TxAuxRaw, aux)
			}
			if tx.Flags&TxFlagHasTxCfg != 0 {
				cfg := &out.TxConfigs[tx.TxCfgIdx]
				fbIf(cfg.NullMask&TxCfgRawFallback != 0, &cfg.RawOff, &cfg.RawLen)
			}
		}
	}
	if fbErr != nil {
		return nil, fbErr
	}
	return metaInfo, nil
}

func FinalizeTxFees(out *DecodedArchive, metaInfo []TxDecodeMetaInfo, cbGID uint32) {
	for ti := range out.Txs {
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 {
			continue
		}
		var cfg *CompactTxConfig
		hasCfg := tx.Flags&TxFlagHasTxCfg != 0
		if hasCfg {
			cfg = &out.TxConfigs[tx.TxCfgIdx]
		}
		hasLim, lim, hasPrice, price, _ := extractCBTx(out.Instrs, out.RawBytes, tx.TopInsStart, tx.TopInsCount, nil, cbGID, false)
		tx.Fee = predictTxFee(int(tx.SigCount), int(tx.TopInsCount), hasLim, lim, hasPrice, price, hasCfg, cfg)
		if !metaInfo[ti].FeeExactPred {
			tx.Fee += uint64(metaInfo[ti].FeeResid)
		}
	}
}

func FinalizeTxCosts(out *DecodedArchive, metaInfo []TxDecodeMetaInfo) {
	for ti := range out.Txs {
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 {
			continue
		}
		nW, allDB := 0, 0
		for _, ak := range out.AKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)] {
			if IsAccountKeyWritable(ak.Flags) {
				nW++
			}
		}
		for j := uint32(0); j < uint32(tx.TopInsCount); j++ {
			allDB += InstrWireDataSize(&out.Instrs[tx.TopInsStart+j])
		}
		baseEst := int64(tx.ComputeUnitsConsumed) + int64(720*int(tx.SigCount)) + int64(300*nW) + int64(allDB/4)
		mi := &metaInfo[ti]
		rem := mi.CostEncoded
		if !mi.CostNonMod8 {
			rem *= 8
		}
		tx.CostUnits = uint64(baseEst + rem)
	}
}

// =============================================================================
// SECTION 12: SIMPLE RETURN DATA + COMPACT BIT-PACKED KEY-ORDER STREAMS
// =============================================================================

type symCnt[T ~byte | ~uint16] struct {
	v T
	c int
}

func selectTop6[T ~byte | ~uint16](syms []symCnt[T]) int {
	top := min(6, len(syms))
	for i := 0; i < top; i++ {
		best := i
		for j := i + 1; j < len(syms); j++ {
			if syms[j].c > syms[best].c || (syms[j].c == syms[best].c && syms[j].v < syms[best].v) {
				best = j
			}
		}
		syms[i], syms[best] = syms[best], syms[i]
	}
	return top
}

func writeOrderEscapes[T ~byte | ~uint16](w *ByteWriter, escIdx []int, escVal []T, rawByte bool) {
	w.WriteUvarint(uint64(len(escIdx)))
	prev := 0
	for i, idx := range escIdx {
		w.WriteUvarint(uint64(idx - prev))
		if rawByte {
			w.PutByte(byte(escVal[i]))
		} else {
			w.WriteUvarint(uint64(escVal[i]))
		}
		prev = idx
	}
}

func readOrderEscapes[T ~byte | ~uint16](sc *binScanner, out []T, rawByte bool) error {
	nEsc := sc.uvarint()
	for pos, e := 0, uint64(0); e < nEsc && sc.err == nil; e++ {
		pos += int(sc.uvarint())
		var v T
		if rawByte {
			v = T(sc.u8())
		} else {
			v = T(sc.uvarint())
		}
		if sc.err == nil {
			if pos < 0 || pos >= len(out) {
				return ErrTruncated
			}
			out[pos] = v
		}
	}
	return sc.err
}

func encodeOrderBytes(vals []byte) []byte {
	n := len(vals)
	if n == 0 {
		return nil
	}
	var hist [256]int
	for _, v := range vals {
		hist[v]++
	}
	w := NewByteWriter(16)
	w.WriteUvarint(uint64(n))
	if hist[0] == n {
		w.PutByte(0)
		return w.Buf
	}
	var syms [256]symCnt[byte]
	ns := 0
	for v := 0; v < 256; v++ {
		if hist[v] > 0 {
			syms[ns] = symCnt[byte]{byte(v), hist[v]}
			ns++
		}
	}
	top := selectTop6(syms[:ns])
	var cov [7]int
	for i := 0; i < 6; i++ {
		cov[i+1] = cov[i]
		if i < top {
			cov[i+1] += syms[i].c
		}
	}
	var mode byte
	var k int
	switch {
	case cov[2]*100 >= n*98:
		mode, k = 1, 2
	case cov[4]*100 >= n*95:
		mode, k = 2, 4
	case cov[6]*100 >= n*92:
		mode, k = 3, 6
	default:
		w.PutByte(4)
		w.WriteBytesRaw(vals)
		return w.Buf
	}

	var pal [6]byte
	var lut [256]int8
	for i := range lut {
		lut[i] = -1
	}
	for i := 0; i < min(k, top); i++ {
		pal[i] = syms[i].v
		lut[pal[i]] = int8(i)
	}

	var packed []byte
	var escIdx []int
	var escVal []byte
	if mode <= 2 {
		sh, bShift := uint(4-mode), uint(mode-1)
		packed = make([]byte, (n+(1<<sh)-1)>>sh)
		for i, v := range vals {
			if c := lut[v]; c < 0 {
				escIdx, escVal = append(escIdx, i), append(escVal, v)
			} else if c != 0 {
				packed[i>>sh] |= byte(c) << ((uint(i) & ((1 << sh) - 1)) << bShift)
			}
		}
	} else {
		packed = make([]byte, (n+2)/3)
		for i := 0; i < n; i += 3 {
			var b byte
			mult := byte(1)
			for t := 0; t < 3 && i+t < n; t++ {
				if c := lut[vals[i+t]]; c < 0 {
					escIdx, escVal = append(escIdx, i+t), append(escVal, vals[i+t])
				} else {
					b += byte(c) * mult
				}
				mult *= 6
			}
			packed[i/3] = b
		}
	}

	w.PutByte(mode)
	w.WriteBytesRaw(pal[:k])
	w.WriteBytesRaw(packed)
	writeOrderEscapes(w, escIdx, escVal, true)
	return w.Buf
}

func decodeOrderBytes(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	sc := newBinScanner(data)
	n := int(sc.uvarint())
	if sc.err != nil || n == 0 {
		return nil, sc.err
	}
	mode := sc.u8()
	if sc.err != nil {
		return nil, sc.err
	}
	out := make([]byte, n)
	switch mode {
	case 0:
		return out, nil
	case 4:
		copy(out, sc.bytes(n))
		return out, sc.err
	case 1, 2, 3:
		pal := sc.bytes(int(mode) * 2)
		pLens := [4]int{0, (n + 7) / 8, (n + 3) / 4, (n + 2) / 3}
		packed := sc.bytes(pLens[mode])
		if sc.err != nil {
			return nil, sc.err
		}
		if mode <= 2 {
			sh, bShift, mask := uint(4-mode), uint(mode-1), byte((1<<(1<<(mode-1)))-1)
			for i := 0; i < n; i++ {
				out[i] = pal[(packed[i>>sh]>>((uint(i)&((1<<sh)-1))<<bShift))&mask]
			}
		} else {
			for i := 0; i < n; i += 3 {
				b := packed[i/3]
				c0, b := b%6, b/6
				c1, c2 := b%6, b/6
				if c2 >= 6 {
					return nil, fmt.Errorf("solpack: invalid base6 order byte")
				}
				out[i] = pal[c0]
				if i+1 < n {
					out[i+1] = pal[c1]
				}
				if i+2 < n {
					out[i+2] = pal[c2]
				}
			}
		}
		return out, readOrderEscapes(&sc, out, true)
	default:
		return nil, fmt.Errorf("solpack: unknown order mode %d", mode)
	}
}

func encodeOrderU16(vals []uint16) []byte {
	n := len(vals)
	if n == 0 {
		return nil
	}
	w := NewByteWriter(32)
	w.WriteUvarint(uint64(n))
	if !slices.ContainsFunc(vals, func(v uint16) bool { return v != 0 }) {
		w.PutByte(0)
		return w.Buf
	}
	freq := make(map[uint16]int, 16)
	for _, v := range vals {
		freq[v]++
	}
	syms := make([]symCnt[uint16], 0, len(freq))
	for v, c := range freq {
		syms = append(syms, symCnt[uint16]{v, c})
	}
	top := selectTop6(syms)
	var pal [6]uint16
	for i := 0; i < top; i++ {
		pal[i] = syms[i].v
	}
	idxBytes := make([]byte, n)
	var escIdx []int
	var escVal []uint16
	for i, v := range vals {
		if p := slices.Index(pal[:top], v); p >= 0 {
			idxBytes[i] = byte(p)
		} else {
			escIdx, escVal = append(escIdx, i), append(escVal, v)
		}
	}
	w.PutByte(1)
	w.PutByte(byte(top))
	for p := 0; p < top; p++ {
		w.WriteUvarint(uint64(pal[p]))
	}
	w.WriteLenBytes(encodeOrderBytes(idxBytes))
	writeOrderEscapes(w, escIdx, escVal, false)
	return w.Buf
}

func decodeOrderU16(data []byte) ([]uint16, error) {
	if len(data) == 0 {
		return nil, nil
	}
	sc := newBinScanner(data)
	n := int(sc.uvarint())
	if sc.err != nil || n == 0 {
		return nil, sc.err
	}
	mode := sc.u8()
	if sc.err != nil {
		return nil, sc.err
	}
	out := make([]uint16, n)
	if mode == 0 {
		return out, nil
	}
	if mode != 1 {
		return nil, fmt.Errorf("solpack: unknown order16 mode %d", mode)
	}
	mB := sc.u8()
	if sc.err != nil || mB == 0 || mB > 6 {
		return nil, fmt.Errorf("solpack: invalid order16 pal len %d", mB)
	}
	var pal [6]uint16
	for p := 0; p < int(mB); p++ {
		pal[p] = uint16(sc.uvarint())
	}
	packed := scanLenBytes(&sc)
	if sc.err != nil {
		return nil, sc.err
	}
	idxBytes, err := decodeOrderBytes(packed)
	if err != nil || len(idxBytes) != n {
		return nil, fmt.Errorf("solpack: order16 len mismatch")
	}
	for i, idx := range idxBytes {
		if int(idx) >= int(mB) {
			return nil, ErrTruncated
		}
		out[i] = pal[idx]
	}
	return out, readOrderEscapes(&sc, out, false)
}

func tagHasParsedOrder(tag ParsedTag) bool { return tag != PTGeneric && tag != PTMemoString }
func tagHasInfoOrder(tag ParsedTag) bool {
	return tag != PTGeneric && tag != PTMemoString && tag != PTInitImmutableOwner && tag != PTSyncNative
}

const (
	koTx, koTr, koMsg, koRD, koCfg, koAK, koATL, koTB, koUIT, koIx3, koIx4, koInG, koPar, koParUIT = 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13
	koCount                                                                                        = 14
)

var koSubIdx = [koCount]int{5, 6, 7, 8, 13, 14, 15, 16, 17, 18, 19, 20, 21, 23}
var koInitCap = [koCount]int{65536, 65536, 65536, 4096, 32768, 262144, 16384, 131072, 131072, 8192, 131072, 32768, 65536, 32768}

func EncodeReturnDataAndKeyOrder(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict) []byte {
	wRDProg, wRDLen, wRDPay, wRDFB := NewByteWriter(4096), NewByteWriter(4096), NewByteWriter(65536), NewByteWriter(64)
	wBlkO, wMetaEsc := NewByteWriter(1024), NewByteWriter(256)
	wMeta0, wMeta1, wMeta2 := NewByteWriter(65536), NewByteWriter(65536), NewByteWriter(65536)

	var ord [koCount][]byte
	for i, c := range koInitCap {
		ord[i] = make([]byte, 0, c)
	}
	var infoByTag [14][]uint16

	encTBOrd := func(tbs []CompactTB) {
		for i := range tbs {
			if tb := &tbs[i]; tb.Flags&TBFlagRawFallback == 0 {
				ord[koTB], ord[koUIT] = append(ord[koTB], tb.TBOrder), append(ord[koUIT], tb.UITOrder)
			}
		}
	}
	encInsOrd := func(a *StripeArena, start uint32, cnt uint16) {
		for k := uint32(0); k < uint32(cnt); k++ {
			ins := &a.Instrs[start+k]
			if ins.SHMode() == SHOmitted {
				ord[koIx3] = append(ord[koIx3], ins.IxOrder)
			} else {
				ord[koIx4] = append(ord[koIx4], ins.IxOrder)
			}
			if ins.IsParsed() && tagHasParsedOrder(ins.Tag) {
				pp := &a.ParsedPayloads[ins.AuxStart]
				ord[koPar] = append(ord[koPar], pp.ParsedOrder)
				if tagHasInfoOrder(ins.Tag) && int(ins.Tag) < len(infoByTag) {
					infoByTag[ins.Tag] = append(infoByTag[ins.Tag], pp.InfoOrder)
				}
				if ins.Tag == PTTransferChecked {
					ord[koParUIT] = append(ord[koParUIT], pp.UITOrder)
				}
			}
		}
	}

	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			wBlkO.WriteUvarint(uint64(blk.Order))
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				if tx.Flags&TxFlagHasReturnData != 0 {
					raw := a.RawBytes[tx.RetDataOff : tx.RetDataOff+tx.RetDataLen]
					if tx.Flags&TxFlagRetDataRaw != 0 {
						wRDFB.WriteLenBytes(raw)
					} else {
						wRDProg.WriteUvarint(uint64(l2gA[tx.RetDataProg]))
						wRDLen.WriteUvarint(uint64(len(raw)))
						wRDPay.WriteBytesRaw(raw)
						ord[koRD] = append(ord[koRD], tx.RDOrder)
					}
				}
				ord[koTx], ord[koTr], ord[koMsg] = append(ord[koTx], tx.TxOrder), append(ord[koTr], tx.TrOrder), append(ord[koMsg], tx.MsgOrder)
				wMeta0.PutByte(tx.MetaOrder[0])
				wMeta1.PutByte(tx.MetaOrder[1])
				wMeta2.PutByte(tx.MetaOrder[2])
				if tx.MetaOrder[2] == 0xFE {
					wMetaEsc.WriteBytesRaw(a.MetaEsc[tx.MetaEscIdx][:])
				}
				if tx.Flags&TxFlagHasTxCfg != 0 {
					if cfg := &a.TxConfigs[tx.TxCfgIdx]; cfg.NullMask&TxCfgRawFallback == 0 {
						ord[koCfg] = append(ord[koCfg], cfg.Order)
					}
				}
				for k := uint32(0); k < uint32(tx.AKCount); k++ {
					ord[koAK] = append(ord[koAK], a.AKs[tx.AKStart+k].Order)
				}
				for k := uint32(0); k < uint32(tx.ATLCount); k++ {
					ord[koATL] = append(ord[koATL], a.ATLs[tx.ATLStart+k].Order)
				}
				encTBOrd(a.TBs[tx.PreTBStart : tx.PreTBStart+uint32(tx.PreTBCount)])
				encTBOrd(a.TBs[tx.PostTBStart : tx.PostTBStart+uint32(tx.PostTBCount)])
				encInsOrd(a, tx.TopInsStart, tx.TopInsCount)
				for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
					ig := &a.InGrps[tx.InGrpStart+g]
					ord[koInG] = append(ord[koInG], ig.Order)
					encInsOrd(a, ig.InsStart, ig.InsCount)
				}
			}
		}
	}

	var infoSubs [14][]byte
	for t := range infoByTag {
		if len(infoByTag[t]) > 0 {
			infoSubs[t] = encodeOrderU16(infoByTag[t])
		}
	}
	var subs [24][]byte
	subs[0], subs[1], subs[2], subs[3], subs[4] = wRDProg.Buf, wRDLen.Buf, wRDPay.Buf, wRDFB.Buf, wBlkO.Buf
	subs[9], subs[10], subs[11], subs[12], subs[22] = wMeta0.Buf, wMeta1.Buf, wMeta2.Buf, wMetaEsc.Buf, PackSubStreams(infoSubs[:]...)
	for i, si := range koSubIdx {
		subs[si] = encodeOrderBytes(ord[i])
	}
	return PackSubStreams(subs[:]...)
}

func DecodeReturnDataAndKeyOrder(data []byte, out *DecodedArchive) error {
	subs, err := UnpackSubStreams(data, 24)
	if err != nil {
		return err
	}
	sRDProg, sRDLen, sRDPay, sRDFB := newBinScanner(subs[0]), newBinScanner(subs[1]), newBinScanner(subs[2]), newBinScanner(subs[3])
	sBlkO := newBinScanner(subs[4])
	sMeta0, sMeta1, sMeta2, sMetaEsc := newBinScanner(subs[9]), newBinScanner(subs[10]), newBinScanner(subs[11]), newBinScanner(subs[12])
	out.RawBytes = slices.Grow(out.RawBytes, len(subs[2])+len(subs[3]))

	var ordBufs [koCount][]byte
	var ordPos [koCount]int
	for i, si := range koSubIdx {
		if ordBufs[i], err = decodeOrderBytes(subs[si]); err != nil {
			return err
		}
	}
	infoSubs, err := UnpackSubStreams(subs[22], 14)
	if err != nil {
		return err
	}
	var infoByTag [14][]uint16
	var infoPos [14]int
	for t := 0; t < 14; t++ {
		if len(infoSubs[t]) > 0 {
			if infoByTag[t], err = decodeOrderU16(infoSubs[t]); err != nil {
				return err
			}
		}
	}

	var decErr error
	nextB := func(k int) byte {
		if decErr != nil {
			return 0
		}
		p := ordPos[k]
		if p >= len(ordBufs[k]) {
			decErr = ErrTruncated
			return 0
		}
		ordPos[k] = p + 1
		return ordBufs[k][p]
	}
	decTBOrd := func(tbs []CompactTB) {
		for i := range tbs {
			if tb := &tbs[i]; tb.Flags&TBFlagRawFallback == 0 {
				tb.TBOrder, tb.UITOrder = nextB(koTB), nextB(koUIT)
			}
		}
	}
	decInsOrd := func(start uint32, cnt uint16) {
		for k := uint32(0); k < uint32(cnt); k++ {
			ins := &out.Instrs[start+k]
			if ins.SHMode() == SHOmitted {
				ins.IxOrder = nextB(koIx3)
			} else {
				ins.IxOrder = nextB(koIx4)
			}
			if ins.IsParsed() && tagHasParsedOrder(ins.Tag) {
				pp := &out.ParsedPayloads[ins.AuxStart]
				pp.ParsedOrder = nextB(koPar)
				if tagHasInfoOrder(ins.Tag) && int(ins.Tag) < len(infoByTag) {
					if p := infoPos[ins.Tag]; p >= len(infoByTag[ins.Tag]) {
						decErr = ErrTruncated
					} else {
						pp.InfoOrder, infoPos[ins.Tag] = infoByTag[ins.Tag][p], p+1
					}
				}
				if ins.Tag == PTTransferChecked {
					pp.UITOrder = nextB(koParUIT)
				}
			}
		}
	}

	nPK := len(out.PKStrs)
	for bi := range out.Blocks {
		blk := &out.Blocks[bi]
		if blk.HasFallback {
			continue
		}
		blk.Order = uint16(sBlkO.uvarint())
		for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount && decErr == nil; ti++ {
			tx := &out.Txs[ti]
			if tx.Flags&TxFlagRawFallback != 0 {
				continue
			}
			if tx.Flags&TxFlagHasReturnData != 0 {
				if tx.Flags&TxFlagRetDataRaw != 0 {
					raw := scanLenBytes(&sRDFB)
					tx.RetDataOff, tx.RetDataLen = uint32(len(out.RawBytes)), uint32(len(raw))
					out.RawBytes = append(out.RawBytes, raw...)
				} else {
					pgU, lnU := sRDProg.uvarint(), sRDLen.uvarint()
					pay := sRDPay.bytes(int(lnU))
					if sRDProg.err == nil && int(pgU) >= nPK {
						decErr = ErrTruncated
					}
					tx.RetDataProg, tx.RetDataOff, tx.RetDataLen = uint32(pgU), uint32(len(out.RawBytes)), uint32(lnU)
					out.RawBytes = append(out.RawBytes, pay...)
					tx.RDOrder = nextB(koRD)
				}
			}
			tx.TxOrder, tx.TrOrder, tx.MsgOrder = nextB(koTx), nextB(koTr), nextB(koMsg)
			tx.MetaOrder = [3]uint8{sMeta0.u8(), sMeta1.u8(), sMeta2.u8()}
			if tx.MetaOrder[2] == 0xFE {
				if eb := sMetaEsc.bytes(12); sMetaEsc.err == nil {
					var arr [12]uint8
					copy(arr[:], eb)
					tx.MetaEscIdx = uint32(len(out.MetaEsc))
					out.MetaEsc = append(out.MetaEsc, arr)
				}
			}
			if tx.Flags&TxFlagHasTxCfg != 0 {
				if cfg := &out.TxConfigs[tx.TxCfgIdx]; cfg.NullMask&TxCfgRawFallback == 0 {
					cfg.Order = nextB(koCfg)
				}
			}
			for k := uint32(0); k < uint32(tx.AKCount); k++ {
				out.AKs[tx.AKStart+k].Order = nextB(koAK)
			}
			for k := uint32(0); k < uint32(tx.ATLCount); k++ {
				out.ATLs[tx.ATLStart+k].Order = nextB(koATL)
			}
			decTBOrd(out.TBs[tx.PreTBStart : tx.PreTBStart+uint32(tx.PreTBCount)])
			decTBOrd(out.TBs[tx.PostTBStart : tx.PostTBStart+uint32(tx.PostTBCount)])
			decInsOrd(tx.TopInsStart, tx.TopInsCount)
			for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
				ig := &out.InGrps[tx.InGrpStart+g]
				ig.Order = nextB(koInG)
				decInsOrd(ig.InsStart, ig.InsCount)
			}
		}
	}
	return firstErr(decErr, sBlkO.err, sRDProg.err, sRDLen.err, sRDPay.err, sRDFB.err, sMeta0.err, sMeta1.err, sMeta2.err, sMetaEsc.err)
}
