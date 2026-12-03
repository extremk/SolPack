package solpack

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"sync"
)

// =============================================================================
// TOP-16 UNIVERSAL PDA1 RULES (EXPLICIT-CANDIDATE, SINGLE SHA-256, ZERO ED25519 MATH)
// =============================================================================

const (
	PDA1PumpSwapUserVol uint8 = 0
	PDA1PumpFunUserVol  uint8 = 1
	numPDA1Rules              = 16
	dictHotMax                = 128   // GIDs 0..127 -> 1B uvarint across all layers (Base+PDA1+ATA)
	dictWarmMax               = 16384 // GIDs 128..16383 -> 2B uvarint across all layers (Base+PDA1+ATA)
	pdaBumpMin                = 240   // 99.9985% of valid Solana PDAs/ATAs have bump in [240..255]
)

type dictTierLayout struct {
	nHotB, nHotP, nHotA    int
	nWarmB, nWarmP, nWarmA int
	nColdB, nColdP, nColdA int
}

func (l dictTierLayout) nHot() int     { return l.nHotB + l.nHotP + l.nHotA }
func (l dictTierLayout) nWarm() int    { return l.nWarmB + l.nWarmP + l.nWarmA }
func (l dictTierLayout) total() int    { return l.nHot() + l.nWarm() + l.nColdB + l.nColdP + l.nColdA }
func (l dictTierLayout) offWarmB() int { return l.nHot() }
func (l dictTierLayout) offWarmP() int { return l.nHot() + l.nWarmB }
func (l dictTierLayout) offWarmA() int { return l.nHot() + l.nWarmB + l.nWarmP }
func (l dictTierLayout) offColdB() int { return l.nHot() + l.nWarm() }
func (l dictTierLayout) offColdP() int { return l.nHot() + l.nWarm() + l.nColdB }
func (l dictTierLayout) offColdA() int { return l.nHot() + l.nWarm() + l.nColdB + l.nColdP }

func tierGID(i, nHot, nWarm, offHot, offWarm, offCold int) uint32 {
	if i < nHot {
		return uint32(offHot + i)
	}
	if i < nHot+nWarm {
		return uint32(offWarm + i - nHot)
	}
	return uint32(offCold + i - nHot - nWarm)
}

func (l dictTierLayout) pda1GID(i int) uint32 {
	return tierGID(i, l.nHotP, l.nWarmP, l.nHotB, l.offWarmP(), l.offColdP())
}
func (l dictTierLayout) ataGID(i int) uint32 {
	return tierGID(i, l.nHotA, l.nWarmA, l.nHotB+l.nHotP, l.offWarmA(), l.offColdA())
}
func (l dictTierLayout) isBaseGID(gid uint32) bool {
	g := int(gid)
	return g < l.nHotB || (g >= l.offWarmB() && g < l.offWarmP()) || (g >= l.offColdB() && g < l.offColdP())
}
func (l dictTierLayout) isBaseOrPDA1GID(gid uint32) bool {
	g := int(gid)
	return g < l.nHotB+l.nHotP || (g >= l.offWarmB() && g < l.offWarmA()) || (g >= l.offColdB() && g < l.offColdA())
}

type pda1RuleDef struct {
	lit    []byte
	prog   [32]byte
	suffix bool // false => [lit, seed], true => [seed, lit]
}

var (
	pdaMarkerBytes = []byte("ProgramDerivedAddress")
	pda1Rules      [numPDA1Rules]pda1RuleDef
	pda1ProgMasks  []struct {
		prog [32]byte
		mask uint16
	}
)

func init() {
	spec := [numPDA1Rules]struct {
		prog   string
		lit    string
		suffix bool
	}{
		{"pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA", "user_volume_accumulator", false},           // 0: PumpSwapUserVol
		{"6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P", "user_volume_accumulator", false},           // 1: PumpFunUserVol
		{"SP12tWFxD9oJsVWNavTTBZvMbA6gkAmxtVgxdqvyvhY", "withdraw", true},                           // 2: SanctumStakeWithdraw
		{"HistoryJTGbKQD2mRgLZ3XhqHnN811Qpez8X9kCcGHoa", "validator-history", false},                // 3: ValidatorHistory
		{"whirLbMiicVdio4qvUfM5KAg6Ct8VwpYzGff3uctyCc", "oracle", false},                            // 4: OrcaOracle
		{"CAMMCzo5YL8w4VFF8KVHrK22GGUsp5VTaW7grrKgrWqK", "pool_tick_array_bitmap_extension", false}, // 5: RayCLMMBitmapExt
		{"6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P", "bonding-curve", false},                     // 6: PumpFunBondingCurve
		{"pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA", "pool-v2", false},                           // 7: PumpSwapPoolV2
		{"LBUZKhRxPF3XUpBCjp4YzTKgLccjZhTSDM9YuVaPwxo", "oracle", false},                            // 8: MeteoraDLMMOracle
		{"CAMMCzo5YL8w4VFF8KVHrK22GGUsp5VTaW7grrKgrWqK", "observation", false},                      // 9: RayCLMMObservation
		{"pfeeUxB6jkeY1Hxd7CsFCAjcbHA9rWtchMGdZ6VojVZ", "sharing-config", false},                    // 10: PumpFunSharingConfig
		{"6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P", "creator-vault", false},                     // 11: PumpFunCreatorVault
		{"CPMMoo8L3F4NbTegBCKVNunggL7H1ZpdTHKxQB5qKP1C", "observation", false},                      // 12: RayCPMMObservation
		{"LBUZKhRxPF3XUpBCjp4YzTKgLccjZhTSDM9YuVaPwxo", "bitmap", false},                            // 13: MeteoraDLMMBitmap
		{"6EF8rrecthR5Dkzon8Nwu78hRvfCKubJ14M5uBEwF6P", "bonding-curve-v2", false},                  // 14: PumpFunBondingCurve2
		{"pAMMBay6oceH9fJKBRHGP5D4bD4sWpmSwMn52FMfXEA", "creator_vault", false},                     // 15: PumpSwapCreatorVault
	}
	byProg := make(map[[32]byte]uint16, 12)
	for ri, s := range spec {
		pk, ok := DecodeBase5832([]byte(s.prog))
		if !ok {
			panic("solpack: invalid PDA1 program pubkey: " + s.prog)
		}
		pda1Rules[ri] = pda1RuleDef{lit: []byte(s.lit), prog: pk, suffix: s.suffix}
		byProg[pk] |= uint16(1) << uint(ri)
	}
	for pk, m := range byProg {
		pda1ProgMasks = append(pda1ProgMasks, struct {
			prog [32]byte
			mask uint16
		}{pk, m})
	}
}

func prepPDA1Buf(buf *[160]byte, rule uint8, seed [32]byte) (n, bumpPos int) {
	sp := &pda1Rules[rule]
	if sp.suffix {
		n += copy(buf[n:], seed[:])
		n += copy(buf[n:], sp.lit)
	} else {
		n += copy(buf[n:], sp.lit)
		n += copy(buf[n:], seed[:])
	}
	bumpPos = n
	n++
	n += copy(buf[n:], sp.prog[:])
	n += copy(buf[n:], pdaMarkerBytes)
	return n, bumpPos
}

func derivePDA1Bump(rule uint8, seed [32]byte, bump byte) [32]byte {
	var buf [160]byte
	n, bp := prepPDA1Buf(&buf, rule, seed)
	buf[bp] = bump
	return sha256.Sum256(buf[:n])
}

