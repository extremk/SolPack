package solpack

import (
	"fmt"
)

// =============================================================================
// SHARED ZERO-ROUTE TX-SHAPE ORDERING (FOR SOL & TOKEN BALANCES)
// =============================================================================

type balShapeRow struct {
	hi uint64 // (ak0Key<<32) | mainProg
	lo uint64 // (AKCount<<32) | (TopInsCount<<16) | InGrpCount
	ti uint32
}

// sortBalShapeRows performs an O(N) stable 8-bit LSD radix sort over (ak0Key, mainProg, packed).
func sortBalShapeRows(rows []balShapeRow, ak0Cnt []uint8, nPK uint32) []uint32 {
	n := len(rows)
	if n == 0 {
		return nil
	}
	var hist [14][256]uint32
	for i := range rows {
		r := &rows[i]
		if ak := uint32(r.hi >> 32); ak < nPK && ak0Cnt[ak] < 2 {
			r.hi = (uint64(nPK) << 32) | (r.hi & 0xFFFFFFFF)
		}
		lo, hi := r.lo, r.hi
		for b := 0; b < 6; b++ {
			hist[b][byte(lo>>(uint(b)*8))]++
		}
		for b := 0; b < 8; b++ {
			hist[6+b][byte(hi>>(uint(b)*8))]++
		}
	}

	src, nu32 := rows, uint32(n)
	var dst []balShapeRow
	for pass := 0; pass < 14; pass++ {
		useHi := pass >= 6
		shift := uint(pass) * 8
		firstByte := byte(src[0].lo >> shift)
		if useHi {
			shift = uint(pass-6) * 8
			firstByte = byte(src[0].hi >> shift)
		}
		if hist[pass][firstByte] == nu32 {
			continue
		}
		if dst == nil {
			dst = make([]balShapeRow, n)
		}
		var off [256]uint32
		var sum uint32
		for b := 0; b < 256; b++ {
			off[b] = sum
			sum += hist[pass][b]
		}
		if useHi {
			for i := range src {
				b := byte(src[i].hi >> shift)
				dst[off[b]] = src[i]
				off[b]++
			}
		} else {
			for i := range src {
				b := byte(src[i].lo >> shift)
				dst[off[b]] = src[i]
				off[b]++
			}
		}
		src, dst = dst, src
	}

	ord := make([]uint32, n)
	for i := range src {
		ord[i] = src[i].ti
	}
	return ord
}

func makeBalShapeRow(ak0, mp uint32, tx *CompactTx, ti uint32) balShapeRow {
	return balShapeRow{
		hi: (uint64(ak0) << 32) | uint64(mp),
		lo: (uint64(tx.AKCount) << 32) | (uint64(tx.TopInsCount) << 16) | uint64(tx.InGrpCount),
		ti: ti,
	}
}

func buildBalShapeOrderArenas(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int) []uint32 {
	nPK, cbGID := uint32(len(d.Pubkeys)), d.ComputeBudgetGID
	ak0Cnt := make([]uint8, nPK)
	rows := make([]balShapeRow, 0, totalTxs)
	idx := uint32(0)
	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				ak0, mp := nPK, nPK
				if tx.AKCount > 0 {
					ak0 = l2gA[a.AKs[tx.AKStart].PK]
					if ak0Cnt[ak0] < 2 {
						ak0Cnt[ak0]++
					}
				}
				for j := uint32(0); j < uint32(tx.TopInsCount); j++ {
					if p := l2gA[a.Instrs[tx.TopInsStart+j].ProgPK]; p != cbGID {
						mp = p
						break
					}
				}
				rows = append(rows, makeBalShapeRow(ak0, mp, tx, idx))
				idx++
			}
		}
	}
	return sortBalShapeRows(rows, ak0Cnt, nPK)
}

func buildBalShapeOrderDecoded(d *GlobalDict, out *DecodedArchive) []uint32 {
	nPK, cbGID := uint32(len(d.Pubkeys)), d.ComputeBudgetGID
	ak0Cnt := make([]uint8, nPK)
	rows := make([]balShapeRow, 0, len(out.Txs))
	for ti := range out.Txs {
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 {
			continue
		}
		ak0, mp := nPK, nPK
		if tx.AKCount > 0 {
			ak0 = out.AKs[tx.AKStart].PK
			if ak0Cnt[ak0] < 2 {
				ak0Cnt[ak0]++
			}
		}
		for j := uint32(0); j < uint32(tx.TopInsCount); j++ {
			if p := out.Instrs[tx.TopInsStart+j].ProgPK; p != cbGID {
				mp = p
				break
			}
		}
		rows = append(rows, makeBalShapeRow(ak0, mp, tx, uint32(ti)))
	}
	return sortBalShapeRows(rows, ak0Cnt, nPK)
}

func fillMintDecFF(n int) []uint8 {
	out := make([]uint8, n)
	for i := range out {
		out[i] = 0xFF
	}
	return out
}

// tryFastMintDecArenas computes the exact mintDec table in a single lightweight pass over
// unified token balances when no mint has conflicting (decimals, noProg, progGID) across
// the archive (true for virtually all Solana blocks). Returns (nil, false) on any conflict
// so the caller can safely fall back to waiting on EncodeTokenBalances's exact mintDec.
func tryFastMintDecArenas(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict) ([]uint8, bool) {
	nPK := len(d.Pubkeys)
	mintDec := fillMintDecFF(nPK)
	mintProg := make([]uint32, nPK)
	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&(TxFlagRawFallback|TxFlagTBUnunified) != 0 || (tx.PreTBCount == 0 && tx.PostTBCount == 0) {
					continue
				}
				for _, span := range [2][2]uint32{{tx.PreTBStart, uint32(tx.PreTBCount)}, {tx.PostTBStart, uint32(tx.PostTBCount)}} {
					for k := span[0]; k < span[0]+span[1]; k++ {
						tb := &a.TBs[k]
						if tb.Decimals == 0xFF {
							return nil, false
						}
						mGID, pGID := l2gA[tb.MintPK], InvalidGID
						if tb.Flags&TBFlagNoProgramID == 0 {
							pGID = l2gA[tb.ProgPK]
						}
						if prev := mintDec[mGID]; prev == 0xFF {
							mintDec[mGID], mintProg[mGID] = tb.Decimals, pGID
						} else if prev != tb.Decimals || mintProg[mGID] != pGID {
							return nil, false
						}
					}
				}
			}
		}
	}
	return mintDec, true
}

