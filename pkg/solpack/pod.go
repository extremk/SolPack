package solpack

import (
	"fmt"
	"runtime"
	"sync"
	"unsafe"
)

const (
	MagicHeader    = "SLPK"
	FormatVersion  = uint16(11)
	MaxWorkers     = 32
	InvalidGID     = ^uint32(0)
	InvalidLocalPK = ^uint32(0)
)

// =============================================================================
// 1. SECTION DIRECTORY (12 CHRONOLOGICAL SECTIONS, ZERO K5 / ZERO SUPERTX)
// =============================================================================

type SectionID uint8

const (
	SecFraming             SectionID = 1  // Top-level JSON framing + raw block/tx/aux fallbacks
	SecBlockHeaders        SectionID = 2  // Delta-coded block headers
	SecBlockhashes         SectionID = 3  // Plain raw 32B unique blockhashes
	SecPubkeyDict          SectionID = 4  // Rev32Rice Base + Top-16 PDA1 + Explicit ATA
	SecSignatures          SectionID = 5  // S4 nibble-packed byte[63] signatures
	SecTxMetaAndAccounts   SectionID = 6  // TxFlags, AKFlags, TxConfig, LUTs+Cache, StaticAKs, Fee/CU/Cost/RBH
	SecSolBalances         SectionID = 7  // Chronological stateful SOL balances
	SecTokenBalances       SectionID = 8  // Chronological stateful Token balances
	SecParsedInstrs        SectionID = 9  // InstrLayout (top+inner+ATA4-fold) + Top-13 ParsedInstrs + GenericJSON
	SecRawInstrAccounts    SectionID = 10 // ProgGID-grouped RawInstrAccounts (Const/AK0 + TupleDict)
	SecRawInstrData        SectionID = 11 // Lean RawInstrData (CB2 + SpanDedup + VecUnroll + Greedy6 + SelBT)
	SecReturnDataAndKeyOrd SectionID = 12 // Simple ReturnData + compact key-order permutation streams
)

const maxSectionID = 13

var CanonicalSectionOrder = []SectionID{
	SecFraming,
	SecBlockHeaders,
	SecBlockhashes,
	SecPubkeyDict,
	SecTxMetaAndAccounts,
	SecSolBalances,
	SecTokenBalances,
	SecParsedInstrs,
	SecRawInstrAccounts,
	SecRawInstrData,
	SecReturnDataAndKeyOrd,
	SecSignatures,
}

func (id SectionID) Name() string {
	switch id {
	case SecFraming:
		return "framing"
	case SecBlockHeaders:
		return "block_headers"
	case SecBlockhashes:
		return "blockhashes"
	case SecPubkeyDict:
		return "pubkey_dict"
	case SecSignatures:
		return "signatures"
	case SecTxMetaAndAccounts:
		return "tx_meta_accounts"
	case SecSolBalances:
		return "sol_balances"
	case SecTokenBalances:
		return "token_balances"
	case SecParsedInstrs:
		return "parsed_instrs"
	case SecRawInstrAccounts:
		return "raw_instr_accounts"
	case SecRawInstrData:
		return "raw_instr_data"
	case SecReturnDataAndKeyOrd:
		return "returndata_keyorder"
	default:
		return fmt.Sprintf("unknown_%d", int(id))
	}
}

type SectionInfo struct {
	ID     SectionID
	Name   string
	Offset int
	Data   []byte
}

type ContainerInfo struct {
	Version      uint16
	Flags        uint16
	NumBlocks    uint32
	NumTxs       uint32
	OrigJSONSize uint64
	HeaderSize   int
	Sections     []SectionInfo
}

type Options struct {
	Workers int // 0 => min(runtime.NumCPU(), 32); always capped at 32
}

func resolveWorkers(w int) int {
	if w <= 0 {
		w = runtime.NumCPU()
	}
	if w > MaxWorkers {
		w = MaxWorkers
	}
	if w < 1 {
		w = 1
	}
	return w
}

func runPar(n, workers int, fn func(s, e int)) {
	if n <= 0 {
		return
	}
	w := resolveWorkers(workers)
	if w > n {
		w = n
	}
	if w <= 1 {
		fn(0, n)
		return
	}
	chunk := (n + w - 1) / w
	var wg sync.WaitGroup
	for i := 0; i < w; i++ {
		lo := i * chunk
		if lo >= n {
			break
		}
		hi := lo + chunk
		if hi > n {
			hi = n
		}
		wg.Add(1)
		go func(s, e int) {
			defer wg.Done()
			fn(s, e)
		}(lo, hi)
	}
	wg.Wait()
}

func unsafeBytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(&b[0], len(b))
}

// =============================================================================
// 2. WELL-KNOWN SOLANA PROGRAM & MINT CONSTANTS
// =============================================================================