func prepATABuf(buf *[150]byte, owner, mint [32]byte, progBit byte) {
	copy(buf[0:32], owner[:])
	if progBit == 1 {
		copy(buf[32:64], PKToken2022Program[:])
	} else {
		copy(buf[32:64], PKTokenProgram[:])
	}
	copy(buf[64:96], mint[:])
	copy(buf[97:129], PKATAProgram[:])
	copy(buf[129:150], pdaMarkerBytes)
}

func deriveATABump(owner, mint [32]byte, progBit, bump byte) [32]byte {
	var buf [150]byte
	prepATABuf(&buf, owner, mint, progBit)
	buf[96] = bump
	return sha256.Sum256(buf[:])
}

func compareRev32(a, b [32]byte) int {
	for i := 31; i >= 0; i-- {
		if a[i] != b[i] {
			return cmp.Compare(a[i], b[i])
		}
	}
	return 0
}

func revBaseRiceK(n int) uint8 {
	if n <= 0 {
		return 0
	}
	avg := (uint64(1<<24) * 693) / (uint64(n) * 1000)
	if avg <= 1 {
		return 0
	}
	return uint8(min(bits.Len64(avg)-1, 24))
}

func encodeRev32Bucket(pks [][32]byte, k uint8, qBW, rBW *BitBufWriter, tail29 []byte) {
	mask := uint32((uint64(1) << k) - 1)
	var prev uint32
	for i, pk := range pks {
		p24 := uint32(pk[31])<<16 | uint32(pk[30])<<8 | uint32(pk[29])
		g := p24 - prev
		prev = p24
		qBW.WriteUnary(g >> k)
		if k > 0 {
			rBW.WriteBits(uint64(g&mask), uint(k))
		}
		copy(tail29[i*29:(i+1)*29], pk[:29])
	}
}

func decodeRev32Bucket(dst [][32]byte, k uint8, qBR, rBR *BitBufReader, tail29 []byte) error {
	var cur uint32
	for i := range dst {
		q, err := qBR.ReadUnary()
		if err != nil {
			return fmt.Errorf("solpack: pubkeyDict truncated riceQ at %d: %w", i, err)
		}
		var rem uint32
		if k > 0 {
			rv, err := rBR.ReadBits(uint(k))
			if err != nil {
				return fmt.Errorf("solpack: pubkeyDict truncated riceR at %d: %w", i, err)
			}
			rem = uint32(rv)
		}
		cur += (q << k) | rem
		copy(dst[i][:29], tail29[i*29:(i+1)*29])
		dst[i][29], dst[i][30], dst[i][31] = byte(cur), byte(cur>>8), byte(cur>>16)
	}
	return nil
}

func (d *GlobalDict) initWellKnownGIDs() {
	slots := [7]struct {
		pk  [32]byte
		dst *uint32
	}{
		{PKWSOLMint, &d.WSOLGID},
		{PKUSDCMint, &d.USDCGID},
		{PKSystemProgram, &d.SystemProgGID},
		{PKTokenProgram, &d.TokenProgGID},
		{PKToken2022Program, &d.Token2022ProgGID},
		{PKComputeBudgetProgram, &d.ComputeBudgetGID},
		{PKRecentBlockhashesSysvar, &d.RecentBHGID},
	}
	for _, s := range slots {
		*s.dst = InvalidGID
	}
	if d.PubkeyID != nil {
		for _, s := range slots {
			if g, ok := d.PubkeyID[s.pk]; ok {
				*s.dst = g
			}
		}
		return
	}
	for i, pk := range d.Pubkeys {
		for _, s := range slots {
			if pk == s.pk {
				*s.dst = uint32(i)
				break
			}
		}
	}
}

func (d *GlobalDict) buildDerivedTables(lay dictTierLayout) {
	total := len(d.Pubkeys)
	d.PDA1Info = make([]PDA1InfoEntry, total)
	d.ATAInfo = make([]ATAInfoEntry, total)
	for i := 0; i < total; i++ {
		d.PDA1Info[i].SeedGID = InvalidGID
		d.ATAInfo[i].OwnerGID = InvalidGID
	}
	d.PDA1ByKey = make(map[PDA1SeedKey]uint32, len(d.EncPDA1))
	for i, r := range d.EncPDA1 {
		gid := lay.pda1GID(i)
		d.PDA1Info[gid] = PDA1InfoEntry{SeedGID: r.SeedGID, Rule: r.Rule}
		d.PDA1ByKey[PDA1SeedKey{SeedGID: r.SeedGID, Rule: r.Rule}] = gid
	}
	d.ATAByTriple = make(map[ATATripleKey]uint32, len(d.EncATA))
	for i, r := range d.EncATA {
		gid := lay.ataGID(i)
		d.ATAInfo[gid] = ATAInfoEntry{OwnerGID: r.OwnerGID, MintGID: r.MintGID, ProgBit: r.ProgBit}
		d.ATAByTriple[ATATripleKey{OwnerGID: r.OwnerGID, MintGID: r.MintGID, ProgBit: r.ProgBit}] = gid
	}
}

// =============================================================================
// GLOBAL DICTIONARY BUILDER (64-SHARD PARALLEL, DETERMINISTIC W=1..32)
// =============================================================================

func buildBlockhashDict(d *GlobalDict, arenas []*StripeArena) {
	totalBlks := 0
	for _, a := range arenas {
		totalBlks += len(a.Blocks)
	}
	d.BlockhashID = make(map[[32]byte]uint32, totalBlks+4096)
	d.BlockToBHIdx = make(map[[32]byte]uint32, totalBlks)
	d.Blockhashes = make([][32]byte, 0, totalBlks+4096)

	var blkIdx uint32
	for _, a := range arenas {
		for bi := range a.Blocks {
			if blk := &a.Blocks[bi]; !blk.HasFallback {
				if _, ok := d.BlockToBHIdx[blk.Blockhash]; !ok {
					d.BlockToBHIdx[blk.Blockhash] = blkIdx
				}
				if _, ok := d.BlockhashID[blk.Blockhash]; !ok {
					d.BlockhashID[blk.Blockhash] = uint32(len(d.Blockhashes))
					d.Blockhashes = append(d.Blockhashes, blk.Blockhash)
				}
			}
			blkIdx++
		}
	}
	d.NumBlockBH = uint32(len(d.Blockhashes))

	extSeen := make(map[[32]byte]struct{}, 4096)
	extList := make([][32]byte, 0, 4096)
	addExt := func(bh [32]byte) {
		if _, inBlk := d.BlockhashID[bh]; inBlk {
			return
		}
		if _, ok := extSeen[bh]; !ok {
			extSeen[bh] = struct{}{}
			extList = append(extList, bh)
		}
	}
	for _, a := range arenas {
		for bi := range a.Blocks {
			if !a.Blocks[bi].HasFallback {
				addExt(a.Blocks[bi].PreviousBlockhash)
			}
		}
		for _, bh := range a.ExtraBHs {
			addExt(bh)
		}
	}
	slices.SortFunc(extList, func(a, b [32]byte) int { return bytes.Compare(a[:], b[:]) })
	d.ExtBHID = make(map[[32]byte]uint32, len(extList))
	for i, bh := range extList {
		d.ExtBHID[bh] = uint32(i)
		d.BlockhashID[bh] = uint32(len(d.Blockhashes))
		d.Blockhashes = append(d.Blockhashes, bh)
	}
}

