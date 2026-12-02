package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math/big"
	"strings"
)

const b58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

// synthDecodeBase5832 decodes a canonical Base58 32-byte pubkey independently of pkg/solpack.
func synthDecodeBase5832(s string) [32]byte {
	var out [32]byte
	val := big.NewInt(0)
	base := big.NewInt(58)
	for i := 0; i < len(s); i++ {
		idx := strings.IndexByte(b58Alphabet, s[i])
		if idx < 0 {
			panic("invalid base58 char in synthDecodeBase5832: " + s)
		}
		val.Mul(val, base)
		val.Add(val, big.NewInt(int64(idx)))
	}
	b := val.Bytes()
	if len(b) > 32 {
		panic("base58 > 32 bytes: " + s)
	}
	copy(out[32-len(b):], b)
	return out
}

var (
	ed25519P = func() *big.Int {
		p := new(big.Int).Lsh(big.NewInt(1), 255)
		return p.Sub(p, big.NewInt(19))
	}()
	ed25519D = func() *big.Int {
		// d = -121665 / 121666 mod p
		num := new(big.Int).Sub(ed25519P, big.NewInt(121665))
		inv := new(big.Int).ModInverse(big.NewInt(121666), ed25519P)
		d := new(big.Int).Mul(num, inv)
		return d.Mod(d, ed25519P)
	}()
)

// synthIsEd25519OnCurve checks if a 32-byte compressed Edwards25519 point is on-curve
// independently of pkg/solpack using math/big Jacobi symbol.
func synthIsEd25519OnCurve(pt [32]byte) bool {
	var be [32]byte
	for i := 0; i < 32; i++ {
		be[i] = pt[31-i]
	}
	be[0] &= 0x7F // clear sign bit
	y := new(big.Int).SetBytes(be[:])
	if y.Cmp(ed25519P) >= 0 {
		return false
	}
	y2 := new(big.Int).Mul(y, y)
	y2.Mod(y2, ed25519P)
	u := new(big.Int).Sub(y2, big.NewInt(1))
	u.Mod(u, ed25519P)
	if u.Sign() == 0 {
		return true
	}
	v := new(big.Int).Mul(ed25519D, y2)
	v.Add(v, big.NewInt(1))
	v.Mod(v, ed25519P)
	uv := new(big.Int).Mul(u, v)
	uv.Mod(uv, ed25519P)
	return big.Jacobi(uv, ed25519P) >= 0
}

func synthOnCurve32(tag string) [32]byte {
	h := sha256.Sum256([]byte("oncurve:" + tag))
	for i := 0; i < 65536; i++ {
		if synthIsEd25519OnCurve(h) {
			return h
		}
		h[0]++
		if h[0] == 0 {
			h[1]++
		}
	}
	panic("failed to find on-curve point")
}

func synthOffCurve32(tag string) [32]byte {
	h := sha256.Sum256([]byte("offcurve:" + tag))
	for i := 0; i < 65536; i++ {
		// Ensure y < p and strictly off-curve
		h[31] &= 0x7F
		if !synthIsEd25519OnCurve(h) {
			return h
		}
		h[0]++
		if h[0] == 0 {
			h[1]++
		}
	}
	panic("failed to find off-curve point")
}

// synthFindATA returns canonical ATA (highest off-curve bump) and a secondary non-canonical
// off-curve bump ATA (exercising PubkeyDictV5 bump-exception table).
func synthFindATA(owner, mint, tokenProg [32]byte) (canon [32]byte, alt [32]byte) {
	ataProg := synthDecodeBase5832(pkAssocToken)
	foundCanon := false
	for bump := 255; bump >= 0; bump-- {
		h := sha256.New()
		h.Write(owner[:])
		h.Write(tokenProg[:])
		h.Write(mint[:])
		h.Write([]byte{byte(bump)})
		h.Write(ataProg[:])
		h.Write([]byte("ProgramDerivedAddress"))
		var sum [32]byte
		h.Sum(sum[:0])
		if !synthIsEd25519OnCurve(sum) {
			if !foundCanon {
				canon = sum
				foundCanon = true
			} else {
				alt = sum
				return canon, alt
			}
		}
	}
	panic("failed to find canonical + alt ATA bumps")
}