const (
	StrTokenProgram            = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	StrToken2022Program        = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"
	StrSystemProgram           = "11111111111111111111111111111111"
	StrATAProgram              = "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL"
	StrMemoV2Program           = "MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr"
	StrMemoV1Program           = "Memo1UhkJRfHyvLMcVucJwxXeuD728EqVDDwQDxFMNo"
	StrMemoV4Program           = "Memo4c2pN8afCj432Lb7RMVKi9PbQnnW7ewFFaV3oAH"
	StrALTProgram              = "AddressLookupTab1e1111111111111111111111111"
	StrStakeProgram            = "Stake11111111111111111111111111111111111111"
	StrBPFUpgradableProgram    = "BPFLoaderUpgradeab1e11111111111111111111111"
	StrRecentBlockhashesSysvar = "SysvarRecentB1ockHashes11111111111111111111"
	StrComputeBudgetProgram    = "ComputeBudget111111111111111111111111111111"
	StrWSOLMint                = "So11111111111111111111111111111111111111112"
	StrUSDCMint                = "EPjFWdd5AufqSSqeM2qN1xzybapC8G4wEGGkZwyTDt1v"
)

var (
	PKTokenProgram            [32]byte
	PKToken2022Program        [32]byte
	PKSystemProgram           [32]byte
	PKATAProgram              [32]byte
	PKMemoV2Program           [32]byte
	PKMemoV1Program           [32]byte
	PKMemoV4Program           [32]byte
	PKALTProgram              [32]byte
	PKStakeProgram            [32]byte
	PKBPFUpgradableProgram    [32]byte
	PKRecentBlockhashesSysvar [32]byte
	PKComputeBudgetProgram    [32]byte
	PKWSOLMint                [32]byte
	PKUSDCMint                [32]byte

	DefaultProgramNameByPK map[[32]byte]string
)

func init() {
	mustPK := func(s string) [32]byte {
		pk, ok := DecodeBase5832([]byte(s))
		if !ok {
			panic("invalid well-known pubkey: " + s)
		}
		return pk
	}
	PKTokenProgram = mustPK(StrTokenProgram)
	PKToken2022Program = mustPK(StrToken2022Program)
	PKSystemProgram = mustPK(StrSystemProgram)
	PKATAProgram = mustPK(StrATAProgram)
	PKMemoV2Program = mustPK(StrMemoV2Program)
	PKMemoV1Program = mustPK(StrMemoV1Program)
	PKMemoV4Program = mustPK(StrMemoV4Program)
	PKALTProgram = mustPK(StrALTProgram)
	PKStakeProgram = mustPK(StrStakeProgram)
	PKBPFUpgradableProgram = mustPK(StrBPFUpgradableProgram)
	PKRecentBlockhashesSysvar = mustPK(StrRecentBlockhashesSysvar)
	PKComputeBudgetProgram = mustPK(StrComputeBudgetProgram)
	PKWSOLMint = mustPK(StrWSOLMint)
	PKUSDCMint = mustPK(StrUSDCMint)

	DefaultProgramNameByPK = map[[32]byte]string{
		PKTokenProgram:         "spl-token",
		PKToken2022Program:     "spl-token",
		PKSystemProgram:        "system",
		PKATAProgram:           "spl-associated-token-account",
		PKMemoV2Program:        "spl-memo",
		PKMemoV1Program:        "spl-memo",
		PKMemoV4Program:        "spl-memo",
		PKALTProgram:           "address-lookup-table",
		PKStakeProgram:         "stake",
		PKBPFUpgradableProgram: "bpf-upgradeable-loader",
	}
}

func DefaultProgramNameFast(pid string) string {
	switch pid {
	case StrTokenProgram, StrToken2022Program:
		return "spl-token"
	case StrSystemProgram:
		return "system"
	case StrATAProgram:
		return "spl-associated-token-account"
	case StrMemoV2Program, StrMemoV1Program, StrMemoV4Program:
		return "spl-memo"
	case StrALTProgram:
		return "address-lookup-table"
	case StrStakeProgram:
		return "stake"
	case StrBPFUpgradableProgram:
		return "bpf-upgradeable-loader"
	default:
		return ""
	}
}

// =============================================================================
// 3. PARSED INSTRUCTION TAGS (TOP-12 HANDLERS + PTATACreate + PTGeneric)
// =============================================================================

type ParsedTag uint8

const (
	PTGeneric               ParsedTag = 0
	PTTransferChecked       ParsedTag = 1  // spl-token:transferChecked  [authority, destination, mint, source] + U64A(amt) + Decimals
	PTATACreateIdempotent   ParsedTag = 2  // spl-ata:createIdempotent   [account, mint, source, systemProgram, tokenProgram, wallet]
	PTCloseAccount          ParsedTag = 3  // spl-token:closeAccount     [account, destination, owner]
	PTInitAccount3          ParsedTag = 4  // spl-token:initializeAccount3 [account, mint, owner]
	PTSysCreateAccount      ParsedTag = 5  // system:createAccount       [newAccount, owner, source] + U64A(lamports) + U64B(space)
	PTSysTransfer           ParsedTag = 6  // system:transfer            [destination, source] + U64A(lamports)
	PTGetAccountDataSizeExt ParsedTag = 7  // spl-token:getAccountDataSize [mint] + ExtTypes
	PTInitImmutableOwner    ParsedTag = 8  // spl-token:initializeImmutableOwner [account]
	PTBurn                  ParsedTag = 9  // spl-token:burn             [account, authority, mint] + U64A(amt)
	PTTransfer              ParsedTag = 10 // spl-token:transfer         [authority, destination, source] + U64A(amt)
	PTSyncNative            ParsedTag = 11 // spl-token:syncNative       [account]
	PTMemoString            ParsedTag = 12 // spl-memo:<string>          DataOff/DataLen in RawBytes
	PTATACreate             ParsedTag = 13 // spl-ata:create             [account, mint, source, systemProgram, tokenProgram, wallet]
)