func BuildGlobalDict(arenas []*StripeArena, workers int) (*GlobalDict, [][]uint32) {
	workers = resolveWorkers(workers)
	d := &GlobalDict{}

	// 1. Build deterministic BlockhashDict concurrently with 64-shard Pubkey aggregation.
	var bhWG sync.WaitGroup
	bhWG.Add(1)
	go func() {
		defer bhWG.Done()
		buildBlockhashDict(d, arenas)
	}()

	// 2. 64-shard parallel Pubkey frequency aggregation across all arenas.
	const numShards = 64
	var shards [numShards]map[[32]byte]uint64
	runPar(numShards, workers, func(s, e int) {
		for sh := s; sh < e; sh++ {
			m := make(map[[32]byte]uint64, 4096)
			for _, a := range arenas {
				for i, pk := range a.LocalPKs {
					if int(pk[0]>>2) == sh {
						m[pk] += uint64(a.LocalPKCnt[i])
					}
				}
			}
			shards[sh] = m
		}
	})

	var shardOff [numShards]int
	totalPKs := 0
	for sh := 0; sh < numShards; sh++ {
		shardOff[sh] = totalPKs
		totalPKs += len(shards[sh])
	}
	if totalPKs == 0 {
		d.PubkeyID = make(map[[32]byte]uint32)
		d.initWellKnownGIDs()
		bhWG.Wait()
		return d, make([][]uint32, len(arenas))
	}

	// Assign temporary IDs 0..totalPKs-1 in deterministic shard-sorted order in parallel,
	// reusing the 64 L2-resident shard maps for lock-free O(1) tmpID lookups (zero serial map build!).
	type tmpPK struct {
		pk   [32]byte
		freq uint64
	}
	const bloomMask = (1 << 24) - 1 // 16M-bit (2 MiB) 2-hash Bloom filter (~0.04% FPR) eliminates L3-miss map lookups
	tmpList := make([]tmpPK, totalPKs)
	runPar(numShards, workers, func(s, e int) {
		for sh := s; sh < e; sh++ {
			m := shards[sh]
			start, pos := shardOff[sh], shardOff[sh]
			for pk, f := range m {
				tmpList[pos] = tmpPK{pk: pk, freq: f}
				pos++
			}
			slices.SortFunc(tmpList[start:pos], func(a, b tmpPK) int { return bytes.Compare(a.pk[:], b.pk[:]) })
			for i := start; i < pos; i++ {
				m[tmpList[i].pk] = uint64(i)
			}
		}
	})
	lookupTmp := func(pk [32]byte) (uint32, bool) {
		v, ok := shards[pk[0]>>2][pk]
		return uint32(v), ok
	}
	tmpBloom := make([]uint64, 1<<18)
	for _, e := range tmpList {
		i0 := binary.LittleEndian.Uint32(e.pk[0:4]) & bloomMask
		i1 := binary.LittleEndian.Uint32(e.pk[4:8]) & bloomMask
		tmpBloom[i0>>6] |= uint64(1) << (i0 & 63)
		tmpBloom[i1>>6] |= uint64(1) << (i1 & 63)
	}
	tmpProgMask := make([]uint16, totalPKs)
	for _, pm := range pda1ProgMasks {
		if tid, ok := lookupTmp(pm.prog); ok {
			tmpProgMask[tid] = pm.mask
		}
	}
	tokTmp, hasTok := lookupTmp(PKTokenProgram)
	tok22Tmp, hasTok22 := lookupTmp(PKToken2022Program)
	wsolTmp, hasWSOL := lookupTmp(PKWSOLMint)
	usdcTmp, hasUSDC := lookupTmp(PKUSDCMint)

	// 3. Collect explicit ATA & Top-16 PDA1 candidates in parallel across arenas using dense
	//    per-arena arrays (zero per-arena Go maps, zero 32B map lookups in tx loop).
	type ataCand struct {
		ta, owner, mint uint32
		progBit         uint8
	}
	type pda1Cand struct {
		seed uint32
		rule uint8
	}
	nArenas := len(arenas)
	l2tByArena := make([][]uint32, nArenas)
	localATACands := make([][]ataCand, nArenas)
	localPDA1Cands := make([][]pda1Cand, nArenas)
	localAK0s := make([][]uint32, nArenas)

	runPar(nArenas, workers, func(s, e int) {
		for ai := s; ai < e; ai++ {
			a := arenas[ai]
			nLoc := len(a.LocalPKs)
			l2t := make([]uint32, nLoc)
			for li, pk := range a.LocalPKs {
				l2t[li] = uint32(shards[pk[0]>>2][pk])
			}
			l2tByArena[ai] = l2t

			seenATA, seenPDA1, seenAK0 := make([]bool, nLoc), make([]uint16, nLoc), make([]bool, nLoc)
			var ataOut []ataCand
			var pda1Out []pda1Cand
			var ak0Out []uint32

			addATA := func(taLoc, oLoc, mLoc, pLoc uint32) {
				if seenATA[taLoc] {
					return
				}
				pT := l2t[pLoc]
				var pb uint8
				if hasTok && pT == tokTmp {
					pb = 0
				} else if hasTok22 && pT == tok22Tmp {
					pb = 1
				} else {
					return
				}
				if taT, oT, mT := l2t[taLoc], l2t[oLoc], l2t[mLoc]; oT != taT && mT != taT {
					seenATA[taLoc] = true
					ataOut = append(ataOut, ataCand{ta: taT, owner: oT, mint: mT, progBit: pb})
				}
			}
			scanATAIns := func(start uint32, cnt uint16) {
				for k := start; k < start+uint32(cnt); k++ {
					if ins := &a.Instrs[k]; ins.IsParsed() && (ins.Tag == PTATACreateIdempotent || ins.Tag == PTATACreate) {
						pp := &a.ParsedPayloads[ins.AuxStart]
						addATA(pp.Pubkeys[0], pp.Pubkeys[5], pp.Pubkeys[1], pp.Pubkeys[4])
					}
				}
			}

			for ti := range a.Txs {
				tx := &a.Txs[ti]
				if tx.Flags&TxFlagRawFallback != 0 {
					continue
				}
				aks := a.AKs[tx.AKStart : tx.AKStart+uint32(tx.AKCount)]
				if len(aks) > 0 && !seenAK0[aks[0].PK] {
					seenAK0[aks[0].PK] = true
					ak0Out = append(ak0Out, l2t[aks[0].PK])
				}
				for _, span := range [2][2]uint32{{tx.PreTBStart, uint32(tx.PreTBCount)}, {tx.PostTBStart, uint32(tx.PostTBCount)}} {
					for k := span[0]; k < span[0]+span[1]; k++ {
						if tb := &a.TBs[k]; tb.Flags&(TBFlagRawFallback|TBFlagNoProgramID) == 0 && int(tb.AccountIndex) < len(aks) {
							addATA(aks[tb.AccountIndex].PK, tb.OwnerPK, tb.MintPK, tb.ProgPK)
						}
					}
				}
				scanATAIns(tx.TopInsStart, tx.TopInsCount)
				for g := tx.InGrpStart; g < tx.InGrpStart+uint32(tx.InGrpCount); g++ {
					ig := &a.InGrps[g]
					scanATAIns(ig.InsStart, ig.InsCount)
				}
				var ruleMask uint16
				for k := range aks {
					ruleMask |= tmpProgMask[l2t[aks[k].PK]]
				}
				for rm := ruleMask; rm != 0; rm &= rm - 1 {
					rl := uint8(bits.TrailingZeros16(rm))
					bit := uint16(1) << rl
					lim := len(aks)
					if (rl == PDA1PumpSwapUserVol || rl == PDA1PumpFunUserVol) && lim > 4 {
						lim = 4
					}
					for k := 0; k < lim; k++ {
						if loc := aks[k].PK; seenPDA1[loc]&bit == 0 {
							seenPDA1[loc] |= bit
							pda1Out = append(pda1Out, pda1Cand{seed: l2t[loc], rule: rl})
						}
					}
				}
			}
			localATACands[ai], localPDA1Cands[ai], localAK0s[ai] = ataOut, pda1Out, ak0Out
		}
	})

	// Deduplicate explicit ATA, PDA1, and ak0 candidates deterministically via dense O(N) arrays.
	ataSeen := make([]bool, totalPKs)
	ataByIdx := make([]ataCand, totalPKs)
	for _, list := range localATACands {
		for _, c := range list {
			if !ataSeen[c.ta] {
				ataSeen[c.ta], ataByIdx[c.ta] = true, c
			}
		}
	}
	ataCandList := make([]ataCand, 0, totalPKs/2)
	for ta, ok := range ataSeen {
		if ok {
			ataCandList = append(ataCandList, ataByIdx[ta])
		}
	}

	pda1Mask := make([]uint16, totalPKs)
	for _, list := range localPDA1Cands {
		for _, c := range list {
			pda1Mask[c.seed] |= uint16(1) << c.rule
		}
	}
	var pda1CandList []pda1Cand
	for rl := uint8(0); rl < numPDA1Rules; rl++ {
		bit := uint16(1) << rl
		for seed, m := range pda1Mask {
			if m&bit != 0 {
				pda1CandList = append(pda1CandList, pda1Cand{seed: uint32(seed), rule: rl})
			}
		}
	}

	ak0Seen := make([]bool, totalPKs)
	for _, list := range localAK0s {
		for _, k := range list {
			ak0Seen[k] = true
		}
	}
	ak0List := make([]uint32, 0, totalPKs/4)
	for k, ok := range ak0Seen {
		if ok {
			ak0List = append(ak0List, uint32(k))
		}
	}

	// 4. Verify PDA1 + Explicit ATA + Implicit (ak0, WSOL/USDC) ATA in parallel!
	//    Hoist constant SHA-256 buffer setup outside the 16-bump loop and pre-filter
	//    tmpID lookups via tmpBloom (rejects ~98% of non-matches in L2/L3 cache).
	type pda1Hit struct {
		target, seed uint32
		rule, bump   uint8
	}
	type ataHit struct {
		target, owner, mint uint32
		progBit, bump       uint8
	}
	pda1Matched := make([]pda1Hit, len(pda1CandList))
	pda1Ok := make([]bool, len(pda1CandList))
	runPar(len(pda1CandList), workers, func(s, e int) {
		var buf [160]byte
		for i := s; i < e; i++ {
			c := pda1CandList[i]
			n, bp := prepPDA1Buf(&buf, c.rule, tmpList[c.seed].pk)
			for b := 255; b >= pdaBumpMin; b-- {
				buf[bp] = byte(b)
				h := sha256.Sum256(buf[:n])
				i0 := binary.LittleEndian.Uint32(h[0:4]) & bloomMask
				if tmpBloom[i0>>6]&(uint64(1)<<(i0&63)) == 0 {
					continue
				}
				i1 := binary.LittleEndian.Uint32(h[4:8]) & bloomMask
				if tmpBloom[i1>>6]&(uint64(1)<<(i1&63)) == 0 {
					continue
				}
				if tgt, ok := lookupTmp(h); ok && tgt != c.seed {
					pda1Matched[i] = pda1Hit{target: tgt, seed: c.seed, rule: c.rule, bump: byte(b)}
					pda1Ok[i] = true
					break
				}
			}
		}
	})

	ataMatched := make([]ataHit, len(ataCandList))
	ataOk := make([]bool, len(ataCandList))
	runPar(len(ataCandList), workers, func(s, e int) {
		var buf [150]byte
		for i := s; i < e; i++ {
			c := ataCandList[i]
			tgtPK := tmpList[c.ta].pk
			prepATABuf(&buf, tmpList[c.owner].pk, tmpList[c.mint].pk, c.progBit)
			for b := 255; b >= pdaBumpMin; b-- {
				buf[96] = byte(b)
				if sha256.Sum256(buf[:]) == tgtPK {
					ataMatched[i] = ataHit{target: c.ta, owner: c.owner, mint: c.mint, progBit: c.progBit, bump: byte(b)}
					ataOk[i] = true
					break
				}
			}
		}
	})

	var implHits []ataHit
	if hasWSOL || hasUSDC {
		var mu sync.Mutex
		runPar(len(ak0List), workers, func(s, e int) {
			var local []ataHit
			var buf [150]byte
			copy(buf[32:64], PKTokenProgram[:])
			copy(buf[97:129], PKATAProgram[:])
			copy(buf[129:150], pdaMarkerBytes)
			probeMint := func(oT, mintTmp uint32, mintPK [32]byte) {
				copy(buf[64:96], mintPK[:])
				for b := 255; b >= pdaBumpMin; b-- {
					buf[96] = byte(b)
					h := sha256.Sum256(buf[:])
					i0 := binary.LittleEndian.Uint32(h[0:4]) & bloomMask
					if tmpBloom[i0>>6]&(uint64(1)<<(i0&63)) == 0 {
						continue
					}
					i1 := binary.LittleEndian.Uint32(h[4:8]) & bloomMask
					if tmpBloom[i1>>6]&(uint64(1)<<(i1&63)) == 0 {
						continue
					}
					if tgt, ok := lookupTmp(h); ok && tgt != oT && tgt != mintTmp {
						local = append(local, ataHit{target: tgt, owner: oT, mint: mintTmp, progBit: 0, bump: byte(b)})
						return
					}
				}
			}
			for i := s; i < e; i++ {
				oT := ak0List[i]
				copy(buf[0:32], tmpList[oT].pk[:])
				if hasWSOL {
					probeMint(oT, wsolTmp, PKWSOLMint)
				}
				if hasUSDC {
					probeMint(oT, usdcTmp, PKUSDCMint)
				}
			}
			if len(local) > 0 {
				mu.Lock()
				implHits = append(implHits, local...)
				mu.Unlock()
			}
		})
		slices.SortFunc(implHits, func(a, b ataHit) int {
			return cmp.Or(cmp.Compare(a.target, b.target), cmp.Compare(a.mint, b.mint), cmp.Compare(a.owner, b.owner))
		})
	}

	// 5. Acyclic layering: Layer 0 Base -> Layer 1 PDA1 (seeds strictly in Base) -> Layer 2 ATA (owner/mint in Base+PDA1).
	layer := make([]uint8, totalPKs) // 0=base, 1=pda1, 2=ata
	pda1Winner := make([]pda1Hit, 0, 16384)
	pda1TargetSeen, isPDA1Seed, usedPDA1Seed := make([]bool, totalPKs), make([]bool, totalPKs), make([]bool, totalPKs)
	for i, ok := range pda1Ok {
		if ok {
			isPDA1Seed[pda1Matched[i].seed] = true
		}
	}
	for i, ok := range pda1Ok {
		if ok {
			if h := pda1Matched[i]; !pda1TargetSeen[h.target] && !isPDA1Seed[h.target] {
				pda1TargetSeen[h.target], layer[h.target] = true, 1
				usedPDA1Seed[h.seed] = true
				pda1Winner = append(pda1Winner, h)
			}
		}
	}

	ataWinner := make([]ataHit, 0, len(ataCandList)+len(implHits))
	addATAHit := func(h ataHit) {
		// Any key used as a PDA1 seed MUST remain in Layer 0 Base so its final GID
		// is resolved before Layer 1 PDA1 encoding; never promote it to Layer 2 ATA.
		if layer[h.target] == 0 && !usedPDA1Seed[h.target] {
			layer[h.target] = 2
			ataWinner = append(ataWinner, h)
		}
	}
	for i, ok := range ataOk {
		if ok {
			addATAHit(ataMatched[i])
		}
	}
	for _, h := range implHits {
		addATAHit(h)
	}
	for {
		demoted := false
		for i := 0; i < len(ataWinner); {
			if h := ataWinner[i]; layer[h.owner] == 2 || layer[h.mint] == 2 {
				layer[h.target] = 0
				ataWinner[i] = ataWinner[len(ataWinner)-1]
				ataWinner = ataWinner[:len(ataWinner)-1]
				demoted = true
			} else {
				i++
			}
		}
		if !demoted {
			break
		}
	}

	// 6. Rank ALL pubkeys (Base + PDA1 + ATA) by global freq desc into 3 GID tiers (Hot/Warm/Cold).
	//    tmpList is globally sorted by pk ascending across all 64 shards (pk[0]>>2), so cmp.Compare(a, b)
	//    is bit-identical to bytes.Compare(tmpList[a].pk, tmpList[b].pk) without touching 32B pubkeys.
	type freqRow struct {
		freq uint64
		t    uint32
	}
	allTmp := make([]freqRow, totalPKs)
	for t := range allTmp {
		allTmp[t] = freqRow{tmpList[t].freq, uint32(t)}
	}
	slices.SortFunc(allTmp, func(a, b freqRow) int {
		return cmp.Or(cmp.Compare(b.freq, a.freq), cmp.Compare(a.t, b.t))
	})
	tier := make([]uint8, totalPKs)
	var baseByTier [3][]uint32
	for rank, fr := range allTmp {
		tr := uint8(2)
		if rank < dictHotMax {
			tr = 0
		} else if rank < dictWarmMax {
			tr = 1
		}
		tier[fr.t] = tr
		if layer[fr.t] == 0 {
			baseByTier[tr] = append(baseByTier[tr], fr.t)
		}
	}
	// HotBase stays in freq-desc order; WarmBase & ColdBase are sorted Rev32 asc concurrently
	// using inline top-8-byte rev keys (LE64(pk[24:32]) has pk[31] as MSB) to avoid cache misses.
	sortBaseRev := func(dst []uint32) {
		type revRow struct {
			k uint64
			t uint32
		}
		rows := make([]revRow, len(dst))
		for i, t := range dst {
			rows[i] = revRow{binary.LittleEndian.Uint64(tmpList[t].pk[24:32]), t}
		}
		slices.SortFunc(rows, func(a, b revRow) int {
			return cmp.Or(cmp.Compare(a.k, b.k), compareRev32(tmpList[a.t].pk, tmpList[b.t].pk))
		})
		for i, r := range rows {
			dst[i] = r.t
		}
	}
	var revWG sync.WaitGroup
	revWG.Add(1)
	go func() {
		defer revWG.Done()
		sortBaseRev(baseByTier[1])
	}()
	sortBaseRev(baseByTier[2])
	revWG.Wait()

	var pda1ByTier [3][]pda1Hit
	for _, h := range pda1Winner {
		pda1ByTier[tier[h.target]] = append(pda1ByTier[tier[h.target]], h)
	}
	var ataByTier [3][]ataHit
	for _, h := range ataWinner {
		ataByTier[tier[h.target]] = append(ataByTier[tier[h.target]], h)
	}

	lay := dictTierLayout{
		len(baseByTier[0]), len(pda1ByTier[0]), len(ataByTier[0]),
		len(baseByTier[1]), len(pda1ByTier[1]), len(ataByTier[1]),
		len(baseByTier[2]), len(pda1ByTier[2]), len(ataByTier[2]),
	}

	tmpToFinal := make([]uint32, totalPKs)
	for i := range tmpToFinal {
		tmpToFinal[i] = InvalidGID
	}
	d.Pubkeys = make([][32]byte, totalPKs)
	d.EncBasePKs = make([][32]byte, 0, lay.nHotB+lay.nWarmB+lay.nColdB)
	for tr, off := range [3]int{0, lay.offWarmB(), lay.offColdB()} {
		cur := uint32(off)
		for _, t := range baseByTier[tr] {
			pk := tmpList[t].pk
			tmpToFinal[t], d.Pubkeys[cur] = cur, pk
			d.EncBasePKs = append(d.EncBasePKs, pk)
			cur++
		}
	}

	// Layer 1: PDA1 (seeds strictly in Base, so SeedGID is already final!)
	type pda1SortRow struct {
		row PDA1EncRow
		tmp uint32
	}
	d.EncPDA1 = make([]PDA1EncRow, 0, len(pda1Winner))
	for tr, off := range [3]int{lay.nHotB, lay.offWarmP(), lay.offColdP()} {
		list := pda1ByTier[tr]
		p1s := make([]pda1SortRow, len(list))
		for i, h := range list {
			seedGID := tmpToFinal[h.seed]
			if seedGID == InvalidGID || !lay.isBaseGID(seedGID) {
				panic(fmt.Sprintf("solpack: PDA1 seed tmp=%d has non-base GID=%d (layer=%d)", h.seed, seedGID, layer[h.seed]))
			}
			p1s[i] = pda1SortRow{PDA1EncRow{SeedGID: seedGID, Rule: h.rule, Bump: h.bump}, h.target}
		}
		slices.SortFunc(p1s, func(a, b pda1SortRow) int {
			return cmp.Or(
				cmp.Compare(a.row.Rule, b.row.Rule),
				cmp.Compare(a.row.SeedGID, b.row.SeedGID),
				cmp.Compare(a.row.Bump, b.row.Bump),
			)
		})
		cur := uint32(off)
		for _, x := range p1s {
			d.EncPDA1 = append(d.EncPDA1, x.row)
			tmpToFinal[x.tmp], d.Pubkeys[cur] = cur, tmpList[x.tmp].pk
			cur++
		}
	}

	// Layer 2: ATA (owner & mint strictly in Base+PDA1, so OwnerGID & MintGID are already final!)
	type ataSortRow struct {
		row ATAEncRow
		tmp uint32
	}
	d.EncATA = make([]ATAEncRow, 0, len(ataWinner))
	for tr, off := range [3]int{lay.nHotB + lay.nHotP, lay.offWarmA(), lay.offColdA()} {
		list := ataByTier[tr]
		as := make([]ataSortRow, len(list))
		for i, h := range list {
			mintGID, ownerGID := tmpToFinal[h.mint], tmpToFinal[h.owner]
			if mintGID == InvalidGID || ownerGID == InvalidGID || !lay.isBaseOrPDA1GID(mintGID) || !lay.isBaseOrPDA1GID(ownerGID) {
				panic(fmt.Sprintf("solpack: ATA owner/mint tmp=(%d,%d) has unresolved GID=(%d,%d)", h.owner, h.mint, ownerGID, mintGID))
			}
			as[i] = ataSortRow{ATAEncRow{MintGID: mintGID, OwnerGID: ownerGID, ProgBit: h.progBit, Bump: h.bump}, h.target}
		}
		slices.SortFunc(as, func(a, b ataSortRow) int {
			return cmp.Or(
				cmp.Compare(a.row.MintGID, b.row.MintGID), cmp.Compare(a.row.ProgBit, b.row.ProgBit),
				cmp.Compare(a.row.OwnerGID, b.row.OwnerGID), cmp.Compare(a.row.Bump, b.row.Bump),
			)
		})
		cur := uint32(off)
		for _, x := range as {
			d.EncATA = append(d.EncATA, x.row)
			tmpToFinal[x.tmp], d.Pubkeys[cur] = cur, tmpList[x.tmp].pk
			cur++
		}
	}

	// Release shard maps and finalize PubkeyID, derived tables, and in-place l2t -> l2g remap concurrently.
	clear(shards[:])
	var finWG sync.WaitGroup
	finWG.Add(2)
	go func() {
		defer finWG.Done()
		pkID := make(map[[32]byte]uint32, totalPKs)
		for i, pk := range d.Pubkeys {
			pkID[pk] = uint32(i)
		}
		d.PubkeyID = pkID
		d.initWellKnownGIDs()
	}()
	go func() {
		defer finWG.Done()
		d.buildDerivedTables(lay)
	}()
	runPar(nArenas, workers, func(s, e int) {
		for ai := s; ai < e; ai++ {
			for li, t := range l2tByArena[ai] {
				l2tByArena[ai][li] = tmpToFinal[t]
			}
		}
	})
	finWG.Wait()
	bhWG.Wait()
	return d, l2tByArena
}

