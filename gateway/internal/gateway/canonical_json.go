package gateway

import (
	"bytes"
	"cmp"
	"encoding"
	"hash"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/protocol"
)

const (
	canonicalHexDigits   = "0123456789abcdef"
	maxCanonicalDepth    = 10000
	canonicalBufferBytes = 4096
)

type canonicalObjEntry struct {
	rawKey     []byte
	decodedKey []byte
	val        []byte
	order      int
}

type canonicalHashWriter struct {
	out        io.Writer
	buf        [canonicalBufferBytes]byte
	n          int
	entries    []canonicalObjEntry
	numScratch [64]byte
}

func (cw *canonicalHashWriter) init(out io.Writer) {
	cw.out = out
	cw.n = 0
	cw.entries = cw.entries[:0]
}

func (cw *canonicalHashWriter) flush() {
	if cw.n > 0 {
		_, _ = cw.out.Write(cw.buf[:cw.n])
		cw.n = 0
	}
}

func (cw *canonicalHashWriter) writeByte(c byte) {
	if cw.n == len(cw.buf) {
		cw.flush()
	}
	cw.buf[cw.n] = c
	cw.n++
}

func (cw *canonicalHashWriter) writeBytes(b []byte) {
	if len(b) == 0 {
		return
	}
	if len(b) <= len(cw.buf)-cw.n {
		cw.n += copy(cw.buf[cw.n:], b)
		return
	}
	cw.flush()
	if len(b) >= len(cw.buf) {
		_, _ = cw.out.Write(b)
		return
	}
	cw.n = copy(cw.buf[:], b)
}

func (cw *canonicalHashWriter) writeString(s string) {
	if s == "" {
		return
	}
	if len(s) <= len(cw.buf)-cw.n {
		cw.n += copy(cw.buf[cw.n:], s)
		return
	}
	cw.flush()
	if len(s) >= len(cw.buf) {
		_, _ = io.WriteString(cw.out, s)
		return
	}
	cw.n = copy(cw.buf[:], s)
}

func (cw *canonicalHashWriter) writeValue(raw []byte, depth int) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[0] {
	case 'n':
		if len(trimmed) == 4 && trimmed[1] == 'u' && trimmed[2] == 'l' && trimmed[3] == 'l' {
			cw.writeString("null")
			return true
		}
		return false
	case 't':
		if len(trimmed) == 4 && trimmed[1] == 'r' && trimmed[2] == 'u' && trimmed[3] == 'e' {
			cw.writeString("true")
			return true
		}
		return false
	case 'f':
		if len(trimmed) == 5 && trimmed[1] == 'a' && trimmed[2] == 'l' && trimmed[3] == 's' && trimmed[4] == 'e' {
			cw.writeString("false")
			return true
		}
		return false
	case '"':
		return cw.writeCanonicalString(trimmed)
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return cw.writeCanonicalNumber(trimmed)
	case '[':
		if depth >= maxCanonicalDepth {
			return false
		}
		cw.writeByte('[')
		first := true
		ok := true
		valid := protocol.ForEachJSONArrayElement(trimmed, func(elem []byte) bool {
			if !first {
				cw.writeByte(',')
			}
			first = false
			if !cw.writeValue(elem, depth+1) {
				ok = false
				return false
			}
			return true
		})
		if !valid || !ok {
			return false
		}
		cw.writeByte(']')
		return true
	case '{':
		if depth >= maxCanonicalDepth {
			return false
		}
		return cw.writeCanonicalObject(trimmed, depth)
	default:
		return false
	}
}

func (cw *canonicalHashWriter) writeCanonicalNumber(raw []byte) bool {
	if !protocol.IsValidJSONNumber(raw) {
		return false
	}
	f, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return false
	}
	abs := math.Abs(f)
	fmtByte := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		fmtByte = 'e'
	}
	b := strconv.AppendFloat(cw.numScratch[:0], f, fmtByte, -1, 64)
	if fmtByte == 'e' {
		n := len(b)
		if n >= 4 && b[n-4] == 'e' && b[n-3] == '-' && b[n-2] == '0' {
			b[n-2] = b[n-1]
			b = b[:n-1]
		}
	}
	cw.writeBytes(b)
	return true
}

