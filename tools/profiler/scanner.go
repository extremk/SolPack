package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"strconv"
	"strings"
)

const voteProgramID = "Vote111111111111111111111111111111111111111"

// formatGoJSONFloat reproduces encoding/json's exact float64 serialization.
func formatGoJSONFloat(f float64, buf []byte) []byte {
	abs := math.Abs(f)
	fm := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		fm = 'e'
	}
	b := strconv.AppendFloat(buf[:0], f, fm, -1, 64)
	if fm == 'e' {
		n := len(b)
		if n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	return b
}

func formatPyRyuFloat(f float64, buf []byte) []byte {
	b := formatGoJSONFloat(f, buf)
	hasDotOrE := false
	for _, c := range b {
		if c == '.' || c == 'e' || c == 'E' {
			hasDotOrE = true
			break
		}
	}
	if !hasDotOrE {
		b = append(b, '.', '0')
	}
	return b
}

func deriveUiAmountString(amount string, decimals int) string {
	if decimals == 0 {
		return amount
	}
	if amount == "0" {
		return "0"
	}
	var sb strings.Builder
	if len(amount) <= decimals {
		sb.Grow(decimals + 2)
		sb.WriteString("0.")
		for i := 0; i < decimals-len(amount); i++ {
			sb.WriteByte('0')
		}
		sb.WriteString(amount)
	} else {
		sb.Grow(len(amount) + 1)
		split := len(amount) - decimals
		sb.WriteString(amount[:split])
		sb.WriteByte('.')
		sb.WriteString(amount[split:])
	}
	s := sb.String()
	i := len(s)
	for i > 0 && s[i-1] == '0' {
		i--
	}
	if i > 0 && s[i-1] == '.' {
		i--
	}
	if i == 0 {
		return "0"
	}
	return s[:i]
}

// jsonScanner is a low-level exact byte-slice scanner for a single block.
type jsonScanner struct {
	data       []byte
	pos        int
	ws         *WorkerStats
	b58DecBuf  []byte
	b58EncBuf  []byte
	floatBuf   []byte
	pathBuf    []string
	blockIndex int
}

func (s *jsonScanner) skipWS(countToken bool) {
	start := s.pos
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\t', '\r', '\n':
			s.pos++
		default:
			if countToken && s.pos > start {
				s.ws.TokenBytes.Whitespace += uint64(s.pos - start)
			}
			return
		}
	}
	if countToken && s.pos > start {
		s.ws.TokenBytes.Whitespace += uint64(s.pos - start)
	}
}

// scanString scans a JSON string starting at opening '"'. Returns inner slice (raw, unescaped), full start/end.
func (s *jsonScanner) scanString() (inner []byte, rawStart, rawEnd int, hasEsc bool, err error) {
	rawStart = s.pos
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return nil, 0, 0, false, fmt.Errorf("expected '\"' at %d", s.pos)
	}
	s.pos++
	contentStart := s.pos
	for s.pos < len(s.data) {
		c := s.data[s.pos]
		if c == '"' {
			inner = s.data[contentStart:s.pos]
			s.pos++
			rawEnd = s.pos
			return inner, rawStart, rawEnd, hasEsc, nil
		}
		if c == '\\' {
			hasEsc = true
			s.pos += 2
			continue
		}
		s.pos++
	}
	return nil, 0, 0, false, fmt.Errorf("unterminated string at %d", rawStart)
}

func (s *jsonScanner) scanNumber() (raw []byte, isFloat bool, err error) {
	start := s.pos
	if s.pos < len(s.data) && s.data[s.pos] == '-' {
		s.pos++
	}
	for s.pos < len(s.data) && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
		s.pos++
	}
	if s.pos < len(s.data) && s.data[s.pos] == '.' {
		isFloat = true
		s.pos++
		for s.pos < len(s.data) && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			s.pos++
		}
	}
	if s.pos < len(s.data) && (s.data[s.pos] == 'e' || s.data[s.pos] == 'E') {
		isFloat = true
		s.pos++
		if s.pos < len(s.data) && (s.data[s.pos] == '+' || s.data[s.pos] == '-') {
			s.pos++
		}
		for s.pos < len(s.data) && s.data[s.pos] >= '0' && s.data[s.pos] <= '9' {
			s.pos++
		}
	}
	if s.pos == start {
		return nil, false, fmt.Errorf("expected number at %d", start)
	}
	return s.data[start:s.pos], isFloat, nil
}

// skipValue advances past one complete JSON value without recording stats. Returns [start, end).
func (s *jsonScanner) skipValue() (int, int, error) {
	s.skipWS(false)
	start := s.pos
	if s.pos >= len(s.data) {
		return 0, 0, fmt.Errorf("unexpected EOF at %d", s.pos)
	}
	switch s.data[s.pos] {
	case '{':
		s.pos++
		s.skipWS(false)
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			s.pos++
			return start, s.pos, nil
		}
		for {
			s.skipWS(false)
			if _, _, _, _, err := s.scanString(); err != nil {
				return 0, 0, err
			}
			s.skipWS(false)
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return 0, 0, fmt.Errorf("expected ':' at %d", s.pos)
			}
			s.pos++
			if _, _, err := s.skipValue(); err != nil {
				return 0, 0, err
			}
			s.skipWS(false)
			if s.pos < len(s.data) && s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.pos < len(s.data) && s.data[s.pos] == '}' {
				s.pos++
				return start, s.pos, nil
			}
			return 0, 0, fmt.Errorf("expected ',' or '}' at %d", s.pos)
		}
	case '[':
		s.pos++
		s.skipWS(false)
		if s.pos < len(s.data) && s.data[s.pos] == ']' {
			s.pos++
			return start, s.pos, nil
		}
		for {
			if _, _, err := s.skipValue(); err != nil {
				return 0, 0, err
			}
			s.skipWS(false)
			if s.pos < len(s.data) && s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.pos < len(s.data) && s.data[s.pos] == ']' {
				s.pos++
				return start, s.pos, nil
			}
			return 0, 0, fmt.Errorf("expected ',' or ']' at %d", s.pos)
		}
	case '"':
		_, _, end, _, err := s.scanString()
		return start, end, err
	case 't':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "true" {
			s.pos += 4
			return start, s.pos, nil
		}
		return 0, 0, fmt.Errorf("invalid literal at %d", s.pos)
	case 'f':
		if s.pos+5 <= len(s.data) && string(s.data[s.pos:s.pos+5]) == "false" {
			s.pos += 5
			return start, s.pos, nil
		}
		return 0, 0, fmt.Errorf("invalid literal at %d", s.pos)
	case 'n':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "null" {
			s.pos += 4
			return start, s.pos, nil
		}
		return 0, 0, fmt.Errorf("invalid literal at %d", s.pos)
	default:
		_, _, err := s.scanNumber()
		return start, s.pos, err
	}
}

func (s *jsonScanner) auditStringEscapes(inner []byte, hasEsc bool, path string) {
	es := &s.ws.Escapes
	hasNonASCII := false
	hasRawHTML := false
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c >= 0x80 {
			hasNonASCII = true
			es.RawNonASCIIBytes++
		} else if c == '<' || c == '>' || c == '&' {
			hasRawHTML = true
		}
	}
	if hasNonASCII {
		es.RawNonASCII++
	}
	if hasRawHTML {
		es.RawHTMLChar++
	}
	if !hasEsc {
		return
	}
	es.StringsWithEscape++
	if es.Paths == nil {
		es.Paths = make(map[string]uint64)
	}
	es.Paths[path]++
	if len(es.Samples) < maxSamples {
		smp := string(inner)
		if len(smp) > 120 {
			smp = smp[:120] + "..."
		}
		es.Samples = append(es.Samples, path+" => "+smp)
	}
	for i := 0; i < len(inner); i++ {
		if inner[i] == '\\' && i+1 < len(inner) {
			i++
			switch inner[i] {
			case '"':
				es.EscQuote++
			case '\\':
				es.EscBackslash++
			case '/':
				es.EscSlash++
			case 'b':
				es.EscBackspace++
			case 'f':
				es.EscFormFeed++
			case 'n':
				es.EscNewline++
			case 'r':
				es.EscCR++
			case 't':
				es.EscTab++
			case 'u':
				if i+4 < len(inner) {
					hex4 := inner[i+1 : i+5]
					hasUpper := false
					for _, h := range hex4 {
						if h >= 'A' && h <= 'F' {
							hasUpper = true
						}
					}
					if hasUpper {
						es.EscUnicodeUpper++
					} else {
						es.EscUnicodeLower++
					}
					low := strings.ToLower(string(hex4))
					if low == "003c" || low == "003e" || low == "0026" {
						es.EscHTML++
					}
					i += 4
				}
			}
		}
	}
}