// =============================================================================
// SECTION 3: BLOCKHASHES (PLAIN RAW 32B, ZERO RICE)
// =============================================================================

func EncodeBlockhashes(d *GlobalDict) []byte {
	n := len(d.Blockhashes)
	w := NewByteWriter(16 + n*32)
	w.WriteUvarint(uint64(d.NumBlockBH))
	w.WriteUvarint(uint64(n))
	for i := 0; i < n; i++ {
		w.WriteBytesRaw(d.Blockhashes[i][:])
	}
	return w.Buf
}

func DecodeBlockhashes(data []byte, workers int) (bhStrs []string, numBlockBH uint32, err error) {
	sc := newBinScanner(data)
	nbU := sc.uvarint()
	totU := sc.uvarint()
	if sc.err != nil {
		return nil, 0, sc.err
	}
	tot := int(totU)
	if nbU > totU || sc.rem() != tot*32 {
		return nil, 0, fmt.Errorf("solpack: blockhashes size mismatch (tot=%d rem=%d)", tot, sc.rem())
	}
	raw := data[sc.pos:]
	bhStrs = make([]string, tot)
	if tot > 0 {
		arena := make([]byte, tot*44)
		runPar(tot, workers, func(s, e int) {
			for i := s; i < e; i++ {
				off := i * 44
				enc := AppendEncodeBase58(arena[off:off:off+44], raw[i*32:(i+1)*32])
				bhStrs[i] = unsafeBytesToString(enc)
			}
		})
	}
	return bhStrs, uint32(nbU), nil
}

