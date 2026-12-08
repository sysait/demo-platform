package pdflogo

import (
	"bytes"
	"math"
	"sort"
	"strconv"
)

type matrix [6]float64

func identityMatrix() matrix {
	return matrix{1, 0, 0, 1, 0, 0}
}

func multiplyMatrix(m1, m2 matrix) matrix {
	return matrix{
		m1[0]*m2[0] + m1[1]*m2[2],
		m1[0]*m2[1] + m1[1]*m2[3],
		m1[2]*m2[0] + m1[3]*m2[2],
		m1[2]*m2[1] + m1[3]*m2[3],
		m1[4]*m2[0] + m1[5]*m2[2] + m2[4],
		m1[4]*m2[1] + m1[5]*m2[3] + m2[5],
	}
}

func transformPoint(m matrix, x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

func transformBox(m matrix, x0, y0, x1, y1 float64) [4]float64 {
	corners := [4][2]float64{
		{x0, y0},
		{x1, y0},
		{x0, y1},
		{x1, y1},
	}
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, pt := range corners {
		tx, ty := transformPoint(m, pt[0], pt[1])
		if tx < minX {
			minX = tx
		}
		if ty < minY {
			minY = ty
		}
		if tx > maxX {
			maxX = tx
		}
		if ty > maxY {
			maxY = ty
		}
	}
	return [4]float64{minX, minY, maxX, maxY}
}

type tokenKind int

const (
	tokWord tokenKind = iota
	tokName
	tokString
	tokHex
	tokArray
	tokDict
)

type token struct {
	kind  tokenKind
	val   string
	num   float64
	isNum bool
	start int
	end   int
}

type opRecord struct {
	operator string
	operands []token
	start    int
	end      int
}

func isPDFWhitespace(b byte) bool {
	return b == 0x00 || b == 0x09 || b == 0x0A || b == 0x0C || b == 0x0D || b == 0x20
}

func isPDFDelimiter(b byte) bool {
	switch b {
	case '(', ')', '<', '>', '[', ']', '{', '}', '/', '%':
		return true
	default:
		return false
	}
}

func skipWhitespaceAndComments(src []byte, pos int) int {
	n := len(src)
	for pos < n {
		if isPDFWhitespace(src[pos]) {
			pos++
			continue
		}
		if src[pos] == '%' {
			for pos < n && src[pos] != '\n' && src[pos] != '\r' {
				pos++
			}
			continue
		}
		break
	}
	return pos
}

func readLiteralString(src []byte, pos int) (token, int) {
	start := pos
	pos++ // skip '('
	depth := 1
	n := len(src)
	for pos < n && depth > 0 {
		b := src[pos]
		if b == '\\' {
			pos += 2
			continue
		}
		if b == '(' {
			depth++
		} else if b == ')' {
			depth--
		}
		pos++
	}
	return token{kind: tokString, val: string(src[start:pos]), start: start, end: pos}, pos
}

func readAngleBracket(src []byte, pos int) (token, int) {
	start := pos
	n := len(src)
	if pos+1 < n && src[pos+1] == '<' {
		pos += 2
		depth := 1
		for pos < n && depth > 0 {
			if src[pos] == '(' {
				_, pos = readLiteralString(src, pos)
				continue
			}
			if pos+1 < n && src[pos] == '<' && src[pos+1] == '<' {
				depth++
				pos += 2
				continue
			}
			if pos+1 < n && src[pos] == '>' && src[pos+1] == '>' {
				depth--
				pos += 2
				continue
			}
			pos++
		}
		return token{kind: tokDict, val: string(src[start:pos]), start: start, end: pos}, pos
	}
	pos++
	for pos < n && src[pos] != '>' {
		pos++
	}
	if pos < n {
		pos++
	}
	return token{kind: tokHex, val: string(src[start:pos]), start: start, end: pos}, pos
}

func readArray(src []byte, pos int) (token, int) {
	start := pos
	pos++ // skip '['
	depth := 1
	n := len(src)
	for pos < n && depth > 0 {
		b := src[pos]
		if b == '%' {
			pos = skipWhitespaceAndComments(src, pos)
			continue
		}
		if b == '(' {
			_, pos = readLiteralString(src, pos)
			continue
		}
		if b == '[' {
			depth++
		} else if b == ']' {
			depth--
		}
		pos++
	}
	return token{kind: tokArray, val: string(src[start:pos]), start: start, end: pos}, pos
}

func readName(src []byte, pos int) (token, int) {
	start := pos
	pos++ // skip '/'
	n := len(src)
	for pos < n && !isPDFWhitespace(src[pos]) && !isPDFDelimiter(src[pos]) {
		pos++
	}
	return token{kind: tokName, val: string(src[start+1 : pos]), start: start, end: pos}, pos
}

func readWord(src []byte, pos int) (token, int) {
	start := pos
	n := len(src)
	for pos < n && !isPDFWhitespace(src[pos]) && !isPDFDelimiter(src[pos]) {
		pos++
	}
	word := string(src[start:pos])
	num, err := strconv.ParseFloat(word, 64)
	return token{
		kind:  tokWord,
		val:   word,
		num:   num,
		isNum: err == nil && !math.IsNaN(num) && !math.IsInf(num, 0),
		start: start,
		end:   pos,
	}, pos
}

func skipInlineImage(src []byte, pos int) int {
	n := len(src)
	for pos < n {
		pos = skipWhitespaceAndComments(src, pos)
		if pos >= n {
			return n
		}
		if src[pos] == '/' {
			_, pos = readName(src, pos)
			continue
		}
		if src[pos] == '(' {
			_, pos = readLiteralString(src, pos)
			continue
		}
		if src[pos] == '<' {
			_, pos = readAngleBracket(src, pos)
			continue
		}
		if src[pos] == '[' {
			_, pos = readArray(src, pos)
			continue
		}
		tok, next := readWord(src, pos)
		pos = next
		if tok.kind == tokWord && tok.val == "ID" {
			if pos < n && src[pos] == '\r' && pos+1 < n && src[pos+1] == '\n' {
				pos += 2
			} else if pos < n && isPDFWhitespace(src[pos]) {
				pos++
			}
			for pos+1 < n {
				if src[pos] == 'E' && src[pos+1] == 'I' &&
					(pos == 0 || isPDFWhitespace(src[pos-1])) &&
					(pos+2 == n || isPDFWhitespace(src[pos+2]) || isPDFDelimiter(src[pos+2])) {
					return pos + 2
				}
				pos++
			}
			return n
		}
	}
	return n
}

func isOperandWord(w string) bool {
	return w == "true" || w == "false" || w == "null"
}

func parseContentOps(src []byte) []opRecord {
	var ops []opRecord
	var operands []token
	pos := 0
	n := len(src)

	for pos < n {
		pos = skipWhitespaceAndComments(src, pos)
		if pos >= n {
			break
		}
		var tok token
		b := src[pos]
		switch {
		case b == '(':
			tok, pos = readLiteralString(src, pos)
			operands = append(operands, tok)
		case b == '<':
			tok, pos = readAngleBracket(src, pos)
			operands = append(operands, tok)
		case b == '[':
			tok, pos = readArray(src, pos)
			operands = append(operands, tok)
		case b == '/':
			tok, pos = readName(src, pos)
			operands = append(operands, tok)
		default:
			tok, pos = readWord(src, pos)
			if tok.isNum || isOperandWord(tok.val) {
				operands = append(operands, tok)
				continue
			}
			if tok.val == "BI" {
				end := skipInlineImage(src, pos)
				start := tok.start
				if len(operands) > 0 {
					start = operands[0].start
				}
				ops = append(ops, opRecord{
					operator: "BI",
					operands: operands,
					start:    start,
					end:      end,
				})
				operands = nil
				pos = end
				continue
			}
			start := tok.start
			if len(operands) > 0 {
				start = operands[0].start
			}
			ops = append(ops, opRecord{
				operator: tok.val,
				operands: operands,
				start:    start,
				end:      tok.end,
			})
			operands = nil
		}
	}
	return ops
}

func stripByteRanges(src []byte, ranges [][2]int) []byte {
	if len(ranges) == 0 {
		return src
	}
	normalized := make([][2]int, 0, len(ranges))
	for _, r := range ranges {
		start, end := r[0], r[1]
		if start < 0 {
			start = 0
		}
		if end > len(src) {
			end = len(src)
		}
		if start < end {
			normalized = append(normalized, [2]int{start, end})
		}
	}
	if len(normalized) == 0 {
		return src
	}
	sort.Slice(normalized, func(i, j int) bool {
		if normalized[i][0] != normalized[j][0] {
			return normalized[i][0] < normalized[j][0]
		}
		return normalized[i][1] < normalized[j][1]
	})
	merged := make([][2]int, 0, len(normalized))
	merged = append(merged, normalized[0])
	for _, r := range normalized[1:] {
		last := &merged[len(merged)-1]
		if r[0] <= last[1] {
			if r[1] > last[1] {
				last[1] = r[1]
			}
			continue
		}
		merged = append(merged, r)
	}
	var buf bytes.Buffer
	buf.Grow(len(src))
	cursor := 0
	for _, r := range merged {
		if r[0] > cursor {
			buf.Write(src[cursor:r[0]])
		}
		buf.WriteByte(' ')
		cursor = r[1]
	}
	if cursor < len(src) {
		buf.Write(src[cursor:])
	}
	return buf.Bytes()
}