// =============================================================================
// SECTION 7: STATEFUL SOL BALANCES (GID-ORDERED FIRSTPRE + SHAPE-GROUPED POST)
// =============================================================================

func EncodeSolBalances(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int) []byte {
	return encodeSolBalancesWithOrder(arenas, l2g, d, totalTxs, nil)
}

func boolU8(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

func encodeSolBalancesWithOrder(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int, shapeOrd []uint32) []byte {
	totalTxs = max(totalTxs, 16)
	nPK := len(d.Pubkeys)
	seen := make([]bool, nPK)
	firstPreByPK := make([]uint64, nPK)
	lastBal := make([]uint64, nPK)

	preExactBW := NewBitWriter(totalTxs * 2)
	preResidVals := make([]int64, 0, totalTxs/2)

	// Per-tx flat staging slabs for shape-grouped emission (zero per-tx heap allocs)
	type txSolRec struct {
		mask                      uint64
		escOff, zeroOff, deltaOff uint32
		escLen, zeroLen, deltaLen uint16
		consFlag                  uint8 // 0=none, 1=false, 2=true
	}
	recs := make([]txSolRec, 0, totalTxs)
	escBits := make([]uint8, 0, 1024)
	zeroBits := make([]uint8, 0, totalTxs*2)
	deltaSlab := make([]int64, 0, totalTxs*2)
	var chgBuf [64]int
	chgSlots := chgBuf[:0]

	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				n := int(tx.AKCount)
				aks := a.AKs[tx.AKStart : tx.AKStart+uint32(n)]
				preB := a.PreBals[tx.BalStart : tx.BalStart+uint32(n)]
				postB := a.PostBals[tx.BalStart : tx.BalStart+uint32(n)]

				chgSlots = chgSlots[:0]
				var sumPre, sumPost uint64
				anyROChg, nW := false, 0
				for j := 0; j < n; j++ {
					isRO := IsAccountKeyRO(aks[j].Flags)
					if !isRO {
						nW++
					}
					pre, post := preB[j], postB[j]
					sumPre += pre
					sumPost += post
					pred := pre
					if j == 0 && pre >= tx.Fee {
						pred = pre - tx.Fee
					}
					if post != pred {
						if post != 0 {
							chgSlots = append(chgSlots, j)
						}
						anyROChg = anyROChg || isRO
					}
				}

				rec := txSolRec{
					escOff: uint32(len(escBits)), zeroOff: uint32(len(zeroBits)), deltaOff: uint32(len(deltaSlab)),
				}
				useCons, skipSlot := false, -1
				if len(chgSlots) > 0 {
					if sumPost == sumPre-tx.Fee {
						useCons, rec.consFlag, skipSlot = true, 2, chgSlots[0]
					} else {
						rec.consFlag = 1
					}
				}

				useEsc := anyROChg || nW > 63
				var wm uint64
				var wBit uint
				for j := 0; j < n; j++ {
					pk := l2gA[aks[j].PK]
					pre, post := preB[j], postB[j]
					if !seen[pk] {
						seen[pk], firstPreByPK[pk], lastBal[pk] = true, pre, pre
					} else if pre == lastBal[pk] {
						preExactBW.WriteBit(0)
					} else {
						preExactBW.WriteBit(1)
						preResidVals = append(preResidVals, int64(pre-lastBal[pk]))
					}

					pred := pre
					if j == 0 && pre >= tx.Fee {
						pred = pre - tx.Fee
					}
					chg := post != pred
					if useEsc {
						escBits = append(escBits, boolU8(chg))
					} else if !IsAccountKeyRO(aks[j].Flags) {
						if chg {
							wm |= uint64(1) << wBit
						}
						wBit++
					}
					if chg {
						zeroBits = append(zeroBits, boolU8(post == 0))
						if post != 0 && !(useCons && j == skipSlot) {
							deltaSlab = append(deltaSlab, int64(post-pred))
						}
					}
				}
				if useEsc {
					rec.mask = 1
				} else {
					rec.mask = wm << 1
				}
				rec.escLen = uint16(len(escBits) - int(rec.escOff))
				rec.zeroLen = uint16(len(zeroBits) - int(rec.zeroOff))
				rec.deltaLen = uint16(len(deltaSlab) - int(rec.deltaOff))
				recs = append(recs, rec)

				for j := 0; j < n; j++ {
					lastBal[l2gA[aks[j].PK]] = postB[j]
				}
			}
		}
	}

	firstPreVals := make([]uint64, 0, nPK)
	for pk, ok := range seen {
		if ok {
			firstPreVals = append(firstPreVals, firstPreByPK[pk])
		}
	}
	if shapeOrd == nil {
		shapeOrd = buildBalShapeOrderArenas(arenas, l2g, d, len(recs))
	}
	wMask := NewByteWriter(len(recs) * 2)
	postChgEscBW := NewBitWriter(len(escBits)/8 + 16)
	postZeroBW := NewBitWriter(len(zeroBits)/8 + 16)
	consBW := NewBitWriter(len(recs)/8 + 16)
	postDeltaVals := make([]int64, 0, len(deltaSlab))

	for _, idx := range shapeOrd {
		rec := &recs[idx]
		wMask.WriteUvarint(rec.mask)
		for _, b := range escBits[rec.escOff : rec.escOff+uint32(rec.escLen)] {
			postChgEscBW.WriteBit(b)
		}
		for _, b := range zeroBits[rec.zeroOff : rec.zeroOff+uint32(rec.zeroLen)] {
			postZeroBW.WriteBit(b)
		}
		if rec.consFlag != 0 {
			consBW.WriteBit(rec.consFlag - 1)
		}
		postDeltaVals = append(postDeltaVals, deltaSlab[rec.deltaOff:rec.deltaOff+uint32(rec.deltaLen)]...)
	}

	fpM, fpP := EncodeHybridU64(firstPreVals)
	rsM, rsP := EncodeHybridI64(preResidVals, false)
	pdM, pdP := EncodeHybridI64(postDeltaVals, true)
	return PackSubStreams(
		wMask.Buf, preExactBW.Finish(), postChgEscBW.Finish(), postZeroBW.Finish(), consBW.Finish(),
		fpM, rsM, pdM, fpP, rsP, pdP,
	)
}

