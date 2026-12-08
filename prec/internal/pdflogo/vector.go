package pdflogo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"
)

type streamSpan struct {
	streamIdx int
	start     int
	end       int
}

type streamSegment struct {
	streamIdx int
	vStart    int
	vEnd      int
}

type vectorPath struct {
	vStart   int
	vEnd     int
	bbox     [4]float64
	ptsCount int
	hasCurve bool
	isFill   bool
}

type textBox [4]float64

type textState struct {
	inBT      bool
	tm        matrix
	tlm       matrix
	fontSize  float64
	hScale    float64
	leading   float64
	charSpace float64
	wordSpace float64
}

func newTextState() textState {
	return textState{
		tm:       identityMatrix(),
		tlm:      identityMatrix(),
		fontSize: 10.0,
		hScale:   1.0,
	}
}

func concatStreams(plan *inspectionPlan, byObjNr map[int]int, targets []streamTarget) ([]byte, []streamSegment) {
	if len(targets) == 0 {
		return nil, nil
	}
	totalLen := 0
	for i, st := range targets {
		totalLen += len(st.rawBytes)
		if i > 0 {
			totalLen++
		}
	}
	var buf bytes.Buffer
	buf.Grow(totalLen)
	segs := make([]streamSegment, 0, len(targets))

	for i, st := range targets {
		if i > 0 {
			buf.WriteByte(' ')
		}
		sIdx := registerStream(plan, byObjNr, st)
		vStart := buf.Len()
		buf.Write(st.rawBytes)
		vEnd := buf.Len()
		segs = append(segs, streamSegment{
			streamIdx: sIdx,
			vStart:    vStart,
			vEnd:      vEnd,
		})
	}
	return buf.Bytes(), segs
}

func mapVirtualSpan(segs []streamSegment, vStart, vEnd int) []streamSpan {
	if vEnd <= vStart {
		return nil
	}
	var spans []streamSpan
	for _, seg := range segs {
		if vEnd <= seg.vStart || vStart >= seg.vEnd {
			continue
		}
		s := vStart - seg.vStart
		if s < 0 {
			s = 0
		}
		e := vEnd - seg.vStart
		segLen := seg.vEnd - seg.vStart
		if e > segLen {
			e = segLen
		}
		if e > s {
			spans = append(spans, streamSpan{
				streamIdx: seg.streamIdx,
				start:     s,
				end:       e,
			})
		}
	}
	return spans
}