// =============================================================================
// SECTION 4: PUBKEY DICT (HOT127 + REV32RICE WARM/COLD + TOP-16 PDA1 + EXPLICIT ATA)
// =============================================================================

func EncodePubkeyDict(d *GlobalDict, _ int) []byte {
	total := len(d.Pubkeys)
	nHot, warmEnd := min(total, dictHotMax), min(total, dictWarmMax)
	countRange := func(lo, hi int) (nB, nP, nA int) {
		for i := lo; i < hi; i++ {
			if i < len(d.PDA1Info) && d.PDA1Info[i].SeedGID != InvalidGID {
				nP++
			} else if i < len(d.ATAInfo) && d.ATAInfo[i].OwnerGID != InvalidGID {
				nA++
			} else {
				nB++
			}
		}
		return
	}
	var lay dictTierLayout
	lay.nHotB, lay.nHotP, lay.nHotA = countRange(0, nHot)
	lay.nWarmB, lay.nWarmP, lay.nWarmA = countRange(nHot, warmEnd)
	lay.nColdB, lay.nColdP, lay.nColdA = countRange(warmEnd, total)

	hotPKs := d.EncBasePKs[:lay.nHotB]
	warmPKs := d.EncBasePKs[lay.nHotB : lay.nHotB+lay.nWarmB]
	coldPKs := d.EncBasePKs[lay.nHotB+lay.nWarmB:]
	kWarm, kCold := revBaseRiceK(lay.nWarmB), revBaseRiceK(lay.nColdB)

	hotRaw := make([]byte, lay.nHotB*32)
	for i := range hotPKs {
		copy(hotRaw[i*32:], hotPKs[i][:])
	}
	qWarmBW, qColdBW := NewBitBufWriter(lay.nWarmB/2+4), NewBitBufWriter(lay.nColdB/2+4)
	rBW := NewBitBufWriter((lay.nWarmB*int(kWarm)+lay.nColdB*int(kCold))/8 + 16)
	tail29 := make([]byte, (lay.nWarmB+lay.nColdB)*29)
	encodeRev32Bucket(warmPKs, kWarm, qWarmBW, rBW, tail29[:lay.nWarmB*29])
	encodeRev32Bucket(coldPKs, kCold, qColdBW, rBW, tail29[lay.nWarmB*29:])

	// Layer 1: PDA1 across 3 tiers (reset delta per tier)
	wP1Rule, wP1Seed, wP1Bump := NewByteWriter(len(d.EncPDA1)), NewByteWriter(len(d.EncPDA1)*3), NewByteWriter(len(d.EncPDA1))
	p1Off := 0
	for _, ln := range [3]int{lay.nHotP, lay.nWarmP, lay.nColdP} {
		var prevR uint8
		var prevS uint32
		for i, r := range d.EncPDA1[p1Off : p1Off+ln] {
			wP1Rule.PutByte(r.Rule)
			if i > 0 && r.Rule == prevR {
				wP1Seed.WriteUvarint(uint64(r.SeedGID - prevS))
			} else {
				wP1Seed.WriteUvarint(uint64(r.SeedGID))
			}
			wP1Bump.PutByte(255 - r.Bump)
			prevR, prevS = r.Rule, r.SeedGID
		}
		p1Off += ln
	}

	// Layer 2: ATA across 3 tiers (run-grouped by (mintGID<<1)|progBit per tier)
	wATAM, wATAC := NewByteWriter(len(d.EncATA)+16), NewByteWriter(len(d.EncATA)+16)
	wATAO, wATAB := NewByteWriter(len(d.EncATA)*3), NewByteWriter(len(d.EncATA))
	var nATAGrps [3]int
	ataOff := 0
	for tr, ln := range [3]int{lay.nHotA, lay.nWarmA, lay.nColdA} {
		rows := d.EncATA[ataOff : ataOff+ln]
		ataOff += ln
		var prevMK uint32
		for i := 0; i < len(rows); {
			mk := (rows[i].MintGID << 1) | uint32(rows[i].ProgBit)
			j := i + 1
			for j < len(rows) && ((rows[j].MintGID<<1)|uint32(rows[j].ProgBit)) == mk {
				j++
			}
			wATAM.WriteUvarint(uint64(mk - prevMK))
			wATAC.WriteUvarint(uint64(j - i))
			prevMK = mk
			nATAGrps[tr]++
			var prevO uint32
			for idx := i; idx < j; idx++ {
				o := rows[idx].OwnerGID
				if idx == i {
					wATAO.WriteUvarint(uint64(o))
				} else {
					wATAO.WriteUvarint(uint64(o - prevO))
				}
				prevO = o
				wATAB.PutByte(255 - rows[idx].Bump)
			}
			i = j
		}
	}

	wHdr := NewByteWriter(64)
	for _, v := range [12]int{
		lay.nHotB, lay.nHotP, lay.nHotA, lay.nWarmB, lay.nWarmP, lay.nWarmA,
		lay.nColdB, lay.nColdP, lay.nColdA, nATAGrps[0], nATAGrps[1], nATAGrps[2],
	} {
		wHdr.WriteUvarint(uint64(v))
	}
	wHdr.PutByte(kWarm)
	wHdr.PutByte(kCold)

	return PackSubStreams(
		wHdr.Buf, wP1Rule.Buf, wP1Seed.Buf, wP1Bump.Buf,
		wATAM.Buf, wATAC.Buf, wATAO.Buf, wATAB.Buf,
		qWarmBW.Finish(), qColdBW.Finish(), rBW.Finish(), hotRaw, tail29,
	)
}