func readBitSticky(br *BitReader, errp *error) uint8 {
	if *errp != nil {
		return 0
	}
	v, err := br.ReadBit()
	if err != nil {
		*errp = err
	}
	return v
}

type solBalDecState struct {
	rPreExact    *BitReader
	preResid     []int64
	pendingFirst []bool
	lastBal      []uint64
	chgState     []uint8
}

func DecodeSolBalances(data []byte, d *GlobalDict, out *DecodedArchive) error {
	st, err := decodeSolBalancesPass1(data, d, out, nil)
	if err != nil {
		return err
	}
	return decodeSolBalancesPass2(st, out)
}

// decodeSolBalancesPass1 decodes SOL balance masks, zeros, conservation flags, and postDeltas
// in zero-route shape order without reading tx.Fee or out.RawBytes.
func decodeSolBalancesPass1(data []byte, d *GlobalDict, out *DecodedArchive, shapeOrd []uint32) (*solBalDecState, error) {
	subs, err := UnpackSubStreams(data, 11)
	if err != nil {
		return nil, err
	}
	rMask := newBinScanner(subs[0])
	rPreExact, rPostEsc, rPostZero, rCons := NewBitReader(subs[1]), NewBitReader(subs[2]), NewBitReader(subs[3]), NewBitReader(subs[4])

	firstPre, err := DecodeHybridU64(subs[5], subs[8])
	if err != nil {
		return nil, fmt.Errorf("solpack: sol firstPre: %w", err)
	}
	preResid, err := DecodeHybridI64(subs[6], subs[9])
	if err != nil {
		return nil, fmt.Errorf("solpack: sol preResid: %w", err)
	}
	postDelta, err := DecodeHybridI64(subs[7], subs[10])
	if err != nil {
		return nil, fmt.Errorf("solpack: sol postDelta: %w", err)
	}

	nPK := len(d.Pubkeys)
	pendingFirst := make([]bool, nPK)
	for ti := range out.Txs {
		if tx := &out.Txs[ti]; tx.Flags&TxFlagRawFallback == 0 {
			for _, ak := range out.AKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)] {
				pendingFirst[ak.PK] = true
			}
		}
	}
	lastBal, fpIdx := make([]uint64, nPK), 0
	for pk, ok := range pendingFirst {
		if ok {
			if fpIdx >= len(firstPre) {
				return nil, ErrTruncated
			}
			lastBal[pk], fpIdx = firstPre[fpIdx], fpIdx+1
		}
	}

	totAK := len(out.AKs)
	out.PreBals, out.PostBals = make([]uint64, totAK), make([]uint64, totAK)
	chgState := make([]uint8, totAK) // 0=unchg, 1=zero, 2=delta(in PostBals), 3=skipCons
	if shapeOrd == nil {
		shapeOrd = buildBalShapeOrderDecoded(d, out)
	}
	pdIdx := 0
	var nzChgBuf [64]int
	nzChgSlots := nzChgBuf[:0]
	var bitErr error

	for _, ti := range shapeOrd {
		tx := &out.Txs[ti]
		n, start := int(tx.AKCount), tx.AKStart
		tx.BalStart = start
		aks := out.AKs[start : start+uint32(n)]
		postB := out.PostBals[start : start+uint32(n)]
		stB := chgState[start : start+uint32(n)]

		mU := rMask.uvarint()
		if rMask.err != nil {
			return nil, rMask.err
		}
		useEsc, wm, wBit := (mU&1) != 0, mU>>1, uint(0)
		nzChgSlots = nzChgSlots[:0]
		for j := 0; j < n && bitErr == nil; j++ {
			var chg bool
			if useEsc {
				chg = readBitSticky(rPostEsc, &bitErr) != 0
			} else if !IsAccountKeyRO(aks[j].Flags) {
				chg = (wm & (uint64(1) << wBit)) != 0
				wBit++
			}
			if !chg {
				continue
			}
			if readBitSticky(rPostZero, &bitErr) != 0 {
				stB[j] = 1
			} else {
				stB[j] = 2
				nzChgSlots = append(nzChgSlots, j)
			}
		}
		if len(nzChgSlots) > 0 && bitErr == nil {
			skipSlot := -1
			if readBitSticky(rCons, &bitErr) != 0 {
				skipSlot = nzChgSlots[0]
				stB[skipSlot] = 3
			}
			for _, j := range nzChgSlots {
				if j == skipSlot {
					continue
				}
				if pdIdx >= len(postDelta) {
					return nil, ErrTruncated
				}
				postB[j], pdIdx = uint64(postDelta[pdIdx]), pdIdx+1
			}
		}
		if bitErr != nil {
			return nil, bitErr
		}
	}
	return &solBalDecState{rPreExact, preResid, pendingFirst, lastBal, chgState}, nil
}

// decodeSolBalancesPass2 runs the chronological state chain to finalize out.PreBals & out.PostBals.
func decodeSolBalancesPass2(st *solBalDecState, out *DecodedArchive) error {
	rsIdx := 0
	var bitErr error
	for ti := range out.Txs {
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 {
			continue
		}
		n, start := int(tx.AKCount), tx.AKStart
		aks := out.AKs[start : start+uint32(n)]
		preB := out.PreBals[start : start+uint32(n)]
		postB := out.PostBals[start : start+uint32(n)]
		stB := st.chgState[start : start+uint32(n)]

		var sumPre uint64
		skipSlot := -1
		for j := 0; j < n; j++ {
			pk := aks[j].PK
			var pre uint64
			if st.pendingFirst[pk] {
				st.pendingFirst[pk] = false
				pre = st.lastBal[pk]
			} else if readBitSticky(st.rPreExact, &bitErr) == 0 {
				pre = st.lastBal[pk]
			} else {
				if rsIdx >= len(st.preResid) {
					return ErrTruncated
				}
				pre = st.lastBal[pk] + uint64(st.preResid[rsIdx])
				rsIdx++
			}
			preB[j] = pre
			sumPre += pre

			pred := pre
			if j == 0 && pre >= tx.Fee {
				pred = pre - tx.Fee
			}
			switch stB[j] {
			case 0:
				postB[j] = pred
			case 1:
				postB[j] = 0
			case 2:
				postB[j] = pred + postB[j]
			case 3:
				skipSlot = j
			}
		}
		if bitErr != nil {
			return bitErr
		}
		if skipSlot >= 0 {
			var sumOther uint64
			for j := 0; j < n; j++ {
				if j != skipSlot {
					sumOther += postB[j]
				}
			}
			postB[skipSlot] = (sumPre - tx.Fee) - sumOther
		}
		for j := 0; j < n; j++ {
			st.lastBal[aks[j].PK] = postB[j]
		}
	}
	return nil
}