// InstrWireDataSize returns the canonical Solana wire data length of a top-level
// instruction for exact TransactionCost data_bytes_cost (totalBytes / 4) prediction.
func InstrWireDataSize(ins *CompactInstr) int {
	if ins.Flags&InstrFlagIsParsed == 0 {
		if ins.Flags&InstrFlagRawIsRaw != 0 {
			return 0
		}
		return int(ins.DataLen)
	}
	switch ins.Tag {
	case PTTransferChecked:
		return 10
	case PTATACreateIdempotent:
		return 1
	case PTATACreate:
		return 0
	case PTCloseAccount, PTInitImmutableOwner, PTSyncNative:
		return 1
	case PTInitAccount3:
		return 33
	case PTSysCreateAccount:
		return 52
	case PTSysTransfer:
		return 12
	case PTTransfer, PTBurn:
		return 9
	case PTMemoString:
		return int(ins.DataLen)
	default:
		return 0
	}
}

// =============================================================================
// 4. BIT FLAGS & FRAMING
// =============================================================================

type Framing struct {
	Prefix     []byte
	UniformSep bool
	Sep        []byte
	Seps       [][]byte
	Suffix     []byte
}

// AccountKey 3-bit state flags.
const (
	AKTxSignerWritable     uint8 = 0
	AKTxSignerReadonly     uint8 = 1
	AKTxNonSignerWritable  uint8 = 2
	AKTxNonSignerReadonly  uint8 = 3
	AKLUTNonSignerWritable uint8 = 4
	AKLUTNonSignerReadonly uint8 = 5
	AKLUTSignerWritable    uint8 = 6
	AKLUTSignerReadonly    uint8 = 7
)

func IsAccountKeyRO(fl uint8) bool {
	return fl == AKTxSignerReadonly || fl == AKTxNonSignerReadonly || fl == AKLUTNonSignerReadonly || fl == AKLUTSignerReadonly
}

func IsAccountKeyWritable(fl uint8) bool {
	return !IsAccountKeyRO(fl)
}

// StackHeightMode values (stored in bits 3..4 of CompactInstr.Flags).
const (
	SHInt     uint8 = 0
	SHNull    uint8 = 1
	SHOmitted uint8 = 2
)

// CompactInstr.Flags bits.
const (
	InstrFlagIsParsed   uint8 = 1 << 0
	InstrFlagRawIsRaw   uint8 = 1 << 1
	InstrFlagProgramOvr uint8 = 1 << 2
	InstrSHModeShift    uint8 = 3 // 2 bits: (Flags >> 3) & 3
	InstrSHModeMask     uint8 = 3 << 3
)

func (ins *CompactInstr) IsParsed() bool   { return ins.Flags&InstrFlagIsParsed != 0 }
func (ins *CompactInstr) RawIsRaw() bool   { return ins.Flags&InstrFlagRawIsRaw != 0 }
func (ins *CompactInstr) ProgramOvr() bool { return ins.Flags&InstrFlagProgramOvr != 0 }
func (ins *CompactInstr) SHMode() uint8    { return (ins.Flags >> InstrSHModeShift) & 3 }
func (ins *CompactInstr) SetSHMode(m uint8) {
	ins.Flags = (ins.Flags &^ InstrSHModeMask) | ((m & 3) << InstrSHModeShift)
}

// CompactTx.VersionKind values.
const (
	VerLegacy uint8 = 0 // "legacy"
	Ver0      uint8 = 1 // 0
	Ver1      uint8 = 2 // 1
	VerCustom uint8 = 3 // verbatim raw in TxAuxRaw.VersionOff/Len
)

// CompactTx.Flags bits.
const (
	TxFlagRawFallback    uint16 = 1 << 0
	TxFlagHasATLs        uint16 = 1 << 1
	TxFlagHasTxCfg       uint16 = 1 << 2
	TxFlagHasReturnData  uint16 = 1 << 3
	TxFlagRetDataRaw     uint16 = 1 << 4
	TxFlagErrIsNull      uint16 = 1 << 5
	TxFlagStatusIsOkNull uint16 = 1 << 6
	TxFlagRewardsIsNull  uint16 = 1 << 7
	TxFlagTBUnunified    uint16 = 1 << 8
	TxFlagHasAuxRaw      uint16 = 1 << 9
)