func DecodePubkeyDict(data []byte, workers int) (*GlobalDict, error) {
	d, err := decodePubkeyDictCore(data, workers)
	if err != nil {
		return nil, err
	}
	d.fillPubkeyStrs(workers)
	return d, nil
}

// decodePubkeyDictCore decodes all raw 32-byte pubkeys (Base + PDA1 + ATA), well-known GIDs,
// and derived ATA/PDA1 lookup tables without blocking on Base58 string materialization.
// d.PubkeyStrs is pre-allocated to exact length so callers may inspect len(d.PubkeyStrs)
// while d.fillPubkeyStrs(workers) runs concurrently in the background.
func decodePubkeyDictCore(data []byte, workers int) (*GlobalDict, error) {
	subs, err := UnpackSubStreams(data, 13)
	if err != nil {
		return nil, err
	}
	rHdr := newBinScanner(subs[0])
	var hdr [12]int
	for i := range hdr {
		hdr[i] = int(rHdr.uvarint())
	}
	kWarm, kCold := rHdr.u8(), rHdr.u8()
	if rHdr.err != nil {
		return nil, rHdr.err
	}
	if kWarm > 24 || kCold > 24 {
		return nil, fmt.Errorf("solpack: pubkeyDict invalid riceK=(%d,%d)", kWarm, kCold)
	}
	lay := dictTierLayout{
		nHotB: hdr[0], nHotP: hdr[1], nHotA: hdr[2],
		nWarmB: hdr[3], nWarmP: hdr[4], nWarmA: hdr[5],
		nColdB: hdr[6], nColdP: hdr[7], nColdA: hdr[8],
	}
	nATAGrps := [3]int{hdr[9], hdr[10], hdr[11]}
	total := lay.total()
	nPDA1 := lay.nHotP + lay.nWarmP + lay.nColdP
	nATA := lay.nHotA + lay.nWarmA + lay.nColdA

	d := &GlobalDict{Pubkeys: make([][32]byte, total)}
	if total == 0 {
		d.initWellKnownGIDs()
		return d, nil
	}
	hotRaw, tail29 := subs[11], subs[12]
	if len(hotRaw) != lay.nHotB*32 || len(tail29) != (lay.nWarmB+lay.nColdB)*29 {
		return nil, fmt.Errorf("solpack: pubkeyDict base size mismatch")
	}

	// 1. Layer 0 Base across 3 tiers (decoded directly into final GID positions)
	for i := 0; i < lay.nHotB; i++ {
		copy(d.Pubkeys[i][:], hotRaw[i*32:(i+1)*32])
	}
	rBR := NewBitBufReader(subs[10])
	if lay.nWarmB > 0 {
		off := lay.offWarmB()
		if err := decodeRev32Bucket(d.Pubkeys[off:off+lay.nWarmB], kWarm, NewBitBufReader(subs[8]), rBR, tail29[:lay.nWarmB*29]); err != nil {
			return nil, err
		}
	}
	if lay.nColdB > 0 {
		off := lay.offColdB()
		if err := decodeRev32Bucket(d.Pubkeys[off:off+lay.nColdB], kCold, NewBitBufReader(subs[9]), rBR, tail29[lay.nWarmB*29:]); err != nil {
			return nil, err
		}
	}

	// 2. Layer 1 PDA1 across 3 tiers (parallel SHA-256 directly into final GID positions)
	d.EncPDA1 = make([]PDA1EncRow, nPDA1)
	rP1R, rP1S, rP1B := newBinScanner(subs[1]), newBinScanner(subs[2]), newBinScanner(subs[3])
	p1Pos := 0
	for _, ln := range [3]int{lay.nHotP, lay.nWarmP, lay.nColdP} {
		var prevR uint8
		var prevS uint32
		for i := 0; i < ln; i++ {
			rl, ds, bd := rP1R.u8(), rP1S.uvarint(), rP1B.u8()
			if rP1R.err != nil || rP1S.err != nil || rP1B.err != nil || int(rl) >= numPDA1Rules {
				return nil, fmt.Errorf("solpack: pubkeyDict invalid PDA1 rule")
			}
			sid := uint32(ds)
			if i > 0 && rl == prevR {
				sid += prevS
			}
			if int(sid) >= total || !lay.isBaseGID(sid) {
				return nil, fmt.Errorf("solpack: pubkeyDict PDA1 seed %d invalid", sid)
			}
			d.EncPDA1[p1Pos] = PDA1EncRow{SeedGID: sid, Rule: rl, Bump: 255 - bd}
			p1Pos++
			prevR, prevS = rl, sid
		}
	}
	if nPDA1 > 0 {
		runPar(nPDA1, workers, func(s, e int) {
			for i := s; i < e; i++ {
				r := d.EncPDA1[i]
				d.Pubkeys[lay.pda1GID(i)] = derivePDA1Bump(r.Rule, d.Pubkeys[r.SeedGID], r.Bump)
			}
		})
	}

	// 3. Layer 2 ATA across 3 tiers (parallel SHA-256 directly into final GID positions)
	d.EncATA = make([]ATAEncRow, nATA)
	rAM, rAC, rAO, rAB := newBinScanner(subs[4]), newBinScanner(subs[5]), newBinScanner(subs[6]), newBinScanner(subs[7])
	pos := 0
	for tr, ln := range [3]int{lay.nHotA, lay.nWarmA, lay.nColdA} {
		tierEnd := pos + ln
		var prevMK uint32
		for g := 0; g < nATAGrps[tr]; g++ {
			mk, cnt := prevMK+uint32(rAM.uvarint()), int(rAC.uvarint())
			prevMK = mk
			mGID, pbit := mk>>1, uint8(mk&1)
			if rAM.err != nil || rAC.err != nil || pos+cnt > tierEnd || int(mGID) >= total || !lay.isBaseOrPDA1GID(mGID) {
				return nil, fmt.Errorf("solpack: pubkeyDict ATA bounds")
			}
			var prevO uint32
			for k := 0; k < cnt; k++ {
				oGID, bd := uint32(rAO.uvarint()), rAB.u8()
				if k > 0 {
					oGID += prevO
				}
				prevO = oGID
				if rAO.err != nil || rAB.err != nil || int(oGID) >= total || !lay.isBaseOrPDA1GID(oGID) {
					return nil, fmt.Errorf("solpack: pubkeyDict ATA owner %d invalid", oGID)
				}
				d.EncATA[pos] = ATAEncRow{MintGID: mGID, OwnerGID: oGID, ProgBit: pbit, Bump: 255 - bd}
				pos++
			}
		}
		if pos != tierEnd {
			return nil, fmt.Errorf("solpack: pubkeyDict ATA tier %d count mismatch (%d != %d)", tr, pos, tierEnd)
		}
	}
	if nATA > 0 {
		runPar(nATA, workers, func(s, e int) {
			for i := s; i < e; i++ {
				r := d.EncATA[i]
				d.Pubkeys[lay.ataGID(i)] = deriveATABump(d.Pubkeys[r.OwnerGID], d.Pubkeys[r.MintGID], r.ProgBit, r.Bump)
			}
		})
	}

	// 4. Pre-allocate PubkeyStrs/PKStrArena and build well-known GIDs + derived tables
	//    (ATAByTriple and PDA1ByKey are needed by DecodeTxMetaAndAccounts).
	//    Base58 string encoding is deferred to d.fillPubkeyStrs(workers) so Stage 1 can start immediately.
	d.PubkeyStrs = make([]string, total)
	d.PKStrArena = make([]byte, total*44)
	d.initWellKnownGIDs()
	d.buildDerivedTables(lay)
	d.EncPDA1 = nil
	d.EncATA = nil
	return d, nil
}

