package solpack

import (
	"encoding/base64"
	"io"
	"slices"
	"sync"
)

// =============================================================================
// 1. FAST INLINE INTEGER FORMATTING & PER-BLOCK SIZE ESTIMATION
// =============================================================================

const smallDigits = "00010203040506070809101112131415161718192021222324252627282930313233343536373839404142434445464748495051525354555657585960616263646566676869707172737475767778798081828384858687888990919293949596979899"

// appendUintFast appends the base-10 ASCII representation of v to dst using
// a 2-digit lookup table (zero strconv overhead, fast paths for <10 and <100).
func appendUintFast(dst []byte, v uint64) []byte {
	if v < 10 {
		return append(dst, byte('0'+v))
	}
	if v < 100 {
		i := v * 2
		return append(dst, smallDigits[i], smallDigits[i+1])
	}
	var buf [20]byte
	pos := 20
	for v >= 100 {
		q := v / 100
		r := (v - q*100) * 2
		v = q
		pos -= 2
		buf[pos] = smallDigits[r]
		buf[pos+1] = smallDigits[r+1]
	}
	if v >= 10 {
		r := v * 2
		pos -= 2
		buf[pos] = smallDigits[r]
		buf[pos+1] = smallDigits[r+1]
	} else {
		pos--
		buf[pos] = byte('0' + v)
	}
	return append(dst, buf[pos:]...)
}

func appendIntFast(dst []byte, v int64) []byte {
	if v < 0 {
		dst = append(dst, '-')
		return appendUintFast(dst, uint64(-v))
	}
	return appendUintFast(dst, uint64(v))
}

func framingSep(framing Framing, blockIdx int) []byte {
	if blockIdx <= 0 {
		return nil
	}
	if framing.UniformSep {
		return framing.Sep
	}
	if blockIdx-1 < len(framing.Seps) {
		return framing.Seps[blockIdx-1]
	}
	return nil
}

func estInstrRange(arch *DecodedArchive, start uint32, count uint16) int {
	est := 0
	end := start + uint32(count)
	for ii := start; ii < end; ii++ {
		ins := &arch.Instrs[ii]
		if !ins.IsParsed() {
			est += 95 + int(ins.AuxCount)*47 + (int(ins.DataLen)*14)/10
		} else if ins.Tag == PTGeneric || ins.Tag == PTMemoString {
			est += 95 + int(ins.DataLen)
		} else {
			est += 320
		}
	}
	return est
}

// estBlockJSONBytes computes a fast, tight upper-bound byte estimate for blockIdx
// in O(instructions in block) so workers allocate once with zero mid-render 2x growslice.
func estBlockJSONBytes(arch *DecodedArchive, blockIdx int) int {
	blk := &arch.Blocks[blockIdx]
	if blk.HasFallback {
		return int(blk.RawFallbackLen)
	}
	est := 260
	if blk.HasNumRewardPartitions {
		est += 36
	}
	txEnd := blk.TxStart + blk.TxCount
	for ti := blk.TxStart; ti < txEnd; ti++ {
		tx := &arch.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 {
			est += int(tx.RawFallbackLen) + 2
			continue
		}
		est += 430 + int(tx.SigCount)*92 + int(tx.AKCount)*148 + int(tx.ATLCount)*115 +
			(int(tx.PreTBCount)+int(tx.PostTBCount))*285 + int(tx.InGrpCount)*32
		if tx.Flags&TxFlagHasTxCfg != 0 {
			est += 130
		}
		if tx.Flags&TxFlagHasReturnData != 0 {
			est += 96 + (int(tx.RetDataLen)*4)/3
		}
		if tx.Flags&TxFlagHasAuxRaw != 0 {
			aux := &arch.TxAuxRaw[tx.AuxRawIdx]
			est += int(aux.VersionLen + aux.ErrLen + aux.StatusLen + aux.RewardsLen)
		}
		for li, aEnd := tx.ATLStart, tx.ATLStart+uint32(tx.ATLCount); li < aEnd; li++ {
			atl := &arch.ATLs[li]
			est += (int(atl.ROLen) + int(atl.WOLen)) * 4
		}
		est += estInstrRange(arch, tx.TopInsStart, tx.TopInsCount)
		for gi, gEnd := tx.InGrpStart, tx.InGrpStart+uint32(tx.InGrpCount); gi < gEnd; gi++ {
			grp := &arch.InGrps[gi]
			est += estInstrRange(arch, grp.InsStart, grp.InsCount)
		}
	}
	return est
}

func estimateArchiveJSONBytes(arch *DecodedArchive, framing Framing) int {
	est := len(framing.Prefix) + len(framing.Suffix)
	if len(arch.Blocks) > 1 {
		if framing.UniformSep {
			est += (len(arch.Blocks) - 1) * len(framing.Sep)
		} else {
			for _, s := range framing.Seps {
				est += len(s)
			}
		}
	}
	est += len(arch.Blocks) * 240
	est += len(arch.Txs) * 440
	est += (len(arch.Sigs) / 64) * 90
	est += len(arch.AKs) * 124
	est += len(arch.ATLs)*92 + len(arch.ATLU8s)*3
	est += len(arch.TBs) * 270
	est += len(arch.Instrs) * 185
	est += len(arch.RawAccGIDs) * 47
	est += (len(arch.RawBytes) * 14) / 10
	est += est / 12
	if est < 1024 {
		est = 1024
	}
	return est
}