// CompactTB.Flags bits.
const (
	TBFlagRawFallback uint8 = 1 << 0
	TBFlagNoProgramID uint8 = 1 << 1
)

// CompactTxConfig.NullMask bits (bits 0..3 = null, bit 4 = raw fallback).
const (
	TxCfgNullCU      uint8 = 1 << 0
	TxCfgNullHeap    uint8 = 1 << 1
	TxCfgNullLoaded  uint8 = 1 << 2
	TxCfgNullPrio    uint8 = 1 << 3
	TxCfgRawFallback uint8 = 1 << 4
)

// =============================================================================
// 5. ZERO-POINTER FLAT POD STRUCTS (`noscan` — 0ms Go GC Scan!)
// =============================================================================

type CompactBlock struct {
	BlockHeight            uint64
	BlockNumber            uint64
	BlockTime              int64
	ParentSlot             uint64
	NumRewardPartitions    uint64
	Blockhash              [32]byte // encode only
	PreviousBlockhash      [32]byte // encode only
	BlockhashID            uint32   // decode only
	PrevBlockhashID        uint32   // decode only
	TxStart                uint32
	TxCount                uint32
	RawFallbackOff         uint32
	RawFallbackLen         uint32
	Order                  uint16 // 7-key order code (0=sorted, 1..7=Go-map cyclic rot, 8..=Lehmer rank)
	HasFallback            bool
	HasNumRewardPartitions bool
	NumRewardPartitionsPos uint8 // 0..7 insertion index among the 8 top-level keys when HasNumRewardPartitions
}

type CompactTx struct {
	Fee                  uint64
	ComputeUnitsConsumed uint64
	CostUnits            uint64
	RecentBlockhash      [32]byte // encode only
	RecentBlockhashID    uint32   // decode only (index into bhStrs)

	SigStart    uint32
	AKStart     uint32
	BalStart    uint32
	ATLStart    uint32
	PreTBStart  uint32
	PostTBStart uint32
	TopInsStart uint32
	InGrpStart  uint32

	RetDataProg uint32 // localPK on encode, globalGID on decode
	RetDataOff  uint32
	RetDataLen  uint32

	RawFallbackOff uint32
	RawFallbackLen uint32

	TxCfgIdx   uint32
	AuxRawIdx  uint32
	MetaEscIdx uint32 // index into MetaEsc when MetaOrder[2] == 0xFE

	SigCount    uint16
	AKCount     uint16
	ATLCount    uint16
	PreTBCount  uint16
	PostTBCount uint16
	TopInsCount uint16
	InGrpCount  uint16
	Flags       uint16

	VersionKind uint8
	TxOrder     uint8   // {meta, transaction, version}
	TrOrder     uint8   // {message, signatures}
	MsgOrder    uint8   // {accountKeys, [addressTableLookups], instructions, recentBlockhash, [transactionConfig]}
	RDOrder     uint8   // {data, programId}
	MetaOrder   [3]byte // [0,0,0]=sorted; bit7 on [2]=2-bucket Go-map; [2]=0xFE => MetaEsc
}

// CompactTxAuxRaw stores rare non-standard raw slices (version/err/status/rewards) in RawBytes.
type CompactTxAuxRaw struct {
	VersionOff uint32
	VersionLen uint32
	ErrOff     uint32
	ErrLen     uint32
	StatusOff  uint32
	StatusLen  uint32
	RewardsOff uint32
	RewardsLen uint32
}

// CompactTxConfig stores Solana v1 message.transactionConfig fields.
type CompactTxConfig struct {
	ComputeUnitLimit            uint64
	HeapSize                    uint64
	LoadedAccountsDataSizeLimit uint64
	PriorityFee                 uint64
	RawOff                      uint32
	RawLen                      uint32
	NullMask                    uint8
	Order                       uint8 // {computeUnitLimit, heapSize, loadedAccountsDataSizeLimit, priorityFee}
	_pad                        [2]byte
}

type CompactAK struct {
	PK    uint32 // localPK on encode, globalGID on decode
	Flags uint8  // AK* 0..7
	Order uint8  // {pubkey, signer, source, writable}
	_pad  [2]byte
}

type CompactATL struct {
	AccountKeyPK uint32 // localPK on encode, globalGID on decode
	ROStart      uint32
	WOStart      uint32
	ROLen        uint16
	WOLen        uint16
	Order        uint8 // {accountKey, readonlyIndexes, writableIndexes}
	_pad         [3]byte
}

type CompactTB struct {
	Amount       uint64
	AccountIndex uint32
	MintPK       uint32 // localPK on encode, globalGID on decode
	OwnerPK      uint32 // localPK on encode, globalGID on decode
	ProgPK       uint32 // localPK on encode, globalGID on decode
	RawOff       uint32
	RawLen       uint32
	Decimals     uint8
	Flags        uint8
	TBOrder      uint8 // {accountIndex, mint, owner, [programId], uiTokenAmount}
	UITOrder     uint8 // {amount, decimals, uiAmount, uiAmountString}
}

