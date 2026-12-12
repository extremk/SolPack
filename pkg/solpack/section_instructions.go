package solpack

import (
	"bytes"
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"unsafe"
)

const piNumChunks = 16

// =============================================================================
// SLPK v11 Section 9: SecParsedInstrs
//   - Unified Tx-Shape Template Dict (layout + parsedTags, top-4096, 1B fast IDs)
//   - Zero-route (shapeID, ak0)-ordered payload emission (16 deterministic chunks)
//   - Top-13 typed parsed handlers + 1-pass txRunningBal + free-bit PK/amt preds
//   - Zero-metadata (progGID, len)-grouped GenericJSON & len-grouped Memo
// =============================================================================

var immutableOwnerBytes = []byte("immutableOwner")

func isKnownParsablePK(pk [32]byte) bool {
	_, ok := DefaultProgramNameByPK[pk]
	return ok
}

func absDiffU64(a, b uint64) uint64 {
	if a >= b {
		return a - b
	}
	return b - a
}

// =============================================================================
// 1. COMPACT PER-TX BALANCE PREDICTION CONTEXT & RUNNING BALANCE TRACKER
// =============================================================================

type tbPredInfo struct {
	hasPre, hasPost   bool
	preAmt, postAmt   uint64
	mintGID, ownerGID uint32
	decimals          uint8
}

type txPredCtx struct {
	hasTBMask       uint64
	tbArr           [64]tbPredInfo
	tbExtra         map[uint32]tbPredInfo
	preBal, postBal []uint64
	fee             uint64
	hasAK0          bool
	ak0GID          uint32
	mintDec         []uint8
}

func (c *txPredCtx) reset(preBal, postBal []uint64, fee uint64, hasAK0 bool, ak0GID uint32) {
	c.hasTBMask = 0
	clear(c.tbExtra)
	c.preBal, c.postBal, c.fee, c.hasAK0, c.ak0GID = preBal, postBal, fee, hasAK0, ak0GID
}

func (c *txPredCtx) setTB(ai uint32, info tbPredInfo) {
	if ai < 64 {
		c.hasTBMask |= uint64(1) << ai
		c.tbArr[ai] = info
		return
	}
	if c.tbExtra == nil {
		c.tbExtra = make(map[uint32]tbPredInfo, 4)
	}
	c.tbExtra[ai] = info
}

func (c *txPredCtx) getTB(idx int) (tbPredInfo, bool) {
	if uint(idx) < 64 {
		if c.hasTBMask&(uint64(1)<<uint(idx)) != 0 {
			return c.tbArr[idx], true
		}
		return tbPredInfo{}, false
	}
	if idx < 0 {
		return tbPredInfo{}, false
	}
	v, ok := c.tbExtra[uint32(idx)]
	return v, ok
}

func (c *txPredCtx) getMintDec(mintGID uint32) (uint8, bool) {
	if int(mintGID) < len(c.mintDec) && c.mintDec[mintGID] != 0xFF {
		return c.mintDec[mintGID], true
	}
	return 0, false
}

func (c *txPredCtx) populateTBs(preTBs, postTBs []CompactTB, l2g []uint32) {
	for pass := 0; pass < 2; pass++ {
		arr := preTBs
		if pass == 1 {
			arr = postTBs
		}
		for i := range arr {
			e := &arr[i]
			if e.Flags&TBFlagRawFallback != 0 {
				continue
			}
			info, _ := c.getTB(int(e.AccountIndex))
			if pass == 1 {
				info.hasPost, info.postAmt = true, e.Amount
			} else {
				info.hasPre, info.preAmt = true, e.Amount
			}
			if l2g != nil {
				info.mintGID, info.ownerGID = l2g[e.MintPK], l2g[e.OwnerPK]
			} else {
				info.mintGID, info.ownerGID = e.MintPK, e.OwnerPK
			}
			info.decimals = e.Decimals
			c.setTB(e.AccountIndex, info)
		}
	}
}

func (c *txPredCtx) forEachTB(fn func(ai int, tb *tbPredInfo)) {
	for m := c.hasTBMask; m != 0; m &= m - 1 {
		i := bits.TrailingZeros64(m)
		fn(i, &c.tbArr[i])
	}
	for k, v := range c.tbExtra {
		fn(int(k), &v)
	}
}

func (c *txPredCtx) predSameMintDst(rb *txRunningBal, srcIdx int, mintGID uint32) (int, bool) {
	allCnt, allIdx, posCnt, posIdx := 0, -1, 0, -1
	c.forEachTB(func(ai int, tb *tbPredInfo) {
		if ai == srcIdx || tb.mintGID != mintGID {
			return
		}
		allCnt, allIdx = allCnt+1, ai
		if rem, ok := rb.getTB(ai); ok && rem > 0 {
			posCnt, posIdx = posCnt+1, ai
		}
	})
	if allCnt == 1 {
		return allIdx, true
	}
	return posIdx, posCnt == 1
}

func (c *txPredCtx) predUniqueNewTB() (int, bool) {
	cnt, idx := 0, -1
	c.forEachTB(func(ai int, tb *tbPredInfo) {
		if !tb.hasPre && tb.hasPost {
			cnt, idx = cnt+1, ai
		}
	})
	return idx, cnt == 1
}

func (c *txPredCtx) uniqueWSOLDelta(wsolGID uint32) (uint64, bool) {
	if wsolGID == InvalidGID {
		return 0, false
	}
	var val uint64
	ok, conflict := false, false
	c.forEachTB(func(_ int, tb *tbPredInfo) {
		if tb.mintGID != wsolGID {
			return
		}
		if d := absDiffU64(tb.postAmt, tb.preAmt); d > 0 {
			if !ok {
				val, ok = d, true
			} else if val != d {
				conflict = true
			}
		}
	})
	return val, ok && !conflict
}

type txRunningBal struct {
	tbMask  uint64
	remTB   [64]int64
	tbExtra map[uint32]int64
	remSol  [256]int64
	solBig  []int64
	sol     []int64
}

func (rb *txRunningBal) init(ctx *txPredCtx) {
	rb.tbMask = ctx.hasTBMask
	for m := ctx.hasTBMask; m != 0; m &= m - 1 {
		i := bits.TrailingZeros64(m)
		rb.remTB[i] = int64(ctx.tbArr[i].postAmt - ctx.tbArr[i].preAmt)
	}
	clear(rb.tbExtra)
	if len(ctx.tbExtra) > 0 {
		if rb.tbExtra == nil {
			rb.tbExtra = make(map[uint32]int64, len(ctx.tbExtra))
		}
		for k, tb := range ctx.tbExtra {
			rb.tbExtra[k] = int64(tb.postAmt - tb.preAmt)
		}
	}
	nBal := min(len(ctx.preBal), len(ctx.postBal))
	if nBal <= len(rb.remSol) {
		rb.sol = rb.remSol[:nBal]
	} else {
		if cap(rb.solBig) < nBal {
			rb.solBig = make([]int64, nBal)
		}
		rb.sol = rb.solBig[:nBal]
	}
	for j := 0; j < nBal; j++ {
		rb.sol[j] = int64(ctx.postBal[j] - ctx.preBal[j])
	}
	if nBal > 0 && ctx.preBal[0] >= ctx.fee {
		rb.sol[0] += int64(ctx.fee)
	}
}

func (rb *txRunningBal) getTB(idx int) (int64, bool) {
	if idx < 0 {
		return 0, false
	}
	if idx < 64 {
		if rb.tbMask&(uint64(1)<<uint(idx)) == 0 {
			return 0, false
		}
		return rb.remTB[idx], true
	}
	v, ok := rb.tbExtra[uint32(idx)]
	return v, ok
}

func (rb *txRunningBal) addTB(idx int, delta int64) {
	if idx < 0 {
		return
	}
	if idx < 64 {
		if rb.tbMask&(uint64(1)<<uint(idx)) != 0 {
			rb.remTB[idx] += delta
		}
		return
	}
	if v, ok := rb.tbExtra[uint32(idx)]; ok {
		rb.tbExtra[uint32(idx)] = v + delta
	}
}

func (rb *txRunningBal) moveTB(srcIdx, dstIdx int, amt uint64) {
	rb.addTB(srcIdx, int64(amt))
	rb.addTB(dstIdx, -int64(amt))
}

func (rb *txRunningBal) getSol(idx int) (int64, bool) {
	if idx < 0 || idx >= len(rb.sol) {
		return 0, false
	}
	return rb.sol[idx], true
}

func (rb *txRunningBal) moveSol(srcIdx, dstIdx int, amt uint64) {
	d := int64(amt)
	if srcIdx >= 0 && srcIdx < len(rb.sol) {
		rb.sol[srcIdx] += d
	}
	if dstIdx >= 0 && dstIdx < len(rb.sol) {
		rb.sol[dstIdx] -= d
	}
}

func (rb *txRunningBal) predUniqueSolPos() (int, bool) {
	cnt, idx := 0, -1
	for i, v := range rb.sol {
		if v > 0 {
			if cnt++; cnt > 1 {
				return -1, false
			}
			idx = i
		}
	}
	return idx, cnt == 1
}

func (rb *txRunningBal) predUniqueNegTB() (int, bool) {
	cnt, idx := 0, -1
	for m := rb.tbMask; m != 0; m &= m - 1 {
		i := bits.TrailingZeros64(m)
		if rb.remTB[i] < 0 {
			if cnt++; cnt > 1 {
				return -1, false
			}
			idx = i
		}
	}
	for k, v := range rb.tbExtra {
		if v < 0 {
			if cnt++; cnt > 1 {
				return -1, false
			}
			idx = int(k)
		}
	}
	return idx, cnt == 1
}

func (rb *txRunningBal) matchTokenAmt(srcIdx, dstIdx int, srcTB, dstTB tbPredInfo, hasSrcTB, hasDstTB bool, prevImm, amt uint64, allowSrcPost bool) uint8 {
	if amt < (1 << 63) {
		if amt > 0 {
			if rem, ok := rb.getTB(srcIdx); ok && rem == -int64(amt) {
				return 1
			}
		}
		if rem, ok := rb.getTB(dstIdx); ok && rem >= 0 && uint64(rem) == amt {
			return 2
		}
	}
	switch {
	case prevImm != 0 && amt == prevImm:
		return 3
	case hasSrcTB && srcTB.hasPre && srcTB.hasPost && absDiffU64(srcTB.postAmt, srcTB.preAmt) == amt:
		return 4
	case hasDstTB && dstTB.hasPre && dstTB.hasPost && absDiffU64(dstTB.postAmt, dstTB.preAmt) == amt:
		return 5
	case hasSrcTB && srcTB.hasPre && !srcTB.hasPost && srcTB.preAmt == amt:
		return 6
	case hasDstTB && !dstTB.hasPre && dstTB.hasPost && dstTB.postAmt == amt:
		return 7
	case allowSrcPost && hasSrcTB && !srcTB.hasPre && srcTB.hasPost && srcTB.postAmt == amt:
		return 8
	}
	return 0
}

func (rb *txRunningBal) decodeTokenAmt(code uint8, srcIdx, dstIdx int, srcTB, dstTB tbPredInfo, prevImm uint64, sPAmt *binScanner) uint64 {
	switch code {
	case 1:
		rem, _ := rb.getTB(srcIdx)
		return uint64(-rem)
	case 2:
		rem, _ := rb.getTB(dstIdx)
		return uint64(rem)
	case 3:
		return prevImm
	case 4:
		return absDiffU64(srcTB.postAmt, srcTB.preAmt)
	case 5:
		return absDiffU64(dstTB.postAmt, dstTB.preAmt)
	case 6:
		return srcTB.preAmt
	case 7:
		return dstTB.postAmt
	case 8:
		return srcTB.postAmt
	default:
		return sPAmt.uvarint()
	}
}

func piMatchAuth(authGID uint32, hasSrcTB bool, srcOwner uint32, predCtx *txPredCtx, hasPrev bool, prevAuth uint32) uint8 {
	switch {
	case hasSrcTB && srcOwner == authGID:
		return 1
	case predCtx.hasAK0 && authGID == predCtx.ak0GID:
		return 2
	case hasPrev && authGID == prevAuth:
		return 3
	default:
		return 0
	}
}