func (cw *canonicalHashWriter) writeCanonicalObject(raw []byte, depth int) bool {
	base := len(cw.entries)
	defer func() {
		cw.entries = cw.entries[:base]
	}()
	order := 0
	decodeOK := true
	valid := protocol.ForEachJSONObjectField(raw, func(keyRaw []byte, complexKey bool, valRaw []byte) bool {
		var decoded []byte
		if !complexKey {
			decoded = keyRaw[1 : len(keyRaw)-1]
		} else {
			var ok bool
			decoded, ok = unquoteJSONKeyBytes(keyRaw)
			if !ok {
				decodeOK = false
				return false
			}
		}
		cw.entries = append(cw.entries, canonicalObjEntry{
			rawKey:     keyRaw,
			decodedKey: decoded,
			val:        valRaw,
			order:      order,
		})
		order++
		return true
	})
	if !valid || !decodeOK {
		return false
	}
	sub := cw.entries[base:]
	if len(sub) > 1 {
		slices.SortFunc(sub, func(a, b canonicalObjEntry) int {
			if c := bytes.Compare(a.decodedKey, b.decodedKey); c != 0 {
				return c
			}
			return cmp.Compare(a.order, b.order)
		})
		// Match encoding/json unmarshal into map[string]any: last occurrence of
		// a duplicate decoded key wins.
		writeIdx := 0
		for i := 0; i < len(sub); i++ {
			if i+1 < len(sub) && bytes.Equal(sub[i].decodedKey, sub[i+1].decodedKey) {
				continue
			}
			sub[writeIdx] = sub[i]
			writeIdx++
		}
		cw.entries = cw.entries[:base+writeIdx]
	}
	end := len(cw.entries)
	cw.writeByte('{')
	for idx := base; idx < end; idx++ {
		if idx > base {
			cw.writeByte(',')
		}
		rawKey := cw.entries[idx].rawKey
		val := cw.entries[idx].val
		if !cw.writeCanonicalString(rawKey) {
			return false
		}
		cw.writeByte(':')
		if !cw.writeValue(val, depth+1) {
			return false
		}
	}
	cw.writeByte('}')
	return true
}

func (cw *canonicalHashWriter) writeCanonicalString(raw []byte) bool {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return false
	}
	inner := raw[1 : len(raw)-1]
	started := false
	runStart := 0
	flushRun := func(end int) {
		if !started {
			cw.writeByte('"')
			started = true
		}
		if end > runStart {
			cw.writeBytes(inner[runStart:end])
		}
	}
	for i := 0; i < len(inner); {
		c := inner[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			if c == '"' || c < 0x20 {
				return false
			}
			if c == '<' || c == '>' || c == '&' {
				flushRun(i)
				cw.writeUnicodeEscape(rune(c))
				i++
				runStart = i
				continue
			}
			// c == '\\'
			flushRun(i)
			i++
			if i >= len(inner) {
				return false
			}
			switch inner[i] {
			case '"', '\\':
				cw.writeByte('\\')
				cw.writeByte(inner[i])
				i++
			case '/':
				cw.writeByte('/')
				i++
			case 'b':
				cw.writeString(`\b`)
				i++
			case 'f':
				cw.writeString(`\f`)
				i++
			case 'n':
				cw.writeString(`\n`)
				i++
			case 'r':
				cw.writeString(`\r`)
				i++
			case 't':
				cw.writeString(`\t`)
				i++
			case 'u':
				rr := parseHex4(inner[i+1:])
				if rr < 0 {
					return false
				}
				i += 5
				if utf16.IsSurrogate(rr) {
					if i+6 <= len(inner) && inner[i] == '\\' && inner[i+1] == 'u' {
						rr2 := parseHex4(inner[i+2:])
						if rr2 >= 0 {
							if dec := utf16.DecodeRune(rr, rr2); dec != unicode.ReplacementChar {
								i += 6
								cw.writeCanonicalRune(dec)
								runStart = i
								continue
							}
						}
					}
					rr = unicode.ReplacementChar
				}
				cw.writeCanonicalRune(rr)
			default:
				return false
			}
			runStart = i
			continue
		}
		rr, size := utf8.DecodeRune(inner[i:])
		if rr == utf8.RuneError && size == 1 {
			flushRun(i)
			// json.Unmarshal coerces invalid UTF-8 bytes to valid U+FFFD, which
			// json.Marshal then emits as raw UTF-8 bytes 0xEF 0xBF 0xBD.
			cw.writeBytes([]byte{0xef, 0xbf, 0xbd})
			i++
			runStart = i
			continue
		}
		if rr == '\u2028' || rr == '\u2029' {
			flushRun(i)
			cw.writeUnicodeEscape(rr)
			i += size
			runStart = i
			continue
		}
		i += size
	}
	if !started {
		cw.writeBytes(raw)
		return true
	}
	if runStart < len(inner) {
		cw.writeBytes(inner[runStart:])
	}
	cw.writeByte('"')
	return true
}