// appendSmart appends src to dst without triggering Go's 2x slice doubling on GiB buffers.
func appendSmart(dst, src []byte) []byte {
	need := len(dst) + len(src)
	if need <= cap(dst) {
		return append(dst, src...)
	}
	newCap := cap(dst) + cap(dst)/8 + len(src) + (4 << 20)
	if newCap < need {
		newCap = need
	}
	grown := make([]byte, len(dst), newCap)
	copy(grown, dst)
	return append(grown, src...)
}

// =============================================================================
// 2. SLIDING-WINDOW WORK-STEALING RENDER ENGINE (Decode & DecodeToWriter)
// =============================================================================

func renderBlockWithSep(b []byte, arch *DecodedArchive, framing Framing, blockIdx int) []byte {
	sep := framingSep(framing, blockIdx)
	need := len(sep) + estBlockJSONBytes(arch, blockIdx)
	if cap(b) < need {
		b = make([]byte, 0, need+need/12+4096)
	}
	b = append(b[:0], sep...)
	return renderBlock(b, arch, blockIdx)
}

func renderArchiveRing(arch *DecodedArchive, framing Framing, origJSONSize uint64, workers int, beforeEmit func(), emit func(blk []byte) error) error {
	nBlocks := len(arch.Blocks)
	if nBlocks == 0 {
		if beforeEmit != nil {
			beforeEmit()
		}
		return nil
	}
	w := resolveWorkers(workers)
	if w > nBlocks {
		w = nBlocks
	}
	bufCap := 256 * 1024
	if origJSONSize > 0 {
		avg := int(origJSONSize / uint64(nBlocks))
		bufCap = avg + avg/4
	}
	if bufCap < 64*1024 {
		bufCap = 64 * 1024
	}
	if bufCap > 2<<20 {
		bufCap = 2 << 20
	}

	if w <= 1 || nBlocks == 1 {
		if beforeEmit != nil {
			beforeEmit()
		}
		buf := make([]byte, 0, bufCap)
		for i := 0; i < nBlocks; i++ {
			buf = renderBlockWithSep(buf, arch, framing, i)
			if err := emit(buf); err != nil {
				return err
			}
		}
		return nil
	}

	ringCap := w + 2
	if ringCap > nBlocks {
		ringCap = nBlocks
	}

	freeBufs := make(chan []byte, ringCap)
	for i := 0; i < ringCap; i++ {
		freeBufs <- make([]byte, 0, bufCap)
	}

	slots := make([][]byte, ringCap)
	slotReady := make([]chan struct{}, ringCap)
	for i := range slotReady {
		slotReady[i] = make(chan struct{}, 1)
	}
	jobs := make(chan int, ringCap)
	for i := 0; i < ringCap; i++ {
		jobs <- i
	}
	nextFeed := ringCap

	var wg sync.WaitGroup
	for wi := 0; wi < w; wi++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for bi := range jobs {
				b := <-freeBufs
				b = renderBlockWithSep(b, arch, framing, bi)
				slot := bi % ringCap
				slots[slot] = b
				slotReady[slot] <- struct{}{}
			}
		}()
	}

	// Overlap large output-slice allocation (beforeEmit) with initial parallel block rendering.
	if beforeEmit != nil {
		beforeEmit()
	}

	var firstErr error
	for bi := 0; bi < nBlocks; bi++ {
		slot := bi % ringCap
		<-slotReady[slot]
		b := slots[slot]
		slots[slot] = nil
		if firstErr == nil {
			if err := emit(b); err != nil {
				firstErr = err
			}
		}
		freeBufs <- b[:0]
		if nextFeed < nBlocks {
			jobs <- nextFeed
			nextFeed++
		}
	}
	close(jobs)
	wg.Wait()
	return firstErr
}

// RenderArchiveWorkStealing renders arch into a single contiguous JSON byte slice
// using bounded sliding-window work-stealing across up to 32 workers.
func RenderArchiveWorkStealing(arch *DecodedArchive, framing Framing, workers int) []byte {
	return renderArchiveWorkStealingWithSize(arch, framing, 0, workers)
}

func renderArchiveWorkStealingWithSize(arch *DecodedArchive, framing Framing, origJSONSize uint64, workers int) []byte {
	capHint := int(origJSONSize)
	if capHint <= 0 || uint64(capHint) != origJSONSize {
		capHint = estimateArchiveJSONBytes(arch, framing)
	}
	var out []byte
	initOut := func() {
		out = make([]byte, 0, capHint)
		out = append(out, framing.Prefix...)
	}
	_ = renderArchiveRing(arch, framing, origJSONSize, workers, initOut, func(blk []byte) error {
		out = appendSmart(out, blk)
		return nil
	})
	out = appendSmart(out, framing.Suffix)
	return out
}

// RenderArchiveToWriter streams rendered JSON blocks in order directly to w
// without ever allocating a full contiguous output buffer.
func RenderArchiveToWriter(w io.Writer, arch *DecodedArchive, framing Framing, workers int) error {
	return renderArchiveToWriterWithSize(w, arch, framing, 0, workers)
}