func piDecodeAuth(code uint8, srcOwner, ak0, prevAuth uint32, sPTFA *binScanner, txGIDs []uint32, numPK int) uint32 {
	switch code {
	case 1:
		return srcOwner
	case 2:
		return ak0
	case 3:
		return prevAuth
	default:
		return piReadPK(sPTFA, txGIDs, numPK)
	}
}

func ataPredLamSp(tokG, tok2022G uint32, accIdx int, preBal, postBal []uint64) (uint64, uint64) {
	lam, sp := uint64(2039280), uint64(165)
	if tok2022G != InvalidGID && tokG == tok2022G {
		lam, sp = 2074080, 170
	}
	if accIdx >= 0 && accIdx < min(len(preBal), len(postBal)) && preBal[accIdx] == 0 && postBal[accIdx] > 0 {
		lam = postBal[accIdx]
	}
	return lam, sp
}

type piTxState struct {
	predCtx                                                  txPredCtx
	rb                                                       txRunningBal
	preBal, postBal                                          []uint64
	nBal, nAK                                                int
	prevTCAuthGID, lastInitedGID, prevDstGID, prevSysDestGID uint32
	prevSyncGID                                              uint32
	hasPrevTCAuth, hasLastInited, hasPrevDst, hasPrevSysDest bool
	hasPrevSync, hasWSOLDelta, hasUniqNewTB                  bool
	lastInitedIdx, prevDstIdx, prevSysDestIdx, prevSyncIdx   int
	uniqNewTBIdx                                             int
	prevImm, prevSolImm, wsolDelta                           uint64
}

func (st *piTxState) initTx(tx *CompactTx, nAK int, ak0GID uint32, allPre, allPost []uint64, allTBs []CompactTB, l2g []uint32, wsolGID uint32) {
	var preBal, postBal []uint64
	if int(tx.BalStart)+nAK <= len(allPre) && int(tx.BalStart)+nAK <= len(allPost) {
		preBal = allPre[tx.BalStart : tx.BalStart+uint32(nAK)]
		postBal = allPost[tx.BalStart : tx.BalStart+uint32(nAK)]
	}
	st.preBal, st.postBal, st.nBal, st.nAK = preBal, postBal, min(len(preBal), len(postBal)), nAK
	st.predCtx.reset(preBal, postBal, tx.Fee, nAK > 0, ak0GID)
	if tx.Flags&TxFlagTBUnunified == 0 {
		st.predCtx.populateTBs(
			allTBs[tx.PreTBStart:tx.PreTBStart+uint32(tx.PreTBCount)],
			allTBs[tx.PostTBStart:tx.PostTBStart+uint32(tx.PostTBCount)],
			l2g,
		)
	}
	st.rb.init(&st.predCtx)
	st.prevTCAuthGID, st.lastInitedGID, st.prevDstGID, st.prevSysDestGID, st.prevSyncGID = 0, 0, 0, 0, 0
	st.hasPrevTCAuth, st.hasLastInited, st.hasPrevDst, st.hasPrevSysDest, st.hasPrevSync = false, false, false, false, false
	st.lastInitedIdx, st.prevDstIdx, st.prevSysDestIdx, st.prevSyncIdx = -1, -1, -1, -1
	st.prevImm, st.prevSolImm = 0, 0
	st.wsolDelta, st.hasWSOLDelta = st.predCtx.uniqueWSOLDelta(wsolGID)
	st.uniqNewTBIdx, st.hasUniqNewTB = st.predCtx.predUniqueNewTB()
}

// =============================================================================
// 2. LAYOUT, ATA-4-FOLD, SHAPE ORDERING, AND GROUPED PAYLOAD HELPERS
// =============================================================================

func isInlineInnerGrps(topN int, grps []CompactInnerGrp) bool {
	prev := -1
	for i := range grps {
		idx := int(grps[i].TopIndex)
		if idx <= prev || idx >= topN || grps[i].InsCount == 0 {
			return false
		}
		prev = idx
	}
	return true
}

func isFoldableATAInnerGroup(top *CompactInstr, grp *CompactInnerGrp, a *StripeArena, l2g []uint32, d *GlobalDict) bool {
	if !top.IsParsed() || top.ProgramOvr() || (top.Tag != PTATACreateIdempotent && top.Tag != PTATACreate) || grp == nil || grp.InsCount != 4 {
		return false
	}
	inners := a.Instrs[grp.InsStart : grp.InsStart+4]
	if !inners[0].IsParsed() || inners[0].Tag != PTGetAccountDataSizeExt ||
		!inners[1].IsParsed() || inners[1].Tag != PTSysCreateAccount ||
		!inners[2].IsParsed() || inners[2].Tag != PTInitImmutableOwner ||
		!inners[3].IsParsed() || inners[3].Tag != PTInitAccount3 {
		return false
	}
	for k := 0; k < 4; k++ {
		if inners[k].ProgramOvr() || inners[k].SHMode() != SHInt || inners[k].StackHeight != 2 {
			return false
		}
	}
	tp := &a.ParsedPayloads[top.AuxStart]
	acc, mint, src, sys, tok, wal := l2g[tp.Pubkeys[0]], l2g[tp.Pubkeys[1]], l2g[tp.Pubkeys[2]], l2g[tp.Pubkeys[3]], l2g[tp.Pubkeys[4]], l2g[tp.Pubkeys[5]]
	if !isKnownParsablePK(d.Pubkeys[sys]) || !isKnownParsablePK(d.Pubkeys[tok]) ||
		l2g[inners[0].ProgPK] != tok || l2g[inners[1].ProgPK] != sys || l2g[inners[2].ProgPK] != tok || l2g[inners[3].ProgPK] != tok {
		return false
	}
	p0, p1, p2, p3 := &a.ParsedPayloads[inners[0].AuxStart], &a.ParsedPayloads[inners[1].AuxStart], &a.ParsedPayloads[inners[2].AuxStart], &a.ParsedPayloads[inners[3].AuxStart]
	if l2g[p0.Pubkeys[0]] != mint || p0.ExtCount != 1 {
		return false
	}
	sp := a.ExtSpans[p0.ExtStart]
	return bytes.Equal(a.RawBytes[sp.Off:sp.Off+sp.Len], immutableOwnerBytes) &&
		l2g[p1.Pubkeys[0]] == acc && l2g[p1.Pubkeys[1]] == tok && l2g[p1.Pubkeys[2]] == src &&
		l2g[p2.Pubkeys[0]] == acc &&
		l2g[p3.Pubkeys[0]] == acc && l2g[p3.Pubkeys[1]] == mint && l2g[p3.Pubkeys[2]] == wal
}

func writeEscInstr(w *ByteWriter, ins *CompactInstr, progGID uint32) {
	shM := ins.SHMode()
	fl := (shM << 1) | bflag(ins.IsParsed(), 1) | bflag(ins.RawIsRaw(), 8) | bflag(ins.ProgramOvr(), 16)
	w.PutByte(fl)
	w.WriteUvarint(uint64(progGID))
	if shM == SHInt {
		w.WriteUvarint(uint64(ins.StackHeight))
	}
}

func findTxGID(txGIDs []uint32, gid uint32) int {
	for i := 0; i < min(len(txGIDs), 255); i++ {
		if txGIDs[i] == gid {
			return i
		}
	}
	return -1
}

func piReadPKRaw(sc *binScanner, txGIDs []uint32, numPK int, wantIdx bool) (uint32, int) {
	b := sc.u8()
	if sc.err != nil {
		return 0, -1
	}
	if b != 0xFF {
		if int(b) >= len(txGIDs) {
			sc.err = ErrTruncated
			return 0, -1
		}
		return txGIDs[b], int(b)
	}
	g := sc.uvarint()
	if sc.err != nil || int(g) >= numPK {
		if sc.err == nil {
			sc.err = ErrTruncated
		}
		return 0, -1
	}
	gid := uint32(g)
	if wantIdx {
		return gid, findTxGID(txGIDs, gid)
	}
	return gid, -1
}

func piReadPK(sc *binScanner, txGIDs []uint32, numPK int) uint32 {
	g, _ := piReadPKRaw(sc, txGIDs, numPK, false)
	return g
}

func piReadPKIdx(sc *binScanner, txGIDs []uint32, numPK int) (uint32, int) {
	return piReadPKRaw(sc, txGIDs, numPK, true)
}

func readEscInstr(sc *binScanner, numPK int) CompactInstr {
	fl, gid := sc.u8(), sc.uvarint()
	if sc.err != nil {
		return CompactInstr{}
	}
	if int(gid) >= numPK {
		sc.err = ErrTruncated
		return CompactInstr{}
	}
	shM := (fl >> 1) & 3
	ins := CompactInstr{
		ProgPK: uint32(gid),
		Flags:  bflag(fl&1 != 0, InstrFlagIsParsed) | bflag(fl&8 != 0, InstrFlagRawIsRaw) | bflag(fl&16 != 0, InstrFlagProgramOvr) | ((shM & 3) << InstrSHModeShift),
	}
	if shM == SHInt {
		ins.StackHeight = uint16(sc.uvarint())
	}
	return ins
}

func buildPIShapeOrder(txShapeID, txAK0 []uint32, numPK int) []uint32 {
	n := len(txShapeID)
	ord := make([]uint32, n)
	for i := range ord {
		ord[i] = uint32(i)
	}
	if n < 32 {
		return ord
	}
	akCnt := make([]uint8, numPK)
	for _, g := range txAK0 {
		if int(g) < numPK && akCnt[g] < 2 {
			akCnt[g]++
		}
	}
	sentinel := uint32(numPK)
	keys := make([]uint64, n)
	for i := 0; i < n; i++ {
		ak := sentinel
		if g := txAK0[i]; int(g) < numPK && akCnt[g] >= 2 {
			ak = g
		}
		keys[i] = (uint64(txShapeID[i]) << 32) | uint64(ak)
	}
	radixSortByU64(ord, keys)
	return ord
}

func (st *piTxState) negTB(txGIDBuf []uint32) (uint32, int, bool) {
	if idx, ok := st.rb.predUniqueNegTB(); ok && idx < st.nAK {
		return txGIDBuf[idx], idx, true
	}
	return InvalidGID, -1, false
}

func (st *piTxState) ataPred(d *GlobalDict, accIdx int, accG uint32) (uint32, uint32, bool) {
	if tb, ok := st.predCtx.getTB(accIdx); ok {
		return tb.mintGID, tb.ownerGID, true
	}
	if oG, mG, _, ok := d.LookupATA(accG); ok {
		return mG, oG, true
	}
	return 0, 0, false
}

func (st *piTxState) solZeroZero(idx int) bool {
	return idx >= 0 && idx < st.nBal && st.preBal[idx] == 0 && st.postBal[idx] == 0
}

func (st *piTxState) predTokenDec(srcTB, dstTB tbPredInfo, hasSrcTB, hasDstTB bool, mintG uint32) (uint8, bool) {
	if hasSrcTB {
		return srcTB.decimals, true
	}
	if hasDstTB {
		return dstTB.decimals, true
	}
	return st.predCtx.getMintDec(mintG)
}

func (st *piTxState) sameMintHit(srcIdx, dstIdx int, hasSrcTB bool, mintG, dstG uint32, txGIDBuf []uint32) bool {
	if !hasSrcTB {
		return false
	}
	pd, ok := st.predCtx.predSameMintDst(&st.rb, srcIdx, mintG)
	return ok && pd == dstIdx && pd < st.nAK && txGIDBuf[pd] == dstG
}

var sysTransferConstLams = [16]uint64{
	6: 2039280, 10: 1488440, 11: 1346200, 12: 0, 13: 2000000, 14: 1000000, 15: 10000000,
}

func sysTransferConstCode(amt uint64) uint8 {
	for c := uint8(10); c <= 15; c++ {
		if sysTransferConstLams[c] == amt {
			return c
		}
	}
	return 0
}