// =============================================================================
// SECTION 8: CHRONOLOGICAL STATEFUL TOKEN BALANCES (ATA-META + WSOL + CONS + HYBRID)
// =============================================================================

const (
	tbModeUnchanged uint8 = 0
	tbModeChanged   uint8 = 1
	tbModePreOnly   uint8 = 2
	tbModePostOnly  uint8 = 3

	tbFlMetaChanged    uint8 = 1 << 2
	tbFlMintDPConflict uint8 = 1 << 3
	tbFlPreZero        uint8 = 1 << 4
	tbFlPreResid       uint8 = 1 << 5
	tbFlPostZero       uint8 = 1 << 6
	tbFlATAMetaHit     uint8 = 1 << 7

	tbProgTokenkeg uint8 = 0
	tbProgToken22  uint8 = 1
	tbProgNone     uint8 = 2
	tbProgOther    uint8 = 3

	wsolRentExempt uint64 = 2039280
)

type tbTAState struct {
	lastAmt  uint64
	mintID   uint32
	ownerID  uint32
	progID   uint32
	decimals uint8
	seen     bool
	noProg   bool
}

type tbMintEntry struct {
	seen     bool
	noProg   bool
	decimals uint8
	progID   uint32
}

func writeTBPubkeyRef(w *ByteWriter, gid uint32, txAKs []uint32) {
	lim := len(txAKs)
	if lim > 255 {
		lim = 255
	}
	for i := 0; i < lim; i++ {
		if txAKs[i] == gid {
			w.PutByte(byte(i))
			return
		}
	}
	w.PutByte(0xFF)
	w.WriteUvarint(uint64(gid))
}

func readTBPubkeyRef(s *binScanner, txAKs []CompactAK, nPK int) uint32 {
	tag := s.u8()
	if s.err != nil {
		return 0
	}
	if tag != 0xFF {
		if int(tag) >= len(txAKs) {
			s.err = fmt.Errorf("solpack: tb pubkey ref %d >= %d", tag, len(txAKs))
			return 0
		}
		return txAKs[tag].PK
	}
	g := s.uvarint()
	if s.err == nil && int(g) >= nPK {
		s.err = ErrTruncated
	}
	return uint32(g)
}

func writeMintDP(w *ByteWriter, dec uint8, noProg bool, progGID uint32, d *GlobalDict, txAKs []uint32) {
	code := tbProgOther
	if noProg {
		code = tbProgNone
	} else if d.TokenProgGID != InvalidGID && progGID == d.TokenProgGID {
		code = tbProgTokenkeg
	} else if d.Token2022ProgGID != InvalidGID && progGID == d.Token2022ProgGID {
		code = tbProgToken22
	}
	if dec >= 63 {
		w.PutByte((63 << 2) | code)
		w.PutByte(dec)
	} else {
		w.PutByte((dec << 2) | code)
	}
	if code == tbProgOther {
		writeTBPubkeyRef(w, progGID, txAKs)
	}
}

func readMintDP(s *binScanner, d *GlobalDict, txAKs []CompactAK, nPK int) (dec uint8, noProg bool, progGID uint32) {
	b := s.u8()
	if s.err != nil {
		return 0, false, 0
	}
	code, dec := b&3, b>>2
	if dec == 63 {
		dec = s.u8()
	}
	switch code {
	case tbProgTokenkeg:
		return dec, false, d.TokenProgGID
	case tbProgToken22:
		return dec, false, d.Token2022ProgGID
	case tbProgNone:
		return dec, true, InvalidGID
	default:
		return dec, false, readTBPubkeyRef(s, txAKs, nPK)
	}
}

func encodeRawTBSlice(w *ByteWriter, a *StripeArena, start uint32, cnt uint16, l2gA []uint32, txAKs []uint32) {
	w.WriteUvarint(uint64(cnt))
	for k := uint32(0); k < uint32(cnt); k++ {
		tb := &a.TBs[start+k]
		if tb.Flags&TBFlagRawFallback != 0 {
			w.PutByte(1)
			w.WriteLenBytes(a.RawBytes[tb.RawOff : tb.RawOff+tb.RawLen])
			continue
		}
		var fl byte
		if tb.Flags&TBFlagNoProgramID != 0 {
			fl = 2
		}
		w.PutByte(fl)
		w.WriteUvarint(uint64(tb.AccountIndex))
		writeTBPubkeyRef(w, l2gA[tb.MintPK], txAKs)
		writeTBPubkeyRef(w, l2gA[tb.OwnerPK], txAKs)
		if fl == 0 {
			writeTBPubkeyRef(w, l2gA[tb.ProgPK], txAKs)
		}
		w.PutByte(tb.Decimals)
		w.WriteUvarint(tb.Amount)
	}
}

func decodeRawTBSlice(s *binScanner, out *DecodedArchive, txAKs []CompactAK, nPK int) (uint32, uint16, error) {
	cnt := int(s.uvarint())
	start := uint32(len(out.TBs))
	for i := 0; i < cnt && s.err == nil; i++ {
		fl := s.u8()
		if fl&1 != 0 {
			raw := s.bytes(int(s.uvarint()))
			if s.err != nil {
				return 0, 0, s.err
			}
			off := uint32(len(out.RawBytes))
			out.RawBytes = append(out.RawBytes, raw...)
			out.TBs = append(out.TBs, CompactTB{RawOff: off, RawLen: uint32(len(raw)), Flags: TBFlagRawFallback})
			continue
		}
		ai := uint32(s.uvarint())
		mG := readTBPubkeyRef(s, txAKs, nPK)
		oG := readTBPubkeyRef(s, txAKs, nPK)
		pG, tbFl := InvalidGID, uint8(0)
		if fl&2 != 0 {
			tbFl = TBFlagNoProgramID
		} else {
			pG = readTBPubkeyRef(s, txAKs, nPK)
		}
		dec := s.u8()
		amt := s.uvarint()
		if s.err != nil {
			return 0, 0, s.err
		}
		out.TBs = append(out.TBs, CompactTB{
			Amount: amt, AccountIndex: ai, MintPK: mG, OwnerPK: oG, ProgPK: pG, Decimals: dec, Flags: tbFl,
		})
	}
	return start, uint16(cnt), s.err
}