func renderArchiveToWriterWithSize(w io.Writer, arch *DecodedArchive, framing Framing, origJSONSize uint64, workers int) error {
	if len(framing.Prefix) > 0 {
		if _, err := w.Write(framing.Prefix); err != nil {
			return err
		}
	}
	err := renderArchiveRing(arch, framing, origJSONSize, workers, nil, func(blk []byte) error {
		if len(blk) > 0 {
			if _, err := w.Write(blk); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(framing.Suffix) > 0 {
		if _, err := w.Write(framing.Suffix); err != nil {
			return err
		}
	}
	return nil
}

// =============================================================================
// 3. PRECOMPUTED KEY-ORDER ROTATION TABLES (ZERO DecodeKeyOrder ON HOT PATHS)
// =============================================================================

var (
	ixRaw4Perm = [5][4]uint8{{0, 1, 2, 3}, {2, 0, 1, 3}, {0, 1, 3, 2}, {1, 3, 2, 0}, {3, 2, 0, 1}}
	ixRaw3Perm = [4][3]uint8{{0, 1, 2}, {2, 0, 1}, {0, 1, 2}, {1, 2, 0}}
	ixPar4Perm = [5][4]uint8{{0, 1, 2, 3}, {1, 2, 0, 3}, {2, 0, 3, 1}, {0, 3, 1, 2}, {3, 1, 2, 0}}
	ixPar3Perm = [4][3]uint8{{0, 1, 2}, {1, 2, 0}, {2, 0, 1}, {0, 1, 2}}
	tb5Perm    = [6][5]uint8{{0, 1, 2, 3, 4}, {0, 1, 4, 2, 3}, {1, 4, 2, 3, 0}, {4, 2, 3, 0, 1}, {2, 3, 0, 1, 4}, {3, 0, 1, 4, 2}}
	tb4Perm    = [5][4]uint8{{0, 1, 2, 3}, {0, 1, 3, 2}, {1, 3, 2, 0}, {3, 2, 0, 1}, {2, 0, 1, 3}}
	uitPerm    = [5][4]uint8{{0, 1, 2, 3}, {2, 1, 0, 3}, {1, 0, 3, 2}, {0, 3, 2, 1}, {3, 2, 1, 0}}
	akWrap     [5][8][2]string
)

func init() {
	var perm [4]uint8
	for ord := uint16(0); ord < 5; ord++ {
		DecodeKeyOrder(ord, 4, GoBaseAK, perm[:])
		for fl := uint8(0); fl < 8; fl++ {
			vals := [4]string{
				1: `"signer":false`,
				2: `"source":"transaction"`,
				3: `"writable":false`,
			}
			if fl < 2 || fl >= 6 {
				vals[1] = `"signer":true`
			}
			if fl >= AKLUTNonSignerWritable {
				vals[2] = `"source":"lookupTable"`
			}
			if fl&1 == 0 {
				vals[3] = `"writable":true`
			}
			var head, tail []byte
			head = append(head, '{')
			afterPK := false
			put := func(s string) {
				if afterPK {
					tail = append(tail, s...)
				} else {
					head = append(head, s...)
				}
			}
			for i := 0; i < 4; i++ {
				if i > 0 {
					put(",")
				}
				if perm[i] == 0 {
					head = append(head, `"pubkey":"`...)
					tail = append(tail, '"')
					afterPK = true
				} else {
					put(vals[perm[i]])
				}
			}
			akWrap[ord][fl] = [2]string{string(head), string(append(tail, '}'))}
		}
	}
}

func appendU64List(dst []byte, vals []uint64) []byte {
	dst = append(dst, '[')
	for i, v := range vals {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendUintFast(dst, v)
	}
	return append(dst, ']')
}

func appendU8List(dst []byte, vals []uint8) []byte {
	dst = append(dst, '[')
	for i, v := range vals {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = appendUintFast(dst, uint64(v))
	}
	return append(dst, ']')
}

func appendInstrList(dst []byte, arch *DecodedArchive, start uint32, count uint16) []byte {
	dst = append(dst, '[')
	for i, end := start, start+uint32(count); i < end; i++ {
		if i > start {
			dst = append(dst, ',')
		}
		dst = renderInstruction(dst, arch, &arch.Instrs[i])
	}
	return append(dst, ']')
}

func appendTBList(dst []byte, arch *DecodedArchive, start uint32, count uint16) []byte {
	dst = append(dst, '[')
	for i, end := start, start+uint32(count); i < end; i++ {
		if i > start {
			dst = append(dst, ',')
		}
		dst = renderTokenBalance(dst, arch, &arch.TBs[i])
	}
	return append(dst, ']')
}

func appendB64DataField(dst, raw []byte) []byte {
	encLen := base64.StdEncoding.EncodedLen(len(raw))
	dst = append(dst, `"data":["`...)
	old := len(dst)
	dst = slices.Grow(dst, encLen)[:old+encLen]
	base64.StdEncoding.Encode(dst[old:old+encLen], raw)
	return append(dst, `","base64"]`...)
}

// =============================================================================
// 4. EXACT KEY-ORDER-PRESERVING BLOCK / TX / META / MESSAGE / INSTR RENDERER
// =============================================================================

func renderBlock(dst []byte, arch *DecodedArchive, blockIdx int) []byte {
	blk := &arch.Blocks[blockIdx]
	if blk.HasFallback {
		return append(dst, arch.RawBytes[blk.RawFallbackOff:blk.RawFallbackOff+blk.RawFallbackLen]...)
	}
	var perm [7]uint8
	DecodeKeyOrder(blk.Order, 7, GoBaseBlock, perm[:])

	dst = append(dst, '{')
	totalKeys := 7
	if blk.HasNumRewardPartitions {
		totalKeys = 8
	}
	stdIdx := 0
	for outIdx := 0; outIdx < totalKeys; outIdx++ {
		if outIdx > 0 {
			dst = append(dst, ',')
		}
		if blk.HasNumRewardPartitions && outIdx == int(blk.NumRewardPartitionsPos) {
			dst = append(dst, `"numRewardPartitions":`...)
			dst = appendUintFast(dst, blk.NumRewardPartitions)
			continue
		}
		switch perm[stdIdx] {
		case 0:
			dst = append(dst, `"blockHeight":`...)
			dst = appendUintFast(dst, blk.BlockHeight)
		case 1:
			dst = append(dst, `"blockNumber":`...)
			dst = appendUintFast(dst, blk.BlockNumber)
		case 2:
			dst = append(dst, `"blockTime":`...)
			dst = appendIntFast(dst, blk.BlockTime)
		case 3:
			dst = append(dst, `"blockhash":"`...)
			dst = append(dst, arch.BHStrs[blk.BlockhashID]...)
			dst = append(dst, '"')
		case 4:
			dst = append(dst, `"parentSlot":`...)
			dst = appendUintFast(dst, blk.ParentSlot)
		case 5:
			dst = append(dst, `"previousBlockhash":"`...)
			dst = append(dst, arch.BHStrs[blk.PrevBlockhashID]...)
			dst = append(dst, '"')
		case 6:
			dst = append(dst, `"transactions":[`...)
			for ti, end := blk.TxStart, blk.TxStart+blk.TxCount; ti < end; ti++ {
				if ti > blk.TxStart {
					dst = append(dst, ',')
				}
				dst = renderTx(dst, arch, int(ti))
			}
			dst = append(dst, ']')
		}
		stdIdx++
	}
	return append(dst, '}')
}

func renderTx(dst []byte, arch *DecodedArchive, txIdx int) []byte {
	tx := &arch.Txs[txIdx]
	if tx.Flags&TxFlagRawFallback != 0 {
		return append(dst, arch.RawBytes[tx.RawFallbackOff:tx.RawFallbackOff+tx.RawFallbackLen]...)
	}
	var aux *CompactTxAuxRaw
	if tx.Flags&TxFlagHasAuxRaw != 0 {
		aux = &arch.TxAuxRaw[tx.AuxRawIdx]
	}

	var perm [3]uint8
	DecodeKeyOrder(uint16(tx.TxOrder), 3, GoBaseTx, perm[:])

	dst = append(dst, '{')
	for i := 0; i < 3; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"meta":`...)
			dst = renderMeta(dst, arch, tx, aux)
		case 1:
			dst = append(dst, `"transaction":`...)
			dst = renderTransaction(dst, arch, tx)
		case 2:
			dst = append(dst, `"version":`...)
			switch tx.VersionKind {
			case VerLegacy:
				dst = append(dst, `"legacy"`...)
			case Ver0:
				dst = append(dst, '0')
			case Ver1:
				dst = append(dst, '1')
			default:
				dst = append(dst, arch.RawBytes[aux.VersionOff:aux.VersionOff+aux.VersionLen]...)
			}
		}
	}
	dst = append(dst, '}')
	return dst
}

func renderMeta(dst []byte, arch *DecodedArchive, tx *CompactTx, aux *CompactTxAuxRaw) []byte {
	hasRD := tx.Flags&TxFlagHasReturnData != 0
	var escPtr *[12]uint8
	if tx.MetaOrder[2] == 0xFE {
		escPtr = &arch.MetaEsc[tx.MetaEscIdx]
	}
	var perm [12]uint8
	n := DecodeMetaOrder(tx.MetaOrder, hasRD, escPtr, &perm)

	dst = append(dst, '{')
	for i := 0; i < n; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"computeUnitsConsumed":`...)
			dst = appendUintFast(dst, tx.ComputeUnitsConsumed)
		case 1:
			dst = append(dst, `"costUnits":`...)
			dst = appendUintFast(dst, tx.CostUnits)
		case 2:
			dst = append(dst, `"err":`...)
			if tx.Flags&TxFlagErrIsNull != 0 {
				dst = append(dst, "null"...)
			} else {
				dst = append(dst, arch.RawBytes[aux.ErrOff:aux.ErrOff+aux.ErrLen]...)
			}
		case 3:
			dst = append(dst, `"fee":`...)
			dst = appendUintFast(dst, tx.Fee)
		case 4:
			dst = append(dst, `"innerInstructions":[`...)
			for gi, end := tx.InGrpStart, tx.InGrpStart+uint32(tx.InGrpCount); gi < end; gi++ {
				if gi > tx.InGrpStart {
					dst = append(dst, ',')
				}
				dst = renderInnerGroup(dst, arch, &arch.InGrps[gi])
			}
			dst = append(dst, ']')
		case 5:
			dst = append(dst, `"postBalances":`...)
			dst = appendU64List(dst, arch.PostBals[tx.BalStart:tx.BalStart+uint32(tx.AKCount)])
		case 6:
			dst = append(dst, `"postTokenBalances":`...)
			dst = appendTBList(dst, arch, tx.PostTBStart, tx.PostTBCount)
		case 7:
			dst = append(dst, `"preBalances":`...)
			dst = appendU64List(dst, arch.PreBals[tx.BalStart:tx.BalStart+uint32(tx.AKCount)])
		case 8:
			dst = append(dst, `"preTokenBalances":`...)
			dst = appendTBList(dst, arch, tx.PreTBStart, tx.PreTBCount)
		case 9:
			dst = append(dst, `"returnData":`...)
			dst = renderReturnData(dst, arch, tx)
		case 10:
			dst = append(dst, `"rewards":`...)
			if tx.Flags&TxFlagRewardsIsNull != 0 {
				dst = append(dst, "null"...)
			} else {
				dst = append(dst, arch.RawBytes[aux.RewardsOff:aux.RewardsOff+aux.RewardsLen]...)
			}
		case 11:
			dst = append(dst, `"status":`...)
			if tx.Flags&TxFlagStatusIsOkNull != 0 {
				dst = append(dst, `{"Ok":null}`...)
			} else {
				dst = append(dst, arch.RawBytes[aux.StatusOff:aux.StatusOff+aux.StatusLen]...)
			}
		}
	}
	return append(dst, '}')
}