func sha256Hex(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (ts *textState) handleOp(op opRecord, ctm matrix) (textBox, bool) {
	switch op.operator {
	case "BT":
		ts.inBT = true
		ts.tm = identityMatrix()
		ts.tlm = identityMatrix()
		return textBox{}, false
	case "ET":
		ts.inBT = false
		return textBox{}, false
	}
	if !ts.inBT {
		return textBox{}, false
	}

	switch op.operator {
	case "Tf":
		if sz, ok := trailingNum(op.operands, 0); ok && sz != 0 {
			ts.fontSize = sz
		}
	case "Tz":
		if sc, ok := trailingNum(op.operands, 0); ok && sc != 0 {
			ts.hScale = sc / 100.0
		}
	case "TL":
		if l, ok := trailingNum(op.operands, 0); ok {
			ts.leading = l
		}
	case "Tc":
		if c, ok := trailingNum(op.operands, 0); ok {
			ts.charSpace = c
		}
	case "Tw":
		if w, ok := trailingNum(op.operands, 0); ok {
			ts.wordSpace = w
		}
	case "Tm":
		if m, ok := trailingMatrix(op.operands); ok {
			ts.tm = m
			ts.tlm = m
		}
	case "Td", "TD":
		tx, okX := trailingNum(op.operands, 1)
		ty, okY := trailingNum(op.operands, 0)
		if okX && okY {
			if op.operator == "TD" {
				ts.leading = -ty
			}
			ts.tlm = multiplyMatrix(matrix{1, 0, 0, 1, tx, ty}, ts.tlm)
			ts.tm = ts.tlm
		}
	case "T*":
		ts.tlm = multiplyMatrix(matrix{1, 0, 0, 1, 0, -ts.leading}, ts.tlm)
		ts.tm = ts.tlm
	case "Tj", "TJ", "'", `"`:
		if op.operator == `"` {
			if aw, okW := leadingNum(op.operands, 0); okW {
				ts.wordSpace = aw
			}
			if ac, okC := leadingNum(op.operands, 1); okC {
				ts.charSpace = ac
			}
			ts.tlm = multiplyMatrix(matrix{1, 0, 0, 1, 0, -ts.leading}, ts.tlm)
			ts.tm = ts.tlm
		} else if op.operator == "'" {
			ts.tlm = multiplyMatrix(matrix{1, 0, 0, 1, 0, -ts.leading}, ts.tlm)
			ts.tm = ts.tlm
		}
		glyphs, spaces, hasVisible, kernSum := measureTextOperands(op.operands)
		if !hasVisible || glyphs == 0 {
			return textBox{}, false
		}
		absFont := math.Abs(ts.fontSize)
		if absFont < 0.5 {
			absFont = 1.0
		}
		advText := float64(glyphs)*(0.62*absFont+ts.charSpace)*ts.hScale +
			float64(spaces)*ts.wordSpace*ts.hScale -
			(kernSum/1000.0)*absFont*ts.hScale
		minAdv := 0.5 * absFont * math.Abs(ts.hScale)
		if advText < minAdv {
			advText = minAdv
		}
		comp := multiplyMatrix(ts.tm, ctm)
		h := absFont
		if h < 1.0 {
			h = 1.0
		}
		bbox := transformBox(comp, 0, -0.25*h, advText, 1.05*h)
		ts.tm = multiplyMatrix(matrix{1, 0, 0, 1, advText, 0}, ts.tm)
		return textBox(bbox), true
	}
	return textBox{}, false
}

func trailingNum(operands []token, fromEnd int) (float64, bool) {
	idx := len(operands) - 1 - fromEnd
	if idx < 0 || !operands[idx].isNum {
		return 0, false
	}
	return operands[idx].num, true
}

func leadingNum(operands []token, idx int) (float64, bool) {
	if idx < 0 || idx >= len(operands) || !operands[idx].isNum {
		return 0, false
	}
	return operands[idx].num, true
}

func trailingMatrix(operands []token) (matrix, bool) {
	if len(operands) < 6 {
		return matrix{}, false
	}
	var m matrix
	base := len(operands) - 6
	for i := 0; i < 6; i++ {
		if !operands[base+i].isNum {
			return matrix{}, false
		}
		m[i] = operands[base+i].num
	}
	return m, true
}

func measureTextOperands(operands []token) (glyphs int, spaces int, hasVisible bool, kernSum float64) {
	for _, op := range operands {
		switch op.kind {
		case tokString:
			g, s, vis := measureLiteralString(op.val)
			glyphs += g
			spaces += s
			hasVisible = hasVisible || vis
		case tokHex:
			g, s, vis := measureHexString(op.val)
			glyphs += g
			spaces += s
			hasVisible = hasVisible || vis
		case tokArray:
			g, s, vis, k := measureTJArray(op.val)
			glyphs += g
			spaces += s
			hasVisible = hasVisible || vis
			kernSum += k
		}
	}
	return glyphs, spaces, hasVisible, kernSum
}

func measureLiteralString(raw string) (glyphs int, spaces int, hasVisible bool) {
	if len(raw) < 2 {
		return 0, 0, false
	}
	inner := raw[1 : len(raw)-1]
	decoded := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		ch := inner[i]
		if ch != '\\' {
			decoded = append(decoded, ch)
			continue
		}
		if i+1 >= len(inner) {
			break
		}
		next := inner[i+1]
		if next == '\r' {
			i++
			if i+1 < len(inner) && inner[i+1] == '\n' {
				i++
			}
			continue
		}
		if next == '\n' {
			i++
			continue
		}
		if next >= '0' && next <= '7' {
			var oct int
			count := 0
			for j := i + 1; j < len(inner) && count < 3; j++ {
				if inner[j] < '0' || inner[j] > '7' {
					break
				}
				oct = oct*8 + int(inner[j]-'0')
				count++
			}
			decoded = append(decoded, byte(oct))
			i += count
			continue
		}
		switch next {
		case 'n':
			decoded = append(decoded, '\n')
		case 'r':
			decoded = append(decoded, '\r')
		case 't':
			decoded = append(decoded, '\t')
		case 'b':
			decoded = append(decoded, '\b')
		case 'f':
			decoded = append(decoded, '\f')
		default:
			decoded = append(decoded, next)
		}
		i++
	}
	return countDecodedGlyphs(decoded)
}