func (s *jsonScanner) auditNumber(raw []byte, isFloat bool, path string) {
	ns := &s.ws.Numbers
	if !isFloat {
		ns.TotalInts++
		if raw[0] == '-' {
			ns.NegInts++
		} else {
			if _, err := strconv.ParseUint(string(raw), 10, 64); err != nil {
				ns.OverflowUint64++
			}
		}
		return
	}
	ns.TotalFloats++
	if ns.FloatPaths == nil {
		ns.FloatPaths = make(map[string]uint64)
	}
	ns.FloatPaths[path]++
	rawStr := string(raw)
	if rawStr == "-0" || rawStr == "-0.0" {
		ns.FloatNegZero++
	}
	hasSci := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == 'e' {
			ns.FloatSciLower++
			hasSci = true
			if i+1 < len(raw) && raw[i+1] == '+' {
				ns.FloatSciPlus++
			}
			if i+3 < len(raw) && (raw[i+1] == '-' || raw[i+1] == '+') && raw[i+2] == '0' {
				ns.FloatSciLeadZero++
			}
		} else if c == 'E' {
			ns.FloatSciUpper++
			hasSci = true
			if i+1 < len(raw) && raw[i+1] == '+' {
				ns.FloatSciPlus++
			}
			if i+3 < len(raw) && (raw[i+1] == '-' || raw[i+1] == '+') && raw[i+2] == '0' {
				ns.FloatSciLeadZero++
			}
		}
	}
	if hasSci && len(ns.FloatSciSamples) < maxSamples {
		ns.FloatSciSamples = append(ns.FloatSciSamples, path+"="+rawStr)
	}
	if !hasSci {
		if strings.HasSuffix(rawStr, ".0") {
			ns.FloatTrailingDot0++
		} else if strings.ContainsRune(rawStr, '.') && raw[len(raw)-1] == '0' {
			ns.FloatTrailingZero++
		}
	}
	f, err := strconv.ParseFloat(rawStr, 64)
	if err == nil {
		goJSON := formatGoJSONFloat(f, s.floatBuf)
		if bytes.Equal(goJSON, raw) {
			ns.FloatMatchGoJSON++
		} else if len(ns.FloatMismatchSamples) < maxSamples {
			ns.FloatMismatchSamples = append(ns.FloatMismatchSamples, fmt.Sprintf("%s raw=%s goJSON=%s", path, rawStr, string(goJSON)))
		}
		pyRyu := formatPyRyuFloat(f, s.floatBuf)
		if bytes.Equal(pyRyu, raw) {
			ns.FloatMatchRyuDot0++
		}
		strG := strconv.AppendFloat(s.floatBuf[:0], f, 'g', -1, 64)
		if bytes.Equal(strG, raw) {
			ns.FloatMatchStrG++
		}
		strF := strconv.AppendFloat(s.floatBuf[:0], f, 'f', -1, 64)
		if bytes.Equal(strF, raw) {
			ns.FloatMatchStrF++
		}
	}
}

// pass1Walk walks the entire block JSON to collect exact TokenBytes, PathStats, Escapes, and Numbers.
func (s *jsonScanner) pass1Walk(path string) error {
	s.skipWS(true)
	if s.pos >= len(s.data) {
		return fmt.Errorf("unexpected EOF at %d", s.pos)
	}
	ps := s.ws.getPath(path)
	ps.TotalCount++

	switch s.data[s.pos] {
	case '{':
		ps.ObjectCount++
		s.ws.TokenBytes.Punctuation++
		s.pos++
		s.skipWS(true)
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			ps.EmptyObjectCount++
			s.ws.TokenBytes.Punctuation++
			s.pos++
			if ps.KeySets == nil {
				ps.KeySets = make(map[string]uint64)
			}
			ps.KeySets["<empty>"]++
			return nil
		}
		var keys []string
		prevKey := ""
		first := true
		outOfOrder := false
		for {
			s.skipWS(true)
			keyInner, kStart, kEnd, kEsc, err := s.scanString()
			if err != nil {
				return err
			}
			if kEsc {
				s.auditStringEscapes(keyInner, true, path+".<key>")
			}
			s.skipWS(true)
			if s.pos >= len(s.data) || s.data[s.pos] != ':' {
				return fmt.Errorf("expected ':' at %d", s.pos)
			}
			s.pos++
			// Key token includes quotes + key bytes + ':'
			s.ws.TokenBytes.KeyTokens += uint64(kEnd-kStart) + 1

			keyStr := string(keyInner)
			if !first {
				if keyStr < prevKey {
					outOfOrder = true
				} else if keyStr == prevKey {
					ps.DupKeyCount++
					if ps.DupKeySample == "" {
						ps.DupKeySample = keyStr
					}
				}
			}
			first = false
			prevKey = keyStr
			keys = append(keys, keyStr)

			childPath := path + "." + keyStr
			if err := s.pass1Walk(childPath); err != nil {
				return err
			}
			s.skipWS(true)
			if s.pos < len(s.data) && s.data[s.pos] == ',' {
				s.ws.TokenBytes.Punctuation++
				s.pos++
				continue
			}
			if s.pos < len(s.data) && s.data[s.pos] == '}' {
				s.ws.TokenBytes.Punctuation++
				s.pos++
				break
			}
			return fmt.Errorf("expected ',' or '}' at %d", s.pos)
		}
		if outOfOrder {
			ps.KeyOrderViol++
			if ps.KeyOrderSample == "" {
				ps.KeyOrderSample = strings.Join(keys, ",")
			}
			// Check for non-adjacent duplicates
			seen := make(map[string]struct{}, len(keys))
			for _, k := range keys {
				if _, dup := seen[k]; dup {
					ps.DupKeyCount++
					if ps.DupKeySample == "" {
						ps.DupKeySample = k
					}
				}
				seen[k] = struct{}{}
			}
		}
		ks := strings.Join(keys, ",")
		if ps.KeySets == nil {
			ps.KeySets = make(map[string]uint64)
		}
		if len(ps.KeySets) < 200 || ps.KeySets[ks] > 0 {
			ps.KeySets[ks]++
		}
		return nil

	case '[':
		ps.ArrayCount++
		s.ws.TokenBytes.Punctuation++
		s.pos++
		s.skipWS(true)
		if s.pos < len(s.data) && s.data[s.pos] == ']' {
			ps.EmptyArrayCount++
			s.ws.TokenBytes.Punctuation++
			s.pos++
			return nil
		}
		elemPath := path + "[]"
		for {
			if err := s.pass1Walk(elemPath); err != nil {
				return err
			}
			s.skipWS(true)
			if s.pos < len(s.data) && s.data[s.pos] == ',' {
				s.ws.TokenBytes.Punctuation++
				s.pos++
				continue
			}
			if s.pos < len(s.data) && s.data[s.pos] == ']' {
				s.ws.TokenBytes.Punctuation++
				s.pos++
				break
			}
			return fmt.Errorf("expected ',' or ']' at %d", s.pos)
		}
		return nil

	case '"':
		ps.StringCount++
		inner, _, _, hasEsc, err := s.scanString()
		if err != nil {
			return err
		}
		if len(inner) == 0 {
			ps.EmptyStringCount++
		}
		s.ws.TokenBytes.ValueQuotes += 2
		s.ws.TokenBytes.StringValueContent += uint64(len(inner))
		s.auditStringEscapes(inner, hasEsc, path)
		return nil

	case 't':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "true" {
			ps.BoolCount++
			s.ws.TokenBytes.BoolNullValueBytes += 4
			s.pos += 4
			return nil
		}
		return fmt.Errorf("invalid literal at %d", s.pos)

	case 'f':
		if s.pos+5 <= len(s.data) && string(s.data[s.pos:s.pos+5]) == "false" {
			ps.BoolCount++
			s.ws.TokenBytes.BoolNullValueBytes += 5
			s.pos += 5
			return nil
		}
		return fmt.Errorf("invalid literal at %d", s.pos)

	case 'n':
		if s.pos+4 <= len(s.data) && string(s.data[s.pos:s.pos+4]) == "null" {
			ps.NullCount++
			s.ws.TokenBytes.BoolNullValueBytes += 4
			s.pos += 4
			return nil
		}
		return fmt.Errorf("invalid literal at %d", s.pos)

	default:
		raw, isFloat, err := s.scanNumber()
		if err != nil {
			return err
		}
		if isFloat {
			ps.FloatCount++
		} else {
			ps.IntCount++
		}
		s.ws.TokenBytes.NumberValueBytes += uint64(len(raw))
		s.auditNumber(raw, isFloat, path)
		return nil
	}
}

// =========================================================================
// PASS 2: Solana Domain & Exact Semantic Byte Breakdown Analyzer
// =========================================================================

type parsedTBEntry struct {
	accountIndex int
	mint         string
	owner        string
	programId    string
	decimals     int
	amount       string
}