// fillPubkeyStrs materializes Base58 strings for all global pubkeys in parallel into d.PKStrArena.
func (d *GlobalDict) fillPubkeyStrs(workers int) {
	total := len(d.Pubkeys)
	if total == 0 {
		return
	}
	if len(d.PubkeyStrs) != total {
		d.PubkeyStrs = make([]string, total)
	}
	if len(d.PKStrArena) < total*44 {
		d.PKStrArena = make([]byte, total*44)
	}
	runPar(total, workers, func(s, e int) {
		for i := s; i < e; i++ {
			off := i * 44
			enc := AppendEncodeBase58(d.PKStrArena[off:off:off+44], d.Pubkeys[i][:])
			d.PubkeyStrs[i] = unsafeBytesToString(enc)
		}
	})
}

// =============================================================================
// SECTION 5: SIGNATURES S4 (4-BIT BYTE[63] NIBBLE PACKING, PARALLEL W=1..32)
// =============================================================================

func forEachNonFBTx(a *StripeArena, fn func(tx *CompactTx)) {
	for bi := range a.Blocks {
		blk := &a.Blocks[bi]
		if blk.HasFallback {
			continue
		}
		for ti := blk.TxStart; ti < blk.TxStart+blk.TxCount; ti++ {
			if tx := &a.Txs[ti]; tx.Flags&TxFlagRawFallback == 0 {
				fn(tx)
			}
		}
	}
}