func walkTxParsedInstrs(tx *CompactTx, instrs []CompactInstr, inGrps []CompactInnerGrp, foldedMask uint64, inline bool, fn func(insIdx uint32, foldedGrp *CompactInnerGrp)) {
	topN, grpSlice := int(tx.TopInsCount), inGrps[tx.InGrpStart:tx.InGrpStart+uint32(tx.InGrpCount)]
	walkRange := func(start uint32, cnt uint16) {
		for k := uint32(0); k < uint32(cnt); k++ {
			if idx := start + k; instrs[idx].IsParsed() {
				fn(idx, nil)
			}
		}
	}
	if !inline {
		walkRange(tx.TopInsStart, tx.TopInsCount)
		for g := range grpSlice {
			walkRange(grpSlice[g].InsStart, grpSlice[g].InsCount)
		}
		return
	}
	gIdx := 0
	for j := 0; j < topN; j++ {
		var grp *CompactInnerGrp
		if gIdx < len(grpSlice) && int(grpSlice[gIdx].TopIndex) == j {
			grp, gIdx = &grpSlice[gIdx], gIdx+1
		}
		isFolded := j < 64 && (foldedMask&(uint64(1)<<uint(j))) != 0
		if idx := tx.TopInsStart + uint32(j); instrs[idx].IsParsed() {
			var fg *CompactInnerGrp
			if isFolded {
				fg = grp
			}
			fn(idx, fg)
		}
		if grp != nil && !isFolded {
			walkRange(grp.InsStart, grp.InsCount)
		}
	}
}

func piGroupedOrder(keys, lens []uint32) []uint32 {
	n := len(lens)
	ord := make([]uint32, n)
	rk := make([]uint64, n)
	for i := 0; i < n; i++ {
		ord[i] = uint32(i)
		if keys != nil {
			rk[i] = (uint64(keys[i]) << 32) | uint64(lens[i])
		} else {
			rk[i] = uint64(lens[i])
		}
	}
	radixSortByU64(ord, rk)
	return ord
}

func piPackGrouped(keys, lens []uint32, slab []byte, offs []int) []byte {
	wLens := NewByteWriter(len(lens)*2 + 8)
	for _, l := range lens {
		wLens.WriteUvarint(uint64(l))
	}
	if len(lens) == 0 {
		return PackSubStreams(wLens.Buf, nil)
	}
	wBytes := NewByteWriter(len(slab))
	for _, idx := range piGroupedOrder(keys, lens) {
		if l := int(lens[idx]); l > 0 {
			wBytes.WriteBytesRaw(slab[offs[idx] : offs[idx]+l])
		}
	}
	return PackSubStreams(wLens.Buf, wBytes.Buf)
}

func piUnpackGrouped(blob []byte, keys []uint32, n int) ([][]byte, error) {
	if n == 0 {
		return nil, nil
	}
	subs, err := UnpackSubStreams(blob, 2)
	if err != nil {
		return nil, err
	}
	sLens, sBytes := newBinScanner(subs[0]), newBinScanner(subs[1])
	lens := make([]uint32, n)
	for i := 0; i < n; i++ {
		lens[i] = uint32(sLens.uvarint())
	}
	if sLens.err != nil {
		return nil, sLens.err
	}
	out := make([][]byte, n)
	for _, idx := range piGroupedOrder(keys, lens) {
		if l := int(lens[idx]); l > 0 {
			out[idx] = sBytes.bytes(l)
		}
	}
	return out, sBytes.err
}

// =============================================================================
// 3. ENCODE SecParsedInstrs
// =============================================================================