func (s *jsonScanner) auditTokenAmount(ta *TokenAmountAudit, amount, decimalsStr, uiAmtRaw, uiAmtStr string, uiAmtIsNull bool) {
	ta.Total++
	if amount == "0" {
		ta.AmountZero++
	}
	if _, err := strconv.ParseUint(amount, 10, 64); err != nil {
		ta.AmountNonUint64++
		if len(ta.AmountNonUint64Samp) < maxSamples {
			ta.AmountNonUint64Samp = append(ta.AmountNonUint64Samp, amount)
		}
	}
	dec, err := strconv.Atoi(decimalsStr)
	if err == nil {
		if ta.DecimalsDist == nil {
			ta.DecimalsDist = make(map[int]uint64)
		}
		ta.DecimalsDist[dec]++
	}
	derived := deriveUiAmountString(amount, dec)
	if derived == uiAmtStr {
		ta.UiAmountStrMatch++
	} else {
		ta.UiAmountStrMismatch++
		if len(ta.UiAmountStrMisSamp) < maxSamples {
			ta.UiAmountStrMisSamp = append(ta.UiAmountStrMisSamp, fmt.Sprintf("amt=%s dec=%d raw=%q derived=%q", amount, dec, uiAmtStr, derived))
		}
	}
	if uiAmtIsNull {
		ta.UiAmountNull++
		if len(ta.UiAmtNullSamp) < maxSamples {
			ta.UiAmtNullSamp = append(ta.UiAmtNullSamp, fmt.Sprintf("amt=%s dec=%d uiStr=%q", amount, dec, uiAmtStr))
		}
		return
	}
	isFloat := strings.ContainsAny(uiAmtRaw, ".eE")
	if isFloat {
		ta.UiAmountFloatToken++
	} else {
		ta.UiAmountIntToken++
	}
	if uiAmtRaw == uiAmtStr {
		ta.UiAmtMatchExactStr++
	} else if len(ta.UiAmtMisExactSamp) < maxSamples {
		ta.UiAmtMisExactSamp = append(ta.UiAmtMisExactSamp, fmt.Sprintf("amt=%s dec=%d uiAmt=%s uiStr=%s", amount, dec, uiAmtRaw, uiAmtStr))
	}

	f, ferr := strconv.ParseFloat(uiAmtStr, 64)
	if ferr == nil {
		goJ := formatGoJSONFloat(f, s.floatBuf)
		if string(goJ) == uiAmtRaw {
			ta.UiAmtMatchGoJSON++
		} else if len(ta.UiAmtMisGoJSONSamp) < maxSamples {
			ta.UiAmtMisGoJSONSamp = append(ta.UiAmtMisGoJSONSamp, fmt.Sprintf("amt=%s dec=%d uiAmt=%s goJSON=%s uiStr=%s", amount, dec, uiAmtRaw, string(goJ), uiAmtStr))
		}
		pyR := formatPyRyuFloat(f, s.floatBuf)
		if string(pyR) == uiAmtRaw {
			ta.UiAmtMatchPyFloat++
		}
		strG := strconv.AppendFloat(s.floatBuf[:0], f, 'g', -1, 64)
		if string(strG) == uiAmtRaw {
			ta.UiAmtMatchStrG++
		}
		strF := strconv.AppendFloat(s.floatBuf[:0], f, 'f', -1, 64)
		if string(strF) == uiAmtRaw {
			ta.UiAmtMatchStrF++
		}
	}
	// Also test parseFloat(amount) / 10^dec
	fa, ferr2 := strconv.ParseFloat(amount, 64)
	if ferr2 == nil {
		fv := fa / math.Pow10(dec)
		goJ2 := formatGoJSONFloat(fv, s.floatBuf)
		if string(goJ2) == uiAmtRaw {
			ta.UiAmtMatchF64Div++
		}
	}
}

func (s *jsonScanner) hashSig16(b []byte) [16]byte {
	var out [16]byte
	h1 := fnv.New64a()
	h1.Write(b)
	binary.LittleEndian.PutUint64(out[0:8], h1.Sum64())
	h2 := fnv.New64()
	h2.Write(b)
	h2.Write([]byte{0xff})
	binary.LittleEndian.PutUint64(out[8:16], h2.Sum64())
	return out
}

func (s *jsonScanner) pass2Block() (BlockSummary, error) {
	bs := BlockSummary{
		Index:   s.blockIndex,
		ByteLen: len(s.data),
	}
	blockStart := s.pos
	s.skipWS(false)
	if s.pos >= len(s.data) || s.data[s.pos] != '{' {
		return bs, fmt.Errorf("block must start with '{'")
	}
	s.pos++
	var blockAccounted uint64
	uniqueAKBlock := make(map[string]struct{}, 2048)
	uniqueRBHBlock := make(map[string]struct{}, 64)

	s.skipWS(false)
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		s.ws.SemBytes.BlockShellAndHeader += uint64(s.pos - blockStart)
		return bs, nil
	}

	for {
		s.skipWS(false)
		kInner, kStart, _, _, err := s.scanString()
		if err != nil {
			return bs, err
		}
		s.skipWS(false)
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			return bs, fmt.Errorf("expected ':' in block")
		}
		s.pos++
		s.skipWS(false)
		key := string(kInner)
		switch key {
		case "blockNumber":
			raw, _, err := s.scanNumber()
			if err != nil {
				return bs, err
			}
			v, _ := strconv.ParseInt(string(raw), 10, 64)
			bs.BlockNumber = v
			bs.HasBlockNumber = true
		case "blockHeight":
			if s.data[s.pos] == 'n' {
				_, _, err = s.skipValue()
			} else {
				raw, _, err2 := s.scanNumber()
				err = err2
				if err == nil {
					v, _ := strconv.ParseInt(string(raw), 10, 64)
					bs.BlockHeight = v
					bs.HasBlockHeight = true
				}
			}
			if err != nil {
				return bs, err
			}
		case "blockTime":
			if s.data[s.pos] == 'n' {
				_, _, err = s.skipValue()
			} else {
				raw, _, err2 := s.scanNumber()
				err = err2
				if err == nil {
					v, _ := strconv.ParseInt(string(raw), 10, 64)
					bs.BlockTime = v
					bs.HasBlockTime = true
				}
			}
			if err != nil {
				return bs, err
			}
		case "parentSlot":
			raw, _, err := s.scanNumber()
			if err != nil {
				return bs, err
			}
			v, _ := strconv.ParseInt(string(raw), 10, 64)
			bs.ParentSlot = v
			bs.HasParentSlot = true
		case "blockhash":
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return bs, err
			}
			bs.Blockhash = string(inner)
			s.ws.B58BlockhashTotal++
			if dec, ok, canon := decodeBase58Canonical(inner, s.b58DecBuf, s.b58EncBuf); ok && canon && len(dec) == 32 {
				s.ws.B58BlockhashValid++
			}
		case "previousBlockhash":
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return bs, err
			}
			bs.PreviousBlockhash = string(inner)
			s.ws.B58BlockhashTotal++
			if dec, ok, canon := decodeBase58Canonical(inner, s.b58DecBuf, s.b58EncBuf); ok && canon && len(dec) == 32 {
				s.ws.B58BlockhashValid++
			}
		case "rewards":
			if s.data[s.pos] == '[' {
				// count elements
				rStart := s.pos
				s.pos++
				s.skipWS(false)
				if s.data[s.pos] != ']' {
					for {
						if _, _, err := s.skipValue(); err != nil {
							return bs, err
						}
						bs.RewardsCount++
						s.ws.BlockRewardCount++
						s.skipWS(false)
						if s.data[s.pos] == ',' {
							s.pos++
							continue
						}
						if s.data[s.pos] == ']' {
							s.pos++
							break
						}
						return bs, fmt.Errorf("bad rewards array")
					}
				} else {
					s.pos++
				}
				_ = rStart
			} else {
				if _, _, err := s.skipValue(); err != nil {
					return bs, err
				}
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.BlockRewards += sz
			blockAccounted += sz
		case "transactions":
			if s.data[s.pos] != '[' {
				return bs, fmt.Errorf("transactions must be array")
			}
			s.pos++
			s.skipWS(false)
			if s.data[s.pos] == ']' {
				s.pos++
			} else {
				for {
					s.skipWS(false)
					txStart := s.pos
					isVote, isFail, err := s.pass2Tx(uniqueAKBlock, uniqueRBHBlock)
					if err != nil {
						return bs, err
					}
					txLen := uint64(s.pos - txStart)
					blockAccounted += txLen
					bs.TxCount++
					if isVote {
						bs.VoteTxCount++
						s.ws.VoteTxCount++
						s.ws.VoteTxBytes += txLen
					} else {
						s.ws.NonVoteTxBytes += txLen
					}
					if isFail {
						bs.FailedTxCount++
						s.ws.FailedTxCount++
						s.ws.FailedTxBytes += txLen
					}
					s.skipWS(false)
					if s.data[s.pos] == ',' {
						s.pos++
						continue
					}
					if s.data[s.pos] == ']' {
						s.pos++
						break
					}
					return bs, fmt.Errorf("expected ',' or ']' in transactions at %d", s.pos)
				}
			}
		default:
			if _, _, err := s.skipValue(); err != nil {
				return bs, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.BlockOther += sz
			blockAccounted += sz
		}
		s.skipWS(false)
		if s.pos < len(s.data) && s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.pos < len(s.data) && s.data[s.pos] == '}' {
			s.pos++
			break
		}
		return bs, fmt.Errorf("expected ',' or '}' in block at %d", s.pos)
	}
	bs.UniqueAKInBlock = len(uniqueAKBlock)
	bs.UniqueRBHInBlock = len(uniqueRBHBlock)
	s.ws.SemBytes.BlockShellAndHeader += uint64(len(s.data)) - blockAccounted
	return bs, nil
}