func EncodeTokenBalances(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int) (data []byte, mintDec []uint8) {
	return encodeTokenBalancesWithOrder(arenas, l2g, d, totalTxs, nil)
}

type tbMintGrp struct {
	mintID          uint32
	sumPre, sumPost uint64
	firstNeed       int
	useCons         bool
}

func findOrAddMintGrp(mGrps []tbMintGrp, mintID uint32) ([]tbMintGrp, int) {
	for i := range mGrps {
		if mGrps[i].mintID == mintID {
			return mGrps, i
		}
	}
	return append(mGrps, tbMintGrp{mintID: mintID, firstNeed: -1}), len(mGrps)
}

func encodeTokenBalancesWithOrder(arenas []*StripeArena, l2g [][]uint32, d *GlobalDict, totalTxs int, shapeOrd []uint32) (data []byte, mintDec []uint8) {
	totalTxs = max(totalTxs, 16)
	nPK := len(d.Pubkeys)
	ta := make([]tbTAState, nPK)
	mCache := make([]tbMintEntry, nPK)
	mintDec = fillMintDecFF(nPK)

	// Stage per-tx hasTB + wHdr bytes into a flat slab for zero-route shape-grouped emission
	type txTBHdr struct {
		hasTB          bool
		hdrOff, hdrLen uint32
	}
	txHdrs := make([]txTBHdr, 0, totalTxs)
	hdrSlab, wPaired := NewByteWriter(totalTxs*10), NewByteWriter(totalTxs*4)
	wNewDP, wConfDP, wUnunified, wPreResid := NewByteWriter(8192), NewByteWriter(256), NewByteWriter(256), NewByteWriter(totalTxs)
	consBW, wsolPreBW, wsolPostBW := NewBitWriter(totalTxs/4), NewBitWriter(totalTxs/4), NewBitWriter(totalTxs/4)
	preFirstVals := make([]uint64, 0, totalTxs)
	chgVals := make([]int64, 0, totalTxs*2)
	postOnlyVals := make([]uint64, 0, totalTxs)
	hasWSOL := d.WSOLGID != InvalidGID

	type uItem struct {
		ai, mintID, ownerID, progID uint32
		dec, mode                   uint8
		noProg                      bool
		preAmt, postAmt             uint64
	}
	var listBuf [32]uItem
	var wsolPostPredBuf, skipPostBuf [32]bool
	var mGrpsBuf [16]tbMintGrp
	var txAKsBuf [64]uint32
	list, wsolPostPred, skipPost, mGrps, txAKs := listBuf[:0], wsolPostPredBuf[:0], skipPostBuf[:0], mGrpsBuf[:0], txAKsBuf[:0]

	for ai, a := range arenas {
		l2gA := l2g[ai]
		for bi := range a.Blocks {
			blk := &a.Blocks[bi]
			if blk.HasFallback {
				continue
			}
			for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				if tx.PreTBCount == 0 && tx.PostTBCount == 0 {
					txHdrs = append(txHdrs, txTBHdr{})
					continue
				}
				nAK := int(tx.AKCount)
				if cap(txAKs) < nAK {
					txAKs = make([]uint32, nAK)
				} else {
					txAKs = txAKs[:nAK]
				}
				for k := 0; k < nAK; k++ {
					txAKs[k] = l2gA[a.AKs[tx.AKStart+uint32(k)].PK]
				}
				if tx.Flags&TxFlagTBUnunified != 0 {
					txHdrs = append(txHdrs, txTBHdr{hasTB: true})
					encodeRawTBSlice(wUnunified, a, tx.PreTBStart, tx.PreTBCount, l2gA, txAKs)
					encodeRawTBSlice(wUnunified, a, tx.PostTBStart, tx.PostTBCount, l2gA, txAKs)
					continue
				}

				pre := a.TBs[tx.PreTBStart : tx.PreTBStart+uint32(tx.PreTBCount)]
				post := a.TBs[tx.PostTBStart : tx.PostTBStart+uint32(tx.PostTBCount)]
				preSol := a.PreBals[tx.BalStart : tx.BalStart+uint32(nAK)]
				postSol := a.PostBals[tx.BalStart : tx.BalStart+uint32(nAK)]

				list = list[:0]
				makeU := func(e *CompactTB, mode uint8, preA, postA uint64) uItem {
					np, pg := e.Flags&TBFlagNoProgramID != 0, InvalidGID
					if !np {
						pg = l2gA[e.ProgPK]
					}
					return uItem{e.AccountIndex, l2gA[e.MintPK], l2gA[e.OwnerPK], pg, e.Decimals, mode, np, preA, postA}
				}
				for i, j := 0, 0; i < len(pre) || j < len(post); {
					if i < len(pre) && (j >= len(post) || pre[i].AccountIndex < post[j].AccountIndex) {
						list = append(list, makeU(&pre[i], tbModePreOnly, pre[i].Amount, 0))
						i++
					} else if j < len(post) && (i >= len(pre) || post[j].AccountIndex < pre[i].AccountIndex) {
						list = append(list, makeU(&post[j], tbModePostOnly, 0, post[j].Amount))
						j++
					} else {
						m := tbModeChanged
						if pre[i].Amount == post[j].Amount {
							m = tbModeUnchanged
						}
						list = append(list, makeU(&pre[i], m, pre[i].Amount, post[j].Amount))
						i, j = i+1, j+1
					}
				}

				nL := len(list)
				hdrOff := uint32(len(hdrSlab.Buf))
				hdrSlab.WriteUvarint(uint64(nL))
				if cap(wsolPostPred) < nL {
					wsolPostPred, skipPost = make([]bool, nL), make([]bool, nL)
				} else {
					wsolPostPred, skipPost = wsolPostPred[:nL], skipPost[:nL]
					clear(wsolPostPred)
					clear(skipPost)
				}

				if hasWSOL {
					for k := range list {
						u := &list[k]
						if u.mintID != d.WSOLGID || int(u.ai) >= nAK || u.postAmt == 0 {
							continue
						}
						if (u.mode == tbModeChanged && int64(u.postAmt-u.preAmt) == int64(postSol[u.ai]-preSol[u.ai])) ||
							(u.mode == tbModePostOnly && postSol[u.ai] >= wsolRentExempt && u.postAmt == postSol[u.ai]-wsolRentExempt) {
							wsolPostPred[k] = true
						}
					}
				}

				mGrps = mGrps[:0]
				for k := range list {
					u := &list[k]
					var gi int
					mGrps, gi = findOrAddMintGrp(mGrps, u.mintID)
					g := &mGrps[gi]
					g.sumPre += u.preAmt
					g.sumPost += u.postAmt
					if g.firstNeed < 0 && (u.mode == tbModeChanged || u.mode == tbModePostOnly) && u.postAmt != 0 && !wsolPostPred[k] {
						g.firstNeed = k
					}
				}
				for gi := range mGrps {
					if g := &mGrps[gi]; g.firstNeed >= 0 {
						eq := g.sumPre == g.sumPost
						consBW.WriteBit(boolU8(eq))
						skipPost[g.firstNeed] = eq
					}
				}

				var prevAI uint32
				for k := range list {
					u := &list[k]
					dAI := u.ai
					if k > 0 {
						dAI = u.ai - prevAI
					}
					prevAI = u.ai
					taPK := txAKs[u.ai]
					st, fl := ta[taPK], u.mode

					if !st.seen || st.mintID != u.mintID || st.ownerID != u.ownerID || st.noProg != u.noProg || st.progID != u.progID || st.decimals != u.dec {
						if oG, mG, _, ok := d.LookupATA(taPK); ok && oG == u.ownerID && mG == u.mintID {
							fl |= tbFlATAMetaHit
						} else {
							fl |= tbFlMetaChanged
							writeTBPubkeyRef(wPaired, u.mintID, txAKs)
							writeTBPubkeyRef(wPaired, u.ownerID, txAKs)
						}
						mc := mCache[u.mintID]
						if !mc.seen || mc.decimals != u.dec || mc.noProg != u.noProg || mc.progID != u.progID {
							if !mc.seen {
								writeMintDP(wNewDP, u.dec, u.noProg, u.progID, d, txAKs)
							} else {
								fl |= tbFlMintDPConflict
								writeMintDP(wConfDP, u.dec, u.noProg, u.progID, d, txAKs)
							}
							mCache[u.mintID] = tbMintEntry{seen: true, noProg: u.noProg, decimals: u.dec, progID: u.progID}
							mintDec[u.mintID] = u.dec
						}
					}

					if u.mode != tbModePostOnly {
						if !st.seen {
							if u.preAmt == 0 {
								fl |= tbFlPreZero
							} else if hasWSOL && u.mintID == d.WSOLGID && int(u.ai) < nAK {
								hit := preSol[u.ai] >= wsolRentExempt && u.preAmt == preSol[u.ai]-wsolRentExempt
								wsolPreBW.WriteBit(boolU8(hit))
								if !hit {
									preFirstVals = append(preFirstVals, u.preAmt)
								}
							} else {
								preFirstVals = append(preFirstVals, u.preAmt)
							}
						} else if u.preAmt != st.lastAmt {
							fl |= tbFlPreResid
							wPreResid.WriteSvarint(int64(u.preAmt - st.lastAmt))
						}
					}

					if u.mode == tbModeChanged || u.mode == tbModePostOnly {
						if u.postAmt == 0 {
							fl |= tbFlPostZero
						} else {
							emitVal := !skipPost[k]
							if hasWSOL && u.mintID == d.WSOLGID {
								wsolPostBW.WriteBit(boolU8(wsolPostPred[k]))
								if wsolPostPred[k] {
									emitVal = false
								}
							}
							if emitVal {
								if u.mode == tbModeChanged {
									chgVals = append(chgVals, int64(u.postAmt-u.preAmt))
								} else {
									postOnlyVals = append(postOnlyVals, u.postAmt)
								}
							}
						}
					}
					hdrSlab.WriteUvarint(uint64(dAI))
					hdrSlab.PutByte(fl)
				}
				txHdrs = append(txHdrs, txTBHdr{hasTB: true, hdrOff: hdrOff, hdrLen: uint32(len(hdrSlab.Buf)) - hdrOff})

				for k := range list {
					u := &list[k]
					nextAmt := u.postAmt
					if u.mode == tbModePreOnly {
						nextAmt = 0
					}
					ta[txAKs[u.ai]] = tbTAState{nextAmt, u.mintID, u.ownerID, u.progID, u.dec, true, u.noProg}
				}
			}
		}
	}

	if shapeOrd == nil {
		shapeOrd = buildBalShapeOrderArenas(arenas, l2g, d, len(txHdrs))
	}
	hasTBBW, wHdr := NewBitWriter(len(txHdrs)/8+16), NewByteWriter(len(hdrSlab.Buf))
	for _, idx := range shapeOrd {
		h := txHdrs[idx]
		hasTBBW.WriteBit(boolU8(h.hasTB))
		if h.hasTB && h.hdrLen > 0 {
			wHdr.WriteBytesRaw(hdrSlab.Buf[h.hdrOff : h.hdrOff+h.hdrLen])
		}
	}

	preM, preP := EncodeHybridU64(preFirstVals)
	chgM, chgP := EncodeHybridI64(chgVals, false)
	poM, poP := EncodeHybridU64(postOnlyVals)
	return PackSubStreams(
		hasTBBW.Finish(), wHdr.Buf, wPaired.Buf, consBW.Finish(),
		wNewDP.Buf, wConfDP.Buf, wUnunified.Buf,
		wsolPreBW.Finish(), wsolPostBW.Finish(), wPreResid.Buf,
		preM, chgM, poM, preP, chgP, poP,
	), mintDec
}