type CompactInstr struct {
	ProgPK      uint32 // localPK on encode, globalGID on decode
	DataOff     uint32 // into RawBytes (raw data / memo / generic JSON)
	DataLen     uint32
	AuxStart    uint32 // raw: into RawAccPKs; parsed: index into ParsedPayloads
	AuxCount    uint16 // raw: account count; parsed: unused
	StackHeight uint16
	Tag         ParsedTag
	Flags       uint8
	IxOrder     uint8 // {accounts, data, programId, [stackHeight]} or {parsed, program, programId, [stackHeight]}
	_pad        uint8
}

type CompactParsedPayload struct {
	U64A        uint64    // amount / lamports
	U64B        uint64    // space
	Pubkeys     [6]uint32 // localPK on encode, globalGID on decode
	ExtStart    uint32    // PTGetAccountDataSizeExt: start in ExtSpanOffs; ProgramOvr: off in RawBytes
	ExtCount    uint16    // PTGetAccountDataSizeExt: count; ProgramOvr: len in RawBytes
	InfoOrder   uint16    // parsed.info key-order code (0=sorted, 1..k=cyclic, k+1..=Lehmer)
	Decimals    uint8     // PTTransferChecked tokenAmount.decimals
	ParsedOrder uint8     // {"info", "type"} order
	UITOrder    uint8     // PTTransferChecked tokenAmount key order
	_pad        byte
}

type CompactExtSpan struct {
	Off uint32
	Len uint32
}

type CompactInnerGrp struct {
	TopIndex uint32
	InsStart uint32
	InsCount uint16
	Order    uint8 // {index, instructions}
	_pad     byte
}

// =============================================================================
// 6. STRIPE ARENA (ENCODE) & DECODED ARCHIVE (DECODE)
// =============================================================================

// StripeArena holds all parsed blocks for one worker stripe in flat zero-pointer POD slices.
type StripeArena struct {
	Blocks         []CompactBlock
	Txs            []CompactTx
	TxConfigs      []CompactTxConfig
	TxAuxRaw       []CompactTxAuxRaw
	Sigs           [][64]byte
	AKs            []CompactAK
	PreBals        []uint64
	PostBals       []uint64
	ATLs           []CompactATL
	ATLU8s         []uint8
	TBs            []CompactTB
	Instrs         []CompactInstr
	ParsedPayloads []CompactParsedPayload
	ExtSpans       []CompactExtSpan
	InGrps         []CompactInnerGrp
	RawAccPKs      []uint32
	RawBytes       []byte
	MetaEsc        [][12]uint8 // exact key-index permutation when tx.MetaOrder[2] == 0xFE

	// Per-stripe pubkey intern table + occurrence counts + extra blockhash counts
	LocalPKs   [][32]byte
	LocalPKCnt []uint32
	ExtraBHs   [][32]byte // unique recentBlockhashes seen in this stripe
}

// DecodedArchive holds all decoded blocks in flat zero-pointer POD slices (~287 MiB live, 0 GC scan).
type DecodedArchive struct {
	Blocks         []CompactBlock
	Txs            []CompactTx
	TxConfigs      []CompactTxConfig
	TxAuxRaw       []CompactTxAuxRaw
	Sigs           []byte // contiguous nSigs*64 raw bytes from SecSignatures
	AKs            []CompactAK
	PreBals        []uint64
	PostBals       []uint64
	ATLs           []CompactATL
	ATLU8s         []uint8
	TBs            []CompactTB
	Instrs         []CompactInstr
	ParsedPayloads []CompactParsedPayload
	ExtSpans       []CompactExtSpan
	InGrps         []CompactInnerGrp
	RawAccGIDs     []uint32
	RawBytes       []byte
	MetaEsc        [][12]uint8

	// Flat string slices (single arena backing bytes) for rendering
	BHStrs []string
	PKStrs []string
}

// =============================================================================
// 7. GLOBAL DICTIONARY & CROSS-SECTION INTERFACES
// =============================================================================

// GlobalDict holds the global Pubkey & Blockhash dictionaries shared across all 12 sections.
type GlobalDict struct {
	Pubkeys    [][32]byte
	PubkeyID   map[[32]byte]uint32
	PubkeyStrs []string // populated during Decode (flat byte arena)
	PKStrArena []byte   // keeps PubkeyStrs backing memory alive

	Blockhashes  [][32]byte
	BlockhashID  map[[32]byte]uint32
	BlockToBHIdx map[[32]byte]uint32
	ExtBHID      map[[32]byte]uint32
	NumBlockBH   uint32

	// Well-known GIDs (InvalidGID if absent)
	WSOLGID          uint32
	USDCGID          uint32
	SystemProgGID    uint32
	TokenProgGID     uint32
	Token2022ProgGID uint32
	ComputeBudgetGID uint32
	RecentBHGID      uint32

	// Dense O(1) derived ATA & PDA1 lookups (populated in section_dict.go)
	ATAInfo     []ATAInfoEntry
	ATAByTriple map[ATATripleKey]uint32
	PDA1Info    []PDA1InfoEntry
	PDA1ByKey   map[PDA1SeedKey]uint32

	// Internal encode payload fields (populated by BuildGlobalDict, consumed by EncodePubkeyDict)
	EncBasePKs [][32]byte
	EncPDA1    []PDA1EncRow
	EncATA     []ATAEncRow
}