func EncodeParsedInstrs(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, mintDec []uint8, totalTxs int, workers int) []byte {
	workers = resolveWorkers(workers)
	// 1. Deterministic Top-63 program GID table (count desc, gid asc)
	freq := make(map[uint32]int, 512)
	forEachArenaTx(arenas, func(ai int, a *StripeArena, _ uint32, tx *CompactTx) {
		m := l2g[ai]
		for j := uint32(0); j < uint32(tx.TopInsCount); j++ {
			freq[m[a.Instrs[tx.TopInsStart+j].ProgPK]]++
		}
		for g := uint32(0); g < uint32(tx.InGrpCount); g++ {
			grp := &a.InGrps[tx.InGrpStart+g]
			for k := uint32(0); k < uint32(grp.InsCount); k++ {
				freq[m[a.Instrs[grp.InsStart+k].ProgPK]]++
			}
		}
	})
	type pf struct {
		gid uint32
		cnt int
	}
	arr := make([]pf, 0, len(freq))
	for g, c := range freq {
		arr = append(arr, pf{g, c})
	}
	sort.Slice(arr, func(i, j int) bool {
		return arr[i].cnt > arr[j].cnt || (arr[i].cnt == arr[j].cnt && arr[i].gid < arr[j].gid)
	})
	if len(arr) > 63 {
		arr = arr[:63]
	}
	progRank := make(map[uint32]uint8, len(arr))
	topKnown := make([]bool, len(arr))
	wTopHdr := NewByteWriter(4 + len(arr)*3)
	wTopHdr.WriteUvarint(uint64(len(arr)))
	for i, x := range arr {
		progRank[x.gid], topKnown[i] = uint8(i), isKnownParsablePK(d.Pubkeys[x.gid])
		wTopHdr.WriteUvarint(uint64(x.gid))
	}

	if totalTxs < 16 {
		totalTxs = 16
	}
	type piTxRef struct {
		ai         int32
		ti         uint32
		foldedMask uint64
		inline     bool
	}
	txRefs := make([]piTxRef, 0, totalTxs)
	txAK0 := make([]uint32, 0, totalTxs)
	wShapeSlab := NewByteWriter(totalTxs * 10)
	txShapeOff, txShapeLen := make([]int, 0, totalTxs), make([]int, 0, totalTxs)
	wInStackExc, wLayoutEsc := NewByteWriter(totalTxs/2), NewByteWriter(totalTxs*2)

	// Pass 2a: chronological layout + parsedTags serialization into wShapeSlab
	forEachArenaTx(arenas, func(ai int, a *StripeArena, ti uint32, tx *CompactTx) {
		m := l2g[ai]
		ak0 := InvalidGID
		if tx.AKCount > 0 {
			ak0 = m[a.AKs[tx.AKStart].PK]
		}
		topN := int(tx.TopInsCount)
		topSlice := a.Instrs[tx.TopInsStart : tx.TopInsStart+uint32(topN)]
		grpSlice := a.InGrps[tx.InGrpStart : tx.InGrpStart+uint32(tx.InGrpCount)]
		shapeStart := len(wShapeSlab.Buf)
		var foldedMask uint64
		inline := topN < 255 && isInlineInnerGrps(topN, grpSlice)
		if !inline {
			wShapeSlab.PutByte(0xFF)
			writeEscSlice := func(sl []CompactInstr) {
				wLayoutEsc.WriteUvarint(uint64(len(sl)))
				for i := range sl {
					writeEscInstr(wLayoutEsc, &sl[i], m[sl[i].ProgPK])
				}
			}
			writeEscSlice(topSlice)
			wLayoutEsc.WriteUvarint(uint64(len(grpSlice)))
			for g := range grpSlice {
				grp := &grpSlice[g]
				wLayoutEsc.WriteUvarint(uint64(grp.TopIndex))
				writeEscSlice(a.Instrs[grp.InsStart : grp.InsStart+uint32(grp.InsCount)])
			}
		} else {
			wShapeSlab.PutByte(byte(topN))
			gIdx := 0
			for j := 0; j < topN; j++ {
				ins := &topSlice[j]
				var grp *CompactInnerGrp
				if gIdx < len(grpSlice) && int(grpSlice[gIdx].TopIndex) == j {
					grp = &grpSlice[gIdx]
					gIdx++
				}
				if grp != nil && j < 64 && isFoldableATAInnerGroup(ins, grp, a, m, d) {
					foldedMask |= uint64(1) << uint(j)
				}
				gid, b := m[ins.ProgPK], byte(63)
				if r, inTop := progRank[gid]; inTop && ins.SHMode() == SHInt && ins.StackHeight == 1 && !ins.RawIsRaw() && !ins.ProgramOvr() {
					b = r | bflag(ins.IsParsed() != topKnown[r], 0x80)
				} else {
					writeEscInstr(wLayoutEsc, ins, gid)
				}
				wShapeSlab.PutByte(b | bflag(grp != nil, 0x40))
				if grp == nil {
					continue
				}
				if j < 64 && (foldedMask&(uint64(1)<<uint(j))) != 0 {
					wShapeSlab.WriteUvarint(0)
					continue
				}
				wShapeSlab.WriteUvarint(uint64(grp.InsCount))
				for k := uint32(0); k < uint32(grp.InsCount); k++ {
					in := &a.Instrs[grp.InsStart+k]
					igid := m[in.ProgPK]
					if ir, iTop := progRank[igid]; iTop && in.SHMode() == SHInt && !in.RawIsRaw() && !in.ProgramOvr() {
						ib := ir | bflag(in.IsParsed() != topKnown[ir], 0x80)
						if in.StackHeight != 2 {
							ib |= 0x40
							wInStackExc.WriteUvarint(uint64(in.StackHeight))
						}
						wShapeSlab.PutByte(ib)
					} else {
						wShapeSlab.PutByte(63)
						writeEscInstr(wLayoutEsc, in, igid)
					}
				}
			}
		}
		walkTxParsedInstrs(tx, a.Instrs, a.InGrps, foldedMask, inline, func(insIdx uint32, _ *CompactInnerGrp) {
			wShapeSlab.PutByte(byte(a.Instrs[insIdx].Tag))
		})
		txRefs = append(txRefs, piTxRef{int32(ai), ti, foldedMask, inline})
		txAK0 = append(txAK0, ak0)
		txShapeOff, txShapeLen = append(txShapeOff, shapeStart), append(txShapeLen, len(wShapeSlab.Buf)-shapeStart)
	})

	// Build Top-4096 Tx-Shape Template Dictionary (1B fast path 1..254, 255+uvarint)
	nTxs := len(txRefs)
	shapeFreq := make(map[string]int, 4096)
	shapeStrs := make([]string, nTxs)
	slab := wShapeSlab.Buf
	for i := 0; i < nTxs; i++ {
		if l := txShapeLen[i]; l > 0 {
			s := unsafe.String(&slab[txShapeOff[i]], l)
			shapeStrs[i] = s
			shapeFreq[s]++
		}
	}
	var hotShapes []string
	for s, c := range shapeFreq {
		if c >= 2 {
			hotShapes = append(hotShapes, s)
		}
	}
	sort.Slice(hotShapes, func(i, j int) bool {
		ci, cj := shapeFreq[hotShapes[i]], shapeFreq[hotShapes[j]]
		return ci > cj || (ci == cj && hotShapes[i] < hotShapes[j])
	})
	if len(hotShapes) > 4096 {
		hotShapes = hotShapes[:4096]
	}
	shapeIDMap := make(map[string]uint32, len(hotShapes))
	wShapeDict := NewByteWriter(len(hotShapes)*10 + 8)
	wShapeDict.WriteUvarint(uint64(len(hotShapes)))
	for i, s := range hotShapes {
		shapeIDMap[s] = uint32(i + 1)
		wShapeDict.WriteUvarint(uint64(len(s)))
		wShapeDict.Buf = append(wShapeDict.Buf, s...)
	}
	wShapeIDs, wShapeMiss := NewByteWriter(nTxs+nTxs/4), NewByteWriter(len(slab)/4)
	txShapeID := make([]uint32, nTxs)
	for i, s := range shapeStrs {
		if id, ok := shapeIDMap[s]; ok {
			txShapeID[i] = id
			if id < 255 {
				wShapeIDs.PutByte(byte(id))
			} else {
				wShapeIDs.PutByte(255)
				wShapeIDs.WriteUvarint(uint64(id - 255))
			}
		} else {
			wShapeIDs.PutByte(0)
			wShapeMiss.Buf = append(wShapeMiss.Buf, s...)
		}
	}
	layoutPacked := PackSubStreams(wShapeDict.Buf, wShapeIDs.Buf, wShapeMiss.Buf)

	// Pass 2b: 16-chunk deterministic parallel payload emission in (shapeID, ak0)-grouped order (W=1 == W=32!)
	txOrd := buildPIShapeOrder(txShapeID, txAK0, len(d.Pubkeys))
	nChunks := piNumChunks
	if nTxs < 512 {
		nChunks = 1
	}

	type piEncChunk struct {
		ptfa, pamt, ataBW, ataAmt []byte
		memoLens, genLens         []uint32
		memoOffs, genOffs         []int
		memoSlab, genSlab         []byte
		genKeys                   []uint32
	}
	chunks := make([]piEncChunk, nChunks)
	hasWSOL, nPK := d.WSOLGID != InvalidGID, len(d.Pubkeys)

	runPar(nChunks, workers, func(cLo, cHi int) {
		for ci := cLo; ci < cHi; ci++ {
			lo, hi := ci*nTxs/nChunks, (ci+1)*nTxs/nChunks
			cTxs := hi - lo
			wPTFA, wPAmt := NewByteWriter(cTxs*10+16), NewByteWriter(cTxs*3+16)
			wATATplBW, wATATplAmt := NewBitWriter(cTxs/2+8), NewByteWriter(256)
			var memoLens, genLens, genKeys []uint32
			var memoOffs, genOffs []int
			memoSlab, genSlab, genScratch := make([]byte, 0, cTxs*2+64), make([]byte, 0, cTxs*2+64), NewByteWriter(512)

			pkEnc := NewPubkeyRefEncoder(d.PubkeyID, nPK)
			st := piTxState{predCtx: txPredCtx{mintDec: mintDec}}
			var txGIDBuf []uint32

			for _, tIdx := range txOrd[lo:hi] {
				ref := txRefs[tIdx]
				a, m := arenas[ref.ai], l2g[ref.ai]
				tx := &a.Txs[ref.ti]
				nAK := int(tx.AKCount)
				if cap(txGIDBuf) < nAK {
					txGIDBuf = make([]uint32, nAK)
				} else {
					txGIDBuf = txGIDBuf[:nAK]
				}
				pkEnc.ResetTxLocal(len(a.LocalPKs))
				for k := 0; k < nAK; k++ {
					lpk := a.AKs[tx.AKStart+uint32(k)].PK
					gid := m[lpk]
					txGIDBuf[k] = gid
					if k < 255 {
						pkEnc.SetLocal(lpk, gid, uint8(k))
					}
				}
				ak0GID := InvalidGID
				if nAK > 0 {
					ak0GID = txGIDBuf[0]
				}
				st.initTx(tx, nAK, ak0GID, a.PreBals, a.PostBals, a.TBs, m, d.WSOLGID)

				lookupIdx := func(locPK uint32) int {
					if idx, ok := pkEnc.LookupLocal(locPK); ok && idx < 0xFF {
						return int(idx)
					}
					return -1
				}
				wPK := func(locPK uint32) (uint32, int) {
					gid := m[locPK]
					if idx := lookupIdx(locPK); idx >= 0 {
						wPTFA.PutByte(byte(idx))
						return gid, idx
					}
					wPTFA.PutByte(0xFF)
					wPTFA.WriteUvarint(uint64(gid))
					return gid, -1
				}
				wPKMiss := func(fl, mask uint8, locPK uint32) {
					if fl&mask == 0 {
						wPK(locPK)
					}
				}
				wPKMissIdx := func(fl, mask uint8, locPK uint32) int {
					if fl&mask == 0 {
						_, idx := wPK(locPK)
						return idx
					}
					return 0
				}
				wPKSentinel := func(locPK uint32, hasP1 bool, p1GID uint32, hasP2 bool, p2GID uint32) (uint32, int) {
					gid, idx := m[locPK], lookupIdx(locPK)
					switch {
					case hasP1 && gid == p1GID:
						wPTFA.PutByte(0xFE)
					case hasP2 && gid == p2GID:
						wPTFA.PutByte(0xFD)
					case idx >= 0 && idx < 0xFD:
						wPTFA.PutByte(byte(idx))
					default:
						wPTFA.PutByte(0xFF)
						wPTFA.WriteUvarint(uint64(gid))
					}
					return gid, idx
				}

				encodeOne := func(ins *CompactInstr, foldedCreate *CompactInstr) {
					pp := &a.ParsedPayloads[ins.AuxStart]
					if ins.ProgramOvr() && ins.Tag != PTGeneric && ins.Tag != PTGetAccountDataSizeExt {
						wPTFA.WriteLenBytes(a.RawBytes[pp.ExtStart : pp.ExtStart+uint32(pp.ExtCount)])
					}
					switch ins.Tag {
					case PTTransferChecked:
						negG, _, hasNeg := st.negTB(txGIDBuf)
						_, srcIdx := wPKSentinel(pp.Pubkeys[3], st.hasPrevDst, st.prevDstGID, hasNeg, negG)
						dstG, mintGID, authGID := m[pp.Pubkeys[1]], m[pp.Pubkeys[2]], m[pp.Pubkeys[0]]
						srcTB, hasSrcTB := st.predCtx.getTB(srcIdx)
						dstIdx := lookupIdx(pp.Pubkeys[1])
						dstTB, hasDstTB := st.predCtx.getTB(dstIdx)

						authCode := piMatchAuth(authGID, hasSrcTB, srcTB.ownerGID, &st.predCtx, st.hasPrevTCAuth, st.prevTCAuthGID)
						st.prevTCAuthGID, st.hasPrevTCAuth = authGID, true
						fl := (authCode << 1) |
							bflag(st.sameMintHit(srcIdx, dstIdx, hasSrcTB, srcTB.mintGID, dstG, txGIDBuf), 0x80) |
							bflag((hasSrcTB && srcTB.mintGID == mintGID) || (!hasSrcTB && hasDstTB && dstTB.mintGID == mintGID), 1)
						if pd, ok := st.predTokenDec(srcTB, dstTB, hasSrcTB, hasDstTB, mintGID); ok && pd == pp.Decimals {
							fl |= 8
						} else {
							wPAmt.PutByte(pp.Decimals)
						}
						amtCode := st.rb.matchTokenAmt(srcIdx, dstIdx, srcTB, dstTB, hasSrcTB, hasDstTB, st.prevImm, pp.U64A, false)
						st.rb.moveTB(srcIdx, dstIdx, pp.U64A)
						st.prevImm = pp.U64A
						st.prevDstIdx, st.prevDstGID, st.hasPrevDst = dstIdx, dstG, true
						wPTFA.PutByte(fl | (amtCode << 4))
						wPKMiss(fl, 0x80, pp.Pubkeys[1])
						wPKMiss(fl, 1, pp.Pubkeys[2])
						if authCode == 0 {
							wPK(pp.Pubkeys[0])
						}
						if amtCode == 0 {
							wPAmt.WriteUvarint(pp.U64A)
						}

					case PTATACreateIdempotent, PTATACreate:
						accGID, accIdx := m[pp.Pubkeys[0]], lookupIdx(pp.Pubkeys[0])
						mintGID, srcGID := m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						sysGID, tokGID, walGID := m[pp.Pubkeys[3]], m[pp.Pubkeys[4]], m[pp.Pubkeys[5]]
						predMintG, predOwnerG, hasPred := st.ataPred(d, accIdx, accGID)
						fl := bflag(st.hasUniqNewTB && st.uniqNewTBIdx == accIdx && accIdx >= 0 && accIdx < nAK && txGIDBuf[accIdx] == accGID, 128) |
							bflag(hasPred && predMintG == mintGID, 1) |
							bflag(st.predCtx.hasAK0 && srcGID == st.predCtx.ak0GID, 2) |
							bflag(d.SystemProgGID != InvalidGID && sysGID == d.SystemProgGID, 16)
						if walGID == srcGID {
							fl |= 4
						} else if hasPred && predOwnerG == walGID {
							fl |= 8
						}
						if d.TokenProgGID != InvalidGID && tokGID == d.TokenProgGID {
							fl |= 32
						} else if d.Token2022ProgGID != InvalidGID && tokGID == d.Token2022ProgGID {
							fl |= 64
						}
						wPTFA.PutByte(fl)
						wPKMiss(fl, 128, pp.Pubkeys[0])
						wPKMiss(fl, 1, pp.Pubkeys[1])
						srcIdx := wPKMissIdx(fl, 2, pp.Pubkeys[2])
						wPKMiss(fl, 12, pp.Pubkeys[5])
						wPKMiss(fl, 16, pp.Pubkeys[3])
						wPKMiss(fl, 96, pp.Pubkeys[4])
						if foldedCreate != nil {
							st.lastInitedGID, st.lastInitedIdx, st.hasLastInited = accGID, accIdx, true
							fcp := &a.ParsedPayloads[foldedCreate.AuxStart]
							predLam, predSp := ataPredLamSp(tokGID, d.Token2022ProgGID, accIdx, st.preBal, st.postBal)
							if fcp.U64A == predLam && fcp.U64B == predSp {
								wATATplBW.WriteBit(0)
							} else {
								wATATplBW.WriteBit(1)
								wATATplAmt.WriteUvarint(fcp.U64A)
								wATATplAmt.WriteUvarint(fcp.U64B)
							}
							if !st.solZeroZero(accIdx) {
								st.rb.moveSol(srcIdx, accIdx, fcp.U64A)
							}
						}

					case PTCloseAccount:
						accGID, destGID, ownerGID := m[pp.Pubkeys[0]], m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						var fl uint8
						accIdx := -1
						switch {
						case st.hasLastInited && accGID == st.lastInitedGID:
							fl, accIdx = 8, st.lastInitedIdx
						case st.hasPrevSync && accGID == st.prevSyncGID:
							fl, accIdx = 16, st.prevSyncIdx
						case st.hasPrevDst && accGID == st.prevDstGID:
							fl, accIdx = 32, st.prevDstIdx
						default:
							accIdx = lookupIdx(pp.Pubkeys[0])
						}
						fl |= bflag(st.predCtx.hasAK0 && destGID == st.predCtx.ak0GID, 1)
						if ownerGID == destGID {
							fl |= 2
						} else if tb, ok := st.predCtx.getTB(accIdx); ok && tb.ownerGID == ownerGID {
							fl |= 4
						}
						wPTFA.PutByte(fl)
						if fl&56 == 0 {
							_, accIdx = wPK(pp.Pubkeys[0])
						}
						destIdx := wPKMissIdx(fl, 1, pp.Pubkeys[1])
						wPKMiss(fl, 6, pp.Pubkeys[2])
						if accIdx >= 0 && accIdx < st.nBal && st.preBal[accIdx] > 0 && st.postBal[accIdx] == 0 {
							st.rb.moveSol(accIdx, destIdx, st.preBal[accIdx])
						}

					case PTInitAccount3:
						accGID, accIdx := wPK(pp.Pubkeys[0])
						st.lastInitedGID, st.lastInitedIdx, st.hasLastInited = accGID, accIdx, true
						mintGID, ownerGID := m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						tb, hasTB := st.predCtx.getTB(accIdx)
						var fl uint8
						if hasTB && tb.mintGID == mintGID {
							fl |= 1
						} else if hasWSOL && mintGID == d.WSOLGID {
							fl |= 4
						}
						if hasTB && tb.ownerGID == ownerGID {
							fl |= 2
						} else if st.predCtx.hasAK0 && ownerGID == st.predCtx.ak0GID {
							fl |= 8
						}
						wPTFA.PutByte(fl)
						wPKMiss(fl, 5, pp.Pubkeys[1])
						wPKMiss(fl, 10, pp.Pubkeys[2])

					case PTSysCreateAccount:
						newAccGID, newAccIdx := wPK(pp.Pubkeys[0])
						st.lastInitedGID, st.lastInitedIdx, st.hasLastInited = newAccGID, newAccIdx, true
						ownerGID, srcGID := m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						fl := bflag(st.predCtx.hasAK0 && srcGID == st.predCtx.ak0GID, 1)
						if d.TokenProgGID != InvalidGID && ownerGID == d.TokenProgGID {
							fl |= 2
						} else if d.Token2022ProgGID != InvalidGID && ownerGID == d.Token2022ProgGID {
							fl |= 4
						}
						var lamCode uint8
						switch {
						case newAccIdx >= 0 && newAccIdx < st.nBal && st.preBal[newAccIdx] == 0 && st.postBal[newAccIdx] == pp.U64A:
							lamCode = 1
						case pp.U64A == 2039280:
							lamCode = 2
						case pp.U64A == 2074080:
							lamCode = 3
						}
						fl |= (lamCode << 3) | bflag(pp.U64B == 165, 32) | bflag(pp.U64B == 170, 64)
						wPTFA.PutByte(fl)
						srcIdx := wPKMissIdx(fl, 1, pp.Pubkeys[2])
						wPKMiss(fl, 6, pp.Pubkeys[1])
						if lamCode == 0 {
							wPAmt.WriteUvarint(pp.U64A)
						}
						if fl&96 == 0 {
							wPAmt.WriteUvarint(pp.U64B)
						}
						if !st.solZeroZero(newAccIdx) {
							st.rb.moveSol(srcIdx, newAccIdx, pp.U64A)
						}

					case PTSysTransfer:
						destGID, srcGID := m[pp.Pubkeys[0]], m[pp.Pubkeys[1]]
						var fl, destPred, lamCode uint8
						destIdx := lookupIdx(pp.Pubkeys[0])
						if st.hasLastInited && destGID == st.lastInitedGID {
							destPred, destIdx = 1, st.lastInitedIdx
						} else if st.hasPrevSysDest && destGID == st.prevSysDestGID {
							destPred, destIdx = 2, st.prevSysDestIdx
						} else if uIdx, ok := st.rb.predUniqueSolPos(); ok && uIdx == destIdx && uIdx < nAK && txGIDBuf[uIdx] == destGID {
							destPred = 3
						}
						srcIdx := 0
						if st.predCtx.hasAK0 && srcGID == st.predCtx.ak0GID {
							fl = 1
						} else {
							srcIdx = lookupIdx(pp.Pubkeys[1])
						}
						amt := pp.U64A
						if amt < (1 << 63) {
							if rem, ok := st.rb.getSol(destIdx); ok && rem >= 0 && uint64(rem) == amt {
								lamCode = 1
							} else if amt > 0 {
								if rem, ok := st.rb.getSol(srcIdx); ok && rem == -int64(amt) {
									lamCode = 2
								}
							}
						}
						if lamCode == 0 {
							dstTB, hasDstTB := st.predCtx.getTB(destIdx)
							switch {
							case destIdx >= 0 && destIdx < st.nBal && absDiffU64(st.postBal[destIdx], st.preBal[destIdx]) == amt:
								lamCode = 3
							case srcIdx >= 0 && srcIdx < st.nBal && absDiffU64(st.postBal[srcIdx], st.preBal[srcIdx]) == amt:
								lamCode = 4
							case st.prevSolImm != 0 && amt == st.prevSolImm:
								lamCode = 5
							case amt == 2039280:
								lamCode = 6
							case hasDstTB && dstTB.hasPost && absDiffU64(dstTB.postAmt, dstTB.preAmt) == amt:
								lamCode = 7
							case st.hasWSOLDelta && amt == st.wsolDelta:
								lamCode = 8
							case st.prevImm != 0 && amt == st.prevImm:
								lamCode = 9
							default:
								lamCode = sysTransferConstCode(amt)
							}
						}
						st.rb.moveSol(srcIdx, destIdx, amt)
						st.prevSolImm = amt
						st.prevSysDestIdx, st.prevSysDestGID, st.hasPrevSysDest = destIdx, destGID, true
						wPTFA.PutByte(fl | (lamCode << 1) | (destPred << 5))
						if destPred == 0 {
							wPK(pp.Pubkeys[0])
						}
						wPKMiss(fl, 1, pp.Pubkeys[1])
						if lamCode == 0 {
							wPAmt.WriteUvarint(amt)
						}

					case PTGetAccountDataSizeExt:
						wPK(pp.Pubkeys[0])
						if pp.ExtCount == 1 {
							sp := a.ExtSpans[pp.ExtStart]
							if bytes.Equal(a.RawBytes[sp.Off:sp.Off+sp.Len], immutableOwnerBytes) {
								wPTFA.PutByte(1)
								break
							}
						}
						wPTFA.PutByte(0)
						wPTFA.WriteUvarint(uint64(pp.ExtCount))
						for ei := uint32(0); ei < uint32(pp.ExtCount); ei++ {
							sp := a.ExtSpans[pp.ExtStart+ei]
							wPTFA.WriteLenBytes(a.RawBytes[sp.Off : sp.Off+sp.Len])
						}

					case PTInitImmutableOwner:
						wPKSentinel(pp.Pubkeys[0], st.hasLastInited, st.lastInitedGID, false, 0)

					case PTSyncNative:
						g, idx := wPKSentinel(pp.Pubkeys[0], st.hasPrevSysDest, st.prevSysDestGID, st.hasLastInited, st.lastInitedGID)
						st.prevSyncGID, st.prevSyncIdx, st.hasPrevSync = g, idx, true
						if st.prevSolImm != 0 {
							st.prevImm = st.prevSolImm
						}

					case PTTransfer:
						authGID, dstGID, srcGID := m[pp.Pubkeys[0]], m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						srcIdx, dstIdx := lookupIdx(pp.Pubkeys[2]), lookupIdx(pp.Pubkeys[1])
						srcTB, hasSrcTB := st.predCtx.getTB(srcIdx)
						dstTB, hasDstTB := st.predCtx.getTB(dstIdx)
						fl := piMatchAuth(authGID, hasSrcTB, srcTB.ownerGID, &st.predCtx, st.hasPrevTCAuth, st.prevTCAuthGID) |
							bflag(st.hasPrevDst && srcGID == st.prevDstGID, 4) |
							bflag(st.sameMintHit(srcIdx, dstIdx, hasSrcTB, srcTB.mintGID, dstGID, txGIDBuf), 8)
						st.prevTCAuthGID, st.hasPrevTCAuth = authGID, true
						code := st.rb.matchTokenAmt(srcIdx, dstIdx, srcTB, dstTB, hasSrcTB, hasDstTB, st.prevImm, pp.U64A, true)
						st.rb.moveTB(srcIdx, dstIdx, pp.U64A)
						st.prevImm = pp.U64A
						st.prevDstIdx, st.prevDstGID, st.hasPrevDst = dstIdx, dstGID, true
						wPTFA.PutByte(fl | (code << 4))
						wPKMiss(fl, 4, pp.Pubkeys[2])
						wPKMiss(fl, 8, pp.Pubkeys[1])
						wPKMiss(fl, 3, pp.Pubkeys[0])
						if code == 0 {
							wPAmt.WriteUvarint(pp.U64A)
						}

					case PTBurn:
						_, srcIdx := wPK(pp.Pubkeys[0])
						authGID, mintGID := m[pp.Pubkeys[1]], m[pp.Pubkeys[2]]
						srcTB, hasSrcTB := st.predCtx.getTB(srcIdx)
						fl := piMatchAuth(authGID, hasSrcTB, srcTB.ownerGID, &st.predCtx, st.hasPrevTCAuth, st.prevTCAuthGID) |
							bflag(hasSrcTB && srcTB.mintGID == mintGID, 4)
						st.prevTCAuthGID, st.hasPrevTCAuth = authGID, true
						code := st.rb.matchTokenAmt(srcIdx, -1, srcTB, tbPredInfo{}, hasSrcTB, false, st.prevImm, pp.U64A, true)
						st.rb.addTB(srcIdx, int64(pp.U64A))
						wPTFA.PutByte(fl | (code << 4))
						wPKMiss(fl, 3, pp.Pubkeys[1])
						wPKMiss(fl, 4, pp.Pubkeys[2])
						if code == 0 {
							wPAmt.WriteUvarint(pp.U64A)
						}

					case PTMemoString:
						memoOffs, memoLens = append(memoOffs, len(memoSlab)), append(memoLens, ins.DataLen)
						if ins.DataLen > 0 {
							memoSlab = append(memoSlab, a.RawBytes[ins.DataOff:ins.DataOff+ins.DataLen]...)
						}

					default: // PTGeneric
						genScratch.Buf = genScratch.Buf[:0]
						if ins.ProgramOvr() {
							genScratch.PutByte(1)
							genScratch.WriteLenBytes(a.RawBytes[pp.ExtStart : pp.ExtStart+uint32(pp.ExtCount)])
						} else {
							genScratch.PutByte(0)
						}
						if ins.DataLen > 0 {
							genScratch.PutByte(1)
							_ = EncodeGenericJSON(genScratch, a.RawBytes[ins.DataOff:ins.DataOff+ins.DataLen], pkEnc)
						} else {
							genScratch.PutByte(0)
						}
						genKeys = append(genKeys, m[ins.ProgPK])
						genOffs, genLens = append(genOffs, len(genSlab)), append(genLens, uint32(len(genScratch.Buf)))
						genSlab = append(genSlab, genScratch.Buf...)
					}
				}

				walkTxParsedInstrs(tx, a.Instrs, a.InGrps, ref.foldedMask, ref.inline, func(insIdx uint32, fg *CompactInnerGrp) {
					var fc *CompactInstr
					if fg != nil {
						fc = &a.Instrs[fg.InsStart+1]
					}
					encodeOne(&a.Instrs[insIdx], fc)
				})
			}
			chunks[ci] = piEncChunk{
				ptfa: wPTFA.Buf, pamt: wPAmt.Buf, ataBW: wATATplBW.Finish(), ataAmt: wATATplAmt.Buf,
				memoLens: memoLens, memoOffs: memoOffs, memoSlab: memoSlab,
				genKeys: genKeys, genLens: genLens, genOffs: genOffs, genSlab: genSlab,
			}
		}
	})

	// Assemble chunk header + concatenated streams in exact chunk order
	wChunkHdr := NewByteWriter(4 + nChunks*12)
	wChunkHdr.WriteUvarint(uint64(nChunks))
	ptfaP, pamtP, ataBWP, ataAmtP := make([][]byte, nChunks), make([][]byte, nChunks), make([][]byte, nChunks), make([][]byte, nChunks)
	var totMemo, totMemoB, totGen, totGenB int
	for i := range chunks {
		c := &chunks[i]
		wChunkHdr.WriteUvarint(uint64(len(c.ptfa)))
		wChunkHdr.WriteUvarint(uint64(len(c.pamt)))
		wChunkHdr.WriteUvarint(uint64(len(c.ataBW)))
		wChunkHdr.WriteUvarint(uint64(len(c.ataAmt)))
		ptfaP[i], pamtP[i], ataBWP[i], ataAmtP[i] = c.ptfa, c.pamt, c.ataBW, c.ataAmt
		totMemo, totMemoB, totGen, totGenB = totMemo+len(c.memoLens), totMemoB+len(c.memoSlab), totGen+len(c.genLens), totGenB+len(c.genSlab)
	}
	memoLensAll, memoOffsAll, memoSlabAll := make([]uint32, 0, totMemo), make([]int, 0, totMemo), make([]byte, 0, totMemoB)
	genKeysAll, genLensAll, genOffsAll, genSlabAll := make([]uint32, 0, totGen), make([]uint32, 0, totGen), make([]int, 0, totGen), make([]byte, 0, totGenB)
	for i := range chunks {
		c := &chunks[i]
		mBase, gBase := len(memoSlabAll), len(genSlabAll)
		memoSlabAll, memoLensAll = append(memoSlabAll, c.memoSlab...), append(memoLensAll, c.memoLens...)
		for _, off := range c.memoOffs {
			memoOffsAll = append(memoOffsAll, mBase+off)
		}
		genSlabAll, genKeysAll, genLensAll = append(genSlabAll, c.genSlab...), append(genKeysAll, c.genKeys...), append(genLensAll, c.genLens...)
		for _, off := range c.genOffs {
			genOffsAll = append(genOffsAll, gBase+off)
		}
	}

	var memoPacked, genPacked []byte
	var packWG sync.WaitGroup
	packWG.Add(2)
	go func() { defer packWG.Done(); memoPacked = piPackGrouped(nil, memoLensAll, memoSlabAll, memoOffsAll) }()
	go func() { defer packWG.Done(); genPacked = piPackGrouped(genKeysAll, genLensAll, genSlabAll, genOffsAll) }()
	packWG.Wait()

	return PackSubStreams(
		wTopHdr.Buf, layoutPacked, wInStackExc.Buf, wLayoutEsc.Buf, wChunkHdr.Buf,
		concatByteSlices(ptfaP), concatByteSlices(pamtP), concatByteSlices(ataBWP), concatByteSlices(ataAmtP),
		memoPacked, genPacked,
	)
}