// pass2Tx scans one transaction object. Because "meta" appears BEFORE "transaction" (alphabetical!),
// we record slices/slices of meta & transaction to cross-check accountKeys against balances/tokenBalances/innerInstructions!
type txCrossData struct {
	akSet       map[string]int
	akList      []string
	hasVote     bool
	isFail      bool
	fee         uint64
	hasFee      bool
	cu          uint64
	hasCU       bool
	costUnits   uint64
	hasCostU    bool
	errRaw      string
	statusRaw   string
	preBal      []uint64
	postBal     []uint64
	preTB       []parsedTBEntry
	postTB      []parsedTBEntry
	innerStart  int
	innerEnd    int
	hasInner    bool
}

func (s *jsonScanner) pass2Tx(uniqueAKBlock, uniqueRBHBlock map[string]struct{}) (isVote bool, isFail bool, err error) {
	txStart := s.pos
	if s.data[s.pos] != '{' {
		return false, false, fmt.Errorf("tx must start with '{'")
	}
	s.pos++
	s.ws.TxCount++
	var txAccounted uint64
	var td txCrossData

	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		s.ws.SemBytes.TxShell += uint64(s.pos - txStart)
		return false, false, nil
	}

	for {
		s.skipWS(false)
		kInner, kStart, _, _, err := s.scanString()
		if err != nil {
			return false, false, err
		}
		s.skipWS(false)
		if s.data[s.pos] != ':' {
			return false, false, fmt.Errorf("expected ':' in tx")
		}
		s.pos++
		s.skipWS(false)
		key := string(kInner)
		switch key {
		case "meta":
			acc, err := s.pass2Meta(&td)
			if err != nil {
				return false, false, err
			}
			txAccounted += acc
		case "transaction":
			acc, err := s.pass2TransactionObj(&td, uniqueAKBlock, uniqueRBHBlock)
			if err != nil {
				return false, false, err
			}
			txAccounted += acc
		case "version":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return false, false, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.TxVersion += sz
			txAccounted += sz
			s.ws.VersionDist[string(s.data[vStart:vEnd])]++
		default:
			if _, _, err := s.skipValue(); err != nil {
				return false, false, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.TxOther += sz
			txAccounted += sz
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			break
		}
		return false, false, fmt.Errorf("expected ',' or '}' in tx at %d", s.pos)
	}

	txEnd := s.pos
	s.ws.SemBytes.TxShell += uint64(txEnd-txStart) - txAccounted

	// Now run cross-field checks between meta and transaction!
	// 1. meta.status vs meta.err
	if td.errRaw != "" && td.statusRaw != "" {
		expected := `{"Ok":null}`
		if td.errRaw != "null" {
			expected = `{"Err":` + td.errRaw + `}`
		}
		if td.statusRaw == expected {
			s.ws.StatusErrMatch++
		} else {
			s.ws.StatusErrMismatch++
			if len(s.ws.StatusErrMisSamp) < maxSamples {
				s.ws.StatusErrMisSamp = append(s.ws.StatusErrMisSamp, fmt.Sprintf("err=%s status=%s", td.errRaw, td.statusRaw))
			}
		}
	}
	// 2. costUnits vs computeUnitsConsumed
	if td.hasCU && td.hasCostU {
		if td.costUnits < td.cu {
			s.ws.CostUnitsLtCU++
		} else if td.costUnits == td.cu {
			s.ws.CostUnitsEqCU++
		}
	}
	// 3. Balances vs accountKeys & deltas
	if len(td.preBal) != len(td.postBal) {
		s.ws.BalPrePostLenMis++
	}
	if len(td.preBal) != len(td.akList) {
		s.ws.BalLenMismatchAK++
	}
	nBal := len(td.preBal)
	if len(td.postBal) < nBal {
		nBal = len(td.postBal)
	}
	for i := 0; i < nBal; i++ {
		s.ws.BalEntryTotal++
		pre := td.preBal[i]
		post := td.postBal[i]
		if pre == 0 {
			s.ws.BalZeroPre++
		}
		if post == 0 {
			s.ws.BalZeroPost++
		}
		if pre > s.ws.BalMaxVal {
			s.ws.BalMaxVal = pre
		}
		if post > s.ws.BalMaxVal {
			s.ws.BalMaxVal = post
		}
		if _, ok := s.ws.BalCommonValues[pre]; ok || len(s.ws.BalCommonValues) < 20000 {
			s.ws.BalCommonValues[pre]++
		}
		if pre == post {
			s.ws.BalUnchanged++
		} else {
			s.ws.BalChanged++
			delta := int64(post) - int64(pre)
			if _, ok := s.ws.BalDeltaDist[delta]; ok || len(s.ws.BalDeltaDist) < 20000 {
				s.ws.BalDeltaDist[delta]++
			}
		}
	}
	if nBal > 0 && td.hasFee && td.preBal[0] >= td.postBal[0] && (td.preBal[0]-td.postBal[0]) == td.fee {
		s.ws.FeeMatchesDelta0++
	}

	// 4. TokenBalances cross-checks (pre vs post, and mint/owner/programId in accountKeys)
	preMap := make(map[int]parsedTBEntry, len(td.preTB))
	for _, e := range td.preTB {
		preMap[e.accountIndex] = e
		if _, ok := td.akSet[e.mint]; ok {
			s.ws.TBMintInAK++
		}
		if e.owner != "" {
			if _, ok := td.akSet[e.owner]; ok {
				s.ws.TBOwnerInAK++
			}
		}
		if e.programId != "" {
			if _, ok := td.akSet[e.programId]; ok {
				s.ws.TBProgInAK++
			}
		}
	}
	seenPre := make(map[int]struct{}, len(td.preTB))
	for _, post := range td.postTB {
		if _, ok := td.akSet[post.mint]; ok {
			s.ws.TBMintInAK++
		}
		if post.owner != "" {
			if _, ok := td.akSet[post.owner]; ok {
				s.ws.TBOwnerInAK++
			}
		}
		if post.programId != "" {
			if _, ok := td.akSet[post.programId]; ok {
				s.ws.TBProgInAK++
			}
		}
		if pre, ok := preMap[post.accountIndex]; ok {
			seenPre[post.accountIndex] = struct{}{}
			s.ws.TBMatchedPair++
			if pre.mint == post.mint && pre.owner == post.owner && pre.programId == post.programId && pre.decimals == post.decimals {
				s.ws.TBMatchedSameMeta++
				if pre.amount == post.amount {
					s.ws.TBMatchedSameAmt++
				}
			}
		} else {
			s.ws.TBPostOnly++
		}
	}
	for idx := range preMap {
		if _, ok := seenPre[idx]; !ok {
			s.ws.TBPreOnly++
		}
	}

	// 5. Now parse innerInstructions (which we deferred until td.akSet was populated!)
	if td.hasInner {
		savedPos := s.pos
		s.pos = td.innerStart
		if err := s.pass2InnerInstructions(&td); err != nil {
			return false, false, err
		}
		s.pos = savedPos
	}

	return td.hasVote, td.isFail, nil
}