func renderReturnData(dst []byte, arch *DecodedArchive, tx *CompactTx) []byte {
	raw := arch.RawBytes[tx.RetDataOff : tx.RetDataOff+tx.RetDataLen]
	if tx.Flags&TxFlagRetDataRaw != 0 {
		return append(dst, raw...)
	}
	// GoBaseRD = {1, 0}: codes 0, 2, 3 => [data, programId]; codes 1, 4 => [programId, data].
	dst = append(dst, '{')
	if tx.RDOrder == 0 || tx.RDOrder == 2 || tx.RDOrder == 3 {
		dst = appendB64DataField(dst, raw)
		dst = append(dst, `,"programId":"`...)
		dst = append(dst, arch.PKStrs[tx.RetDataProg]...)
		return append(dst, `"}`...)
	}
	dst = append(dst, `"programId":"`...)
	dst = append(dst, arch.PKStrs[tx.RetDataProg]...)
	dst = append(dst, `",`...)
	dst = appendB64DataField(dst, raw)
	return append(dst, '}')
}

func renderInnerGroup(dst []byte, arch *DecodedArchive, grp *CompactInnerGrp) []byte {
	// GoBaseInnerG = {0, 1}: codes 0, 1, 3 => [index, instructions]; codes 2, 4 => [instructions, index].
	if grp.Order == 0 || grp.Order == 1 || grp.Order == 3 {
		dst = append(dst, `{"index":`...)
		dst = appendUintFast(dst, uint64(grp.TopIndex))
		dst = append(dst, `,"instructions":`...)
		dst = appendInstrList(dst, arch, grp.InsStart, grp.InsCount)
		return append(dst, '}')
	}
	dst = append(dst, `{"instructions":`...)
	dst = appendInstrList(dst, arch, grp.InsStart, grp.InsCount)
	dst = append(dst, `,"index":`...)
	dst = appendUintFast(dst, uint64(grp.TopIndex))
	return append(dst, '}')
}