// =============================================================================
// 4. DECODE SecParsedInstrs (Stage 1: Layout + Tags, Stage 2: Payloads)
// =============================================================================

type ParsedInstrStageReader struct {
	chunkHdr, ptfaData, pamtData, ataBWData, ataAmtData, memoData, genData []byte
	txGlobalIdx, txShapeID                                                 []uint32
	txFoldedMask                                                           []uint64
	txInline                                                               []bool
	numMemo, numParsedEst                                                  int
}

func DecodeInstrLayout(data []byte, d *GlobalDict, out *DecodedArchive) (*ParsedInstrStageReader, error) {
	subs, err := UnpackSubStreams(data, 11)
	if err != nil {
		return nil, err
	}
	laySubs, err := UnpackSubStreams(subs[1], 3)
	if err != nil {
		return nil, err
	}
	sHdr, sInStackExc, sLayoutEsc := newBinScanner(subs[0]), newBinScanner(subs[2]), newBinScanner(subs[3])
	sShapeDict, sShapeIDs, sShapeMiss := newBinScanner(laySubs[0]), newBinScanner(laySubs[1]), newBinScanner(laySubs[2])

	nTop := sHdr.uvarint()
	if sHdr.err != nil {
		return nil, sHdr.err
	}
	if nTop > 63 {
		return nil, fmt.Errorf("solpack: invalid topProgs count %d", nTop)
	}
	numPK := len(d.Pubkeys)
	topProgs, topKnown := make([]uint32, nTop), make([]bool, nTop)
	for i := uint64(0); i < nTop; i++ {
		g := sHdr.uvarint()
		if sHdr.err != nil {
			return nil, sHdr.err
		}
		if int(g) >= numPK {
			return nil, ErrTruncated
		}
		topProgs[i], topKnown[i] = uint32(g), isKnownParsablePK(d.Pubkeys[g])
	}
	nDict := int(sShapeDict.uvarint())
	shapeDict := make([][]byte, nDict)
	for i := range shapeDict {
		shapeDict[i] = scanLenBytes(&sShapeDict)
	}
	if sShapeDict.err != nil {
		return nil, sShapeDict.err
	}

	estTxs := len(out.Txs)
	if cap(out.Instrs) < estTxs*6 {
		out.Instrs = make([]CompactInstr, 0, estTxs*8)
	}
	if cap(out.InGrps) < estTxs {
		out.InGrps = make([]CompactInnerGrp, 0, estTxs)
	}
	txGlobalIdx, txShapeID := make([]uint32, 0, estTxs), make([]uint32, 0, estTxs)
	txFoldedMask, txInline := make([]uint64, 0, estTxs), make([]bool, 0, estTxs)
	var txParsedBuf []uint32
	numMemo, numParsedEst := 0, 0
	var dictSc binScanner

	decRanked := func(code uint8, exc bool, sh uint16) (CompactInstr, error) {
		if int(code) >= len(topProgs) {
			return CompactInstr{}, fmt.Errorf("solpack: layout progRank %d out of range", code)
		}
		return CompactInstr{ProgPK: topProgs[code], StackHeight: sh, Flags: bflag(topKnown[code] != exc, InstrFlagIsParsed)}, nil
	}
	pushIns := func(ins CompactInstr) {
		if ins.IsParsed() {
			txParsedBuf = append(txParsedBuf, uint32(len(out.Instrs)))
		}
		out.Instrs = append(out.Instrs, ins)
	}
	appendEsc := func(n uint64) {
		for k := uint64(0); k < n; k++ {
			pushIns(readEscInstr(&sLayoutEsc, numPK))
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
				continue
			}
			sb := sShapeIDs.u8()
			sid := uint32(sb)
			if sb == 255 {
				sid = 255 + uint32(sShapeIDs.uvarint())
			}
			if sShapeIDs.err != nil {
				return nil, sShapeIDs.err
			}
			sShape := &sShapeMiss
			if sid > 0 {
				if int(sid) > nDict {
					return nil, fmt.Errorf("solpack: shapeID %d out of range", sid)
				}
				dictSc = newBinScanner(shapeDict[sid-1])
				sShape = &dictSc
			}

			var foldedMask uint64
			txParsedBuf = txParsedBuf[:0]
			topCntB := sShape.u8()
			if sShape.err != nil {
				return nil, sShape.err
			}
			inline := topCntB != 0xFF
			if !inline {
				topN := sLayoutEsc.uvarint()
				tx.TopInsStart, tx.TopInsCount = uint32(len(out.Instrs)), uint16(topN)
				appendEsc(topN)
				nGrp := sLayoutEsc.uvarint()
				tx.InGrpStart, tx.InGrpCount = uint32(len(out.InGrps)), uint16(nGrp)
				for g := uint64(0); g < nGrp; g++ {
					idx, nIns := sLayoutEsc.uvarint(), sLayoutEsc.uvarint()
					inStart := uint32(len(out.Instrs))
					appendEsc(nIns)
					out.InGrps = append(out.InGrps, CompactInnerGrp{TopIndex: uint32(idx), InsStart: inStart, InsCount: uint16(nIns)})
				}
			} else if topN := int(topCntB); topN > 0 {
				topStart := uint32(len(out.Instrs))
				out.Instrs = slices.Grow(out.Instrs, topN)
				out.Instrs = out.Instrs[:int(topStart)+topN]
				tx.TopInsStart, tx.TopInsCount, tx.InGrpStart = topStart, uint16(topN), uint32(len(out.InGrps))
				grpCnt := 0
				for j := 0; j < topN; j++ {
					b := sShape.u8()
					pCode, hasInner, parsedExc := b&0x3F, (b&0x40) != 0, (b&0x80) != 0
					var ins CompactInstr
					if pCode < 63 {
						if ins, err = decRanked(pCode, parsedExc, 1); err != nil {
							return nil, err
						}
					} else {
						ins = readEscInstr(&sLayoutEsc, numPK)
					}
					topGlobal := topStart + uint32(j)
					out.Instrs[topGlobal] = ins
					if ins.IsParsed() {
						txParsedBuf = append(txParsedBuf, topGlobal)
					}
					if hasInner {
						nIn := sShape.uvarint()
						inStart := uint32(len(out.Instrs))
						if nIn == 0 {
							foldedMask |= uint64(1) << uint(j)
							for k := 0; k < 4; k++ {
								out.Instrs = append(out.Instrs, CompactInstr{Flags: InstrFlagIsParsed, StackHeight: 2})
							}
							numParsedEst += 4
							out.InGrps = append(out.InGrps, CompactInnerGrp{TopIndex: uint32(j), InsStart: inStart, InsCount: 4})
							grpCnt++
							continue
						}
						for k := uint64(0); k < nIn; k++ {
							ib := sShape.u8()
							ipCode, stackNot2, iParsedExc := ib&0x3F, (ib&0x40) != 0, (ib&0x80) != 0
							var inIns CompactInstr
							if ipCode < 63 {
								sh := uint16(2)
								if stackNot2 {
									sh = uint16(sInStackExc.uvarint())
								}
								if inIns, err = decRanked(ipCode, iParsedExc, sh); err != nil {
									return nil, err
								}
							} else {
								inIns = readEscInstr(&sLayoutEsc, numPK)
							}
							pushIns(inIns)
						}
						out.InGrps = append(out.InGrps, CompactInnerGrp{TopIndex: uint32(j), InsStart: inStart, InsCount: uint16(nIn)})
						grpCnt++
					}
					if err := firstErr(sShape.err, sInStackExc.err, sLayoutEsc.err); err != nil {
						return nil, err
					}
				}
				tx.InGrpCount = uint16(grpCnt)
			}
			for _, idx := range txParsedBuf {
				tag := ParsedTag(sShape.u8())
				out.Instrs[idx].Tag = tag
				if tag == PTMemoString {
					numMemo++
				}
			}
			numParsedEst += len(txParsedBuf)
			txGlobalIdx, txShapeID = append(txGlobalIdx, ti), append(txShapeID, sid)
			txFoldedMask, txInline = append(txFoldedMask, foldedMask), append(txInline, inline)
			if err := firstErr(sShape.err, sLayoutEsc.err); err != nil {
				return nil, err
			}
		}
	}
	return &ParsedInstrStageReader{
		chunkHdr: subs[4], ptfaData: subs[5], pamtData: subs[6],
		ataBWData: subs[7], ataAmtData: subs[8], memoData: subs[9], genData: subs[10],
		txGlobalIdx: txGlobalIdx, txShapeID: txShapeID, txFoldedMask: txFoldedMask, txInline: txInline,
		numMemo: numMemo, numParsedEst: numParsedEst,
	}, nil
}