type ATAInfoEntry struct {
	OwnerGID uint32
	MintGID  uint32
	ProgBit  uint8
}

type ATATripleKey struct {
	OwnerGID uint32
	MintGID  uint32
	ProgBit  uint8
}

type PDA1InfoEntry struct {
	SeedGID uint32
	Rule    uint8
}

type PDA1SeedKey struct {
	SeedGID uint32
	Rule    uint8
}

type PDA1EncRow struct {
	SeedGID uint32
	Rule    uint8
	Bump    uint8
}

type ATAEncRow struct {
	MintGID  uint32
	OwnerGID uint32
	ProgBit  uint8
	Bump     uint8
}

func (d *GlobalDict) LookupATA(gid uint32) (ownerGID, mintGID uint32, progBit uint8, ok bool) {
	if d == nil || int(gid) >= len(d.ATAInfo) {
		return 0, 0, 0, false
	}
	e := d.ATAInfo[gid]
	if e.OwnerGID == InvalidGID {
		return 0, 0, 0, false
	}
	return e.OwnerGID, e.MintGID, e.ProgBit, true
}

func (d *GlobalDict) LookupATAByTriple(ownerGID, mintGID uint32, progBit uint8) (uint32, bool) {
	if d == nil || d.ATAByTriple == nil {
		return 0, false
	}
	g, ok := d.ATAByTriple[ATATripleKey{OwnerGID: ownerGID, MintGID: mintGID, ProgBit: progBit}]
	return g, ok
}

func (d *GlobalDict) LookupPDA1(gid uint32) (rule uint8, seedGID uint32, ok bool) {
	if d == nil || int(gid) >= len(d.PDA1Info) {
		return 0, 0, false
	}
	e := d.PDA1Info[gid]
	if e.SeedGID == InvalidGID {
		return 0, 0, false
	}
	return e.Rule, e.SeedGID, true
}

func (d *GlobalDict) LookupPDA1ByRuleSeed(rule uint8, seedGID uint32) (uint32, bool) {
	if d == nil || d.PDA1ByKey == nil {
		return 0, false
	}
	g, ok := d.PDA1ByKey[PDA1SeedKey{Rule: rule, SeedGID: seedGID}]
	return g, ok
}

// TxDecodeMetaInfo carries deferred fee/cost prediction fields across Decode stages.
type TxDecodeMetaInfo struct {
	FeeResid     int64
	CostEncoded  int64
	FeeExactPred bool
	CostNonMod8  bool
	HasTB        bool
}

// =============================================================================
// 8. ZERO-ALLOC KEY-ORDER PERMUTATION CODEC (ASCII-SORTED + GO-MAP + LEHMER)
// =============================================================================
//
// Convention for every k-key object (k <= 7):
//   - Canonical field indices are 0..k-1 in ASCII-sorted key order.
//   - goBase[0..k-1] is the empirical Go-map insertion order of those same indices.
//   - Code 0       : ASCII-sorted [0, 1, ..., k-1] (0 bytes entropy on sorted JSON!)
//   - Code 1..k    : Cyclic rotation r = code-1 of goBase: goBase[(r+i)%k]
//   - Code k+1..   : Lehmer rank (0..k!-1) for any other permutation (100% lossless!)
//     For k <= 5 (k! <= 120), k + 1 + 119 <= 125 fits in a single uint8!
//     For k == 6,7 (k! <= 5040), fits in uint16!