func measureHexString(raw string) (glyphs int, spaces int, hasVisible bool) {
	if len(raw) < 2 {
		return 0, 0, false
	}
	var hexDigits []byte
	for i := 1; i < len(raw)-1; i++ {
		c := raw[i]
		if isPDFWhitespace(c) {
			continue
		}
		hexDigits = append(hexDigits, c)
	}
	if len(hexDigits)%2 == 1 {
		hexDigits = append(hexDigits, '0')
	}
	decoded := make([]byte, 0, len(hexDigits)/2)
	for i := 0; i+1 < len(hexDigits); i += 2 {
		hi := hexNibble(hexDigits[i])
		lo := hexNibble(hexDigits[i+1])
		decoded = append(decoded, byte((hi<<4)|lo))
	}
	return countDecodedGlyphs(decoded)
}

func hexNibble(b byte) int {
	switch {
	case b >= '0' && b <= '9':
		return int(b - '0')
	case b >= 'a' && b <= 'f':
		return int(b-'a') + 10
	case b >= 'A' && b <= 'F':
		return int(b-'A') + 10
	default:
		return 0
	}
}

func countDecodedGlyphs(decoded []byte) (glyphs int, spaces int, hasVisible bool) {
	if len(decoded) >= 2 && decoded[0] == 0xFE && decoded[1] == 0xFF {
		for i := 2; i+1 < len(decoded); i += 2 {
			code := (uint16(decoded[i]) << 8) | uint16(decoded[i+1])
			glyphs++
			if code == ' ' || code == '\t' || code == '\n' || code == '\r' || code == 0x00A0 {
				if code == ' ' {
					spaces++
				}
			} else if code != 0 {
				hasVisible = true
			}
		}
		return glyphs, spaces, hasVisible
	}
	for _, b := range decoded {
		glyphs++
		switch b {
		case ' ':
			spaces++
		case '\t', '\n', '\r', 0:
		default:
			hasVisible = true
		}
	}
	return glyphs, spaces, hasVisible
}

func measureTJArray(raw string) (glyphs int, spaces int, hasVisible bool, kernSum float64) {
	src := []byte(raw)
	n := len(src)
	pos := 0
	if n >= 2 && src[0] == '[' {
		pos = 1
		n--
	}
	for pos < n {
		pos = skipWhitespaceAndComments(src[:n], pos)
		if pos >= n {
			break
		}
		switch src[pos] {
		case '(':
			tok, next := readLiteralString(src[:n], pos)
			pos = next
			g, s, vis := measureLiteralString(tok.val)
			glyphs += g
			spaces += s
			hasVisible = hasVisible || vis
		case '<':
			tok, next := readAngleBracket(src[:n], pos)
			pos = next
			if tok.kind == tokHex {
				g, s, vis := measureHexString(tok.val)
				glyphs += g
				spaces += s
				hasVisible = hasVisible || vis
			}
		case '/', '[', ']':
			pos++
		default:
			tok, next := readWord(src[:n], pos)
			pos = next
			if tok.isNum {
				kernSum += tok.num
			}
		}
	}
	return glyphs, spaces, hasVisible, kernSum
}