func (cw *canonicalHashWriter) writeCanonicalRune(r rune) {
	if r < utf8.RuneSelf {
		switch r {
		case '\\', '"':
			cw.writeByte('\\')
			cw.writeByte(byte(r))
		case '\b':
			cw.writeString(`\b`)
		case '\f':
			cw.writeString(`\f`)
		case '\n':
			cw.writeString(`\n`)
		case '\r':
			cw.writeString(`\r`)
		case '\t':
			cw.writeString(`\t`)
		default:
			if r < 0x20 || r == '<' || r == '>' || r == '&' {
				cw.writeUnicodeEscape(r)
				return
			}
			cw.writeByte(byte(r))
		}
		return
	}
	if r == '\u2028' || r == '\u2029' {
		cw.writeUnicodeEscape(r)
		return
	}
	var utfBuf [utf8.UTFMax]byte
	n := utf8.EncodeRune(utfBuf[:], r)
	cw.writeBytes(utfBuf[:n])
}

func (cw *canonicalHashWriter) writeUnicodeEscape(r rune) {
	var esc [6]byte
	esc[0] = '\\'
	esc[1] = 'u'
	esc[2] = canonicalHexDigits[(r>>12)&0xF]
	esc[3] = canonicalHexDigits[(r>>8)&0xF]
	esc[4] = canonicalHexDigits[(r>>4)&0xF]
	esc[5] = canonicalHexDigits[r&0xF]
	cw.writeBytes(esc[:])
}

func parseHex4(b []byte) rune {
	if len(b) < 4 {
		return -1
	}
	var r rune
	for i := 0; i < 4; i++ {
		c := b[i]
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			return -1
		}
		r = (r << 4) | v
	}
	return r
}

func unquoteJSONKeyBytes(raw []byte) ([]byte, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return nil, false
	}
	inner := raw[1 : len(raw)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); {
		c := inner[i]
		if c < utf8.RuneSelf {
			if c == '"' || c < 0x20 {
				return nil, false
			}
			if c != '\\' {
				out = append(out, c)
				i++
				continue
			}
			i++
			if i >= len(inner) {
				return nil, false
			}
			switch inner[i] {
			case '"', '\\', '/':
				out = append(out, inner[i])
				i++
			case 'b':
				out = append(out, '\b')
				i++
			case 'f':
				out = append(out, '\f')
				i++
			case 'n':
				out = append(out, '\n')
				i++
			case 'r':
				out = append(out, '\r')
				i++
			case 't':
				out = append(out, '\t')
				i++
			case 'u':
				rr := parseHex4(inner[i+1:])
				if rr < 0 {
					return nil, false
				}
				i += 5
				if utf16.IsSurrogate(rr) {
					if i+6 <= len(inner) && inner[i] == '\\' && inner[i+1] == 'u' {
						rr2 := parseHex4(inner[i+2:])
						if rr2 >= 0 {
							if dec := utf16.DecodeRune(rr, rr2); dec != unicode.ReplacementChar {
								i += 6
								out = utf8.AppendRune(out, dec)
								continue
							}
						}
					}
					rr = unicode.ReplacementChar
				}
				out = utf8.AppendRune(out, rr)
			default:
				return nil, false
			}
			continue
		}
		rr, size := utf8.DecodeRune(inner[i:])
		if rr == utf8.RuneError && size == 1 {
			out = utf8.AppendRune(out, unicode.ReplacementChar)
			i++
			continue
		}
		out = append(out, inner[i:i+size]...)
		i += size
	}
	return out, true
}

// writeCanonicalJSONToHash streams the canonical JSON representation of raw
// (matching json.Marshal(any) byte-for-byte) into h. On invalid JSON or
// overflowing numbers it falls back to writing raw unchanged.
func writeCanonicalJSONToHash(h hash.Hash, raw []byte) {
	var cw canonicalHashWriter
	cw.init(h)
	cw.writeCanonicalWithHashFallback(h, nil, raw)
}

func (cw *canonicalHashWriter) writeCanonicalWithHashFallback(h hash.Hash, prefix, raw []byte) {
	var snapBuf [128]byte
	var snap []byte
	var hasSnap bool
	if appender, ok := h.(encoding.BinaryAppender); ok {
		if s, err := appender.AppendBinary(snapBuf[:0]); err == nil {
			snap = s
			hasSnap = true
		}
	}
	cw.n = 0
	if len(prefix) > 0 {
		cw.writeBytes(prefix)
	}
	if cw.writeValue(raw, 0) {
		cw.flush()
		return
	}
	cw.n = 0
	if hasSnap {
		if unmarshaler, ok := h.(encoding.BinaryUnmarshaler); ok {
			_ = unmarshaler.UnmarshalBinary(snap)
		}
	}
	if len(prefix) > 0 {
		_, _ = h.Write(prefix)
	}
	_, _ = h.Write(raw)
}

func writeCanonicalJSONToWriter(dst *bytes.Buffer, raw []byte) {
	start := dst.Len()
	var cw canonicalHashWriter
	cw.init(dst)
	if cw.writeValue(raw, 0) {
		cw.flush()
		return
	}
	dst.Truncate(start)
	_, _ = dst.Write(raw)
}