func renderTokenBalance(dst []byte, arch *DecodedArchive, tb *CompactTB) []byte {
	if tb.Flags&TBFlagRawFallback != 0 {
		return append(dst, arch.RawBytes[tb.RawOff:tb.RawOff+tb.RawLen]...)
	}
	noProg := tb.Flags&TBFlagNoProgramID != 0
	var perm [5]uint8
	k := 5
	if noProg {
		k = 4
		if tb.TBOrder <= 4 {
			copy(perm[:4], tb4Perm[tb.TBOrder][:])
		} else {
			DecodeKeyOrder(uint16(tb.TBOrder), 4, GoBaseTB4, perm[:4])
		}
	} else if tb.TBOrder <= 5 {
		perm = tb5Perm[tb.TBOrder]
	} else {
		DecodeKeyOrder(uint16(tb.TBOrder), 5, GoBaseTB5, perm[:5])
	}

	dst = append(dst, '{')
	for i := 0; i < k; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		fi := perm[i]
		if noProg && fi == 3 {
			fi = 4
		}
		switch fi {
		case 0:
			dst = append(dst, `"accountIndex":`...)
			dst = appendUintFast(dst, uint64(tb.AccountIndex))
		case 1:
			dst = append(dst, `"mint":"`...)
			dst = append(dst, arch.PKStrs[tb.MintPK]...)
			dst = append(dst, '"')
		case 2:
			dst = append(dst, `"owner":"`...)
			dst = append(dst, arch.PKStrs[tb.OwnerPK]...)
			dst = append(dst, '"')
		case 3:
			dst = append(dst, `"programId":"`...)
			dst = append(dst, arch.PKStrs[tb.ProgPK]...)
			dst = append(dst, '"')
		case 4:
			dst = append(dst, `"uiTokenAmount":`...)
			dst = renderUiTokenAmount(dst, tb.Amount, tb.Decimals, true, tb.UITOrder)
		}
	}
	return append(dst, '}')
}

func renderUiTokenAmount(dst []byte, amt uint64, dec uint8, isTB bool, uitOrder uint8) []byte {
	var perm [4]uint8
	if uitOrder <= 4 {
		perm = uitPerm[uitOrder]
	} else {
		DecodeKeyOrder(uint16(uitOrder), 4, GoBaseUIT, perm[:])
	}
	dst = append(dst, '{')
	for i := 0; i < 4; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"amount":"`...)
			dst = appendUintFast(dst, amt)
			dst = append(dst, '"')
		case 1:
			dst = append(dst, `"decimals":`...)
			dst = appendUintFast(dst, uint64(dec))
		case 2:
			dst = append(dst, `"uiAmount":`...)
			dst = AppendUiAmount(dst, amt, dec, isTB)
		case 3:
			dst = append(dst, `"uiAmountString":"`...)
			dst = AppendUiAmountString(dst, amt, dec)
			dst = append(dst, '"')
		}
	}
	return append(dst, '}')
}

func appendSigsField(dst []byte, arch *DecodedArchive, tx *CompactTx) []byte {
	dst = append(dst, `"signatures":[`...)
	for si, end := tx.SigStart, tx.SigStart+uint32(tx.SigCount); si < end; si++ {
		if si > tx.SigStart {
			dst = append(dst, ',')
		}
		dst = append(dst, '"')
		off := uint64(si) * 64
		dst = AppendEncodeBase58(dst, arch.Sigs[off:off+64])
		dst = append(dst, '"')
	}
	return append(dst, ']')
}