func DecodeParsedInstrPayloads(pr *ParsedInstrStageReader, d *GlobalDict, mintDec []uint8, out *DecodedArchive, workers int) error {
	if pr == nil || len(pr.txGlobalIdx) == 0 {
		return nil
	}
	workers = resolveWorkers(workers)
	nTxs, numPK := len(pr.txGlobalIdx), len(d.Pubkeys)
	txAK0 := make([]uint32, nTxs)
	for i, ti := range pr.txGlobalIdx {
		if tx := &out.Txs[ti]; tx.AKCount > 0 {
			txAK0[i] = out.AKs[tx.AKStart].PK
		} else {
			txAK0[i] = InvalidGID
		}
	}
	txOrd := buildPIShapeOrder(pr.txShapeID, txAK0, numPK)

	// Parse deterministic chunk length header & slice per-chunk sub-streams
	sCH := newBinScanner(pr.chunkHdr)
	nChunks := int(sCH.uvarint())
	if sCH.err != nil || nChunks < 1 || nChunks > 64 {
		return fmt.Errorf("solpack: invalid parsed instr chunk count %d", nChunks)
	}
	ptfaSub, pamtSub, ataBWSub, ataAmtSub := make([][]byte, nChunks), make([][]byte, nChunks), make([][]byte, nChunks), make([][]byte, nChunks)
	var oPTFA, oPAmt, oATABW, oATAAmt int
	for ci := 0; ci < nChunks; ci++ {
		lPTFA, lPAmt, lATABW, lATAAmt := int(sCH.uvarint()), int(sCH.uvarint()), int(sCH.uvarint()), int(sCH.uvarint())
		if sCH.err != nil ||
			oPTFA+lPTFA > len(pr.ptfaData) || oPAmt+lPAmt > len(pr.pamtData) ||
			oATABW+lATABW > len(pr.ataBWData) || oATAAmt+lATAAmt > len(pr.ataAmtData) {
			return ErrTruncated
		}
		ptfaSub[ci], pamtSub[ci] = pr.ptfaData[oPTFA:oPTFA+lPTFA], pr.pamtData[oPAmt:oPAmt+lPAmt]
		ataBWSub[ci], ataAmtSub[ci] = pr.ataBWData[oATABW:oATABW+lATABW], pr.ataAmtData[oATAAmt:oATAAmt+lATAAmt]
		oPTFA, oPAmt, oATABW, oATAAmt = oPTFA+lPTFA, oPAmt+lPAmt, oATABW+lATABW, oATAAmt+lATAAmt
	}

	// Pre-scan: collect exact per-chunk PP counts, Ext estimates, Memo/Generic offsets & PTGeneric ProgPKs
	var genProgGIDs []uint32
	chunkMemoStart, chunkGenStart := make([]int, nChunks), make([]int, nChunks)
	chunkPPCount, chunkExtEst := make([]uint32, nChunks), make([]uint32, nChunks)
	memoCnt, genCnt := 0, 0
	for ci := 0; ci < nChunks; ci++ {
		chunkMemoStart[ci], chunkGenStart[ci] = memoCnt, genCnt
		lo, hi := ci*nTxs/nChunks, (ci+1)*nTxs/nChunks
		var ppC, extC uint32
		for _, tIdx := range txOrd[lo:hi] {
			tx := &out.Txs[pr.txGlobalIdx[tIdx]]
			walkTxParsedInstrs(tx, out.Instrs, out.InGrps, pr.txFoldedMask[tIdx], pr.txInline[tIdx], func(insIdx uint32, fg *CompactInnerGrp) {
				ppC++
				if fg != nil {
					ppC, extC = ppC+4, extC+1
				}
				switch ins := &out.Instrs[insIdx]; ins.Tag {
				case PTMemoString:
					memoCnt++
				case PTGeneric:
					genProgGIDs = append(genProgGIDs, ins.ProgPK)
					genCnt++
				case PTGetAccountDataSizeExt:
					extC++
				}
			})
		}
		chunkPPCount[ci], chunkExtEst[ci] = ppC, extC
	}

	// Unpack memo & generic payloads concurrently (zero-copy)
	var memoPayloads, genPayloads [][]byte
	var memoErr, genErr error
	var unpackWG sync.WaitGroup
	unpackWG.Add(2)
	go func() { defer unpackWG.Done(); memoPayloads, memoErr = piUnpackGrouped(pr.memoData, nil, pr.numMemo) }()
	go func() {
		defer unpackWG.Done()
		genPayloads, genErr = piUnpackGrouped(pr.genData, genProgGIDs, len(genProgGIDs))
	}()
	unpackWG.Wait()
	if err := firstErr(memoErr, genErr); err != nil {
		return err
	}

	// Pre-allocate out.ParsedPayloads ONCE to exact size so chunks write directly (zero locPP double-alloc!)
	ppBase, chunkRawEst := make([]uint32, nChunks), make([]int, nChunks)
	curPP := uint32(len(out.ParsedPayloads))
	for ci := 0; ci < nChunks; ci++ {
		ppBase[ci] = curPP
		curPP += chunkPPCount[ci]
		mLo, mHi, gLo, gHi := chunkMemoStart[ci], memoCnt, chunkGenStart[ci], genCnt
		if ci+1 < nChunks {
			mHi, gHi = chunkMemoStart[ci+1], chunkGenStart[ci+1]
		}
		rawSum := (gHi-gLo)*96 + 16
		for k := mLo; k < mHi; k++ {
			rawSum += len(memoPayloads[k])
		}
		chunkRawEst[ci] = rawSum
	}
	out.ParsedPayloads = slices.Grow(out.ParsedPayloads, int(curPP)-len(out.ParsedPayloads))
	out.ParsedPayloads = out.ParsedPayloads[:int(curPP)]

	immOwnOff := uint32(len(out.RawBytes))
	out.RawBytes = append(out.RawBytes, immutableOwnerBytes...)
	immOwnLen := uint32(len(immutableOwnerBytes))
	const immOwnSentinel = ^uint32(0)

	// Phase 1: Parallel chunk decode directly into disjoint out.ParsedPayloads + compact local Ext/Raw slabs
	type piDecChunk struct {
		ext                []CompactExtSpan
		raw                []byte
		extPP, ovrPP, dIns []uint32
	}
	dChunks := make([]piDecChunk, nChunks)
	var firstChunkErr atomic.Pointer[error]
	setErr := func(err error) {
		if err != nil {
			firstChunkErr.CompareAndSwap(nil, &err)
		}
	}

	runPar(nChunks, workers, func(cLo, cHi int) {
		for ci := cLo; ci < cHi; ci++ {
			if firstChunkErr.Load() != nil {
				return
			}
			lo, hi := ci*nTxs/nChunks, (ci+1)*nTxs/nChunks
			sPTFA, sPAmt, sATAAmt := newBinScanner(ptfaSub[ci]), newBinScanner(pamtSub[ci]), newBinScanner(ataAmtSub[ci])
			rATABW := BitReader{Data: ataBWSub[ci]}
			var chunkErr error

			ppCur := ppBase[ci]
			locExt := make([]CompactExtSpan, 0, chunkExtEst[ci]+4)
			locRaw := make([]byte, 0, chunkRawEst[ci])
			extPP := make([]uint32, 0, chunkExtEst[ci]+4)
			var ovrPP, dataIns []uint32

			st := piTxState{predCtx: txPredCtx{mintDec: mintDec}}
			pkDec := PubkeyRefDecoder{GlobalStrs: d.PubkeyStrs}
			var txGIDBuf []uint32
			var genOutBuf []byte
			memoCur, genCur := chunkMemoStart[ci], chunkGenStart[ci]

			rPK := func() uint32 { return piReadPK(&sPTFA, txGIDBuf, numPK) }
			rPKI := func() (uint32, int) { return piReadPKIdx(&sPTFA, txGIDBuf, numPK) }
			pkOr := func(hit bool, pred uint32) uint32 {
				if hit {
					return pred
				}
				return rPK()
			}
			pk2Or := func(h1 bool, p1 uint32, h2 bool, p2 uint32) uint32 {
				if h1 {
					return p1
				}
				if h2 {
					return p2
				}
				return rPK()
			}
			ak0Or := func(hit bool) (uint32, int) {
				if hit {
					return st.predCtx.ak0GID, 0
				}
				return rPKI()
			}
			dstOrSameMint := func(hit bool, srcIdx int, mintG uint32) (uint32, int) {
				if hit {
					idx, _ := st.predCtx.predSameMintDst(&st.rb, srcIdx, mintG)
					return txGIDBuf[idx], idx
				}
				return rPKI()
			}

			for _, tIdx := range txOrd[lo:hi] {
				tx := &out.Txs[pr.txGlobalIdx[tIdx]]
				nAK := int(tx.AKCount)
				if cap(txGIDBuf) < nAK {
					txGIDBuf = make([]uint32, nAK)
				} else {
					txGIDBuf = txGIDBuf[:nAK]
				}
				for k := 0; k < nAK; k++ {
					txGIDBuf[k] = out.AKs[tx.AKStart+uint32(k)].PK
				}
				pkDec.TxAKGIDs = txGIDBuf
				ak0GID := InvalidGID
				if nAK > 0 {
					ak0GID = txGIDBuf[0]
				}
				st.initTx(tx, nAK, ak0GID, out.PreBals, out.PostBals, out.TBs, nil, d.WSOLGID)

				readPKSentinel := func(p1GID uint32, p1Idx int, p2GID uint32, p2Idx int) (uint32, int) {
					b := sPTFA.u8()
					if sPTFA.err != nil {
						return 0, -1
					}
					switch b {
					case 0xFE:
						return p1GID, p1Idx
					case 0xFD:
						return p2GID, p2Idx
					case 0xFF:
						g := sPTFA.uvarint()
						if sPTFA.err != nil || int(g) >= numPK {
							if sPTFA.err == nil {
								sPTFA.err = ErrTruncated
							}
							return 0, -1
						}
						return uint32(g), findTxGID(txGIDBuf, uint32(g))
					default:
						if int(b) >= nAK {
							chunkErr = fmt.Errorf("solpack: pk sentinel idx %d >= %d", b, nAK)
							return 0, -1
						}
						return txGIDBuf[b], int(b)
					}
				}

				decodeOne := func(insIdx uint32, foldedGrp *CompactInnerGrp) {
					ins := &out.Instrs[insIdx]
					ppIdx := ppCur
					ppCur++
					ins.AuxStart = ppIdx
					pp := &out.ParsedPayloads[ppIdx]

					if ins.ProgramOvr() && ins.Tag != PTGeneric && ins.Tag != PTGetAccountDataSizeExt {
						if ovr := scanLenBytes(&sPTFA); len(ovr) > 0 {
							pp.ExtStart, pp.ExtCount = uint32(len(locRaw)), uint16(len(ovr))
							locRaw, ovrPP = append(locRaw, ovr...), append(ovrPP, ppIdx)
						}
					}
					switch ins.Tag {
					case PTTransferChecked:
						negG, negIdx, _ := st.negTB(txGIDBuf)
						srcG, srcIdx := readPKSentinel(st.prevDstGID, st.prevDstIdx, negG, negIdx)
						fl := sPTFA.u8()
						srcTB, hasSrcTB := st.predCtx.getTB(srcIdx)
						dstG, dstIdx := dstOrSameMint(fl&0x80 != 0, srcIdx, srcTB.mintGID)
						dstTB, hasDstTB := st.predCtx.getTB(dstIdx)

						predMint := dstTB.mintGID
						if hasSrcTB {
							predMint = srcTB.mintGID
						}
						mintG := pkOr(fl&1 != 0, predMint)
						authG := piDecodeAuth((fl>>1)&3, srcTB.ownerGID, st.predCtx.ak0GID, st.prevTCAuthGID, &sPTFA, txGIDBuf, numPK)
						st.prevTCAuthGID = authG

						var dec uint8
						if fl&8 != 0 {
							dec, _ = st.predTokenDec(srcTB, dstTB, hasSrcTB, hasDstTB, mintG)
						} else {
							dec = sPAmt.u8()
						}
						amt := st.rb.decodeTokenAmt((fl>>4)&7, srcIdx, dstIdx, srcTB, dstTB, st.prevImm, &sPAmt)
						st.rb.moveTB(srcIdx, dstIdx, amt)
						st.prevImm = amt
						st.prevDstIdx, st.prevDstGID = dstIdx, dstG
						pp.Pubkeys, pp.U64A, pp.Decimals = [6]uint32{authG, dstG, mintG, srcG}, amt, dec

					case PTATACreateIdempotent, PTATACreate:
						fl := sPTFA.u8()
						accG, accIdx := uint32(0), st.uniqNewTBIdx
						if fl&128 != 0 {
							accG = txGIDBuf[accIdx]
						} else {
							accG, accIdx = rPKI()
						}
						predMintG, predOwnerG, _ := st.ataPred(d, accIdx, accG)
						mintG := pkOr(fl&1 != 0, predMintG)
						srcG, srcIdx := ak0Or(fl&2 != 0)
						walG := pk2Or(fl&4 != 0, srcG, fl&8 != 0, predOwnerG)
						sysG := pkOr(fl&16 != 0, d.SystemProgGID)
						tokG := pk2Or(fl&32 != 0, d.TokenProgGID, fl&64 != 0, d.Token2022ProgGID)
						pp.Pubkeys = [6]uint32{accG, mintG, srcG, sysG, tokG, walG}

						if foldedGrp != nil {
							st.lastInitedGID, st.lastInitedIdx = accG, accIdx
							lam, sp := ataPredLamSp(tokG, d.Token2022ProgGID, accIdx, st.preBal, st.postBal)
							b, berr := rATABW.ReadBit()
							if berr != nil {
								chunkErr = berr
								return
							}
							if b == 1 {
								lam, sp = sATAAmt.uvarint(), sATAAmt.uvarint()
							}
							if !st.solZeroZero(accIdx) {
								st.rb.moveSol(srcIdx, accIdx, lam)
							}
							extIdx := uint32(len(locExt))
							locExt = append(locExt, CompactExtSpan{Off: immOwnSentinel, Len: immOwnLen})
							basePP := ppCur
							ppCur += 4
							out.ParsedPayloads[basePP+0] = CompactParsedPayload{Pubkeys: [6]uint32{mintG}, ExtStart: extIdx, ExtCount: 1}
							out.ParsedPayloads[basePP+1] = CompactParsedPayload{U64A: lam, U64B: sp, Pubkeys: [6]uint32{accG, tokG, srcG}}
							out.ParsedPayloads[basePP+2] = CompactParsedPayload{Pubkeys: [6]uint32{accG}}
							out.ParsedPayloads[basePP+3] = CompactParsedPayload{Pubkeys: [6]uint32{accG, mintG, walG}}
							extPP = append(extPP, basePP)
							inStart := foldedGrp.InsStart
							out.Instrs[inStart+0] = CompactInstr{ProgPK: tokG, AuxStart: basePP + 0, StackHeight: 2, Tag: PTGetAccountDataSizeExt, Flags: InstrFlagIsParsed}
							out.Instrs[inStart+1] = CompactInstr{ProgPK: sysG, AuxStart: basePP + 1, StackHeight: 2, Tag: PTSysCreateAccount, Flags: InstrFlagIsParsed}
							out.Instrs[inStart+2] = CompactInstr{ProgPK: tokG, AuxStart: basePP + 2, StackHeight: 2, Tag: PTInitImmutableOwner, Flags: InstrFlagIsParsed}
							out.Instrs[inStart+3] = CompactInstr{ProgPK: tokG, AuxStart: basePP + 3, StackHeight: 2, Tag: PTInitAccount3, Flags: InstrFlagIsParsed}
						}

					case PTCloseAccount:
						fl := sPTFA.u8()
						var accG uint32
						accIdx := -1
						switch {
						case fl&8 != 0:
							accG, accIdx = st.lastInitedGID, st.lastInitedIdx
						case fl&16 != 0:
							accG, accIdx = st.prevSyncGID, st.prevSyncIdx
						case fl&32 != 0:
							accG, accIdx = st.prevDstGID, st.prevDstIdx
						default:
							accG, accIdx = rPKI()
						}
						destG, destIdx := ak0Or(fl&1 != 0)
						tb, _ := st.predCtx.getTB(accIdx)
						ownG := pk2Or(fl&2 != 0, destG, fl&4 != 0, tb.ownerGID)
						if accIdx >= 0 && accIdx < st.nBal && st.preBal[accIdx] > 0 && st.postBal[accIdx] == 0 {
							st.rb.moveSol(accIdx, destIdx, st.preBal[accIdx])
						}
						pp.Pubkeys = [6]uint32{accG, destG, ownG}

					case PTInitAccount3:
						accG, accIdx := rPKI()
						st.lastInitedGID, st.lastInitedIdx = accG, accIdx
						fl := sPTFA.u8()
						tb, _ := st.predCtx.getTB(accIdx)
						pp.Pubkeys = [6]uint32{accG, pk2Or(fl&1 != 0, tb.mintGID, fl&4 != 0, d.WSOLGID), pk2Or(fl&2 != 0, tb.ownerGID, fl&8 != 0, st.predCtx.ak0GID)}

					case PTSysCreateAccount:
						newAccG, newAccIdx := rPKI()
						st.lastInitedGID, st.lastInitedIdx = newAccG, newAccIdx
						fl := sPTFA.u8()
						srcG, srcIdx := ak0Or(fl&1 != 0)
						ownG := pk2Or(fl&2 != 0, d.TokenProgGID, fl&4 != 0, d.Token2022ProgGID)
						var lam, sp uint64
						if lc := (fl >> 3) & 3; lc == 0 {
							lam = sPAmt.uvarint()
						} else if lc == 1 {
							lam = st.postBal[newAccIdx]
						} else {
							lam = [4]uint64{2: 2039280, 3: 2074080}[lc]
						}
						if fl&32 != 0 {
							sp = 165
						} else if fl&64 != 0 {
							sp = 170
						} else {
							sp = sPAmt.uvarint()
						}
						if !st.solZeroZero(newAccIdx) {
							st.rb.moveSol(srcIdx, newAccIdx, lam)
						}
						pp.Pubkeys, pp.U64A, pp.U64B = [6]uint32{newAccG, ownG, srcG}, lam, sp

					case PTSysTransfer:
						fl := sPTFA.u8()
						var destG uint32
						var destIdx int
						switch (fl >> 5) & 3 {
						case 1:
							destG, destIdx = st.lastInitedGID, st.lastInitedIdx
						case 2:
							destG, destIdx = st.prevSysDestGID, st.prevSysDestIdx
						case 3:
							destIdx, _ = st.rb.predUniqueSolPos()
							destG = txGIDBuf[destIdx]
						default:
							destG, destIdx = rPKI()
						}
						srcG, srcIdx := ak0Or(fl&1 != 0)
						var lam uint64
						switch lc := (fl >> 1) & 15; lc {
						case 0:
							lam = sPAmt.uvarint()
						case 1:
							rem, _ := st.rb.getSol(destIdx)
							lam = uint64(rem)
						case 2:
							rem, _ := st.rb.getSol(srcIdx)
							lam = uint64(-rem)
						case 3:
							lam = absDiffU64(st.postBal[destIdx], st.preBal[destIdx])
						case 4:
							lam = absDiffU64(st.postBal[srcIdx], st.preBal[srcIdx])
						case 5:
							lam = st.prevSolImm
						case 7:
							dstTB, _ := st.predCtx.getTB(destIdx)
							lam = absDiffU64(dstTB.postAmt, dstTB.preAmt)
						case 8:
							lam = st.wsolDelta
						case 9:
							lam = st.prevImm
						default:
							lam = sysTransferConstLams[lc]
						}
						st.rb.moveSol(srcIdx, destIdx, lam)
						st.prevSolImm = lam
						st.prevSysDestIdx, st.prevSysDestGID = destIdx, destG
						pp.Pubkeys, pp.U64A = [6]uint32{destG, srcG}, lam

					case PTGetAccountDataSizeExt:
						pp.Pubkeys[0], pp.ExtStart = rPK(), uint32(len(locExt))
						extPP = append(extPP, ppIdx)
						if sPTFA.u8() == 1 {
							pp.ExtCount = 1
							locExt = append(locExt, CompactExtSpan{Off: immOwnSentinel, Len: immOwnLen})
						} else {
							cnt := sPTFA.uvarint()
							pp.ExtCount = uint16(cnt)
							for ei := uint64(0); ei < cnt && sPTFA.err == nil; ei++ {
								eb := scanLenBytes(&sPTFA)
								locExt = append(locExt, CompactExtSpan{Off: uint32(len(locRaw)), Len: uint32(len(eb))})
								locRaw = append(locRaw, eb...)
							}
						}

					case PTInitImmutableOwner:
						pp.Pubkeys[0], _ = readPKSentinel(st.lastInitedGID, st.lastInitedIdx, 0, -1)

					case PTSyncNative:
						g, idx := readPKSentinel(st.prevSysDestGID, st.prevSysDestIdx, st.lastInitedGID, st.lastInitedIdx)
						pp.Pubkeys[0] = g
						st.prevSyncGID, st.prevSyncIdx = g, idx
						if st.prevSolImm != 0 {
							st.prevImm = st.prevSolImm
						}

					case PTTransfer:
						fl := sPTFA.u8()
						srcG, srcIdx := st.prevDstGID, st.prevDstIdx
						if fl&4 == 0 {
							srcG, srcIdx = rPKI()
						}
						srcTB, _ := st.predCtx.getTB(srcIdx)
						dstG, dstIdx := dstOrSameMint(fl&8 != 0, srcIdx, srcTB.mintGID)
						authG := piDecodeAuth(fl&3, srcTB.ownerGID, st.predCtx.ak0GID, st.prevTCAuthGID, &sPTFA, txGIDBuf, numPK)
						st.prevTCAuthGID = authG
						dstTB, _ := st.predCtx.getTB(dstIdx)
						amt := st.rb.decodeTokenAmt(fl>>4, srcIdx, dstIdx, srcTB, dstTB, st.prevImm, &sPAmt)
						st.rb.moveTB(srcIdx, dstIdx, amt)
						st.prevImm = amt
						st.prevDstIdx, st.prevDstGID = dstIdx, dstG
						pp.Pubkeys, pp.U64A = [6]uint32{authG, dstG, srcG}, amt

					case PTBurn:
						srcG, srcIdx := rPKI()
						fl := sPTFA.u8()
						srcTB, _ := st.predCtx.getTB(srcIdx)
						authG := piDecodeAuth(fl&3, srcTB.ownerGID, st.predCtx.ak0GID, st.prevTCAuthGID, &sPTFA, txGIDBuf, numPK)
						st.prevTCAuthGID = authG
						mintG := pkOr(fl&4 != 0, srcTB.mintGID)
						amt := st.rb.decodeTokenAmt(fl>>4, srcIdx, -1, srcTB, tbPredInfo{}, st.prevImm, &sPAmt)
						st.rb.addTB(srcIdx, int64(amt))
						pp.Pubkeys, pp.U64A = [6]uint32{srcG, authG, mintG}, amt

					case PTMemoString:
						mb := memoPayloads[memoCur]
						memoCur++
						if len(mb) > 0 {
							ins.DataOff, ins.DataLen = uint32(len(locRaw)), uint32(len(mb))
							locRaw, dataIns = append(locRaw, mb...), append(dataIns, insIdx)
						}

					case PTGeneric:
						sg := newBinScanner(genPayloads[genCur])
						genCur++
						if sg.u8() != 0 {
							if ovr := scanLenBytes(&sg); len(ovr) > 0 {
								pp.ExtStart, pp.ExtCount = uint32(len(locRaw)), uint16(len(ovr))
								locRaw, ovrPP = append(locRaw, ovr...), append(ovrPP, ppIdx)
							}
						}
						if sg.u8() != 0 && sg.err == nil {
							rg := ByteReader{Data: sg.b, Pos: sg.pos}
							genOutBuf = genOutBuf[:0]
							var derr error
							if genOutBuf, derr = DecodeGenericJSON(genOutBuf, &rg, &pkDec); derr != nil {
								chunkErr = derr
								return
							}
							if len(genOutBuf) > 0 {
								ins.DataOff, ins.DataLen = uint32(len(locRaw)), uint32(len(genOutBuf))
								locRaw, dataIns = append(locRaw, genOutBuf...), append(dataIns, insIdx)
							}
						}
						if sg.err != nil {
							chunkErr = sg.err
						}

					default:
						chunkErr = fmt.Errorf("solpack: unknown parsed tag %d", ins.Tag)
					}
					if foldedGrp != nil && ins.Tag != PTATACreateIdempotent && ins.Tag != PTATACreate {
						chunkErr = ErrTruncated
					}
				}

				walkTxParsedInstrs(tx, out.Instrs, out.InGrps, pr.txFoldedMask[tIdx], pr.txInline[tIdx], func(insIdx uint32, fg *CompactInnerGrp) {
					if chunkErr == nil && sPTFA.err == nil && sPAmt.err == nil && sATAAmt.err == nil {
						decodeOne(insIdx, fg)
					}
				})
				if err := firstErr(chunkErr, sPTFA.err, sPAmt.err, sATAAmt.err); err != nil {
					setErr(err)
					return
				}
			}
			dChunks[ci] = piDecChunk{ext: locExt, raw: locRaw, extPP: extPP, ovrPP: ovrPP, dIns: dataIns}
		}
	})
	if ep := firstChunkErr.Load(); ep != nil {
		return *ep
	}

	// Phase 2: Single pre-grow + parallel copy & targeted offset fixup (zero tx/instr rescan!)
	extBase, rawBase := make([]uint32, nChunks), make([]uint32, nChunks)
	curExt, curRaw := uint32(len(out.ExtSpans)), uint32(len(out.RawBytes))
	var addExt, addRaw int
	for ci := 0; ci < nChunks; ci++ {
		extBase[ci], rawBase[ci] = curExt, curRaw
		curExt, curRaw = curExt+uint32(len(dChunks[ci].ext)), curRaw+uint32(len(dChunks[ci].raw))
		addExt, addRaw = addExt+len(dChunks[ci].ext), addRaw+len(dChunks[ci].raw)
	}
	out.ExtSpans = slices.Grow(out.ExtSpans, addExt)
	out.ExtSpans = out.ExtSpans[:int(curExt)]
	out.RawBytes = slices.Grow(out.RawBytes, addRaw)
	out.RawBytes = out.RawBytes[:int(curRaw)]

	runPar(nChunks, workers, func(cLo, cHi int) {
		for ci := cLo; ci < cHi; ci++ {
			dc := &dChunks[ci]
			eb, rb := extBase[ci], rawBase[ci]
			copy(out.ExtSpans[eb:], dc.ext)
			copy(out.RawBytes[rb:], dc.raw)
			extSlice := out.ExtSpans[eb : eb+uint32(len(dc.ext))]
			for i := range extSlice {
				if extSlice[i].Off == immOwnSentinel {
					extSlice[i].Off = immOwnOff
				} else {
					extSlice[i].Off += rb
				}
			}
			for _, p := range dc.extPP {
				out.ParsedPayloads[p].ExtStart += eb
			}
			for _, p := range dc.ovrPP {
				out.ParsedPayloads[p].ExtStart += rb
			}
			for _, idx := range dc.dIns {
				out.Instrs[idx].DataOff += rb
			}
			*dc = piDecChunk{}
		}
	})
	return nil
}