func synthCreateWithSeed(base [32]byte, seed string, owner [32]byte) [32]byte {
	h := sha256.New()
	h.Write(base[:])
	h.Write([]byte(seed))
	h.Write(owner[:])
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

func synthSigCustom(r [32]byte, sTag string, lastByte byte) string {
	s := sha256.Sum256([]byte("sigS:" + sTag))
	var raw [64]byte
	copy(raw[:32], r[:])
	copy(raw[32:], s[:])
	raw[63] = lastByte
	return synthBase58(raw[:])
}

// synthBase58 encodes raw bytes to canonical Bitcoin/Solana Base58 independently of pkg/solpack.
func synthBase58(input []byte) string {
	zeros := 0
	for zeros < len(input) && input[zeros] == 0 {
		zeros++
	}
	size := (len(input)-zeros)*138/100 + 1
	buf := make([]byte, size)
	length := 0
	for _, b := range input[zeros:] {
		carry := int(b)
		i := 0
		for j := size - 1; (carry != 0 || i < length) && j >= 0; j-- {
			carry += 256 * int(buf[j])
			buf[j] = byte(carry % 58)
			carry /= 58
			i++
		}
		length = i
	}
	j := size - length
	for j < size && buf[j] == 0 {
		j++
	}
	out := make([]byte, 0, zeros+(size-j))
	for i := 0; i < zeros; i++ {
		out = append(out, '1')
	}
	for ; j < size; j++ {
		out = append(out, b58Alphabet[buf[j]])
	}
	return string(out)
}

func synthPubkeyRaw(tag string) [32]byte {
	return sha256.Sum256([]byte("pk:" + tag))
}

func synthPubkey(tag string) string {
	h := synthPubkeyRaw(tag)
	return synthBase58(h[:])
}

func synthBlockhash(tag string) string {
	h := sha256.Sum256([]byte("bh:" + tag))
	return synthBase58(h[:])
}

func synthSig(tag string) string {
	h1 := sha256.Sum256([]byte("sig1:" + tag))
	h2 := sha256.Sum256([]byte("sig2:" + tag))
	var raw [64]byte
	copy(raw[:32], h1[:])
	copy(raw[32:], h2[:])
	return synthBase58(raw[:])
}

const (
	pkSystemProg = "11111111111111111111111111111111"
	pkTokenkeg   = "TokenkegQfeZyiNwAJbNbGKPFXCWuBvf9Ss623VQ5DA"
	pkTokenzQd   = "TokenzQdBNbLqP5VEhdkAS6EPFLC1PHnBqCXEpPxuEb"
	pkAssocToken = "ATokenGPvbdGVxr1b2hvZbsiqW5xWH25efTNsLJA8knL"
	pkMemoV2     = "MemoSq4gqABAXKb96qnH8TysNcWxMyWCqXgDLGmfcHr"
	pkALTProg    = "AddressLookupTab1e1111111111111111111111111"
	pkCompBudget = "ComputeBudget111111111111111111111111111111"
)

// AdversarialCase defines a named synthetic/mutated Solana JSON corpus test case.
type AdversarialCase struct {
	Name        string
	Description string
	RawJSON     []byte
}

func wrapBlocks(blocks []string, prefix, sep, suffix string) []byte {
	var buf bytes.Buffer
	buf.WriteString(prefix)
	for i, b := range blocks {
		if i > 0 {
			buf.WriteString(sep)
		}
		buf.WriteString(b)
	}
	buf.WriteString(suffix)
	return buf.Bytes()
}

// BuildAdversarialCorpus returns a comprehensive suite of synthetic Solana JSON payloads
// designed to break overfitted assumptions and exercise every lossless fallback path.
func BuildAdversarialCorpus() []AdversarialCase {
	var cases []AdversarialCase

	pkAlice := synthPubkey("alice")
	pkBob := synthPubkey("bob")
	pkCarol := synthPubkey("carol")
	pkMintA := synthPubkey("mintA")
	pkMintB := synthPubkey("mintB")
	pkATA1 := synthPubkey("ata1")
	pkATA2 := synthPubkey("ata2")
	pkATA3 := synthPubkey("ata3")
	pkLUT1 := synthPubkey("lut1")
	pkLutKeyA := synthPubkey("lutKeyA")
	pkLutKeyB := synthPubkey("lutKeyB")
	pkCustomProg := synthPubkey("customProg")
	pkCustomTokenProg := synthPubkey("customTokenProg")
	pkOutside1 := synthPubkey("outside1")
	pkOutside2 := synthPubkey("outside2")

	bh0 := synthBlockhash("bh0")
	bh1 := synthBlockhash("bh1")
	bh2 := synthBlockhash("bh2")
	bh3 := synthBlockhash("bh3")
	bhExternal := synthBlockhash("bhExternal")

	// 1. Violated SOL conservation, extreme uint64 balances, zero/weird fees, post[0] != pre[0]-fee
	{
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":0,"costUnits":123456,"err":null,"fee":0,"innerInstructions":[],"postBalances":[18446744073709551615,999999999999,0],"postTokenBalances":[],"preBalances":[1000000000,500000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s","%s"],"data":"3Bxs4NN8M2Yn4TLb","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkBob, pkSystemProg, pkAlice, pkBob, pkSystemProg, bhExternal, synthSig("sol-viol-1"))
		blk := fmt.Sprintf(`{"blockHeight":100,"blockNumber":500000,"blockTime":1760000001,"blockhash":"%s","parentSlot":499999,"previousBlockhash":"%s","transactions":[%s]}`,
			bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "sol_conservation_violation_and_uint64_max",
			Description: "Violated SOL conservation (sum(post) != sum(pre)-fee), fee=0, uint64 max balance, external blockhash",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 2. Violated SPL conservation + changing mint decimals + changing mint programId + 3rd unknown token programId + create/close accounts
	{
		// Block 1: mintA uses decimals=6, Tokenkeg; SPL conservation violated (pre=1000, post=5000+2500)
		tx1 := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":42000,"costUnits":50000,"err":null,"fee":7777,"innerInstructions":[],"postBalances":[99992223,2039280,2039280,1],"postTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"5000000","decimals":6,"uiAmount":5.0,"uiAmountString":"5"}},{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"2500000","decimals":6,"uiAmount":2.5,"uiAmountString":"2.5"}}],"preBalances":[100000000,2039280,2039280,1],"preTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"1000000","decimals":6,"uiAmount":1.0,"uiAmountString":"1"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkMintA, pkAlice, pkTokenkeg,
			pkMintA, pkBob, pkTokenkeg,
			pkMintA, pkAlice, pkTokenkeg,
			pkAlice, pkATA1, pkATA2, pkTokenkeg,
			pkATA1, pkTokenkeg, bh0, synthSig("spl-viol-1"))

		// Block 2: SAME mintA now has decimals=9 and TokenzQd, AND ata2 uses a 3rd unknown token programId, AND ata1 closes while ata3 has uint64 max!
		tx2 := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":55000,"costUnits":60000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[99987223,0,2039280,2039280,1],"postTokenBalances":[{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"0","decimals":9,"uiAmount":null,"uiAmountString":"0"}},{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"18446744073709551615","decimals":0,"uiAmount":1.8446744073709552e19,"uiAmountString":"18446744073709551615"}}],"preBalances":[99992223,2039280,2039280,2039280,1],"preTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"5000000000","decimals":9,"uiAmount":5.0,"uiAmountString":"5"}},{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"2500000000","decimals":9,"uiAmount":2.5,"uiAmountString":"2.5"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"3","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkMintA, pkBob, pkCustomTokenProg,
			pkMintB, pkCarol, pkTokenzQd,
			pkMintA, pkAlice, pkTokenzQd,
			pkMintA, pkBob, pkCustomTokenProg,
			pkAlice, pkATA1, pkATA2, pkATA3, pkTokenzQd,
			pkATA2, pkTokenzQd, bh1, synthSig("spl-viol-2"))

		blk1 := fmt.Sprintf(`{"blockHeight":101,"blockNumber":500001,"blockTime":1760000002,"blockhash":"%s","parentSlot":500000,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx1)
		blk2 := fmt.Sprintf(`{"blockHeight":102,"blockNumber":500002,"blockTime":1760000003,"blockhash":"%s","parentSlot":500001,"previousBlockhash":"%s","transactions":[%s]}`, bh2, bh1, tx2)
		cases = append(cases, AdversarialCase{
			Name:        "spl_conservation_violation_mint_mutation_and_unknown_program",
			Description: "Violated SPL conservation, mint changes decimals (6->9) and programId (Tokenkeg->TokenzQd->unknown), account create & close, uint64 max",
			RawJSON:     wrapBlocks([]string{blk1, blk2}, "[", "\n,", "\n]"),
		})
	}

	// 3. Mutated LUT entries across blocks + demoted writable keys + non-canonical 6-state accountKey ordering + version 0
	{
		// Block 1: LUT1 slot 5 resolves to pkLutKeyA; non-canonical flag order (readonly tx key BEFORE writable tx key, signer readonly before signer writable)
		tx1 := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":1500,"costUnits":2000,"err":null,"fee":10000,"innerInstructions":[],"postBalances":[90000,10000,10000,10000,10000],"postTokenBalances":[],"preBalances":[100000,10000,10000,10000,10000],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":false},{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"lookupTable","writable":true}],"addressTableLookups":[{"accountKey":"%s","readonlyIndexes":[9],"writableIndexes":[5]}],"instructions":[{"accounts":["%s","%s"],"data":"1","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s","%s"]},"version":0}`,
			pkAlice, pkBob, pkCarol, pkSystemProg, pkLutKeyA,
			pkLUT1, pkAlice, pkLutKeyA, pkSystemProg, bh0, synthSig("lut-1a"), synthSig("lut-1b"))

		// Block 2: SAME LUT1 slot 5 now resolves to pkLutKeyB! Plus lookupTable key has signer=false,writable=false before lookupTable writable=true!
		tx2 := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":1500,"costUnits":2000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[95000,10000,10000,10000],"postTokenBalances":[],"preBalances":[100000,10000,10000,10000],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"lookupTable","writable":false},{"pubkey":"%s","signer":false,"source":"lookupTable","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"addressTableLookups":[{"accountKey":"%s","readonlyIndexes":[12],"writableIndexes":[5]}],"instructions":[{"accounts":["%s","%s"],"data":"1","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":0}`,
			pkAlice, pkLutKeyA, pkLutKeyB, pkSystemProg,
			pkLUT1, pkAlice, pkLutKeyB, pkSystemProg, bh1, synthSig("lut-2a"))

		blk1 := fmt.Sprintf(`{"blockHeight":200,"blockNumber":600000,"blockTime":1760000100,"blockhash":"%s","parentSlot":599999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx1)
		blk2 := fmt.Sprintf(`{"blockHeight":201,"blockNumber":600001,"blockTime":1760000101,"blockhash":"%s","parentSlot":600000,"previousBlockhash":"%s","transactions":[%s]}`, bh2, bh1, tx2)
		cases = append(cases, AdversarialCase{
			Name:        "mutated_lut_entries_and_demoted_writable_keys",
			Description: "Same (lutPK, index) resolves to different pubkeys across blocks, LUT index count mismatch, interleaved/demoted writable flags",
			RawJSON:     wrapBlocks([]string{blk1, blk2}, "[", "\n,", "\n]"),
		})
	}

	// 4. Weird uiAmount values (0, 0.0, null, scientific <1e-5 & >=1e16, mismatched custom formatting)
	{
		// Mix of standard ryu scientific notation AND non-standard/swapped uiAmount/uiAmountString that MUST trigger exact lossless fallback
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":20000,"costUnits":25000,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"0","decimals":6,"uiAmount":0.0,"uiAmountString":"0"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"5","decimals":8,"uiAmount":5e-8,"uiAmountString":"0.00000005"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"123","decimals":12,"uiAmount":1.23e-10,"uiAmountString":"0.000000000123"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"10000000000000000","decimals":0,"uiAmount":1e16,"uiAmountString":"10000000000000000"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"0","decimals":6,"uiAmount":null,"uiAmountString":"0.000000"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2}]}],"postBalances":[95000,10000,10000,10000,1],"postTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"0","decimals":6,"uiAmount":0.0,"uiAmountString":"0"}},{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"188","decimals":9,"uiAmount":1.88e-7,"uiAmountString":"0.000000188"}},{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"1500000","decimals":6,"uiAmount":1.50,"uiAmountString":"001.50"}}],"preBalances":[100000,10000,10000,10000,1],"preTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"0","decimals":6,"uiAmount":0,"uiAmountString":"0"}},{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"18446744073709551615","decimals":0,"uiAmount":1.8446744073709552e19,"uiAmountString":"18446744073709551615"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"4","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenkeg,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenkeg,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenkeg,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenkeg,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenkeg,
			pkMintA, pkAlice, pkTokenkeg,
			pkMintA, pkBob, pkTokenkeg,
			pkMintB, pkCarol, pkTokenkeg,
			pkMintA, pkAlice, pkTokenkeg,
			pkMintB, pkBob, pkTokenkeg,
			pkAlice, pkATA1, pkATA2, pkATA3, pkTokenkeg,
			pkATA1, pkTokenkeg, bh0, synthSig("uiamount-1"))
		blk := fmt.Sprintf(`{"blockHeight":300,"blockNumber":700000,"blockTime":1760000200,"blockhash":"%s","parentSlot":699999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "weird_uiAmount_scientific_and_non_ryu_fallback",
			Description: "0, 0.0, null, <1e-5, >=1e16, uint64 max, and intentionally non-canonical 1.50 / 001.50 formatting",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 5. String escaping & UTF-8 torture: control chars \u0000..\u001f, HTML < > &, emoji, CJK, quotes, backslashes
	{
		var ctrlEscapes strings.Builder
		for c := 0; c < 0x20; c++ {
			switch c {
			case '\b':
				ctrlEscapes.WriteString(`\b`)
			case '\f':
				ctrlEscapes.WriteString(`\f`)
			case '\n':
				ctrlEscapes.WriteString(`\n`)
			case '\r':
				ctrlEscapes.WriteString(`\r`)
			case '\t':
				ctrlEscapes.WriteString(`\t`)
			default:
				fmt.Fprintf(&ctrlEscapes, `\u%04x`, c)
			}
		}
		memoPayload := fmt.Sprintf(`Hello 中文Solana 🚀🔥 <script>a&b>c</script> \"quoted\" \\backslash\\ \/slash %s \u001B`, ctrlEscapes.String())
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":5000,"costUnits":6000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[95000,1],"postTokenBalances":[],"preBalances":[100000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"parsed":"%s","program":"spl-memo","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkMemoV2, memoPayload, pkMemoV2, bh0, synthSig("utf8-esc-1"))
		blk := fmt.Sprintf(`{"blockHeight":400,"blockNumber":800000,"blockTime":1760000300,"blockhash":"%s","parentSlot":799999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "string_escaping_utf8_html_control_chars",
			Description: "Non-ASCII UTF-8 (CJK + emoji), raw HTML < > &, all control chars \\u0000..\\u001f, \\\", \\\\, \\/, uppercase \\u001B",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 6. Exotic & unseen parsed instructions: custom-prog:superSwap, spl-token:batch, transferCheckedWithFee,
	//    setAuthority (null vs outside-AK string), extendLookupTable (outside-AK newAddresses), non-1 top stackHeight, returnData
	{
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":120000,"costUnits":150000,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[{"parsed":{"info":{"instructions":[{"info":{"amount":"100","authority":"%s","destination":"%s","source":"%s"},"type":"transfer"},{"info":{"amount":"200","authority":"%s","destination":"%s","source":"%s"},"type":"transfer"}]},"type":"batch"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","destination":"%s","feeAmount":{"amount":"12","decimals":6,"uiAmount":0.000012,"uiAmountString":"0.000012"},"mint":"%s","source":"%s","tokenAmount":{"amount":"10000","decimals":6,"uiAmount":0.01,"uiAmountString":"0.01"}},"type":"transferCheckedWithFee"},"program":"spl-token","programId":"%s","stackHeight":3},{"parsed":{"info":{"account":"%s","authority":"%s","authorityType":"mintTokens","newAuthority":null},"type":"setAuthority"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"account":"%s","authority":"%s","authorityType":"freezeAccount","newAuthority":"%s"},"type":"setAuthority"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"authority":"%s","lookupTable":"%s","newAddresses":["%s","%s"],"payer":"%s"},"type":"extendLookupTable"},"program":"address-lookup-table","programId":"%s","stackHeight":6}]}],"postBalances":[95000,10000,10000,1,1,1],"postTokenBalances":[],"preBalances":[100000,10000,10000,1,1,1],"preTokenBalances":[],"returnData":{"data":["SGVsbG8gU29sYW5hIQ==","base64"],"programId":"%s"},"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"parsed":{"info":{"active":true,"extra":{"nested":[1,-2,3.14,null,"<ok>"]},"minOut":"99999999999999999999","user":"%s"},"type":"superSwap"},"program":"custom-prog","programId":"%s","stackHeight":null}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkATA2, pkATA1,
			pkAlice, pkATA2, pkATA1,
			pkTokenkeg,
			pkAlice, pkATA2, pkMintA, pkATA1, pkTokenzQd,
			pkATA1, pkAlice, pkTokenkeg,
			pkATA1, pkAlice, pkOutside1, pkTokenkeg,
			pkAlice, pkLUT1, pkOutside1, pkOutside2, pkAlice, pkALTProg,
			pkCustomProg,
			pkAlice, pkATA1, pkATA2, pkTokenkeg, pkTokenzQd, pkCustomProg,
			pkAlice, pkCustomProg, bh0, synthSig("exotic-parsed-1"))
		blk := fmt.Sprintf(`{"blockHeight":500,"blockNumber":900000,"blockTime":1760000400,"blockhash":"%s","parentSlot":899999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "exotic_parsed_batch_fee_null_auth_outside_ak_unseen_type",
			Description: "Unseen (custom-prog:superSwap) with negative int/bool/float/null/nested, spl-token:batch, transferCheckedWithFee, null & outside-AK newAuthority, extendLookupTable outside-AK, stackHeight:null & 6, returnData",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 7. Non-null meta.err, non-standard meta.status, non-empty meta.rewards, loadedAddresses, logMessages, extra JSON keys
	{
		tx := fmt.Sprintf(`{"extraTxField":"kept","meta":{"computeUnitsConsumed":1234,"err":{"InstructionError":[0,{"Custom":6001}]},"extraMeta":{"z":1,"a":2},"fee":5000,"innerInstructions":[],"loadedAddresses":{"readonly":["%s"],"writable":["%s"]},"logMessages":["Program %s invoke [1]","Program log: <err> & fail","Program %s failed: custom program error: 0x1771"],"postBalances":[95000,1],"postTokenBalances":[],"preBalances":[100000,1],"preTokenBalances":[],"rewards":[{"commission":null,"lamports":12345,"postBalance":100012345,"pubkey":"%s","rewardType":"Fee"}],"status":{"Err":{"InstructionError":[0,{"Custom":6001}]}}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"1111","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkOutside1, pkOutside2, pkCustomProg, pkCustomProg, pkAlice,
			pkAlice, pkCustomProg, pkAlice, pkCustomProg, bh0, synthSig("meta-exotic-1"))
		blk := fmt.Sprintf(`{"blockHeight":null,"blockNumber":950000,"blockTime":null,"blockhash":"%s","extraBlockKey":[1,2,3],"parentSlot":949995,"previousBlockhash":"%s","rewards":[{"commission":5,"lamports":5000,"postBalance":999999,"pubkey":"%s","rewardType":"Fee"}],"transactions":[%s]}`,
			bh1, bhExternal, pkAlice, tx)
		cases = append(cases, AdversarialCase{
			Name:        "exotic_meta_err_status_rewards_loadedAddresses_logs_extra_keys",
			Description: "Non-null meta.err, Err status, non-empty rewards, loadedAddresses, logMessages, missing costUnits, null blockHeight/blockTime, unknown extra keys",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 8. Empty blocks, non-contiguous slots (jumps & backwards), broken previousBlockhash chain, custom framing
	{
		blkEmpty1 := fmt.Sprintf(`{"blockHeight":10,"blockNumber":100,"blockTime":1760001000,"blockhash":"%s","parentSlot":99,"previousBlockhash":"%s","transactions":[]}`, bh0, bhExternal)
		blkEmpty2 := fmt.Sprintf(`{"blockHeight":15,"blockNumber":105,"blockTime":1760001010,"blockhash":"%s","parentSlot":100,"previousBlockhash":"%s","transactions":[]}`, bh1, bhExternal)
		blkEmpty3 := fmt.Sprintf(`{"blockHeight":14,"blockNumber":103,"blockTime":1760001005,"blockhash":"%s","parentSlot":102,"previousBlockhash":"%s","transactions":[]}`, bh2, bh3)
		cases = append(cases, AdversarialCase{
			Name:        "empty_blocks_non_contiguous_slots_and_custom_framing",
			Description: "Multiple empty blocks, non-contiguous & decreasing slots, broken previousBlockhash chain, non-standard JSON array framing",
			RawJSON:     wrapBlocks([]string{blkEmpty1, blkEmpty2, blkEmpty3}, "[\n", ",\n", "\n]\n"),
		})
		cases = append(cases, AdversarialCase{
			Name:        "zero_blocks_empty_array",
			Description: "Completely empty JSON array []",
			RawJSON:     []byte("[]"),
		})
	}

	// 9. Multi-block (20 blocks) stateful churn: cross-block SOL/SPL balance continuity + periodic violations + LUT hits & mutations + parsed-from-meta hits & misses
	{
		var blocks []string
		prevBH := bh0
		aliceSOL := uint64(50_000_000_000)
		bobSOL := uint64(10_000_000_000)
		ata1Amt := uint64(1_000_000_000)
		ata2Amt := uint64(500_000_000)

		for b := 0; b < 20; b++ {
			curBH := synthBlockhash(fmt.Sprintf("churn-bh-%d", b))
			var txs []string
			for t := 0; t < 4; t++ {
				fee := uint64(5000)
				transferLamports := uint64(1000 * (b + 1) * (t + 1))
				preAlice := aliceSOL
				preBob := bobSOL
				// Every 7th tx violates SOL conservation; others conserve SOL
				if (b*4+t)%7 == 3 {
					aliceSOL -= fee
					bobSOL += transferLamports + 777
				} else {
					aliceSOL -= fee + transferLamports
					bobSOL += transferLamports
				}

				tokDelta := uint64(100 * (b + 1))
				preA1 := ata1Amt
				preA2 := ata2Amt
				// Every 5th tx violates SPL conservation; others conserve SPL
				if (b*4+t)%5 == 2 {
					ata1Amt -= tokDelta
					ata2Amt += tokDelta + 13
				} else {
					ata1Amt -= tokDelta
					ata2Amt += tokDelta
				}

				// Mutate LUT slot 3 on block 10
				lutResolved := pkLutKeyA
				if b >= 10 {
					lutResolved = pkLutKeyB
				}

				// Parsed transferChecked amount matches tokDelta normally, mismatches on t==3
				instrAmt := tokDelta
				if t == 3 {
					instrAmt = tokDelta + 1
				}

				// Format uiAmount for decimals=6 cleanly
				fmtUI := func(v uint64) (string, string) {
					whole := v / 1_000_000
					frac := v % 1_000_000
					if frac == 0 {
						return fmt.Sprintf("%d.0", whole), fmt.Sprintf("%d", whole)
					}
					fStr := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
					s := fmt.Sprintf("%d.%s", whole, fStr)
					return s, s
				}
				preA1F, preA1S := fmtUI(preA1)
				preA2F, preA2S := fmtUI(preA2)
				postA1F, postA1S := fmtUI(ata1Amt)
				postA2F, postA2S := fmtUI(ata2Amt)
				inF, inS := fmtUI(instrAmt)

				tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":%d,"costUnits":%d,"err":null,"fee":%d,"innerInstructions":[{"index":0,"instructions":[{"parsed":{"info":{"authority":"%s","destination":"%s","mint":"%s","source":"%s","tokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}},"type":"transferChecked"},"program":"spl-token","programId":"%s","stackHeight":2},{"parsed":{"info":{"destination":"%s","lamports":%d,"source":"%s"},"type":"transfer"},"program":"system","programId":"%s","stackHeight":2}]}],"postBalances":[%d,%d,2039280,2039280,1,1,1],"postTokenBalances":[{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}},{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"preBalances":[%d,%d,2039280,2039280,1,1,1],"preTokenBalances":[{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}},{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"lookupTable","writable":false}],"addressTableLookups":[{"accountKey":"%s","readonlyIndexes":[3],"writableIndexes":[]}],"instructions":[{"accounts":["%s","%s","%s"],"data":"3Bxs4NN8M2Yn4TLb","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":0}`,
					25000+t*500, 30000+t*500, fee,
					pkAlice, pkATA2, pkMintA, pkATA1, instrAmt, inF, inS, pkTokenkeg,
					pkBob, transferLamports, pkAlice, pkSystemProg,
					aliceSOL, bobSOL,
					pkMintA, pkAlice, pkTokenkeg, ata1Amt, postA1F, postA1S,
					pkMintA, pkBob, pkTokenkeg, ata2Amt, postA2F, postA2S,
					preAlice, preBob,
					pkMintA, pkAlice, pkTokenkeg, preA1, preA1F, preA1S,
					pkMintA, pkBob, pkTokenkeg, preA2, preA2F, preA2S,
					pkAlice, pkBob, pkATA1, pkATA2, pkSystemProg, pkTokenkeg, lutResolved,
					pkLUT1, pkAlice, pkBob, lutResolved, pkSystemProg, prevBH, synthSig(fmt.Sprintf("churn-%d-%d", b, t)))
				txs = append(txs, tx)
			}
			slot := 443700000 + b
			blk := fmt.Sprintf(`{"blockHeight":%d,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
				443600000+b, slot, 1760002000+b, curBH, slot-1, prevBH, strings.Join(txs, ","))
			blocks = append(blocks, blk)
			prevBH = curBH
		}
		cases = append(cases, AdversarialCase{
			Name:        "multiblock_20_stateful_churn_and_determinism",
			Description: "20 blocks x 4 txs mixing SOL/SPL conservation hits & violations, LUT cache hit & mid-stream mutation, parsed-from-meta hits & mismatches",
			RawJSON:     wrapBlocks(blocks, "[", "\n,", "\n]"),
		})
	}

	// 10. v3 Raw data edge cases: empty "" data, 1-byte data (zero & non-zero), empty accounts[], AND 70 accountKeys (progIdx >= 64!)
	{
		const nAK = 70
		aks := make([]string, nAK)
		akObjs := make([]string, nAK)
		preB := make([]string, nAK)
		postB := make([]string, nAK)
		for i := 0; i < nAK; i++ {
			aks[i] = synthPubkey(fmt.Sprintf("hi-ak-%d", i))
			signer := "false"
			writable := "false"
			if i == 0 {
				signer = "true"
				writable = "true"
				preB[i] = "1000000"
				postB[i] = "995000"
			} else {
				preB[i] = "1"
				postB[i] = "1"
			}
			akObjs[i] = fmt.Sprintf(`{"pubkey":"%s","signer":%s,"source":"transaction","writable":%s}`, aks[i], signer, writable)
		}
		prog64 := aks[64]
		prog68 := aks[68]
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":9000,"costUnits":12000,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[{"accounts":[],"data":"","programId":"%s","stackHeight":2},{"accounts":["%s","%s"],"data":"1","programId":"%s","stackHeight":2},{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":3}]}],"postBalances":[%s],"postTokenBalances":[],"preBalances":[%s],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[%s],"instructions":[{"accounts":[],"data":"","programId":"%s","stackHeight":1},{"accounts":["%s","%s","%s"],"data":"1","programId":"%s","stackHeight":1},{"accounts":["%s","%s"],"data":"2","programId":"%s","stackHeight":1},{"accounts":["%s"],"data":"1111","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			prog64,
			aks[65], aks[69], prog68,
			aks[66], prog68,
			strings.Join(postB, ","), strings.Join(preB, ","),
			strings.Join(akObjs, ","),
			prog64,
			aks[0], aks[65], aks[69], prog68,
			aks[66], aks[67], prog68,
			aks[69], prog64,
			bh0, synthSig("v3-raw-edge-1"))
		blk := fmt.Sprintf(`{"blockHeight":600,"blockNumber":960000,"blockTime":1760003000,"blockhash":"%s","parentSlot":959999,"previousBlockhash":"%s","transactions":[%s]}`,
			bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "v3_raw_data_empty_1byte_empty_accounts_and_progIdx_ge_64",
			Description: "Empty raw data \"\", 1-byte raw data (0x00 and 0x01), empty accounts[], and 70 accountKeys with progIdx=64 & 68 (both top & inner)",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 11. v3 Anchor emit_cpi! (>16 identical-length events) with embedded 32B PKs (txAK, globalDict, embDict, raw32, zero32) +
	//     SmartFields u64 wraparound (MaxUint64, c[a]+c[b] & c[a]-c[b] wrap, blockTime/slot/txMeta matches) + 5I accounts[] patterns
	{
		pkEventProg := synthPubkey("anchorEventProg")
		pkGlobalOnly := synthPubkey("globalOnlyPK")
		rawGlobalOnly := synthPubkeyRaw("globalOnlyPK")
		rawEmbRepeated := synthPubkeyRaw("embDictOnlyPK")
		rawAlice := synthPubkeyRaw("alice")
		rawBob := synthPubkeyRaw("bob")
		rawATA1 := synthPubkeyRaw("ata1")
		rawATA2 := synthPubkeyRaw("ata2")
		var zero32 [32]byte

		// Anchor emit_cpi! 16B discriminator: e445a52e51cb9a1d + 8B custom event tag
		anchorDisc := []byte{0xe4, 0x45, 0xa5, 0x2e, 0x51, 0xcb, 0x9a, 0x1d, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}

		// Block 0 tx0 introduces pkGlobalOnly in tx.accountKeys so it exists in globalDict (but NOT in subsequent event txs!)
		txSeed := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":1000,"costUnits":1500,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkGlobalOnly, pkGlobalOnly, pkGlobalOnly, bh0, synthSig("v3-anchor-seed"))

		// 24 transactions in Block 0 each emitting an identical-length 168-byte Anchor emit_cpi! inner event + top-level call
		const nEvents = 24
		const blkSlot = uint64(970000)
		const blkTime = uint64(1760004000)
		txs := []string{txSeed}
		reserve := uint64(5_000_000_000)
		for i := 0; i < nEvents; i++ {
			preRes := reserve
			delta := uint64(10_000 + i*777)
			reserve += delta

			// Build 168-byte event:
			// [0..16):   anchorDisc (16B)
			// [16..48):  PK slot 1 (txAK hits on most rows, zero32 on i%8==0, globalDict miss-txAK on i%8==1)
			// [48..80):  PK slot 2 (embDict repeated on 16 rows, unique raw32 on 5 rows, txAK on 3 rows)
			// [80..112): pure all-zero 32B padding (tests excluding pure zero32 slots)
			// [112..120): u64 blockTime (1 row intentionally MaxUint64)
			// [120..128): u64 blockNumber
			// [128..136): u64 poolReserve (= postTB or MaxUint64 on i==23)
			// [136..144): u64 colA (includes MaxUint64, MaxUint64-5, 0, 1)
			// [144..152): u64 colB (includes 10, MaxUint64, 0)
			// [152..160): u64 colSum = colA + colB (mod 2^64 wrapping!)
			// [160..168): u64 colDiff = colA - colB (mod 2^64 wrapping!)
			var ev [168]byte
			copy(ev[0:16], anchorDisc)
			switch i % 8 {
			case 0:
				copy(ev[16:48], zero32[:])
			case 1:
				copy(ev[16:48], rawGlobalOnly[:])
			default:
				if i%2 == 0 {
					copy(ev[16:48], rawATA1[:])
				} else {
					copy(ev[16:48], rawATA2[:])
				}
			}
			switch {
			case i < 16:
				copy(ev[48:80], rawEmbRepeated[:])
			case i < 21:
				u := synthPubkeyRaw(fmt.Sprintf("unique-raw32-miss-%d", i))
				copy(ev[48:80], u[:])
			default:
				copy(ev[48:80], rawBob[:])
			}
			copy(ev[80:112], zero32[:])

			btVal := blkTime
			if i == 19 {
				btVal = ^uint64(0) // MaxUint64
			}
			resVal := reserve
			if i == 23 {
				resVal = ^uint64(0)
			}
			var colA, colB uint64
			switch i {
			case 0:
				colA, colB = ^uint64(0), 10 // wraparound on +
			case 1:
				colA, colB = 5, ^uint64(0) // wraparound on + and -
			case 2:
				colA, colB = 0, 1 // wraparound on -
			case 3:
				colA, colB = ^uint64(0)-5, ^uint64(0)-3
			default:
				colA = uint64(i) * 100000
				colB = delta
			}
			binary.LittleEndian.PutUint64(ev[112:120], btVal)
			binary.LittleEndian.PutUint64(ev[120:128], blkSlot)
			binary.LittleEndian.PutUint64(ev[128:136], resVal)
			binary.LittleEndian.PutUint64(ev[136:144], colA)
			binary.LittleEndian.PutUint64(ev[144:152], colB)
			binary.LittleEndian.PutUint64(ev[152:160], colA+colB)
			binary.LittleEndian.PutUint64(ev[160:168], colA-colB)
			evB58 := synthBase58(ev[:])

			// Top-level 24-byte raw instruction with fixed 5-account tuple (some varying slots to exercise 5I!)
			var topRaw [24]byte
			copy(topRaw[0:8], []byte{0xaa, 0xbb, 0xcc, 0xdd, 0x11, 0x22, 0x33, 0x44})
			binary.LittleEndian.PutUint64(topRaw[8:16], delta)
			binary.LittleEndian.PutUint64(topRaw[16:24], colA)
			topB58 := synthBase58(topRaw[:])
			_ = rawAlice

			var varyAcc string
			if i%3 == 0 {
				varyAcc = pkBob
			} else {
				varyAcc = pkCarol
			}

			fmtUI := func(v uint64) (string, string) {
				whole := v / 1_000_000
				frac := v % 1_000_000
				if frac == 0 {
					return fmt.Sprintf("%d.0", whole), fmt.Sprintf("%d", whole)
				}
				fStr := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
				s := fmt.Sprintf("%d.%s", whole, fStr)
				return s, s
			}
			preF, preS := fmtUI(preRes)
			postF, postS := fmtUI(reserve)

			tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":45000,"costUnits":50000,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[{"accounts":["%s"],"data":"%s","programId":"%s","stackHeight":2}]}],"postBalances":[995000,10000,10000,2039280,2039280,1,1],"postTokenBalances":[{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"preBalances":[1000000,10000,10000,2039280,2039280,1,1],"preTokenBalances":[{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s","%s","%s","%s","%s"],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
				pkEventProg, evB58, pkEventProg,
				pkMintA, pkAlice, pkTokenkeg, reserve, postF, postS,
				pkMintA, pkAlice, pkTokenkeg, preRes, preF, preS,
				pkAlice, pkBob, pkCarol, pkATA1, pkATA2, pkTokenkeg, pkEventProg,
				pkAlice, varyAcc, pkATA1, pkATA2, pkTokenkeg, topB58, pkEventProg,
				bh0, synthSig(fmt.Sprintf("v3-anchor-%d", i)))
			txs = append(txs, tx)
		}
		blk := fmt.Sprintf(`{"blockHeight":610,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
			blkSlot, blkTime, bh1, blkSlot-1, bh0, strings.Join(txs, ","))
		cases = append(cases, AdversarialCase{
			Name:        "v3_anchor_emit_cpi_embedded_pks_smartfields_u64_wrap_and_5I",
			Description: "24 identical-length Anchor emit_cpi! events with txAK/globalDict/embDict/raw32/zero32 embedded PKs, MaxUint64 & wrapping c[a]+-c[b] SmartFields, and 5I accounts[]",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 12. v3 Phase 2B edge cases: isParsed exceptions (Tokenkeg raw, System raw, customProg parsed),
	//     ComputeBudget fee hits + mismatches + MaxUint64 cuPrice overflow + truncated CB data,
	//     and 260 blocks testing recentBlockhash age > 254 (rbhAge=259), age=1, and external dict hit!
	{
		// Encode ComputeBudget raw instruction payloads
		cbLimit := func(lim uint32) string {
			var b [5]byte
			b[0] = 0x02
			binary.LittleEndian.PutUint32(b[1:5], lim)
			return synthBase58(b[:])
		}
		cbPrice := func(price uint64) string {
			var b [9]byte
			b[0] = 0x03
			binary.LittleEndian.PutUint64(b[1:9], price)
			return synthBase58(b[:])
		}
		cbTrunc := synthBase58([]byte{0x02}) // 1-byte truncated SetComputeUnitLimit

		const nBlks = 260
		bhs := make([]string, nBlks)
		for b := 0; b < nBlks; b++ {
			bhs[b] = synthBlockhash(fmt.Sprintf("p2b-bh-%d", b))
		}
		blocks := make([]string, 0, nBlks)
		prev := bh0
		for b := 0; b < nBlks; b++ {
			slot := 980000 + b
			var txsStr string
			if b == nBlks-1 {
				// Block 259:
				// Tx A: ComputeBudget exact fee hit (5000 + ceil(200000*100000/1e6) = 25000), rbhAge = 259 (> 254!),
				//       AND isParsed exceptions: Tokenkeg raw + System raw + customProg parsed!
				txA := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":200000,"costUnits":205000,"err":null,"fee":25000,"innerInstructions":[],"postBalances":[975000,1,1,1,1],"postTokenBalances":[],"preBalances":[1000000,1,1,1,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":["%s"],"data":"3Bxs4NN8M2Yn4TLb","programId":"%s","stackHeight":1},{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1},{"parsed":{"info":{"x":1},"type":"customOp"},"program":"custom-prog","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
					pkAlice, pkCompBudget, pkSystemProg, pkTokenkeg, pkCustomProg,
					cbLimit(200000), pkCompBudget,
					cbPrice(100000), pkCompBudget,
					pkAlice, pkSystemProg,
					pkAlice, pkTokenkeg,
					pkCustomProg,
					bhs[0], // age = 259 (> 254!)
					synthSig("p2b-txA"))

				// Tx B: ComputeBudget DELIBERATE fee mismatch (2 sigs -> predicted 10000+20000=30000, actual 99999), rbhAge = 1
				txB := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":50000,"costUnits":50000,"err":null,"fee":99999,"innerInstructions":[],"postBalances":[875001,10000,1],"postTokenBalances":[],"preBalances":[975000,10000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":true,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":[],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s","%s"]},"version":"legacy"}`,
					pkAlice, pkBob, pkCompBudget,
					cbLimit(200000), pkCompBudget,
					cbPrice(100000), pkCompBudget,
					bhs[b-1], // age = 1
					synthSig("p2b-txB-1"), synthSig("p2b-txB-2"))

				// Tx C: ComputeBudget MaxUint64 cuPrice overflow test + truncated 1-byte CB instruction + external blockhash!
				txC := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":1500,"costUnits":1500,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[870001,1],"postTokenBalances":[],"preBalances":[875001,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":[],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
					pkAlice, pkCompBudget,
					cbLimit(1400000), pkCompBudget,
					cbPrice(^uint64(0)), pkCompBudget,
					cbTrunc, pkCompBudget,
					bhExternal, // external dict hit
					synthSig("p2b-txC"))

				txsStr = strings.Join([]string{txA, txB, txC}, ",")
			} else if b == 0 {
				// Block 0: normal customProg raw + Tokenkeg parsed so program->isParsed has clear majority opposite of Block 259 exceptions
				tx0 := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":2000,"costUnits":2500,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1,1],"postTokenBalances":[],"preBalances":[1000000,1,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1},{"accounts":["%s"],"data":"3","programId":"%s","stackHeight":1},{"parsed":{"info":{"account":"%s","authority":"%s","authorityType":"mintTokens","newAuthority":null},"type":"setAuthority"},"program":"spl-token","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
					pkAlice, pkCustomProg, pkTokenkeg,
					pkAlice, pkCustomProg,
					pkAlice, pkCustomProg,
					pkAlice, pkAlice, pkTokenkeg,
					bh0, synthSig("p2b-tx0"))
				txsStr = tx0
			}
			blk := fmt.Sprintf(`{"blockHeight":%d,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
				700000+b, slot, 1760005000+b, bhs[b], slot-1, prev, txsStr)
			blocks = append(blocks, blk)
			prev = bhs[b]
		}
		cases = append(cases, AdversarialCase{
			Name:        "v3_phase2b_isParsed_exceptions_computeBudget_fee_and_rbhAge_259",
			Description: "260 blocks testing rbhAge=259 (>254) & external dict, isParsed exceptions (System/Tokenkeg raw, customProg parsed), ComputeBudget fee hit/mismatch/MaxUint64-overflow/truncated",
			RawJSON:     wrapBlocks(blocks, "[", "\n,", "\n]"),
		})
	}

	// 14. V5 PubkeyDictV5: canonical ATAs (Tokenkeg & Token2022), non-canonical bump-exception ATA,
	//     CreateAccountWithSeed (lamports=2039280/space=165 hit + non-standard miss + empty/UTF-8/32B seeds)
	{
		rawAlice := synthPubkeyRaw("alice")
		rawMintA := synthPubkeyRaw("mintA")
		rawMintB := synthPubkeyRaw("mintB")
		rawTok := synthDecodeBase5832(pkTokenkeg)
		rawTok22 := synthDecodeBase5832(pkTokenzQd)

		canonATA1, altATA1 := synthFindATA(rawAlice, rawMintA, rawTok)
		canonATA2, altATA2 := synthFindATA(rawAlice, rawMintB, rawTok22)
		pkCanonATA1 := synthBase58(canonATA1[:])
		pkAltATA1 := synthBase58(altATA1[:])
		pkCanonATA2 := synthBase58(canonATA2[:])
		pkAltATA2 := synthBase58(altATA2[:])

		seedEmpty := ""
		seedStd := "wsol-seed-1"
		seedEsc := "seed:\n\"ok\"<>"
		seed32 := "0123456789abcdef0123456789abcdef"
		pkSeedEmpty := synthBase58(func() []byte { x := synthCreateWithSeed(rawAlice, seedEmpty, rawTok); return x[:] }())
		pkSeedStd := synthBase58(func() []byte { x := synthCreateWithSeed(rawAlice, seedStd, rawTok); return x[:] }())
		pkSeedEsc := synthBase58(func() []byte { x := synthCreateWithSeed(rawAlice, seedEsc, rawTok22); return x[:] }())
		pkSeed32 := synthBase58(func() []byte { x := synthCreateWithSeed(rawAlice, seed32, rawTok); return x[:] }())

		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":30000,"costUnits":35000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[90000000,2039280,2039280,2039280,2039280,2039280,5000000,2039280,2039280,1,1,1,1,1],"postTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"1000","decimals":6,"uiAmount":0.001,"uiAmountString":"0.001"}},{"accountIndex":2,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"2000","decimals":6,"uiAmount":0.002,"uiAmountString":"0.002"}},{"accountIndex":3,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"3000","decimals":9,"uiAmount":0.000003,"uiAmountString":"0.000003"}},{"accountIndex":4,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"4000","decimals":9,"uiAmount":0.000004,"uiAmountString":"0.000004"}}],"preBalances":[100000000,0,0,0,0,0,0,0,0,1,1,1,1,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"parsed":{"info":{"base":"%s","lamports":2039280,"newAccount":"%s","owner":"%s","seed":"%s","source":"%s","space":165},"type":"createAccountWithSeed"},"program":"system","programId":"%s","stackHeight":1},{"parsed":{"info":{"base":"%s","lamports":5000000,"newAccount":"%s","owner":"%s","seed":"","source":"%s","space":200},"type":"createAccountWithSeed"},"program":"system","programId":"%s","stackHeight":1},{"parsed":{"info":{"base":"%s","lamports":2039280,"newAccount":"%s","owner":"%s","seed":"seed:\n\"ok\"<>","source":"%s","space":165},"type":"createAccountWithSeed"},"program":"system","programId":"%s","stackHeight":1},{"parsed":{"info":{"base":"%s","lamports":2039280,"newAccount":"%s","owner":"%s","seed":"%s","source":"%s","space":165},"type":"createAccountWithSeed"},"program":"system","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkMintA, pkAlice, pkTokenkeg,
			pkMintA, pkAlice, pkTokenkeg,
			pkMintB, pkAlice, pkTokenzQd,
			pkMintB, pkAlice, pkTokenzQd,
			pkAlice, pkCanonATA1, pkAltATA1, pkCanonATA2, pkAltATA2, pkSeedStd, pkSeedEmpty, pkSeedEsc, pkSeed32,
			pkMintA, pkMintB, pkSystemProg, pkTokenkeg, pkTokenzQd,
			pkAlice, pkSeedStd, pkTokenkeg, seedStd, pkAlice, pkSystemProg,
			pkAlice, pkSeedEmpty, pkTokenkeg, pkAlice, pkSystemProg,
			pkAlice, pkSeedEsc, pkTokenzQd, pkAlice, pkSystemProg,
			pkAlice, pkSeed32, pkTokenkeg, seed32, pkAlice, pkSystemProg,
			bh0, synthSig("v5-pkdict-1"))
		blk := fmt.Sprintf(`{"blockHeight":800,"blockNumber":990000,"blockTime":1760010000,"blockhash":"%s","parentSlot":989999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "v5_pubkey_dict_ata_bump_exc_and_create_with_seed",
			Description: "Canonical + non-canonical bump-exception ATAs (Tokenkeg & Token2022) and CreateAccountWithSeed (lamports=2039280/space=165 hits & misses, empty/escaped/32B seeds)",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 15. V5 Signatures S3: on-curve R, off-curve R, non-canonical y>=p R, y=1 edge R, sig[63]<16 & sig[63]>=16, multi-sig
	{
		rOn1 := synthOnCurve32("s3-on-1")
		rOn2 := synthOnCurve32("s3-on-2")
		rOff1 := synthOffCurve32("s3-off-1")
		rOff2 := synthOffCurve32("s3-off-2")
		var rNonCanonY [32]byte // y = 2^255 - 1 >= p
		for i := 0; i < 31; i++ {
			rNonCanonY[i] = 0xFF
		}
		rNonCanonY[31] = 0x7F
		var rY1Pos, rY1Neg [32]byte // y = 1 (x = 0, sign=0 and sign=1)
		rY1Pos[0] = 1
		rY1Neg[0] = 1
		rY1Neg[31] = 0x80

		sigs := []string{
			synthSigCustom(rOn1, "1", 0x05),       // on-curve, <16 (fast path)
			synthSigCustom(rOn2, "2", 0xAB),       // on-curve, >=16
			synthSigCustom(rOff1, "3", 0x02),      // off-curve, <16
			synthSigCustom(rOff2, "4", 0xFF),      // off-curve, >=16
			synthSigCustom(rNonCanonY, "5", 0x00), // y >= p, <16
			synthSigCustom(rY1Pos, "6", 0x0F),     // y=1 sign=0, boundary 15
			synthSigCustom(rY1Neg, "7", 0x10),     // y=1 sign=1, boundary 16
		}
		txs := make([]string, 0, len(sigs))
		for i, sig := range sigs {
			sigArr := fmt.Sprintf(`"%s"`, sig)
			if i == 0 {
				// Multi-sig tx mixing on-curve + off-curve + high-byte
				sigArr = fmt.Sprintf(`"%s","%s","%s"`, sigs[0], sigs[2], sigs[3])
			}
			tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":1500,"costUnits":2000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":[%s]},"version":"legacy"}`,
				pkAlice, pkSystemProg, pkAlice, pkSystemProg, bh0, sigArr)
			txs = append(txs, tx)
		}
		blk := fmt.Sprintf(`{"blockHeight":810,"blockNumber":991000,"blockTime":1760011000,"blockhash":"%s","parentSlot":990999,"previousBlockhash":"%s","transactions":[%s]}`,
			bh1, bh0, strings.Join(txs, ","))
		cases = append(cases, AdversarialCase{
			Name:        "v5_signatures_s3_oncurve_offcurve_and_high_byte63",
			Description: "Ed25519 S3 edge cases: on-curve/off-curve/y>=p/y=1 R points combined with sig[63] in {0,2,5,15,16,171,255} and multi-sig txs",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 16. V5 RawInstrAccounts 5I+++: >= 90 txs crossing MultiKey(2, thr=75), AK0Pred, DerivedPred ATA & WSOL-ATA,
	//     duplicate slots, non-canonical ATA miss, inner parent refs, and external account (0xFF escape)
	{
		const pkWSOL = "So11111111111111111111111111111111111111112"
		rawWSOL := synthDecodeBase5832(pkWSOL)
		rawTok := synthDecodeBase5832(pkTokenkeg)
		rawMintA := synthPubkeyRaw("mintA")
		pk5IProg := synthPubkey("v5-5i-prog")

		const nTx = 90
		txs := make([]string, 0, nTx)
		for i := 0; i < nTx; i++ {
			ownerTag := fmt.Sprintf("5i-user-%d", i%12)
			rawOwner := synthPubkeyRaw(ownerTag)
			pkOwner := synthBase58(rawOwner[:])
			ataA, altA := synthFindATA(rawOwner, rawMintA, rawTok)
			wsolATA, _ := synthFindATA(rawOwner, rawWSOL, rawTok)
			pkATAA := synthBase58(ataA[:])
			pkAltA := synthBase58(altA[:])
			pkWsolATA := synthBase58(wsolATA[:])

			// Slot 5 varies between pkBob, pkCarol, and pkOutside1 (not in accountKeys -> 0xFF escape!)
			varySlot := pkBob
			if i%7 == 0 {
				varySlot = pkCarol
			} else if i%11 == 0 {
				varySlot = pkOutside1
			}
			// Slot 2 is real ATA most of the time, non-ATA miss on i%9==0
			ataSlot := pkATAA
			if i%9 == 0 {
				ataSlot = pkAltA
			}
			tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":20000,"costUnits":25000,"err":null,"fee":5000,"innerInstructions":[{"index":0,"instructions":[{"accounts":["%s","%s","%s","%s"],"data":"3","programId":"%s","stackHeight":2}]}],"postBalances":[995000,10000,10000,2039280,2039280,2039280,1,1,1,1],"postTokenBalances":[],"preBalances":[1000000,10000,10000,2039280,2039280,2039280,1,1,1,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s","%s","%s","%s","%s","%s","%s","%s"],"data":"2","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
				pkOwner, pkATAA, varySlot, pkTokenkeg, pk5IProg,
				pkOwner, pkBob, pkCarol, pkATAA, pkAltA, pkWsolATA, pkMintA, pkWSOL, pkTokenkeg, pk5IProg,
				pkOwner, pkMintA, ataSlot, pkWsolATA, pkOwner, varySlot, pkAltA, pkTokenkeg, pk5IProg,
				bh0, synthSig(fmt.Sprintf("v5-5i-%d", i)))
			txs = append(txs, tx)
		}
		blk := fmt.Sprintf(`{"blockHeight":820,"blockNumber":992000,"blockTime":1760012000,"blockhash":"%s","parentSlot":991999,"previousBlockhash":"%s","transactions":[%s]}`,
			bh1, bh0, strings.Join(txs, ","))
		cases = append(cases, AdversarialCase{
			Name:        "v5_raw_accounts_5ippp_dag_multikey_and_ext",
			Description: "90 txs crossing 5I+++ MultiKey(2,thr=75) with AK0Pred, DerivedPred ATA/WSOL-ATA hits & misses, dup slots, inner refs, and external 0xFF accounts",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 17. V5 RawData V6: VecUnroll (OPT-4), Borsh-shift unaligned fields (OPT-3b), Cross-prog intra-tx span dedup (OPT-1),
	//     Slippage-BPS (OPT-3d), and ComputeBudget V6 lengths {1,5,6,9,37,69,80} (OPT-5)
	{
		pkVecProg := synthPubkey("v5-vec-prog")
		pkShiftProg := synthPubkey("v5-shift-prog")
		pkSpanProgA := synthPubkey("v5-span-progA")
		pkSpanProgB := synthPubkey("v5-span-progB")
		pkSlipProg := synthPubkey("v5-slip-prog")

		vecDisc := []byte{0x8d, 0xe6, 0xd6, 0xf2, 0x11, 0x22, 0x33, 0x44}
		shiftDisc := []byte{0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee}
		slipDisc := []byte{0x55, 0x44, 0x33, 0x22, 0x11, 0x00, 0xfe, 0xed}

		const blkSlot = uint64(993000)
		const blkTime = uint64(1760013000)
		const nTx = 40
		txs := make([]string, 0, nTx)
		bal := uint64(9_000_000_000)

		for i := 0; i < nTx; i++ {
			preBal := bal
			delta := uint64(1_000_000 + i*12345)
			bal += delta

			// OPT-4 VecUnroll payload: 8B disc + 4B u32 count + count*32B records
			// On i==38 emit malformed non-multiple length (15 bytes); on i==39 count=0 (12 bytes)
			var vecPay []byte
			if i == 38 {
				vecPay = make([]byte, 15)
				copy(vecPay[:8], vecDisc)
				vecPay[14] = 0x77
			} else {
				cnts := []int{1, 2, 3, 5, 8, 2, 4, 1}
				cnt := cnts[i%len(cnts)]
				if i == 39 {
					cnt = 0
				}
				vecPay = make([]byte, 12+cnt*32)
				copy(vecPay[:8], vecDisc)
				binary.LittleEndian.PutUint32(vecPay[8:12], uint32(cnt))
				for r := 0; r < cnt; r++ {
					off := 12 + r*32
					binary.LittleEndian.PutUint64(vecPay[off:off+8], uint64(r+1)*1000+uint64(i))
					binary.LittleEndian.PutUint64(vecPay[off+8:off+16], blkTime)
					binary.LittleEndian.PutUint64(vecPay[off+16:off+24], delta)
					binary.LittleEndian.PutUint64(vecPay[off+24:off+32], uint64(r))
				}
			}

			// OPT-3b Borsh-shift payload: 8B disc + 1B flag + unaligned u64s at 9, 17, 25, 33 (41B total)
			var shiftPay [41]byte
			copy(shiftPay[:8], shiftDisc)
			shiftPay[8] = byte(i & 1)
			v0 := blkTime
			if i == 37 {
				v0 = ^uint64(0)
			}
			binary.LittleEndian.PutUint64(shiftPay[9:17], v0)
			binary.LittleEndian.PutUint64(shiftPay[17:25], delta)
			binary.LittleEndian.PutUint64(shiftPay[25:33], bal)
			binary.LittleEndian.PutUint64(shiftPay[33:41], v0+delta) // wrapping u64!

			// OPT-1 Cross-prog intra-tx span dedup: shared 64B span embedded at offset 8 in progA (80B) and offset 24 in progB (96B)
			sharedSpan := make([]byte, 64)
			for k := 0; k < 64; k++ {
				sharedSpan[k] = byte((i*37 + k*13 + 7) & 0xFF)
			}
			spanA := make([]byte, 80)
			copy(spanA[:8], []byte{0x10, 0x20, 0x30, 0x40, 0x50, 0x60, 0x70, 0x80})
			copy(spanA[8:72], sharedSpan)
			binary.LittleEndian.PutUint64(spanA[72:80], delta)
			spanB := make([]byte, 96)
			copy(spanB[:8], []byte{0x90, 0x80, 0x70, 0x60, 0x50, 0x40, 0x30, 0x20})
			binary.LittleEndian.PutUint64(spanB[8:16], blkSlot)
			binary.LittleEndian.PutUint64(spanB[16:24], uint64(i))
			copy(spanB[24:88], sharedSpan)
			if i == 36 {
				spanB[50] ^= 0x01 // 1-byte mutation -> partial/miss test
			}
			binary.LittleEndian.PutUint64(spanB[88:96], preBal)

			// OPT-3d Slippage-BPS: 8B disc + u64 minOut (100 bps floor) + u64 maxIn (50 bps ceil) = 24B
			var slipPay [24]byte
			copy(slipPay[:8], slipDisc)
			minOut := (delta * (10000 - 100)) / 10000
			maxIn := (delta*(10000+50) + 9999) / 10000
			if i == 35 {
				minOut += 99999 // deliberate miss
			}
			binary.LittleEndian.PutUint64(slipPay[8:16], minOut)
			binary.LittleEndian.PutUint64(slipPay[16:24], maxIn)

			// OPT-5 ComputeBudget V6 varied payload lengths {5, 9(price), 9(custom), 6, 37, 69, 1, 80}
			var cbExtra []byte
			switch i % 8 {
			case 0:
				cbExtra = make([]byte, 5)
				cbExtra[0] = 0x02
				binary.LittleEndian.PutUint32(cbExtra[1:5], 200000+uint32(i*1000))
			case 1:
				cbExtra = make([]byte, 9)
				cbExtra[0] = 0x03
				binary.LittleEndian.PutUint64(cbExtra[1:9], 50000)
			case 2:
				cbExtra = make([]byte, 9)
				cbExtra[0] = 0x09 // non-price 9B CB
				binary.LittleEndian.PutUint64(cbExtra[1:9], uint64(i+1))
			case 3:
				cbExtra = []byte{0x04, 0x01, 0x02, 0x03, 0x04, byte(i)} // len 6
			case 4:
				cbExtra = make([]byte, 37) // 5B hdr + 32B random crypto tail
				cbExtra[0] = 0x05
				h := sha256.Sum256([]byte(fmt.Sprintf("cb37-%d", i)))
				copy(cbExtra[5:37], h[:])
			case 5:
				cbExtra = make([]byte, 69) // 5B hdr + 64B random crypto tail
				cbExtra[0] = 0x06
				h1 := sha256.Sum256([]byte(fmt.Sprintf("cb69a-%d", i)))
				h2 := sha256.Sum256([]byte(fmt.Sprintf("cb69b-%d", i)))
				copy(cbExtra[5:37], h1[:])
				copy(cbExtra[37:69], h2[:])
			case 6:
				cbExtra = []byte{0x02} // len 1 truncated
			default:
				cbExtra = make([]byte, 80) // len 80 fallback
				cbExtra[0] = 0x07
				cbExtra[79] = byte(i)
			}

			fmtUI := func(v uint64) (string, string) {
				whole := v / 1_000_000
				frac := v % 1_000_000
				if frac == 0 {
					return fmt.Sprintf("%d.0", whole), fmt.Sprintf("%d", whole)
				}
				fStr := strings.TrimRight(fmt.Sprintf("%06d", frac), "0")
				s := fmt.Sprintf("%d.%s", whole, fStr)
				return s, s
			}
			preF, preS := fmtUI(preBal)
			postF, postS := fmtUI(bal)

			tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":80000,"costUnits":85000,"err":null,"fee":5000,"innerInstructions":[{"index":1,"instructions":[{"accounts":["%s"],"data":"%s","programId":"%s","stackHeight":2},{"accounts":["%s"],"data":"%s","programId":"%s","stackHeight":2}]}],"postBalances":[995000,2039280,1,1,1,1,1,1,1],"postTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"preBalances":[1000000,2039280,1,1,1,1,1,1,1],"preTokenBalances":[{"accountIndex":1,"mint":"%s","owner":"%s","programId":"%s","uiTokenAmount":{"amount":"%d","decimals":6,"uiAmount":%s,"uiAmountString":"%s"}}],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":[],"data":"%s","programId":"%s","stackHeight":1},{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":1},{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":1},{"accounts":["%s","%s"],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
				pkAlice, synthBase58(spanA), pkSpanProgA,
				pkAlice, synthBase58(spanB), pkSpanProgB,
				pkMintA, pkAlice, pkTokenkeg, bal, postF, postS,
				pkMintA, pkAlice, pkTokenkeg, preBal, preF, preS,
				pkAlice, pkATA1, pkCompBudget, pkVecProg, pkShiftProg, pkSpanProgA, pkSpanProgB, pkSlipProg, pkTokenkeg,
				synthBase58(cbExtra), pkCompBudget,
				pkAlice, pkATA1, synthBase58(vecPay), pkVecProg,
				pkAlice, pkATA1, synthBase58(shiftPay[:]), pkShiftProg,
				pkAlice, pkATA1, synthBase58(slipPay[:]), pkSlipProg,
				bh0, synthSig(fmt.Sprintf("v5-rawdata-%d", i)))
			txs = append(txs, tx)
		}
		blk := fmt.Sprintf(`{"blockHeight":830,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
			blkSlot, blkTime, bh1, blkSlot-1, bh0, strings.Join(txs, ","))
		cases = append(cases, AdversarialCase{
			Name:        "v5_rawdata_vec_unroll_borsh_shift_span_dedup_slippage_cb",
			Description: "40 txs exercising RawData V6: VecUnroll (0..8 elems + malformed), Borsh-shift unaligned u64s, cross-prog span dedup, slippage-BPS, and CB lengths {1,5,6,9,37,69,80}",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 18. V5 ReturnData V6: exact match, partial substring (rd inside instr & instr inside rd with prefix/suffix), empty, unique 288B
	{
		rawInstr1 := make([]byte, 140)
		for i := range rawInstr1 {
			rawInstr1[i] = byte((i*17 + 3) & 0xFF)
		}
		rdExact := rawInstr1
		rdSubInsideInstr := rawInstr1[19 : 19+48] // 48B slice embedded inside 140B raw instr

		rawInstr2 := make([]byte, 64)
		for i := range rawInstr2 {
			rawInstr2[i] = byte((i*29 + 11) & 0xFF)
		}
		rdContainingInstr := make([]byte, 120) // 20B prefix + 64B rawInstr2 + 36B suffix
		for i := 0; i < 20; i++ {
			rdContainingInstr[i] = byte(0xA0 + i)
		}
		copy(rdContainingInstr[20:84], rawInstr2)
		for i := 84; i < 120; i++ {
			rdContainingInstr[i] = byte(0x50 + i)
		}

		rdUnique288 := make([]byte, 288)
		for i := range rdUnique288 {
			rdUnique288[i] = byte((i*41 + 9) & 0xFF)
		}

		rdCases := []struct {
			instrData []byte
			rdData    []byte
		}{
			{rawInstr1, rdExact},
			{rawInstr1, rdSubInsideInstr},
			{rawInstr2, rdContainingInstr},
			{rawInstr2, []byte{}},
			{rawInstr2, rdUnique288},
		}
		txs := make([]string, 0, len(rdCases))
		for i, rc := range rdCases {
			tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":10000,"costUnits":12000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"returnData":{"data":["%s","base64"],"programId":"%s"},"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"%s","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
				base64.StdEncoding.EncodeToString(rc.rdData), pkCustomProg,
				pkAlice, pkCustomProg,
				pkAlice, synthBase58(rc.instrData), pkCustomProg,
				bh0, synthSig(fmt.Sprintf("v5-rd-%d", i)))
			txs = append(txs, tx)
		}
		blk := fmt.Sprintf(`{"blockHeight":840,"blockNumber":994000,"blockTime":1760014000,"blockhash":"%s","parentSlot":993999,"previousBlockhash":"%s","transactions":[%s]}`,
			bh1, bh0, strings.Join(txs, ","))
		cases = append(cases, AdversarialCase{
			Name:        "v5_returndata_partial_substring_and_edge_cases",
			Description: "ReturnData V6: exact match, partial substring (rd inside instr & instr inside rd with prefix/suffix), empty base64, unique 288B payload",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 19. V5 ParsedInstrStrings V6: hex memos (lower, upper, mixed-case, 0x, 0X, prefix:hex, odd-len, empty, escaped quotes)
	{
		memos := []string{
			`deadbeef0123456789abcdef01234567`,
			`DEADBEEF0123456789ABCDEF`,
			`DeAdBeEf0123456789aBcDeF`,
			`0xdeadbeef00ff`,
			`0XDEADBEEF00FF`,
			`order:0123456789abcdef0123456789abcdef`,
			`id:0x0123abcd`,
			`abc`,
			`0x123`,
			`p:abcde`,
			``,
			`hex:\"deadbeef\"\n`,
		}
		var instrs []string
		for _, m := range memos {
			instrs = append(instrs, fmt.Sprintf(`{"parsed":"%s","program":"spl-memo","programId":"%s","stackHeight":1}`, m, pkMemoV2))
		}
		tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":15000,"costUnits":18000,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[%s],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
			pkAlice, pkMemoV2, strings.Join(instrs, ","), bh0, synthSig("v5-hexmemo-1"))
		blk := fmt.Sprintf(`{"blockHeight":850,"blockNumber":995000,"blockTime":1760015000,"blockhash":"%s","parentSlot":994999,"previousBlockhash":"%s","transactions":[%s]}`, bh1, bh0, tx)
		cases = append(cases, AdversarialCase{
			Name:        "v5_parsed_strings_hex_memos_and_case_preservation",
			Description: "ParsedInstrStrings V6 hex memos: lower/upper/mixed-case, 0x/0X, prefix:hex, odd-len, empty, and JSON escapes",
			RawJSON:     wrapBlocks([]string{blk}, "[", "\n,", "\n]"),
		})
	}

	// 20. V5 SuperTx V6: 270 distinct K5 buckets (>256 spillover into bucket 255), ak0 CU delta & rbhAge mod-254,
	//     plus non-ASCII-sorted JSON keys & pretty-printed whitespace fallback
	{
		const nDistinct = 270
		bhs := []string{bh0, bh1, bh2, bh3}
		var blocks []string
		for b := 0; b < 3; b++ {
			var txs []string
			startIdx := b * 90
			for i := 0; i < 90; i++ {
				id := startIdx + i
				prog := synthPubkey(fmt.Sprintf("k5-spill-prog-%d", id))
				cu := uint64(0)
				switch i % 4 {
				case 0:
					cu = 0
				case 1:
					cu = 1400000
				case 2:
					cu = uint64(id * 37)
				case 3:
					cu = 500000 - uint64(i*100)
				}
				rbh := bhs[i%len(bhs)]
				if i%13 == 0 {
					rbh = bhExternal
				}
				tx := fmt.Sprintf(`{"meta":{"computeUnitsConsumed":%d,"costUnits":%d,"err":null,"fee":5000,"innerInstructions":[],"postBalances":[995000,1],"postTokenBalances":[],"preBalances":[1000000,1],"preTokenBalances":[],"rewards":null,"status":{"Ok":null}},"transaction":{"message":{"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true},{"pubkey":"%s","signer":false,"source":"transaction","writable":false}],"instructions":[{"accounts":["%s"],"data":"2","programId":"%s","stackHeight":1}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":"legacy"}`,
					cu, cu+5000, pkAlice, prog, pkAlice, prog, rbh, synthSig(fmt.Sprintf("v5-k5-%d", id)))
				txs = append(txs, tx)
			}
			// On block 2, append a non-ASCII-sorted key order tx to verify byte-exact tx fallback
			if b == 2 {
				nonCanonTx := fmt.Sprintf(`{"version":"legacy","transaction":{"signatures":["%s"],"message":{"recentBlockhash":"%s","instructions":[],"accountKeys":[{"pubkey":"%s","signer":true,"source":"transaction","writable":true}]}},"meta":{"status":{"Ok":null},"rewards":null,"preTokenBalances":[],"preBalances":[1000000],"postTokenBalances":[],"postBalances":[995000],"innerInstructions":[],"fee":5000,"err":null,"costUnits":2000,"computeUnitsConsumed":1000}}`,
					synthSig("v5-noncanon-tx"), bh0, pkAlice)
				txs = append(txs, nonCanonTx)
			}
			slot := 996000 + b
			blk := fmt.Sprintf(`{"blockHeight":%d,"blockNumber":%d,"blockTime":%d,"blockhash":"%s","parentSlot":%d,"previousBlockhash":"%s","transactions":[%s]}`,
				860+b, slot, 1760016000+b, bhs[b+1], slot-1, bhs[b], strings.Join(txs, ","))
			blocks = append(blocks, blk)
		}
		// Block 3: pretty-printed whitespace + non-ASCII key order at block level -> block RawFallback
		prettyBlk := fmt.Sprintf(`{ "blockNumber": 996003, "blockHeight": 863, "blockTime": 1760016003, "blockhash": "%s", "parentSlot": 996002, "previousBlockhash": "%s", "transactions": [] }`,
			synthBlockhash("pretty-bh"), bh3)
		blocks = append(blocks, prettyBlk)
		_ = nDistinct
		cases = append(cases, AdversarialCase{
			Name:        "v5_supertx_k5_270_buckets_spillover_and_noncanonical_json",
			Description: "270 distinct K5 buckets (>256 spillover), ak0 CU/rbhAge jumps, plus non-ASCII key-order tx and pretty-printed block fallback",
			RawJSON:     wrapBlocks(blocks, "[", "\n,", "\n]"),
		})
	}

	// 21. V8 Go-map randomized key order on EVERY object + Solana version:1 + message.transactionConfig (null, non-null, raw fallback) + omitted TB programId
	{
		tx1 := fmt.Sprintf(`{"version":1,"transaction":{"signatures":["%s"],"message":{"recentBlockhash":"%s","transactionConfig":{"priorityFee":10000,"computeUnitLimit":200000,"loadedAccountsDataSizeLimit":null,"heapSize":65536},"accountKeys":[{"writable":true,"pubkey":"%s","source":"transaction","signer":true},{"source":"transaction","pubkey":"%s","writable":true,"signer":false},{"signer":false,"source":"transaction","writable":false,"pubkey":"%s"}],"instructions":[{"stackHeight":1,"programId":"%s","program":"spl-token","parsed":{"type":"transferChecked","info":{"tokenAmount":{"uiAmount":2.5,"decimals":6,"amount":"2500000","uiAmountString":"2.5"},"source":"%s","mint":"%s","destination":"%s","authority":"%s"}}}]}},"meta":{"status":{"Ok":null},"fee":15000,"preBalances":[1000000,2039280,1],"postBalances":[985000,2039280,1],"innerInstructions":[],"preTokenBalances":[{"mint":"%s","accountIndex":1,"uiTokenAmount":{"uiAmountString":"5","uiAmount":5.0,"decimals":6,"amount":"5000000"},"owner":"%s"}],"postTokenBalances":[{"uiTokenAmount":{"decimals":6,"uiAmount":2.5,"amount":"2500000","uiAmountString":"2.5"},"programId":"%s","owner":"%s","mint":"%s","accountIndex":1}],"rewards":null,"computeUnitsConsumed":12000,"costUnits":16000,"err":null}}`,
			synthSig("v8-v1-1"), bh0, pkAlice, pkATA1, pkTokenkeg, pkTokenkeg, pkATA1, pkMintA, pkATA1, pkAlice,
			pkMintA, pkAlice, pkTokenkeg, pkAlice, pkMintA)
		tx2 := fmt.Sprintf(`{"transaction":{"message":{"instructions":[],"transactionConfig":{"extraFutureKey":true,"priorityFee":null},"accountKeys":[{"pubkey":"%s","writable":true,"signer":true,"source":"transaction"}],"recentBlockhash":"%s"},"signatures":["%s"]},"version":1,"meta":{"err":null,"costUnits":1200,"computeUnitsConsumed":450,"rewards":null,"preTokenBalances":[],"postTokenBalances":[],"innerInstructions":[],"postBalances":[995000],"preBalances":[1000000],"fee":5000,"status":{"Ok":null}}}`,
			pkAlice, bh0, synthSig("v8-v1-2"))
		blk := fmt.Sprintf(`{"blockTime":1770000123,"blockHeight":476497000,"blockNumber":476497001,"previousBlockhash":"%s","blockhash":"%s","parentSlot":476497000,"transactions":[%s,%s]}`,
			bh0, bh1, tx1, tx2)
		cases = append(cases, AdversarialCase{
			Name:        "v8_randomized_gomap_keyorder_and_v1_transactionConfig",
			Description: "Go-map randomized key order on every object, Solana version:1, message.transactionConfig (structured + raw fallback), omitted TB programId",
			RawJSON:     wrapBlocks([]string{blk}, "[", ",", "]"),
		})
	}

	return cases
}