var (
	// Block (7 keys, ASCII: 0:blockHeight 1:blockNumber 2:blockTime 3:blockhash 4:parentSlot 5:previousBlockhash 6:transactions)
	GoBaseBlock = []uint8{2, 0, 1, 5, 3, 4, 6}
	// Tx (3 keys, ASCII: 0:meta 1:transaction 2:version)
	GoBaseTx = []uint8{1, 0, 2}
	// Transaction (2 keys, ASCII: 0:message 1:signatures)
	GoBaseTr = []uint8{1, 0}
	// Message 3 keys (ASCII: 0:accountKeys 1:instructions 2:recentBlockhash)
	GoBaseMsg3 = []uint8{0, 2, 1}
	// Message 4 keys + ATL (ASCII: 0:accountKeys 1:addressTableLookups 2:instructions 3:recentBlockhash)
	GoBaseMsg4ATL = []uint8{0, 3, 2, 1}
	// Message 4 keys + TxCfg (ASCII: 0:accountKeys 1:instructions 2:recentBlockhash 3:transactionConfig)
	GoBaseMsg4Cfg = []uint8{0, 2, 1, 3}
	// Message 5 keys (ASCII: 0:accountKeys 1:addressTableLookups 2:instructions 3:recentBlockhash 4:transactionConfig)
	GoBaseMsg5 = []uint8{0, 3, 2, 1, 4}
	// AccountKey (4 keys, ASCII: 0:pubkey 1:signer 2:source 3:writable)
	GoBaseAK = []uint8{0, 3, 1, 2}
	// RawInstr 4 keys (ASCII: 0:accounts 1:data 2:programId 3:stackHeight)
	GoBaseIxRaw4 = []uint8{2, 0, 1, 3}
	// RawInstr 3 keys (ASCII: 0:accounts 1:data 2:programId)
	GoBaseIxRaw3 = []uint8{2, 0, 1}
	// ParsedInstr 4 keys (ASCII: 0:parsed 1:program 2:programId 3:stackHeight)
	GoBaseIxPar4 = []uint8{1, 2, 0, 3}
	// ParsedInstr 3 keys (ASCII: 0:parsed 1:program 2:programId)
	GoBaseIxPar3 = []uint8{1, 2, 0}
	// InnerGroup (2 keys, ASCII: 0:index 1:instructions)
	GoBaseInnerG = []uint8{0, 1}
	// TokenBalance 5 keys (ASCII: 0:accountIndex 1:mint 2:owner 3:programId 4:uiTokenAmount)
	GoBaseTB5 = []uint8{0, 1, 4, 2, 3}
	// TokenBalance 4 keys (ASCII: 0:accountIndex 1:mint 2:owner 3:uiTokenAmount)
	GoBaseTB4 = []uint8{0, 1, 3, 2}
	// UiTokenAmount (4 keys, ASCII: 0:amount 1:decimals 2:uiAmount 3:uiAmountString)
	GoBaseUIT = []uint8{2, 1, 0, 3}
	// ATL (3 keys, ASCII: 0:accountKey 1:readonlyIndexes 2:writableIndexes)
	GoBaseATL = []uint8{0, 2, 1}
	// ReturnData (2 keys, ASCII: 0:data 1:programId)
	GoBaseRD = []uint8{1, 0}
	// TransactionConfig (4 keys, ASCII: 0:computeUnitLimit 1:heapSize 2:loadedAccountsDataSizeLimit 3:priorityFee)
	GoBaseTxCfg = []uint8{3, 0, 2, 1}
	// Parsed wrapper (2 keys, ASCII: 0:info 1:type)
	GoBaseParsed = []uint8{0, 1}
	// Meta (12 keys, ASCII: 0:computeUnitsConsumed 1:costUnits 2:err 3:fee 4:innerInstructions
	//   5:postBalances 6:postTokenBalances 7:preBalances 8:preTokenBalances 9:returnData 10:rewards 11:status)
	// Go-map order indices into ASCII 0..11:
	GoBaseMeta12 = [12]uint8{2, 11, 3, 7, 5, 4, 8, 6, 10, 0, 1, 9}
	// Inverse map: asciiIdx -> pos in GoBaseMeta12
	MetaASCIIToGoPos = [12]uint8{9, 10, 0, 2, 5, 4, 7, 3, 6, 11, 8, 1}
)

var factTable = [8]uint16{1, 1, 2, 6, 24, 120, 720, 5040}

func lehmerEncode(perm []uint8) uint16 {
	n := len(perm)
	var rank uint16
	for i := 0; i < n; i++ {
		smaller := uint16(0)
		pi := perm[i]
		for j := i + 1; j < n; j++ {
			if perm[j] < pi {
				smaller++
			}
		}
		rank += smaller * factTable[n-1-i]
	}
	return rank
}

func lehmerDecode(rank uint16, n int, out []uint8) {
	var avail [8]uint8
	for i := 0; i < n; i++ {
		avail[i] = uint8(i)
	}
	rem := n
	for i := 0; i < n; i++ {
		f := factTable[n-1-i]
		idx := int(rank / f)
		rank %= f
		out[i] = avail[idx]
		rem--
		for j := idx; j < rem; j++ {
			avail[j] = avail[j+1]
		}
	}
}

// EncodeKeyOrder encodes any permutation of 0..k-1 (k <= 7) into a compact uint16 code.
// For k <= 5, the return value always fits in uint8 (<= 125).
func EncodeKeyOrder(perm []uint8, goBase []uint8) uint16 {
	k := len(perm)
	if k <= 1 {
		return 0
	}
	// Check ASCII-sorted identity first -> 0
	isIdent := true
	for i := 0; i < k; i++ {
		if perm[i] != uint8(i) {
			isIdent = false
			break
		}
	}
	if isIdent {
		return 0
	}
	// Check cyclic rotations of goBase (if provided) -> 1..k
	if len(goBase) == k {
		for r := 0; r < k; r++ {
			ok := true
			for i := 0; i < k; i++ {
				if perm[i] != goBase[(r+i)%k] {
					ok = false
					break
				}
			}
			if ok {
				return uint16(1 + r)
			}
		}
	} else {
		// Cyclic rotation of sorted identity -> 1..k-1
		for r := 1; r < k; r++ {
			ok := true
			for i := 0; i < k; i++ {
				if perm[i] != uint8((r+i)%k) {
					ok = false
					break
				}
			}
			if ok {
				return uint16(r)
			}
		}
	}
	if len(goBase) == k {
		return uint16(k+1) + lehmerEncode(perm)
	}
	return uint16(k) + lehmerEncode(perm)
}