func renderTransaction(dst []byte, arch *DecodedArchive, tx *CompactTx) []byte {
	// GoBaseTr = {1, 0}: codes 0, 2, 3 => [message, signatures]; codes 1, 4 => [signatures, message].
	if tx.TrOrder == 0 || tx.TrOrder == 2 || tx.TrOrder == 3 {
		dst = append(dst, `{"message":`...)
		dst = renderMessage(dst, arch, tx)
		dst = append(dst, ',')
		dst = appendSigsField(dst, arch, tx)
		return append(dst, '}')
	}
	dst = append(dst, '{')
	dst = appendSigsField(dst, arch, tx)
	dst = append(dst, `,"message":`...)
	dst = renderMessage(dst, arch, tx)
	return append(dst, '}')
}

func renderMessage(dst []byte, arch *DecodedArchive, tx *CompactTx) []byte {
	hasATL := tx.Flags&TxFlagHasATLs != 0
	hasCfg := tx.Flags&TxFlagHasTxCfg != 0

	var perm [5]uint8
	var n int
	switch {
	case !hasATL && !hasCfg:
		n = 3
		DecodeKeyOrder(uint16(tx.MsgOrder), 3, GoBaseMsg3, perm[:3])
	case hasATL && !hasCfg:
		n = 4
		DecodeKeyOrder(uint16(tx.MsgOrder), 4, GoBaseMsg4ATL, perm[:4])
	case !hasATL && hasCfg:
		n = 4
		DecodeKeyOrder(uint16(tx.MsgOrder), 4, GoBaseMsg4Cfg, perm[:4])
	default:
		n = 5
		DecodeKeyOrder(uint16(tx.MsgOrder), 5, GoBaseMsg5, perm[:5])
	}

	dst = append(dst, '{')
	for i := 0; i < n; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		fi := perm[i]
		// Map dense index back to full 5-key space:
		// 0:accountKeys, 1:addressTableLookups, 2:instructions, 3:recentBlockhash, 4:transactionConfig
		if !hasATL && fi > 0 {
			fi++
		}
		switch fi {
		case 0:
			dst = append(dst, `"accountKeys":[`...)
			for ai, end := tx.AKStart, tx.AKStart+uint32(tx.AKCount); ai < end; ai++ {
				if ai > tx.AKStart {
					dst = append(dst, ',')
				}
				dst = renderAccountKey(dst, arch, &arch.AKs[ai])
			}
			dst = append(dst, ']')
		case 1:
			dst = append(dst, `"addressTableLookups":[`...)
			for li, end := tx.ATLStart, tx.ATLStart+uint32(tx.ATLCount); li < end; li++ {
				if li > tx.ATLStart {
					dst = append(dst, ',')
				}
				dst = renderATL(dst, arch, &arch.ATLs[li])
			}
			dst = append(dst, ']')
		case 2:
			dst = append(dst, `"instructions":`...)
			dst = appendInstrList(dst, arch, tx.TopInsStart, tx.TopInsCount)
		case 3:
			dst = append(dst, `"recentBlockhash":"`...)
			dst = append(dst, arch.BHStrs[tx.RecentBlockhashID]...)
			dst = append(dst, '"')
		case 4:
			dst = append(dst, `"transactionConfig":`...)
			dst = renderTxConfig(dst, arch, &arch.TxConfigs[tx.TxCfgIdx])
		}
	}
	return append(dst, '}')
}

func renderAccountKey(dst []byte, arch *DecodedArchive, ak *CompactAK) []byte {
	fl := ak.Flags & 7
	if ak.Order <= 4 {
		w := &akWrap[ak.Order][fl]
		dst = append(dst, w[0]...)
		dst = append(dst, arch.PKStrs[ak.PK]...)
		return append(dst, w[1]...)
	}
	var perm [4]uint8
	DecodeKeyOrder(uint16(ak.Order), 4, GoBaseAK, perm[:])
	dst = append(dst, '{')
	for i := 0; i < 4; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"pubkey":"`...)
			dst = append(dst, arch.PKStrs[ak.PK]...)
			dst = append(dst, '"')
		case 1:
			if fl < 2 || fl >= 6 {
				dst = append(dst, `"signer":true`...)
			} else {
				dst = append(dst, `"signer":false`...)
			}
		case 2:
			if fl >= AKLUTNonSignerWritable {
				dst = append(dst, `"source":"lookupTable"`...)
			} else {
				dst = append(dst, `"source":"transaction"`...)
			}
		case 3:
			if fl&1 == 0 {
				dst = append(dst, `"writable":true`...)
			} else {
				dst = append(dst, `"writable":false`...)
			}
		}
	}
	return append(dst, '}')
}

func renderATL(dst []byte, arch *DecodedArchive, atl *CompactATL) []byte {
	var perm [3]uint8
	DecodeKeyOrder(uint16(atl.Order), 3, GoBaseATL, perm[:])

	dst = append(dst, '{')
	for i := 0; i < 3; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"accountKey":"`...)
			dst = append(dst, arch.PKStrs[atl.AccountKeyPK]...)
			dst = append(dst, '"')
		case 1:
			dst = append(dst, `"readonlyIndexes":`...)
			dst = appendU8List(dst, arch.ATLU8s[atl.ROStart:atl.ROStart+uint32(atl.ROLen)])
		case 2:
			dst = append(dst, `"writableIndexes":`...)
			dst = appendU8List(dst, arch.ATLU8s[atl.WOStart:atl.WOStart+uint32(atl.WOLen)])
		}
	}
	return append(dst, '}')
}