func EncodeSignatures(arenas []*StripeArena, workers int) []byte {
	nArenas := len(arenas)
	arenaStart := make([]int, nArenas)
	nSigs := 0
	for ai, a := range arenas {
		arenaStart[ai] = nSigs
		forEachNonFBTx(a, func(tx *CompactTx) { nSigs += int(tx.SigCount) })
	}
	if nSigs == 0 {
		return nil
	}

	wHdr := NewByteWriter(16)
	wHdr.WriteUvarint(uint64(nSigs))
	nib4Len, raw63Len := (nSigs+1)/2, nSigs*63

	// Pre-compute exact PackSubStreams header for the 99.9999% fast path (nEsc == 0, len(wEsc) == 1)
	// so we allocate the final output buffer ONCE and single-copy each 63B signature directly into place.
	hdrPrefix := NewByteWriter(48)
	for _, v := range [5]int{4, len(wHdr.Buf), nib4Len, 1, raw63Len} {
		hdrPrefix.WriteUvarint(uint64(v))
	}
	hdrOff := len(hdrPrefix.Buf)
	nib4Off := hdrOff + len(wHdr.Buf)
	escOff := nib4Off + nib4Len
	raw63Off := escOff + 1

	out := make([]byte, raw63Off+raw63Len)
	raw63 := out[raw63Off:]
	b63 := make([]byte, nSigs)
	arenaEsc := make([]bool, nArenas)

	runPar(nArenas, workers, func(s, e int) {
		for ai := s; ai < e; ai++ {
			a, gIdx, hasEsc := arenas[ai], arenaStart[ai], false
			forEachNonFBTx(a, func(tx *CompactTx) {
				for _, sig := range a.Sigs[tx.SigStart : tx.SigStart+uint32(tx.SigCount)] {
					copy(raw63[gIdx*63:gIdx*63+63], sig[:63])
					b63[gIdx] = sig[63]
					if sig[63] >= 16 {
						hasEsc = true
					}
					gIdx++
				}
			})
			arenaEsc[ai] = hasEsc
		}
	})

	nib4 := out[nib4Off : nib4Off+nib4Len]
	for p := 0; p < nSigs/2; p++ {
		nib4[p] = (b63[p*2] & 0x0F) | ((b63[p*2+1] & 0x0F) << 4)
	}
	if nSigs&1 != 0 {
		nib4[nSigs/2] = b63[nSigs-1] & 0x0F
	}
	if !slices.Contains(arenaEsc, true) {
		copy(out[0:hdrOff], hdrPrefix.Buf)
		copy(out[hdrOff:nib4Off], wHdr.Buf)
		out[escOff] = 0
		return out
	}

	wEsc := NewByteWriter(32)
	nEsc := 0
	for _, b := range b63 {
		if b >= 16 {
			nEsc++
		}
	}
	wEsc.WriteUvarint(uint64(nEsc))
	for i, b := range b63 {
		if b >= 16 {
			wEsc.WriteUvarint(uint64(i))
			wEsc.PutByte(b)
		}
	}
	return PackSubStreams(wHdr.Buf, nib4, wEsc.Buf, raw63)
}

func DecodeSignatures(data []byte, workers int) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	subs, err := UnpackSubStreams(data, 4)
	if err != nil {
		return nil, err
	}
	rH := newBinScanner(subs[0])
	nSigs := int(rH.uvarint())
	if rH.err != nil {
		return nil, rH.err
	}
	if nSigs == 0 {
		return nil, nil
	}
	nib4, raw63 := subs[1], subs[3]
	if len(nib4) != (nSigs+1)/2 || len(raw63) != nSigs*63 {
		return nil, fmt.Errorf("solpack: sig size mismatch (nSigs=%d nib4=%d raw63=%d)", nSigs, len(nib4), len(raw63))
	}
	out := make([]byte, nSigs*64)
	if nPairs := nSigs / 2; nPairs > 0 {
		runPar(nPairs, workers, func(s, e int) {
			for p := s; p < e; p++ {
				i0, i1, nb := p*2, p*2+1, nib4[p]
				copy(out[i0*64:i0*64+63], raw63[i0*63:i0*63+63])
				out[i0*64+63] = nb & 0x0F
				copy(out[i1*64:i1*64+63], raw63[i1*63:i1*63+63])
				out[i1*64+63] = nb >> 4
			}
		})
	}
	if nSigs&1 != 0 {
		last := nSigs - 1
		copy(out[last*64:last*64+63], raw63[last*63:last*63+63])
		out[last*64+63] = nib4[nSigs/2] & 0x0F
	}
	rEsc := newBinScanner(subs[2])
	nEsc := rEsc.uvarint()
	for i := uint64(0); i < nEsc && rEsc.err == nil; i++ {
		idx, v := rEsc.uvarint(), rEsc.u8()
		if rEsc.err == nil {
			if int(idx) >= nSigs {
				return nil, fmt.Errorf("solpack: sig escape idx %d >= %d", idx, nSigs)
			}
			out[int(idx)*64+63] = v
		}
	}
	if rEsc.err != nil {
		return nil, rEsc.err
	}
	return out, nil
}