// DecodeKeyOrder decodes a code produced by EncodeKeyOrder into out[:k].
func DecodeKeyOrder(code uint16, k int, goBase []uint8, out []uint8) {
	if k <= 0 {
		return
	}
	if code == 0 {
		for i := 0; i < k; i++ {
			out[i] = uint8(i)
		}
		return
	}
	if len(goBase) == k {
		if int(code) <= k {
			r := int(code - 1)
			for i := 0; i < k; i++ {
				out[i] = goBase[(r+i)%k]
			}
			return
		}
		lehmerDecode(code-uint16(k+1), k, out)
		return
	}
	if int(code) < k {
		r := int(code)
		for i := 0; i < k; i++ {
			out[i] = uint8((r + i) % k)
		}
		return
	}
	lehmerDecode(code-uint16(k), k, out)
}

// EncodeMetaOrder encodes the key permutation of meta (11 keys without returnData, 12 with returnData).
// perm contains ASCII field indices 0..11 in the exact order seen in JSON.
// Returns (metaOrder [3]byte, isEsc bool). If isEsc is true, caller appends exact perm to MetaEsc.
func EncodeMetaOrder(perm []uint8, hasRD bool) ([3]byte, bool) {
	n := len(perm)
	// 1. Check ASCII-sorted order
	isSorted := true
	for i := 1; i < n; i++ {
		if perm[i] <= perm[i-1] {
			isSorted = false
			break
		}
	}
	if isSorted {
		return [3]byte{0, 0, 0}, false
	}

	// 2. Try 2-bucket Go-map cyclic split in GoBaseMeta12 coordinates
	var idxs [12]uint8
	for i := 0; i < n; i++ {
		idxs[i] = MetaASCIIToGoPos[perm[i]]
	}
	isCyclicAsc := func(a []uint8) (byte, bool) {
		m := len(a)
		if m <= 1 {
			return 0, true
		}
		desc := 0
		descPos := 0
		for i := 0; i < m-1; i++ {
			if a[i] > a[i+1] {
				desc++
				descPos = i + 1
			}
		}
		if desc == 0 {
			return 0, true
		}
		if desc == 1 && a[m-1] < a[0] {
			return byte(m - descPos), true
		}
		return 0, false
	}
	for s := 1; s <= n; s++ {
		rA, okA := isCyclicAsc(idxs[:s])
		if !okA {
			continue
		}
		rB, okB := isCyclicAsc(idxs[s:n])
		if !okB {
			continue
		}
		var mask uint16
		for i := s; i < n; i++ {
			mask |= 1 << uint(idxs[i])
		}
		// Verify round-trip!
		mo := [3]byte{
			byte(mask & 0xFF),
			byte(((mask >> 8) & 0x0F) | (uint16(rA) << 4)),
			0x80 | rB,
		}
		return mo, false
	}
	// 3. Escape to MetaEsc
	return [3]byte{0, 0, 0xFE}, true
}

// DecodeMetaOrder reconstructs the exact ASCII field index order (0..11) for meta into out.
func DecodeMetaOrder(mo [3]byte, hasRD bool, esc *[12]uint8, out *[12]uint8) int {
	n := 11
	if hasRD {
		n = 12
	}
	if mo[2] == 0 {
		// ASCII-sorted
		p := 0
		for i := uint8(0); i < 12; i++ {
			if i == 9 && !hasRD {
				continue
			}
			out[p] = i
			p++
		}
		return n
	}
	if mo[2] == 0xFE {
		copy(out[:n], esc[:n])
		return n
	}
	mask := uint16(mo[0]) | (uint16(mo[1]&0x0F) << 8)
	rA := int(mo[1] >> 4)
	rB := int(mo[2] & 0x7F)
	var bA [12]uint8
	var bB [12]uint8
	nA, nB := 0, 0
	for goPos := uint8(0); goPos < 12; goPos++ {
		if goPos == 11 && !hasRD { // GoBaseMeta12[11] == 9 (returnData)
			continue
		}
		if (mask & (1 << goPos)) == 0 {
			bA[nA] = GoBaseMeta12[goPos]
			nA++
		} else {
			bB[nB] = GoBaseMeta12[goPos]
			nB++
		}
	}
	p := 0
	if nA > 0 {
		startA := rA % nA
		for i := 0; i < nA; i++ {
			out[p] = bA[(startA+i)%nA]
			p++
		}
	}
	if nB > 0 {
		startB := rB % nB
		for i := 0; i < nB; i++ {
			out[p] = bB[(startB+i)%nB]
			p++
		}
	}
	return p
}