func appendNullOrU64(dst []byte, isNull bool, v uint64) []byte {
	if isNull {
		return append(dst, "null"...)
	}
	return appendUintFast(dst, v)
}

func renderTxConfig(dst []byte, arch *DecodedArchive, cfg *CompactTxConfig) []byte {
	if cfg.NullMask&TxCfgRawFallback != 0 {
		return append(dst, arch.RawBytes[cfg.RawOff:cfg.RawOff+cfg.RawLen]...)
	}
	var perm [4]uint8
	DecodeKeyOrder(uint16(cfg.Order), 4, GoBaseTxCfg, perm[:])

	dst = append(dst, '{')
	for i := 0; i < 4; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			dst = append(dst, `"computeUnitLimit":`...)
			dst = appendNullOrU64(dst, cfg.NullMask&TxCfgNullCU != 0, cfg.ComputeUnitLimit)
		case 1:
			dst = append(dst, `"heapSize":`...)
			dst = appendNullOrU64(dst, cfg.NullMask&TxCfgNullHeap != 0, cfg.HeapSize)
		case 2:
			dst = append(dst, `"loadedAccountsDataSizeLimit":`...)
			dst = appendNullOrU64(dst, cfg.NullMask&TxCfgNullLoaded != 0, cfg.LoadedAccountsDataSizeLimit)
		case 3:
			dst = append(dst, `"priorityFee":`...)
			dst = appendNullOrU64(dst, cfg.NullMask&TxCfgNullPrio != 0, cfg.PriorityFee)
		}
	}
	return append(dst, '}')
}

func renderInstruction(dst []byte, arch *DecodedArchive, ins *CompactInstr) []byte {
	shMode := ins.SHMode()
	hasSH := shMode != SHOmitted
	k := 3
	if hasSH {
		k = 4
	}
	var perm [4]uint8
	isPar := ins.IsParsed()
	if hasSH {
		if ins.IxOrder <= 4 {
			if isPar {
				perm = ixPar4Perm[ins.IxOrder]
			} else {
				perm = ixRaw4Perm[ins.IxOrder]
			}
		} else {
			base := GoBaseIxRaw4
			if isPar {
				base = GoBaseIxPar4
			}
			DecodeKeyOrder(uint16(ins.IxOrder), 4, base, perm[:4])
		}
	} else {
		if ins.IxOrder <= 3 {
			if isPar {
				copy(perm[:3], ixPar3Perm[ins.IxOrder][:])
			} else {
				copy(perm[:3], ixRaw3Perm[ins.IxOrder][:])
			}
		} else {
			base := GoBaseIxRaw3
			if isPar {
				base = GoBaseIxPar3
			}
			DecodeKeyOrder(uint16(ins.IxOrder), 3, base, perm[:3])
		}
	}

	pidStr := arch.PKStrs[ins.ProgPK]
	var pp *CompactParsedPayload
	if isPar {
		pp = &arch.ParsedPayloads[ins.AuxStart]
	}

	dst = append(dst, '{')
	for i := 0; i < k; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		switch perm[i] {
		case 0:
			if !isPar {
				dst = append(dst, `"accounts":[`...)
				if end := ins.AuxStart + uint32(ins.AuxCount); ins.AuxStart < end {
					dst = append(dst, '"')
					dst = append(dst, arch.PKStrs[arch.RawAccGIDs[ins.AuxStart]]...)
					for ai := ins.AuxStart + 1; ai < end; ai++ {
						dst = append(dst, `","`...)
						dst = append(dst, arch.PKStrs[arch.RawAccGIDs[ai]]...)
					}
					dst = append(dst, `"]`...)
				} else {
					dst = append(dst, ']')
				}
			} else {
				dst = append(dst, `"parsed":`...)
				dst = renderParsedValue(dst, arch, ins, pp)
			}
		case 1:
			if !isPar {
				dst = append(dst, `"data":"`...)
				if ins.DataLen > 0 {
					raw := arch.RawBytes[ins.DataOff : ins.DataOff+ins.DataLen]
					if ins.RawIsRaw() {
						dst = append(dst, raw...)
					} else {
						dst = AppendEncodeBase58(dst, raw)
					}
				}
				dst = append(dst, '"')
			} else {
				dst = append(dst, `"program":"`...)
				if ins.ProgramOvr() {
					dst = append(dst, arch.RawBytes[pp.ExtStart:pp.ExtStart+uint32(pp.ExtCount)]...)
				} else {
					dst = append(dst, DefaultProgramNameFast(pidStr)...)
				}
				dst = append(dst, '"')
			}
		case 2:
			dst = append(dst, `"programId":"`...)
			dst = append(dst, pidStr...)
			dst = append(dst, '"')
		case 3:
			dst = append(dst, `"stackHeight":`...)
			dst = appendNullOrU64(dst, shMode == SHNull, uint64(ins.StackHeight))
		}
	}
	return append(dst, '}')
}

type parsedFieldSpec struct {
	keyPrefix string // e.g. `"authority":`
	kind      byte   // 'P', 'S', 'A', 'B', 'T', 'E'
	slot      uint8
}

type parsedTagSchema struct {
	typeVal string
	fields  []parsedFieldSpec
}