func (s *jsonScanner) pass2Meta(td *txCrossData) (uint64, error) {
	if s.data[s.pos] == 'n' {
		_, _, err := s.skipValue()
		return 0, err
	}
	if s.data[s.pos] != '{' {
		return 0, fmt.Errorf("meta must be object or null")
	}
	s.pos++
	var accounted uint64
	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		return 0, nil
	}
	for {
		s.skipWS(false)
		kInner, kStart, _, _, err := s.scanString()
		if err != nil {
			return 0, err
		}
		s.skipWS(false)
		if s.data[s.pos] != ':' {
			return 0, fmt.Errorf("expected ':' in meta")
		}
		s.pos++
		s.skipWS(false)
		key := string(kInner)
		switch key {
		case "computeUnitsConsumed":
			if s.data[s.pos] == 'n' {
				_, _, err = s.skipValue()
			} else {
				raw, _, err2 := s.scanNumber()
				err = err2
				if err == nil {
					v, _ := strconv.ParseUint(string(raw), 10, 64)
					td.cu = v
					td.hasCU = true
					s.ws.CUCount++
					s.ws.CUSum += v
					if v == 0 {
						s.ws.CUZero++
					}
					if v > s.ws.CUMax {
						s.ws.CUMax = v
					}
				}
			}
			if err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaComputeUnits += sz
			accounted += sz
		case "costUnits":
			if s.data[s.pos] == 'n' {
				_, _, err = s.skipValue()
			} else {
				raw, _, err2 := s.scanNumber()
				err = err2
				if err == nil {
					v, _ := strconv.ParseUint(string(raw), 10, 64)
					td.costUnits = v
					td.hasCostU = true
					s.ws.CostUnitsCount++
					s.ws.CostUnitsSum += v
					if v == 0 {
						s.ws.CostUnitsZero++
					}
					if v > s.ws.CostUnitsMax {
						s.ws.CostUnitsMax = v
					}
				}
			}
			if err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaCostUnits += sz
			accounted += sz
		case "fee":
			raw, _, err := s.scanNumber()
			if err != nil {
				return 0, err
			}
			v, _ := strconv.ParseUint(string(raw), 10, 64)
			td.fee = v
			td.hasFee = true
			if v == 0 {
				s.ws.FeeZero++
			}
			if v > s.ws.FeeMax {
				s.ws.FeeMax = v
			}
			if _, ok := s.ws.FeeDist[v]; ok || len(s.ws.FeeDist) < 20000 {
				s.ws.FeeDist[v]++
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaFee += sz
			accounted += sz
		case "err":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			raw := string(s.data[vStart:vEnd])
			td.errRaw = raw
			if raw != "null" {
				td.isFail = true
			}
			s.ws.ErrDist[raw]++
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaErr += sz
			accounted += sz
		case "status":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			raw := string(s.data[vStart:vEnd])
			td.statusRaw = raw
			s.ws.StatusDist[raw]++
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaStatus += sz
			accounted += sz
		case "rewards":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			if string(s.data[vStart:vEnd]) != "null" && string(s.data[vStart:vEnd]) != "[]" {
				s.ws.TxRewardNonNull++
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaRewards += sz
			accounted += sz
		case "logMessages":
			if s.data[s.pos] == '[' {
				s.ws.LogMsgTxCount++
				s.pos++
				s.skipWS(false)
				if s.data[s.pos] != ']' {
					for {
						if _, _, err := s.skipValue(); err != nil {
							return 0, err
						}
						s.ws.LogMsgLineCount++
						s.skipWS(false)
						if s.data[s.pos] == ',' {
							s.pos++
							continue
						}
						if s.data[s.pos] == ']' {
							s.pos++
							break
						}
						return 0, fmt.Errorf("bad logMessages")
					}
				} else {
					s.pos++
				}
			} else {
				if _, _, err := s.skipValue(); err != nil {
					return 0, err
				}
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaLogMessages += sz
			accounted += sz
		case "loadedAddresses":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			if string(s.data[vStart:vEnd]) != "null" {
				s.ws.LoadedAddrCount++
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaLoadedAddresses += sz
			accounted += sz
		case "returnData":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			if string(s.data[vStart:vEnd]) != "null" {
				s.ws.ReturnDataCount++
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaReturnData += sz
			accounted += sz
		case "preBalances":
			arr, err := s.scanUint64Array()
			if err != nil {
				return 0, err
			}
			td.preBal = arr
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaPreBalances += sz
			accounted += sz
		case "postBalances":
			arr, err := s.scanUint64Array()
			if err != nil {
				return 0, err
			}
			td.postBal = arr
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaPostBalances += sz
			accounted += sz
		case "preTokenBalances":
			arr, err := s.scanTokenBalances(true)
			if err != nil {
				return 0, err
			}
			td.preTB = arr
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaPreTokenBalances += sz
			accounted += sz
		case "postTokenBalances":
			arr, err := s.scanTokenBalances(false)
			if err != nil {
				return 0, err
			}
			td.postTB = arr
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaPostTokenBalances += sz
			accounted += sz
		case "innerInstructions":
			vStart, vEnd, err := s.skipValue()
			if err != nil {
				return 0, err
			}
			td.innerStart = vStart
			td.innerEnd = vEnd
			td.hasInner = true
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaInnerInstructions += sz
			accounted += sz
		default:
			if _, _, err := s.skipValue(); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MetaOther += sz
			accounted += sz
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			break
		}
		return 0, fmt.Errorf("expected ',' or '}' in meta at %d", s.pos)
	}
	return accounted, nil
}

func (s *jsonScanner) scanUint64Array() ([]uint64, error) {
	if s.data[s.pos] != '[' {
		return nil, fmt.Errorf("expected '[' for uint64 array at %d", s.pos)
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == ']' {
		s.pos++
		return nil, nil
	}
	var res []uint64
	for {
		s.skipWS(false)
		raw, _, err := s.scanNumber()
		if err != nil {
			return nil, err
		}
		v, _ := strconv.ParseUint(string(raw), 10, 64)
		res = append(res, v)
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return res, nil
		}
		return nil, fmt.Errorf("bad uint64 array at %d", s.pos)
	}
}

func (s *jsonScanner) scanTokenBalances(isPre bool) ([]parsedTBEntry, error) {
	if s.data[s.pos] == 'n' {
		_, _, err := s.skipValue()
		return nil, err
	}
	if s.data[s.pos] != '[' {
		return nil, fmt.Errorf("expected '[' for tokenBalances")
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == ']' {
		s.pos++
		return nil, nil
	}
	var out []parsedTBEntry
	for {
		s.skipWS(false)
		if s.data[s.pos] != '{' {
			return nil, fmt.Errorf("expected '{' in tokenBalance")
		}
		s.pos++
		var e parsedTBEntry
		if isPre {
			s.ws.PreTBTotal++
		} else {
			s.ws.PostTBTotal++
		}
		s.skipWS(false)
		if s.data[s.pos] != '}' {
			for {
				s.skipWS(false)
				kInner, kStart, _, _, err := s.scanString()
				if err != nil {
					return nil, err
				}
				s.skipWS(false)
				s.pos++ // ':'
				s.skipWS(false)
				key := string(kInner)
				switch key {
				case "accountIndex":
					raw, _, err := s.scanNumber()
					if err != nil {
						return nil, err
					}
					e.accountIndex, _ = strconv.Atoi(string(raw))
					s.ws.TBFieldBytes["accountIndex"] += uint64(s.pos - kStart)
				case "mint":
					inner, _, _, _, err := s.scanString()
					if err != nil {
						return nil, err
					}
					e.mint = string(inner)
					s.ws.TBMintCounts[e.mint]++
					s.ws.TBFieldBytes["mint"] += uint64(s.pos - kStart)
				case "owner":
					if s.data[s.pos] == 'n' {
						_, _, _ = s.skipValue()
					} else {
						inner, _, _, _, err := s.scanString()
						if err != nil {
							return nil, err
						}
						e.owner = string(inner)
						s.ws.TBOwnerCounts[e.owner]++
					}
					s.ws.TBFieldBytes["owner"] += uint64(s.pos - kStart)
				case "programId":
					if s.data[s.pos] == 'n' {
						_, _, _ = s.skipValue()
					} else {
						inner, _, _, _, err := s.scanString()
						if err != nil {
							return nil, err
						}
						e.programId = string(inner)
						s.ws.TBProgramCounts[e.programId]++
					}
					s.ws.TBFieldBytes["programId"] += uint64(s.pos - kStart)
				case "uiTokenAmount":
					amt, dec, err := s.scanUiTokenAmount(&s.ws.TBTokenAmountAudit, true)
					if err != nil {
						return nil, err
					}
					e.amount = amt
					e.decimals = dec
					s.ws.TBFieldBytes["uiTokenAmount"] += uint64(s.pos - kStart)
				default:
					if _, _, err := s.skipValue(); err != nil {
						return nil, err
					}
					s.ws.TBFieldBytes["other"] += uint64(s.pos - kStart)
				}
				s.skipWS(false)
				if s.data[s.pos] == ',' {
					s.pos++
					continue
				}
				if s.data[s.pos] == '}' {
					s.pos++
					break
				}
				return nil, fmt.Errorf("bad tokenBalance object")
			}
		} else {
			s.pos++
		}
		out = append(out, e)
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return out, nil
		}
		return nil, fmt.Errorf("bad tokenBalances array")
	}
}

func (s *jsonScanner) scanUiTokenAmount(audit *TokenAmountAudit, trackFieldBytes bool) (string, int, error) {
	if s.data[s.pos] != '{' {
		return "", 0, fmt.Errorf("expected '{' for uiTokenAmount")
	}
	s.pos++
	var amt, decStr, uiAmtRaw, uiAmtStr string
	var uiAmtIsNull bool
	s.skipWS(false)
	if s.data[s.pos] != '}' {
		for {
			s.skipWS(false)
			kInner, kStart, _, _, err := s.scanString()
			if err != nil {
				return "", 0, err
			}
			s.skipWS(false)
			s.pos++ // ':'
			s.skipWS(false)
			key := string(kInner)
			switch key {
			case "amount":
				inner, _, _, _, err := s.scanString()
				if err != nil {
					return "", 0, err
				}
				amt = string(inner)
				if trackFieldBytes {
					s.ws.TBFieldBytes["uiTokenAmount.amount"] += uint64(s.pos - kStart)
				}
			case "decimals":
				raw, _, err := s.scanNumber()
				if err != nil {
					return "", 0, err
				}
				decStr = string(raw)
				if trackFieldBytes {
					s.ws.TBFieldBytes["uiTokenAmount.decimals"] += uint64(s.pos - kStart)
				}
			case "uiAmount":
				if s.data[s.pos] == 'n' {
					_, _, err := s.skipValue()
					if err != nil {
						return "", 0, err
					}
					uiAmtIsNull = true
					uiAmtRaw = "null"
				} else {
					raw, _, err := s.scanNumber()
					if err != nil {
						return "", 0, err
					}
					uiAmtRaw = string(raw)
				}
				if trackFieldBytes {
					s.ws.TBFieldBytes["uiTokenAmount.uiAmount"] += uint64(s.pos - kStart)
				}
			case "uiAmountString":
				inner, _, _, _, err := s.scanString()
				if err != nil {
					return "", 0, err
				}
				uiAmtStr = string(inner)
				if trackFieldBytes {
					s.ws.TBFieldBytes["uiTokenAmount.uiAmountString"] += uint64(s.pos - kStart)
				}
			default:
				if _, _, err := s.skipValue(); err != nil {
					return "", 0, err
				}
			}
			s.skipWS(false)
			if s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.data[s.pos] == '}' {
				s.pos++
				break
			}
			return "", 0, fmt.Errorf("bad uiTokenAmount")
		}
	} else {
		s.pos++
	}
	s.auditTokenAmount(audit, amt, decStr, uiAmtRaw, uiAmtStr, uiAmtIsNull)
	dec, _ := strconv.Atoi(decStr)
	return amt, dec, nil
}

func (s *jsonScanner) pass2TransactionObj(td *txCrossData, uniqueAKBlock, uniqueRBHBlock map[string]struct{}) (uint64, error) {
	if s.data[s.pos] != '{' {
		return 0, fmt.Errorf("transaction must be object")
	}
	s.pos++
	var accounted uint64
	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		return 0, nil
	}
	for {
		s.skipWS(false)
		kInner, kStart, _, _, err := s.scanString()
		if err != nil {
			return 0, err
		}
		s.skipWS(false)
		s.pos++ // ':'
		s.skipWS(false)
		key := string(kInner)
		switch key {
		case "message":
			acc, err := s.pass2Message(td, uniqueAKBlock, uniqueRBHBlock)
			if err != nil {
				return 0, err
			}
			accounted += acc
		case "signatures":
			if err := s.scanSignatures(); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.TxSignatures += sz
			accounted += sz
		default:
			if _, _, err := s.skipValue(); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.TxOther += sz
			accounted += sz
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			break
		}
		return 0, fmt.Errorf("bad transaction object")
	}
	return accounted, nil
}

func (s *jsonScanner) scanSignatures() error {
	if s.data[s.pos] != '[' {
		return fmt.Errorf("signatures must be array")
	}
	s.pos++
	s.skipWS(false)
	cnt := 0
	if s.data[s.pos] != ']' {
		for {
			s.skipWS(false)
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return err
			}
			cnt++
			s.ws.SigTotal++
			dec, ok, canon := decodeBase58Canonical(inner, s.b58DecBuf, s.b58EncBuf)
			if ok {
				s.ws.SigValidB58++
				if canon {
					s.ws.SigCanonB58++
				}
				if len(dec) == 64 {
					s.ws.SigLen64++
				} else if len(s.ws.SigNon64Samp) < maxSamples {
					s.ws.SigNon64Samp = append(s.ws.SigNon64Samp, fmt.Sprintf("len=%d %s", len(dec), string(inner)))
				}
			} else if len(s.ws.SigNon64Samp) < maxSamples {
				s.ws.SigNon64Samp = append(s.ws.SigNon64Samp, "invalid:"+string(inner))
			}
			s.ws.SigHashes[s.hashSig16(inner)]++

			s.skipWS(false)
			if s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.data[s.pos] == ']' {
				s.pos++
				break
			}
			return fmt.Errorf("bad signatures array")
		}
	} else {
		s.pos++
	}
	s.ws.SigPerTxDist[cnt]++
	return nil
}

func (s *jsonScanner) pass2Message(td *txCrossData, uniqueAKBlock, uniqueRBHBlock map[string]struct{}) (uint64, error) {
	if s.data[s.pos] != '{' {
		return 0, fmt.Errorf("message must be object")
	}
	s.pos++
	var accounted uint64
	// Defer instructions if it ever appears before accountKeys (unlikely since alphabetical: accountKeys < instructions)
	var deferredInstrStart int
	var hasDeferredInstr bool

	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		return 0, nil
	}
	for {
		s.skipWS(false)
		kInner, kStart, _, _, err := s.scanString()
		if err != nil {
			return 0, err
		}
		s.skipWS(false)
		s.pos++ // ':'
		s.skipWS(false)
		key := string(kInner)
		switch key {
		case "accountKeys":
			if err := s.scanAccountKeys(td, uniqueAKBlock); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgAccountKeys += sz
			accounted += sz
		case "instructions":
			if td.akSet != nil {
				if err := s.scanInstructionArray(td, &s.ws.TopInstr, false); err != nil {
					return 0, err
				}
			} else {
				vStart, _, err := s.skipValue()
				if err != nil {
					return 0, err
				}
				deferredInstrStart = vStart
				hasDeferredInstr = true
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgInstructions += sz
			accounted += sz
		case "recentBlockhash":
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return 0, err
			}
			rbh := string(inner)
			s.ws.RBHTotal++
			s.ws.RBHCounts[rbh]++
			uniqueRBHBlock[rbh] = struct{}{}
			if dec, ok, canon := decodeBase58Canonical(inner, s.b58DecBuf, s.b58EncBuf); ok {
				s.ws.RBHValidB58++
				if canon {
					s.ws.RBHCanonB58++
				}
				if len(dec) == 32 {
					s.ws.RBHLen32++
				}
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgRecentBlockhash += sz
			accounted += sz
		case "addressTableLookups":
			if s.data[s.pos] == '[' {
				s.pos++
				s.skipWS(false)
				if s.data[s.pos] != ']' {
					for {
						if _, _, err := s.skipValue(); err != nil {
							return 0, err
						}
						s.ws.ATLCount++
						s.skipWS(false)
						if s.data[s.pos] == ',' {
							s.pos++
							continue
						}
						if s.data[s.pos] == ']' {
							s.pos++
							break
						}
						return 0, fmt.Errorf("bad addressTableLookups")
					}
				} else {
					s.pos++
				}
			} else {
				if _, _, err := s.skipValue(); err != nil {
					return 0, err
				}
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgAddressTableLookups += sz
			accounted += sz
		case "header":
			if _, _, err := s.skipValue(); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgHeader += sz
			accounted += sz
		default:
			if _, _, err := s.skipValue(); err != nil {
				return 0, err
			}
			sz := uint64(s.pos - kStart)
			s.ws.SemBytes.MsgOther += sz
			accounted += sz
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			break
		}
		return 0, fmt.Errorf("bad message object at %d", s.pos)
	}
	if hasDeferredInstr {
		saved := s.pos
		s.pos = deferredInstrStart
		if err := s.scanInstructionArray(td, &s.ws.TopInstr, false); err != nil {
			return 0, err
		}
		s.pos = saved
	}
	return accounted, nil
}

func akTier(source string, signer, writable bool) int {
	if source == "transaction" {
		if signer && writable {
			return 0
		}
		if signer && !writable {
			return 1
		}
		if !signer && writable {
			return 2
		}
		return 3
	}
	if source == "lookupTable" && !signer {
		if writable {
			return 4
		}
		return 5
	}
	return 99
}

func (s *jsonScanner) scanAccountKeys(td *txCrossData, uniqueAKBlock map[string]struct{}) error {
	if s.data[s.pos] != '[' {
		return fmt.Errorf("accountKeys must be array")
	}
	s.pos++
	s.skipWS(false)
	td.akSet = make(map[string]int, 32)
	if s.data[s.pos] == ']' {
		s.pos++
		s.ws.AKPerTxHist[0]++
		return nil
	}
	prevTier := -1
	orderOK := true
	violDesc := ""
	hasDup := false

	for {
		s.skipWS(false)
		elemStart := s.pos
		var pk string
		var pkRawBytes uint64
		var src string
		var signer, writable bool
		var isObj bool

		if s.data[s.pos] == '{' {
			isObj = true
			s.pos++
			s.skipWS(false)
			if s.data[s.pos] != '}' {
				for {
					s.skipWS(false)
					kInner, _, _, _, err := s.scanString()
					if err != nil {
						return err
					}
					s.skipWS(false)
					s.pos++ // ':'
					s.skipWS(false)
					switch string(kInner) {
					case "pubkey":
						inner, _, _, _, err := s.scanString()
						if err != nil {
							return err
						}
						pk = string(inner)
						pkRawBytes = uint64(len(inner))
					case "source":
						inner, _, _, _, err := s.scanString()
						if err != nil {
							return err
						}
						src = string(inner)
					case "signer":
						if s.data[s.pos] == 't' {
							signer = true
							s.pos += 4
						} else {
							signer = false
							s.pos += 5
						}
					case "writable":
						if s.data[s.pos] == 't' {
							writable = true
							s.pos += 4
						} else {
							writable = false
							s.pos += 5
						}
					default:
						if _, _, err := s.skipValue(); err != nil {
							return err
						}
					}
					s.skipWS(false)
					if s.data[s.pos] == ',' {
						s.pos++
						continue
					}
					if s.data[s.pos] == '}' {
						s.pos++
						break
					}
					return fmt.Errorf("bad accountKey object")
				}
			} else {
				s.pos++
			}
		} else if s.data[s.pos] == '"' {
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return err
			}
			pk = string(inner)
			pkRawBytes = uint64(len(inner))
		} else {
			return fmt.Errorf("unexpected accountKey elem")
		}

		elemBytes := uint64(s.pos - elemStart)
		s.ws.AKTotal++
		s.ws.AKBytesPubkey += pkRawBytes
		s.ws.AKBytesMeta += elemBytes - pkRawBytes

		if pk == voteProgramID {
			td.hasVote = true
		}
		if _, dup := td.akSet[pk]; dup {
			hasDup = true
		} else {
			td.akSet[pk] = len(td.akList)
		}
		td.akList = append(td.akList, pk)
		s.ws.AKCounts[pk]++
		uniqueAKBlock[pk] = struct{}{}

		dec, ok, canon := decodeBase58Canonical([]byte(pk), s.b58DecBuf, s.b58EncBuf)
		if ok {
			s.ws.AKValidB58++
			if canon {
				s.ws.AKCanonB58++
			}
			if len(dec) == 32 {
				s.ws.AKLen32++
			} else if len(s.ws.AKNon32Samp) < maxSamples {
				s.ws.AKNon32Samp = append(s.ws.AKNon32Samp, fmt.Sprintf("len=%d %s", len(dec), pk))
			}
		} else if len(s.ws.AKNon32Samp) < maxSamples {
			s.ws.AKNon32Samp = append(s.ws.AKNon32Samp, "invalid:"+pk)
		}

		if isObj {
			s.ws.AKSourceDist[src]++
			combo := fmt.Sprintf("%s|s=%v|w=%v", src, signer, writable)
			s.ws.AKComboDist[combo]++
			tier := akTier(src, signer, writable)
			if tier == 99 || tier < prevTier {
				orderOK = false
				if violDesc == "" {
					violDesc = fmt.Sprintf("prevTier=%d -> tier=%d (%s)", prevTier, tier, combo)
				}
			}
			prevTier = tier
		}

		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == ']' {
			s.pos++
			break
		}
		return fmt.Errorf("bad accountKeys array")
	}

	s.ws.AKPerTxHist[len(td.akList)]++
	if hasDup {
		s.ws.AKHasDupInTx++
	}
	if orderOK {
		s.ws.AKCanonOrderOK++
	} else {
		s.ws.AKCanonOrderViol++
		if len(s.ws.AKCanonOrderSamp) < maxSamples {
			s.ws.AKCanonOrderSamp = append(s.ws.AKCanonOrderSamp, violDesc)
		}
	}
	return nil
}

func (s *jsonScanner) pass2InnerInstructions(td *txCrossData) error {
	if s.data[s.pos] == 'n' {
		_, _, err := s.skipValue()
		return err
	}
	if s.data[s.pos] != '[' {
		return fmt.Errorf("innerInstructions must be array or null")
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == ']' {
		s.pos++
		s.ws.InnerGroupEmptyTx++
		return nil
	}
	prevIdx := -1
	monotone := true
	for {
		s.skipWS(false)
		if s.data[s.pos] != '{' {
			return fmt.Errorf("expected '{' in innerInstructions group")
		}
		s.pos++
		s.ws.InnerGroupCount++
		s.skipWS(false)
		if s.data[s.pos] != '}' {
			for {
				s.skipWS(false)
				kInner, _, _, _, err := s.scanString()
				if err != nil {
					return err
				}
				s.skipWS(false)
				s.pos++ // ':'
				s.skipWS(false)
				switch string(kInner) {
				case "index":
					raw, _, err := s.scanNumber()
					if err != nil {
						return err
					}
					idx, _ := strconv.Atoi(string(raw))
					if idx <= prevIdx {
						monotone = false
					}
					prevIdx = idx
				case "instructions":
					if err := s.scanInstructionArray(td, &s.ws.InnerInstr, true); err != nil {
						return err
					}
				default:
					if _, _, err := s.skipValue(); err != nil {
						return err
					}
				}
				s.skipWS(false)
				if s.data[s.pos] == ',' {
					s.pos++
					continue
				}
				if s.data[s.pos] == '}' {
					s.pos++
					break
				}
				return fmt.Errorf("bad innerInstructions group object")
			}
		} else {
			s.pos++
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == ']' {
			s.pos++
			break
		}
		return fmt.Errorf("bad innerInstructions array")
	}
	if monotone {
		s.ws.InnerIndexMonotone++
	} else {
		s.ws.InnerIndexNonMono++
	}
	return nil
}

func (s *jsonScanner) scanInstructionArray(td *txCrossData, st *InstrSubStats, isInner bool) error {
	if s.data[s.pos] != '[' {
		return fmt.Errorf("instructions must be array")
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == ']' {
		s.pos++
		return nil
	}
	for {
		s.skipWS(false)
		if err := s.scanSingleInstruction(td, st, isInner); err != nil {
			return err
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == ']' {
			s.pos++
			return nil
		}
		return fmt.Errorf("bad instructions array")
	}
}

func (s *jsonScanner) scanSingleInstruction(td *txCrossData, st *InstrSubStats, isInner bool) error {
	instStart := s.pos
	if s.data[s.pos] != '{' {
		return fmt.Errorf("instruction must be object")
	}
	s.pos++
	st.TotalCount++

	var hasParsed, hasData, hasAccounts bool
	var programName, programId string
	var parsedType string
	var parsedInfoKeys string
	var stackHeightVal = "<omitted>"
	var parsedStart, parsedEnd int
	var dataSlice []byte
	var accountsList []string

	s.skipWS(false)
	if s.data[s.pos] != '}' {
		for {
			s.skipWS(false)
			kInner, kStart, _, _, err := s.scanString()
			if err != nil {
				return err
			}
			s.skipWS(false)
			s.pos++ // ':'
			s.skipWS(false)
			key := string(kInner)
			switch key {
			case "accounts":
				hasAccounts = true
				if s.data[s.pos] != '[' {
					return fmt.Errorf("instruction accounts must be array")
				}
				s.pos++
				s.skipWS(false)
				if s.data[s.pos] != ']' {
					for {
						s.skipWS(false)
						inner, _, _, _, err := s.scanString()
						if err != nil {
							return err
						}
						accountsList = append(accountsList, string(inner))
						s.skipWS(false)
						if s.data[s.pos] == ',' {
							s.pos++
							continue
						}
						if s.data[s.pos] == ']' {
							s.pos++
							break
						}
						return fmt.Errorf("bad instruction accounts")
					}
				} else {
					s.pos++
				}
				st.AccountsBytes += uint64(s.pos - kStart)
			case "data":
				hasData = true
				inner, _, _, _, err := s.scanString()
				if err != nil {
					return err
				}
				dataSlice = inner
				st.DataBytes += uint64(s.pos - kStart)
			case "programId":
				inner, _, _, _, err := s.scanString()
				if err != nil {
					return err
				}
				programId = string(inner)
				st.ProgramIdBytes += uint64(s.pos - kStart)
			case "program":
				inner, _, _, _, err := s.scanString()
				if err != nil {
					return err
				}
				programName = string(inner)
				st.ProgramBytes += uint64(s.pos - kStart)
			case "parsed":
				hasParsed = true
				parsedStart = s.pos
				pType, pInfoKeys, err := s.scanParsedField(td)
				if err != nil {
					return err
				}
				parsedEnd = s.pos
				parsedType = pType
				parsedInfoKeys = pInfoKeys
				st.ParsedFieldBytes += uint64(s.pos - kStart)
			case "stackHeight":
				vStart, vEnd, err := s.skipValue()
				if err != nil {
					return err
				}
				stackHeightVal = string(s.data[vStart:vEnd])
				st.StackHeightBytes += uint64(s.pos - kStart)
			default:
				if _, _, err := s.skipValue(); err != nil {
					return err
				}
			}
			s.skipWS(false)
			if s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.data[s.pos] == '}' {
				s.pos++
				break
			}
			return fmt.Errorf("bad instruction object")
		}
	} else {
		s.pos++
	}

	instBytes := uint64(s.pos - instStart)
	st.TotalBytes += instBytes
	if st.StackHeightDist == nil {
		st.StackHeightDist = make(map[string]uint64)
	}
	st.StackHeightDist[stackHeightVal]++

	if programId != "" {
		s.ws.ProgramIdCounts[programId]++
		if programId == voteProgramID {
			td.hasVote = true
		}
	}

	if hasParsed {
		st.ParsedCount++
		st.ParsedBytes += instBytes
		st.ParsedProgIdTotal++
		if _, ok := td.akSet[programId]; ok {
			st.ParsedProgIdInAK++
		}
		if programName != "" && programId != "" {
			if s.ws.ProgNameToIds[programName] == nil {
				s.ws.ProgNameToIds[programName] = make(map[string]uint64)
			}
			s.ws.ProgNameToIds[programName][programId]++
			if s.ws.ProgIdToNames[programId] == nil {
				s.ws.ProgIdToNames[programId] = make(map[string]uint64)
			}
			s.ws.ProgIdToNames[programId][programName]++
		}
		ptKey := programName + ":" + parsedType
		pts := s.ws.ParsedTypes[ptKey]
		if pts == nil {
			pts = &ParsedTypeStats{InfoKeys: make(map[string]uint64)}
			s.ws.ParsedTypes[ptKey] = pts
		}
		if isInner {
			pts.InnerCount++
		} else {
			pts.TopCount++
		}
		pts.TotalBytes += instBytes
		if parsedInfoKeys != "" {
			if len(pts.InfoKeys) < 50 || pts.InfoKeys[parsedInfoKeys] > 0 {
				pts.InfoKeys[parsedInfoKeys]++
			}
		}
		if parsedType == "<string>" {
			s.ws.MemoCount++
			s.ws.MemoBytes += uint64(parsedEnd - parsedStart)
			rawMemo := s.data[parsedStart:parsedEnd]
			for _, c := range rawMemo {
				if c >= 0x80 {
					s.ws.MemoNonASCII++
					break
				}
			}
			if len(s.ws.MemoSamples) < maxSamples {
				sm := string(rawMemo)
				if len(sm) > 100 {
					sm = sm[:100] + "..."
				}
				s.ws.MemoSamples = append(s.ws.MemoSamples, sm)
			}
		}
	} else if hasData || hasAccounts {
		st.RawCount++
		st.RawBytes += instBytes
		st.RawProgramIdTotal++
		if _, ok := td.akSet[programId]; ok {
			st.RawProgramIdInAK++
		}
		for _, acc := range accountsList {
			st.RawAccountsTotal++
			if _, ok := td.akSet[acc]; ok {
				st.RawAccountsInAK++
			}
		}
		// Audit data encoding
		st.DataRawStrBytes += uint64(len(dataSlice))
		if len(dataSlice) == 0 {
			st.DataEmpty++
			if st.DataLenHist == nil {
				st.DataLenHist = make(map[int]uint64)
			}
			st.DataLenHist[0]++
		} else {
			dec, ok, canon := decodeBase58Canonical(dataSlice, s.b58DecBuf, s.b58EncBuf)
			if ok {
				st.DataValidB58++
				if canon {
					st.DataCanonB58++
				}
				st.DataDecodedBytes += uint64(len(dec))
				if st.DataLenHist == nil {
					st.DataLenHist = make(map[int]uint64)
				}
				st.DataLenHist[len(dec)]++
				if len(dec) >= 1 {
					if st.Disc1 == nil {
						st.Disc1 = make(map[uint8]uint64)
					}
					st.Disc1[dec[0]]++
				}
				if len(dec) >= 4 {
					if st.Disc4 == nil {
						st.Disc4 = make(map[uint32]uint64)
					}
					d4 := binary.LittleEndian.Uint32(dec[:4])
					if _, exists := st.Disc4[d4]; exists || len(st.Disc4) < 50000 {
						st.Disc4[d4]++
					}
				}
				if len(dec) >= 8 {
					if st.Disc8 == nil {
						st.Disc8 = make(map[uint64]uint64)
					}
					d8 := binary.LittleEndian.Uint64(dec[:8])
					if _, exists := st.Disc8[d8]; exists || len(st.Disc8) < 50000 {
						st.Disc8[d8]++
					}
				}
			} else {
				st.DataInvalidB58++
				if _, err := base64.StdEncoding.DecodeString(string(dataSlice)); err == nil {
					st.DataValidB64++
				}
				if len(st.DataInvalidSamp) < maxSamples {
					sm := string(dataSlice)
					if len(sm) > 80 {
						sm = sm[:80] + "..."
					}
					st.DataInvalidSamp = append(st.DataInvalidSamp, sm)
				}
			}
		}
	} else {
		st.OtherCount++
	}
	return nil
}

func (s *jsonScanner) scanParsedField(td *txCrossData) (pType string, infoKeys string, err error) {
	if s.data[s.pos] == '"' {
		_, _, _, _, err = s.scanString()
		return "<string>", "", err
	}
	if s.data[s.pos] != '{' {
		_, _, err = s.skipValue()
		return "<other>", "", err
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		return "<empty>", "", nil
	}
	for {
		s.skipWS(false)
		kInner, _, _, _, err := s.scanString()
		if err != nil {
			return "", "", err
		}
		s.skipWS(false)
		s.pos++ // ':'
		s.skipWS(false)
		switch string(kInner) {
		case "type":
			inner, _, _, _, err := s.scanString()
			if err != nil {
				return "", "", err
			}
			pType = string(inner)
		case "info":
			ik, err := s.scanParsedInfo(td)
			if err != nil {
				return "", "", err
			}
			infoKeys = ik
		default:
			if _, _, err := s.skipValue(); err != nil {
				return "", "", err
			}
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			return pType, infoKeys, nil
		}
		return "", "", fmt.Errorf("bad parsed object")
	}
}

func (s *jsonScanner) scanParsedInfo(td *txCrossData) (string, error) {
	if s.data[s.pos] != '{' {
		_, _, err := s.skipValue()
		return "<non-obj>", err
	}
	s.pos++
	s.skipWS(false)
	if s.data[s.pos] == '}' {
		s.pos++
		return "<empty>", nil
	}
	var keys []string
	for {
		s.skipWS(false)
		kInner, _, _, _, err := s.scanString()
		if err != nil {
			return "", err
		}
		key := string(kInner)
		keys = append(keys, key)
		s.skipWS(false)
		s.pos++ // ':'
		s.skipWS(false)
		if key == "tokenAmount" && s.data[s.pos] == '{' {
			if _, _, err := s.scanUiTokenAmount(&s.ws.ParsedTokenAudit, false); err != nil {
				return "", err
			}
		} else {
			if err := s.scanParsedInfoVal(td); err != nil {
				return "", err
			}
		}
		s.skipWS(false)
		if s.data[s.pos] == ',' {
			s.pos++
			continue
		}
		if s.data[s.pos] == '}' {
			s.pos++
			return strings.Join(keys, ","), nil
		}
		return "", fmt.Errorf("bad parsed.info object")
	}
}

func (s *jsonScanner) scanParsedInfoVal(td *txCrossData) error {
	s.skipWS(false)
	switch s.data[s.pos] {
	case '"':
		inner, _, _, hasEsc, err := s.scanString()
		if err != nil {
			return err
		}
		if !hasEsc && len(inner) >= 32 && len(inner) <= 44 {
			if dec, ok, canon := decodeBase58Canonical(inner, s.b58DecBuf, s.b58EncBuf); ok && canon && len(dec) == 32 {
				s.ws.ParsedInfoPubTotal++
				if _, exists := td.akSet[string(inner)]; exists {
					s.ws.ParsedInfoPubInAK++
				}
			}
		}
		return nil
	case '[':
		s.pos++
		s.skipWS(false)
		if s.data[s.pos] == ']' {
			s.pos++
			return nil
		}
		for {
			if err := s.scanParsedInfoVal(td); err != nil {
				return err
			}
			s.skipWS(false)
			if s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.data[s.pos] == ']' {
				s.pos++
				return nil
			}
			return fmt.Errorf("bad array in parsed.info")
		}
	case '{':
		s.pos++
		s.skipWS(false)
		if s.data[s.pos] == '}' {
			s.pos++
			return nil
		}
		for {
			s.skipWS(false)
			kInner, _, _, _, err := s.scanString()
			if err != nil {
				return err
			}
			s.skipWS(false)
			s.pos++ // ':'
			s.skipWS(false)
			if string(kInner) == "tokenAmount" && s.data[s.pos] == '{' {
				if _, _, err := s.scanUiTokenAmount(&s.ws.ParsedTokenAudit, false); err != nil {
					return err
				}
			} else {
				if err := s.scanParsedInfoVal(td); err != nil {
					return err
				}
			}
			s.skipWS(false)
			if s.data[s.pos] == ',' {
				s.pos++
				continue
			}
			if s.data[s.pos] == '}' {
				s.pos++
				return nil
			}
			return fmt.Errorf("bad nested object in parsed.info")
		}
	default:
		_, _, err := s.skipValue()
		return err
	}
}