func isFillOp(op string) bool {
	switch op {
	case "f", "F", "f*", "B", "B*", "b", "b*":
		return true
	default:
		return false
	}
}

func isPaintOrEndOp(op string) bool {
	if isFillOp(op) {
		return true
	}
	switch op {
	case "S", "s", "n":
		return true
	default:
		return false
	}
}

func boxesNear(a, b [4]float64, pad float64) bool {
	return !(a[2]+pad < b[0] || b[2]+pad < a[0] || a[3]+pad < b[1] || b[3]+pad < a[1])
}

func boxContained(inner, outer [4]float64) bool {
	return inner[0] >= outer[0] && inner[1] >= outer[1] && inner[2] <= outer[2] && inner[3] <= outer[3]
}

func unionBox(a, b [4]float64) [4]float64 {
	return [4]float64{
		math.Min(a[0], b[0]),
		math.Min(a[1], b[1]),
		math.Max(a[2], b[2]),
		math.Max(a[3], b[3]),
	}
}

func detectVectorLogos(
	pageNr int,
	pageW, pageH float64,
	segs []streamSegment,
	paths []vectorPath,
	textBoxes []textBox,
) []candidate {
	// shortcut: geometric + BT/ET text-overlap clustering for CAD inline vector logos; upgrade to rasterized connected-component/CV check when outlined logos appear in non-title-block page regions
	if len(paths) == 0 {
		return nil
	}
	if pageW <= 0 {
		pageW = 595
	}
	if pageH <= 0 {
		pageH = 842
	}
	pageArea := pageW * pageH

	var eligible []vectorPath
	for _, p := range paths {
		if !p.isFill {
			continue
		}
		w := p.bbox[2] - p.bbox[0]
		h := p.bbox[3] - p.bbox[1]
		if w > 0.45*pageW || h > 0.35*pageH || (w*h)/pageArea > 0.08 {
			continue
		}
		if (w > 80 && h < 2.5) || (h > 80 && w < 2.5) {
			continue
		}
		if p.ptsCount <= 5 && !p.hasCurve &&
			(p.bbox[0] < pageW*0.022 || p.bbox[2] > pageW*0.978 || p.bbox[1] < pageH*0.022 || p.bbox[3] > pageH*0.978) {
			continue
		}
		eligible = append(eligible, p)
	}
	if len(eligible) == 0 {
		return nil
	}

	used := make([]bool, len(eligible))
	type cluster struct {
		items []vectorPath
		bbox  [4]float64
	}
	var clusters []cluster
	for i := range eligible {
		if used[i] {
			continue
		}
		used[i] = true
		c := cluster{
			items: []vectorPath{eligible[i]},
			bbox:  eligible[i].bbox,
		}
		for {
			changed := false
			for j := range eligible {
				if used[j] || !boxesNear(c.bbox, eligible[j].bbox, 5.0) {
					continue
				}
				used[j] = true
				c.items = append(c.items, eligible[j])
				c.bbox = unionBox(c.bbox, eligible[j].bbox)
				changed = true
			}
			if !changed {
				break
			}
		}
		clusters = append(clusters, c)
	}

	var candidates []candidate
	logoSeq := 0
	for _, cl := range clusters {
		cb := cl.bbox
		w := cb[2] - cb[0]
		h := cb[3] - cb[1]
		areaRatio := (w * h) / pageArea
		if w < 14 || h < 8 || w > 380 || h > 200 || areaRatio > 0.08 {
			continue
		}
		aspect := w / h
		if aspect < 0.25 || aspect > 10.0 {
			continue
		}

		overlapsText := false
		for _, tb := range textBoxes {
			if boxesNear(cb, [4]float64(tb), 1.5) {
				overlapsText = true
				break
			}
		}
		if overlapsText {
			continue
		}

		complexSubpaths := 0
		totalPts := 0
		maxPts := 0
		anyCurve := false
		for _, p := range cl.items {
			if p.ptsCount >= 6 || p.hasCurve {
				complexSubpaths++
			}
			totalPts += p.ptsCount
			if p.ptsCount > maxPts {
				maxPts = p.ptsCount
			}
			if p.hasCurve {
				anyCurve = true
			}
		}
		if complexSubpaths == 0 && len(cl.items) < 4 {
			continue
		}
		if totalPts < 16 && !anyCurve {
			continue
		}

		var score float64
		var reasons []string

		inHeader := cb[1] >= pageH*0.72
		inFooter := cb[3] <= pageH*0.22
		inCorner := (cb[0] <= pageW*0.30 || cb[2] >= pageW*0.70) && (cb[1] >= pageH*0.65 || cb[3] <= pageH*0.28)
		inTitleBlock := cb[3] <= pageH*0.30 && (cb[2] >= pageW*0.65 || cb[0] <= pageW*0.35)
		if inHeader || inFooter || inCorner || inTitleBlock {
			score += 0.45
			reasons = append(reasons, "header_footer_or_title_block")
		}
		if (maxPts >= 8 || anyCurve) && totalPts >= 24 {
			score += 0.25
			reasons = append(reasons, "complex_vector_artwork")
		}
		if len(cl.items) >= 3 && complexSubpaths >= 2 {
			score += 0.10
			reasons = append(reasons, "multi_part_emblem")
		}
		if w >= 16 && w <= 280 && h >= 10 && h <= 140 && aspect >= 0.35 && aspect <= 8.0 {
			score += 0.10
			reasons = append(reasons, "compact_brand_size")
		}

		paddedCB := [4]float64{cb[0] - 1.5, cb[1] - 1.5, cb[2] + 1.5, cb[3] + 1.5}
		var spans []streamSpan
		for _, p := range paths {
			if boxContained(p.bbox, paddedCB) {
				spans = append(spans, mapVirtualSpan(segs, p.vStart, p.vEnd)...)
			}
		}
		if len(spans) == 0 {
			continue
		}

		logoSeq++
		hash := vectorClusterHash(cb, totalPts, cl.items)
		score = math.Round(score*100) / 100
		candidates = append(candidates, candidate{
			detection: Detection{
				Page:    pageNr,
				Name:    fmt.Sprintf("VectorLogo#%d", logoSeq),
				Subtype: "VectorLogo",
				BBox:    cb,
				Score:   score,
				Reasons: reasons,
				IsLogo:  score >= logoScoreThreshold,
			},
			spans:       spans,
			contentHash: hash,
		})
	}
	return candidates
}

func vectorClusterHash(cb [4]float64, totalPts int, items []vectorPath) string {
	w := cb[2] - cb[0]
	h := cb[3] - cb[1]
	if w <= 0 {
		w = 1
	}
	if h <= 0 {
		h = 1
	}
	sigs := make([]string, 0, len(items))
	for _, p := range items {
		relX := math.Round(((p.bbox[0]-cb[0])/w)*100) / 100
		relY := math.Round(((p.bbox[1]-cb[1])/h)*100) / 100
		relW := math.Round(((p.bbox[2]-p.bbox[0])/w)*100) / 100
		relH := math.Round(((p.bbox[3]-p.bbox[1])/h)*100) / 100
		sigs = append(sigs, fmt.Sprintf("%.2f:%.2f:%.2f:%.2f:%d", relX, relY, relW, relH, p.ptsCount))
	}
	sort.Strings(sigs)
	raw := fmt.Sprintf("%.1fx%.1f:%d:%d:%s", w, h, len(items), totalPts, strings.Join(sigs, "|"))
	return sha256Hex([]byte(raw))
}