var parsedTagSchemas = [14]parsedTagSchema{
	PTTransferChecked:       {`"transferChecked"`, []parsedFieldSpec{{`"authority":`, 'P', 0}, {`"destination":`, 'P', 1}, {`"mint":`, 'P', 2}, {`"source":`, 'P', 3}, {`"tokenAmount":`, 'T', 0}}},
	PTATACreateIdempotent:   {`"createIdempotent"`, []parsedFieldSpec{{`"account":`, 'P', 0}, {`"mint":`, 'P', 1}, {`"source":`, 'P', 2}, {`"systemProgram":`, 'P', 3}, {`"tokenProgram":`, 'P', 4}, {`"wallet":`, 'P', 5}}},
	PTATACreate:             {`"create"`, []parsedFieldSpec{{`"account":`, 'P', 0}, {`"mint":`, 'P', 1}, {`"source":`, 'P', 2}, {`"systemProgram":`, 'P', 3}, {`"tokenProgram":`, 'P', 4}, {`"wallet":`, 'P', 5}}},
	PTCloseAccount:          {`"closeAccount"`, []parsedFieldSpec{{`"account":`, 'P', 0}, {`"destination":`, 'P', 1}, {`"owner":`, 'P', 2}}},
	PTInitAccount3:          {`"initializeAccount3"`, []parsedFieldSpec{{`"account":`, 'P', 0}, {`"mint":`, 'P', 1}, {`"owner":`, 'P', 2}}},
	PTSysCreateAccount:      {`"createAccount"`, []parsedFieldSpec{{`"lamports":`, 'A', 0}, {`"newAccount":`, 'P', 0}, {`"owner":`, 'P', 1}, {`"source":`, 'P', 2}, {`"space":`, 'B', 0}}},
	PTSysTransfer:           {`"transfer"`, []parsedFieldSpec{{`"destination":`, 'P', 0}, {`"lamports":`, 'A', 0}, {`"source":`, 'P', 1}}},
	PTGetAccountDataSizeExt: {`"getAccountDataSize"`, []parsedFieldSpec{{`"extensionTypes":`, 'E', 0}, {`"mint":`, 'P', 0}}},
	PTInitImmutableOwner:    {`"initializeImmutableOwner"`, []parsedFieldSpec{{`"account":`, 'P', 0}}},
	PTBurn:                  {`"burn"`, []parsedFieldSpec{{`"account":`, 'P', 0}, {`"amount":`, 'S', 0}, {`"authority":`, 'P', 1}, {`"mint":`, 'P', 2}}},
	PTTransfer:              {`"transfer"`, []parsedFieldSpec{{`"amount":`, 'S', 0}, {`"authority":`, 'P', 0}, {`"destination":`, 'P', 1}, {`"source":`, 'P', 2}}},
	PTSyncNative:            {`"syncNative"`, []parsedFieldSpec{{`"account":`, 'P', 0}}},
}

func renderParsedInfoFields(dst []byte, arch *DecodedArchive, sc *parsedTagSchema, pp *CompactParsedPayload) []byte {
	kLen := len(sc.fields)
	var iPerm [6]uint8
	if int(pp.InfoOrder) < kLen {
		r := int(pp.InfoOrder)
		for j := 0; j < kLen; j++ {
			iPerm[j] = uint8((r + j) % kLen)
		}
	} else {
		DecodeKeyOrder(pp.InfoOrder, kLen, nil, iPerm[:kLen])
	}
	for j := 0; j < kLen; j++ {
		if j > 0 {
			dst = append(dst, ',')
		}
		f := &sc.fields[iPerm[j]]
		dst = append(dst, f.keyPrefix...)
		switch f.kind {
		case 'P':
			dst = append(dst, '"')
			dst = append(dst, arch.PKStrs[pp.Pubkeys[f.slot]]...)
			dst = append(dst, '"')
		case 'S':
			dst = append(dst, '"')
			dst = appendUintFast(dst, pp.U64A)
			dst = append(dst, '"')
		case 'A':
			dst = appendUintFast(dst, pp.U64A)
		case 'B':
			dst = appendUintFast(dst, pp.U64B)
		case 'T':
			dst = renderUiTokenAmount(dst, pp.U64A, pp.Decimals, false, pp.UITOrder)
		case 'E':
			dst = append(dst, '[')
			for ei, end := pp.ExtStart, pp.ExtStart+uint32(pp.ExtCount); ei < end; ei++ {
				if ei > pp.ExtStart {
					dst = append(dst, ',')
				}
				sp := arch.ExtSpans[ei]
				dst = append(dst, '"')
				dst = append(dst, arch.RawBytes[sp.Off:sp.Off+sp.Len]...)
				dst = append(dst, '"')
			}
			dst = append(dst, ']')
		}
	}
	return dst
}

func renderParsedValue(dst []byte, arch *DecodedArchive, ins *CompactInstr, pp *CompactParsedPayload) []byte {
	switch ins.Tag {
	case PTGeneric:
		return append(dst, arch.RawBytes[ins.DataOff:ins.DataOff+ins.DataLen]...)
	case PTMemoString:
		dst = append(dst, '"')
		dst = append(dst, arch.RawBytes[ins.DataOff:ins.DataOff+ins.DataLen]...)
		return append(dst, '"')
	}

	sc := &parsedTagSchemas[ins.Tag]
	// GoBaseParsed = {0, 1}: codes 0, 1, 3 => [info, type]; codes 2, 4 => [type, info].
	if pp.ParsedOrder == 0 || pp.ParsedOrder == 1 || pp.ParsedOrder == 3 {
		dst = append(dst, `{"info":{`...)
		dst = renderParsedInfoFields(dst, arch, sc, pp)
		dst = append(dst, `},"type":`...)
		dst = append(dst, sc.typeVal...)
		return append(dst, '}')
	}
	dst = append(dst, `{"type":`...)
	dst = append(dst, sc.typeVal...)
	dst = append(dst, `,"info":{`...)
	dst = renderParsedInfoFields(dst, arch, sc, pp)
	return append(dst, "}}"...)
}