type tbDecState struct {
	rPaired    binScanner
	rCons      *BitReader
	rNewDP     binScanner
	rConfDP    binScanner
	rUnunified binScanner
	rWSOLPre   *BitReader
	rWSOLPost  *BitReader
	rPreResid  binScanner
	preFirst   []uint64
	chgVals    []int64
	poVals     []uint64
	txHasTB    []bool
	txHdrStart []uint32
	txHdrLen   []uint16
	hdrAI      []uint16
	hdrFl      []uint8
	exactTBs   int
}

func DecodeTokenBalances(data []byte, d *GlobalDict, out *DecodedArchive) (mintDec []uint8, err error) {
	st, err := decodeTokenBalancesPass1(data, d, out, nil)
	if err != nil {
		return nil, err
	}
	return decodeTokenBalancesPass2(st, d, out)
}

// decodeTokenBalancesPass1 unpacks TB substreams, decodes hybrid integer arrays, and runs
// Pass 1 (shape-ordered hasTB + wHdr) into local flat slabs while counting exactTBs.
func decodeTokenBalancesPass1(data []byte, d *GlobalDict, out *DecodedArchive, shapeOrd []uint32) (*tbDecState, error) {
	subs, err := UnpackSubStreams(data, 16)
	if err != nil {
		return nil, err
	}
	rHasTB := NewBitReader(subs[0])
	rHdr := newBinScanner(subs[1])

	preFirst, err := DecodeHybridU64(subs[10], subs[13])
	if err != nil {
		return nil, fmt.Errorf("solpack: tb preFirst: %w", err)
	}
	chgVals, err := DecodeHybridI64(subs[11], subs[14])
	if err != nil {
		return nil, fmt.Errorf("solpack: tb chg: %w", err)
	}
	poVals, err := DecodeHybridU64(subs[12], subs[15])
	if err != nil {
		return nil, fmt.Errorf("solpack: tb postOnly: %w", err)
	}

	if shapeOrd == nil {
		shapeOrd = buildBalShapeOrderDecoded(d, out)
	}
	estHdr := len(subs[1])/2 + 16
	txHasTB := make([]bool, len(out.Txs))
	txHdrStart := make([]uint32, len(out.Txs))
	txHdrLen := make([]uint16, len(out.Txs))
	hdrAI := make([]uint16, 0, estHdr)
	hdrFl := make([]uint8, 0, estHdr)
	exactTBs := 0
	var bitErr error

	for _, ti := range shapeOrd {
		if readBitSticky(rHasTB, &bitErr) == 0 {
			if bitErr != nil {
				return nil, fmt.Errorf("solpack: tb hasTB tx %d: %w", ti, bitErr)
			}
			continue
		}
		txHasTB[ti] = true
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagTBUnunified != 0 {
			exactTBs += 4
			continue
		}
		nAK := int(tx.AKCount)
		nL := int(rHdr.uvarint())
		txHdrStart[ti] = uint32(len(hdrAI))
		txHdrLen[ti] = uint16(nL)
		var prevAI uint32
		for k := 0; k < nL && rHdr.err == nil; k++ {
			dAI := rHdr.uvarint()
			fl := rHdr.u8()
			ai := uint32(dAI)
			if k > 0 {
				ai = prevAI + uint32(dAI)
			}
			prevAI = ai
			if rHdr.err == nil && int(ai) >= nAK {
				return nil, fmt.Errorf("solpack: tb acctIdx %d >= %d", ai, nAK)
			}
			hdrAI = append(hdrAI, uint16(ai))
			hdrFl = append(hdrFl, fl)
			mode := fl & 3
			if mode != tbModePostOnly {
				exactTBs++
			}
			if mode != tbModePreOnly {
				exactTBs++
			}
		}
		if rHdr.err != nil {
			return nil, rHdr.err
		}
	}

	return &tbDecState{
		rPaired: newBinScanner(subs[2]), rCons: NewBitReader(subs[3]),
		rNewDP: newBinScanner(subs[4]), rConfDP: newBinScanner(subs[5]),
		rUnunified: newBinScanner(subs[6]), rWSOLPre: NewBitReader(subs[7]),
		rWSOLPost: NewBitReader(subs[8]), rPreResid: newBinScanner(subs[9]),
		preFirst: preFirst, chgVals: chgVals, poVals: poVals,
		txHasTB: txHasTB, txHdrStart: txHdrStart, txHdrLen: txHdrLen,
		hdrAI: hdrAI, hdrFl: hdrFl, exactTBs: exactTBs,
	}, nil
}

// decodeTokenBalancesPass2 runs the chronological stateful reconstruction into exact-sized out.TBs.
func decodeTokenBalancesPass2(st *tbDecState, d *GlobalDict, out *DecodedArchive) (mintDec []uint8, err error) {
	nPK := len(d.Pubkeys)
	ta, mCache, mintDec := make([]tbTAState, nPK), make([]tbMintEntry, nPK), fillMintDecFF(nPK)
	out.TBs = make([]CompactTB, 0, st.exactTBs)
	hasWSOL := d.WSOLGID != InvalidGID
	pfIdx, chgIdx, poIdx := 0, 0, 0
	var bitErr error

	type decItem struct {
		ai, mintID, ownerID, progID uint32
		dec, fl, mode               uint8
		noProg, wsolPostHit, cons   bool
		preAmt, postAmt             uint64
	}
	var itemsBuf [32]decItem
	var mGrpsBuf [16]tbMintGrp
	items, mGrps := itemsBuf[:0], mGrpsBuf[:0]

	appendSide := func(skipMode uint8) (uint32, uint16) {
		start := uint32(len(out.TBs))
		var cnt uint16
		for k := range items {
			u := &items[k]
			if u.mode == skipMode {
				continue
			}
			var tbFl uint8
			if u.noProg {
				tbFl = TBFlagNoProgramID
			}
			amt := u.preAmt
			if skipMode == tbModePreOnly {
				amt = u.postAmt
			}
			out.TBs = append(out.TBs, CompactTB{
				Amount: amt, AccountIndex: u.ai, MintPK: u.mintID, OwnerPK: u.ownerID,
				ProgPK: u.progID, Decimals: u.dec, Flags: tbFl,
			})
			cnt++
		}
		return start, cnt
	}

	for ti := range out.Txs {
		tx := &out.Txs[ti]
		if tx.Flags&TxFlagRawFallback != 0 || !st.txHasTB[ti] {
			continue
		}
		nAK := int(tx.AKCount)
		txAKs := out.AKs[tx.AKStart : tx.AKStart+uint32(nAK)]
		if tx.Flags&TxFlagTBUnunified != 0 {
			if tx.PreTBStart, tx.PreTBCount, err = decodeRawTBSlice(&st.rUnunified, out, txAKs, nPK); err != nil {
				return nil, err
			}
			if tx.PostTBStart, tx.PostTBCount, err = decodeRawTBSlice(&st.rUnunified, out, txAKs, nPK); err != nil {
				return nil, err
			}
			continue
		}

		preSol := out.PreBals[tx.BalStart : tx.BalStart+uint32(nAK)]
		postSol := out.PostBals[tx.BalStart : tx.BalStart+uint32(nAK)]
		hStart, nL := st.txHdrStart[ti], int(st.txHdrLen[ti])
		items, mGrps = items[:0], mGrps[:0]

		for k := 0; k < nL; k++ {
			ai, fl := uint32(st.hdrAI[hStart+uint32(k)]), st.hdrFl[hStart+uint32(k)]
			taPK := txAKs[ai].PK
			cur, mode := ta[taPK], fl&3
			mintID, ownerID, progID, dec, noProg := cur.mintID, cur.ownerID, cur.progID, cur.decimals, cur.noProg

			if fl&(tbFlATAMetaHit|tbFlMetaChanged) != 0 {
				if fl&tbFlATAMetaHit != 0 {
					oG, mG, _, ok := d.LookupATA(taPK)
					if !ok {
						return nil, fmt.Errorf("solpack: tb ATA meta miss for gid %d", taPK)
					}
					ownerID, mintID = oG, mG
				} else {
					mintID = readTBPubkeyRef(&st.rPaired, txAKs, nPK)
					ownerID = readTBPubkeyRef(&st.rPaired, txAKs, nPK)
					if st.rPaired.err != nil {
						return nil, st.rPaired.err
					}
				}
				mc := mCache[mintID]
				if !mc.seen || fl&tbFlMintDPConflict != 0 {
					dpScan := &st.rNewDP
					if mc.seen {
						dpScan = &st.rConfDP
					}
					dec, noProg, progID = readMintDP(dpScan, d, txAKs, nPK)
					if dpScan.err != nil {
						return nil, dpScan.err
					}
					mCache[mintID] = tbMintEntry{seen: true, noProg: noProg, decimals: dec, progID: progID}
					mintDec[mintID] = dec
				} else {
					dec, noProg, progID = mc.decimals, mc.noProg, mc.progID
				}
			}

			var preAmt uint64
			if mode != tbModePostOnly {
				if !cur.seen {
					if fl&tbFlPreZero == 0 {
						if hasWSOL && mintID == d.WSOLGID && int(ai) < nAK && readBitSticky(st.rWSOLPre, &bitErr) != 0 {
							preAmt = preSol[ai] - wsolRentExempt
						} else if bitErr == nil {
							if pfIdx >= len(st.preFirst) {
								return nil, ErrTruncated
							}
							preAmt = st.preFirst[pfIdx]
							pfIdx++
						}
					}
				} else if fl&tbFlPreResid != 0 {
					preAmt = cur.lastAmt + uint64(st.rPreResid.svarint())
					if st.rPreResid.err != nil {
						return nil, st.rPreResid.err
					}
				} else {
					preAmt = cur.lastAmt
				}
			}

			var postAmt uint64
			wsolHit := false
			if mode == tbModeUnchanged {
				postAmt = preAmt
			} else if (mode == tbModeChanged || mode == tbModePostOnly) && fl&tbFlPostZero == 0 && hasWSOL && mintID == d.WSOLGID {
				if readBitSticky(st.rWSOLPost, &bitErr) != 0 {
					wsolHit = true
					if mode == tbModeChanged {
						postAmt = preAmt + (postSol[ai] - preSol[ai])
					} else {
						postAmt = postSol[ai] - wsolRentExempt
					}
				}
			}
			items = append(items, decItem{ai, mintID, ownerID, progID, dec, fl, mode, noProg, wsolHit, false, preAmt, postAmt})
		}

		// Reconstruct conservation groups in identical order to Encode
		for k := range items {
			u := &items[k]
			var gi int
			mGrps, gi = findOrAddMintGrp(mGrps, u.mintID)
			g := &mGrps[gi]
			g.sumPre += u.preAmt
			if g.firstNeed < 0 && (u.mode == tbModeChanged || u.mode == tbModePostOnly) && (u.fl&tbFlPostZero == 0) && !u.wsolPostHit {
				g.firstNeed = k
			}
		}
		for gi := range mGrps {
			if g := &mGrps[gi]; g.firstNeed >= 0 && readBitSticky(st.rCons, &bitErr) != 0 {
				g.useCons = true
				items[g.firstNeed].cons = true
			}
		}
		if bitErr != nil {
			return nil, bitErr
		}

		for k := range items {
			u := &items[k]
			if (u.mode != tbModeChanged && u.mode != tbModePostOnly) || (u.fl&tbFlPostZero != 0) || u.wsolPostHit || u.cons {
				continue
			}
			if u.mode == tbModeChanged {
				if chgIdx >= len(st.chgVals) {
					return nil, ErrTruncated
				}
				u.postAmt = u.preAmt + uint64(st.chgVals[chgIdx])
				chgIdx++
			} else {
				if poIdx >= len(st.poVals) {
					return nil, ErrTruncated
				}
				u.postAmt = st.poVals[poIdx]
				poIdx++
			}
		}

		for gi := range mGrps {
			if g := &mGrps[gi]; g.useCons {
				var sumOther uint64
				for k := range items {
					if k != g.firstNeed && items[k].mintID == g.mintID {
						sumOther += items[k].postAmt
					}
				}
				items[g.firstNeed].postAmt = g.sumPre - sumOther
			}
		}

		tx.PreTBStart, tx.PreTBCount = appendSide(tbModePostOnly)
		tx.PostTBStart, tx.PostTBCount = appendSide(tbModePreOnly)

		for k := range items {
			u := &items[k]
			nextAmt := u.postAmt
			if u.mode == tbModePreOnly {
				nextAmt = 0
			}
			ta[txAKs[u.ai].PK] = tbTAState{nextAmt, u.mintID, u.ownerID, u.progID, u.dec, true, u.noProg}
		}
	}
	return mintDec, nil
}
