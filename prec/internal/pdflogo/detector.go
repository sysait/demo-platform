package pdflogo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

func init() {
	api.DisableConfigDir()
}

const logoScoreThreshold = 0.50

// Detection describes a single XObject placement inspected in the PDF.
type Detection struct {
	Page     int        `json:"page"`
	Name     string     `json:"name"`
	ObjectNr int        `json:"object_nr"`
	Subtype  string     `json:"subtype"`
	BBox     [4]float64 `json:"bbox"`
	Score    float64    `json:"score"`
	Reasons  []string   `json:"reasons"`
	IsLogo   bool       `json:"is_logo"`
	Removed  bool       `json:"removed"`
}

// Report summarizes logo detection and removal across a PDF document.
type Report struct {
	PagesProcessed int         `json:"pages_processed"`
	LogosDetected  int         `json:"logos_detected"`
	LogosRemoved   int         `json:"logos_removed"`
	Detections     []Detection `json:"detections"`
}

type streamTarget struct {
	sd       *types.StreamDict
	objNr    int
	parent   types.Dict // set when sd is inline in pageDict ("Contents")
	rawBytes []byte
}

type xobjLocation struct {
	pageDict types.Dict
	resDict  types.Dict
	xobjDict types.Dict
	xobjRef  *types.IndirectRef
	name     string
	objNr    int
}

type candidate struct {
	detection   Detection
	spans       []streamSpan
	contentHash string
	loc         xobjLocation
}

type inspectionPlan struct {
	ctx        *model.Context
	streams    []streamTarget
	candidates []candidate
}

func openRelaxedContext(c context.Context, rs io.ReadSeeker) (*model.Context, error) {
	conf := model.NewDefaultConfiguration()
	conf.ValidationMode = model.ValidationRelaxed
	ctx, err := api.ReadContext(c, rs, conf)
	if err != nil {
		return nil, fmt.Errorf("read pdf context: %w", err)
	}
	if err := ctx.EnsurePageCount(); err != nil {
		return nil, fmt.Errorf("ensure page count: %w", err)
	}
	return ctx, nil
}

// InspectBytes analyzes a PDF byte slice and returns logo detection findings without modifying the PDF.
func InspectBytes(c context.Context, data []byte) (*Report, error) {
	plan, err := buildInspectionPlan(c, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	report := &Report{
		PagesProcessed: plan.ctx.PageCount,
		Detections:     make([]Detection, 0, len(plan.candidates)),
	}
	for _, cand := range plan.candidates {
		if cand.detection.IsLogo {
			report.LogosDetected++
		}
		report.Detections = append(report.Detections, cand.detection)
	}
	return report, nil
}

func buildInspectionPlan(c context.Context, rs io.ReadSeeker) (*inspectionPlan, error) {
	ctx, err := openRelaxedContext(c, rs)
	if err != nil {
		return nil, err
	}

	plan := &inspectionPlan{ctx: ctx}
	streamIndexByObjNr := make(map[int]int)

	for pageNr := 1; pageNr <= ctx.PageCount; pageNr++ {
		pageDict, _, inhPAttrs, err := ctx.PageDict(c, pageNr, false)
		if err != nil {
			return nil, fmt.Errorf("page %d dict: %w", pageNr, err)
		}
		pageW, pageH := pageDimensions(inhPAttrs)
		resDict := effectiveResources(ctx, pageDict, inhPAttrs)

		pageStreams, err := collectPageStreams(ctx, pageDict)
		if err != nil {
			return nil, fmt.Errorf("page %d contents: %w", pageNr, err)
		}

		ctm := identityMatrix()
		var stack []matrix
		visitedForms := make(map[int]bool)

		rawBundle, segs := concatStreams(plan, streamIndexByObjNr, pageStreams)
		if err := scanStreamBundle(c, ctx, plan, streamIndexByObjNr, pageNr, pageW, pageH, pageDict, resDict, segs, rawBundle, &ctm, &stack, visitedForms); err != nil {
			return nil, fmt.Errorf("scan page %d stream: %w", pageNr, err)
		}
	}

	scoreCandidates(plan)
	return plan, nil
}

func registerStream(plan *inspectionPlan, byObjNr map[int]int, st streamTarget) int {
	if st.objNr > 0 {
		if idx, ok := byObjNr[st.objNr]; ok {
			return idx
		}
	}
	idx := len(plan.streams)
	plan.streams = append(plan.streams, st)
	if st.objNr > 0 {
		byObjNr[st.objNr] = idx
	}
	return idx
}

func scanStreamBundle(
	c context.Context,
	ctx *model.Context,
	plan *inspectionPlan,
	streamIndexByObjNr map[int]int,
	pageNr int,
	pageW, pageH float64,
	pageDict, resDict types.Dict,
	segs []streamSegment,
	rawBytes []byte,
	ctm *matrix,
	stack *[]matrix,
	visitedForms map[int]bool,
) error {
	ops := parseContentOps(rawBytes)
	ts := newTextState()
	var textBoxes []textBox
	var vectorPaths []vectorPath
	pathStart := -1
	var pathPts [][2]float64
	hasCurve := false
	hasClip := false
	inlineIdx := 0

	resetPath := func() {
		pathStart = -1
		pathPts = pathPts[:0]
		hasCurve = false
		hasClip = false
	}

	for _, op := range ops {
		switch op.operator {
		case "q":
			*stack = append(*stack, *ctm)
			continue
		case "Q":
			if len(*stack) > 0 {
				*ctm = (*stack)[len(*stack)-1]
				*stack = (*stack)[:len(*stack)-1]
			}
			continue
		case "cm":
			if m, ok := trailingMatrix(op.operands); ok {
				*ctm = multiplyMatrix(m, *ctm)
			}
			continue
		}

		if tb, ok := ts.handleOp(op, *ctm); ok {
			textBoxes = append(textBoxes, tb)
			continue
		}
		if ts.inBT || op.operator == "BT" || op.operator == "ET" {
			continue
		}

		switch op.operator {
		case "BI":
			spans := mapVirtualSpan(segs, op.start, op.end)
			if len(spans) > 0 {
				inlineIdx++
				bbox := transformBox(*ctm, 0, 0, 1, 1)
				hash := sha256Hex(rawBytes[op.start:op.end])
				cand := buildCandidate(pageNr, fmt.Sprintf("InlineImg#%d", inlineIdx), 0, "InlineImage", bbox, pageW, pageH, 0, 0, false, hash, spans, xobjLocation{})
				plan.candidates = append(plan.candidates, cand)
			}

		case "Do":
			if len(op.operands) == 0 {
				continue
			}
			last := op.operands[len(op.operands)-1]
			if last.kind != tokName {
				continue
			}
			xobjName := last.val
			sd, objNr, xobjDict, xobjRef, ok := resolveXObject(ctx, resDict, xobjName)
			if !ok {
				continue
			}
			subtype := ""
			if s := sd.Subtype(); s != nil {
				subtype = *s
			}

			spans := mapVirtualSpan(segs, op.start, op.end)
			switch subtype {
			case "Image":
				bbox := transformBox(*ctm, 0, 0, 1, 1)
				hash := hashStream(sd)
				hasMask := sd.HasEntry("SMask") || sd.HasEntry("Mask")
				pxW, pxH := intVal(sd.IntEntry("Width")), intVal(sd.IntEntry("Height"))
				cand := buildCandidate(pageNr, xobjName, objNr, "Image", bbox, pageW, pageH, pxW, pxH, hasMask, hash, spans, xobjLocation{
					pageDict: pageDict,
					resDict:  resDict,
					xobjDict: xobjDict,
					xobjRef:  xobjRef,
					name:     xobjName,
					objNr:    objNr,
				})
				plan.candidates = append(plan.candidates, cand)

			case "Form":
				if objNr > 0 && visitedForms[objNr] {
					continue
				}
				if err := ensureStreamDecoded(sd); err != nil {
					continue
				}
				formMatrix := parseMatrixEntry(sd.Dict, "Matrix")
				composed := multiplyMatrix(formMatrix, *ctm)
				if formHasBodyText(sd.Content) {
					if objNr > 0 {
						visitedForms[objNr] = true
					}
					formRes := resDict
					if fr := resolveDictEntry(ctx, sd.Dict, "Resources"); fr != nil {
						formRes = fr
					}
					formBundle, formSegs := concatStreams(plan, streamIndexByObjNr, []streamTarget{{
						sd:       sd,
						objNr:    objNr,
						rawBytes: sd.Content,
					}})
					var formStack []matrix
					_ = scanStreamBundle(c, ctx, plan, streamIndexByObjNr, pageNr, pageW, pageH, pageDict, formRes, formSegs, formBundle, &composed, &formStack, visitedForms)
					if objNr > 0 {
						delete(visitedForms, objNr)
					}
					continue
				}
				fx0, fy0, fx1, fy1 := parseBBoxEntry(sd.Dict, pageW, pageH)
				bbox := transformBox(composed, fx0, fy0, fx1, fy1)
				hash := hashStream(sd)
				cand := buildCandidate(pageNr, xobjName, objNr, "Form", bbox, pageW, pageH, 0, 0, false, hash, spans, xobjLocation{
					pageDict: pageDict,
					resDict:  resDict,
					xobjDict: xobjDict,
					xobjRef:  xobjRef,
					name:     xobjName,
					objNr:    objNr,
				})
				plan.candidates = append(plan.candidates, cand)
			}

		case "m", "l":
			x, okX := trailingNum(op.operands, 1)
			y, okY := trailingNum(op.operands, 0)
			if okX && okY {
				if pathStart < 0 {
					pathStart = op.start
				}
				tx, ty := transformPoint(*ctm, x, y)
				pathPts = append(pathPts, [2]float64{tx, ty})
			}

		case "c":
			if len(op.operands) >= 6 {
				base := len(op.operands) - 6
				valid := true
				for i := 0; i < 6; i++ {
					if !op.operands[base+i].isNum {
						valid = false
						break
					}
				}
				if valid {
					if pathStart < 0 {
						pathStart = op.start
					}
					hasCurve = true
					for i := 0; i < 6; i += 2 {
						tx, ty := transformPoint(*ctm, op.operands[base+i].num, op.operands[base+i+1].num)
						pathPts = append(pathPts, [2]float64{tx, ty})
					}
				}
			}

		case "v", "y":
			if len(op.operands) >= 4 {
				base := len(op.operands) - 4
				valid := true
				for i := 0; i < 4; i++ {
					if !op.operands[base+i].isNum {
						valid = false
						break
					}
				}
				if valid {
					if pathStart < 0 {
						pathStart = op.start
					}
					hasCurve = true
					for i := 0; i < 4; i += 2 {
						tx, ty := transformPoint(*ctm, op.operands[base+i].num, op.operands[base+i+1].num)
						pathPts = append(pathPts, [2]float64{tx, ty})
					}
				}
			}

		case "re":
			if len(op.operands) >= 4 {
				base := len(op.operands) - 4
				if op.operands[base].isNum && op.operands[base+1].isNum && op.operands[base+2].isNum && op.operands[base+3].isNum {
					if pathStart < 0 {
						pathStart = op.start
					}
					x := op.operands[base].num
					y := op.operands[base+1].num
					rw := op.operands[base+2].num
					rh := op.operands[base+3].num
					corners := [4][2]float64{{x, y}, {x + rw, y}, {x + rw, y + rh}, {x, y + rh}}
					for _, pt := range corners {
						tx, ty := transformPoint(*ctm, pt[0], pt[1])
						pathPts = append(pathPts, [2]float64{tx, ty})
					}
				}
			}

		case "h":
			if pathStart < 0 {
				pathStart = op.start
			}

		case "W", "W*":
			hasClip = true

		default:
			if isPaintOrEndOp(op.operator) {
				if pathStart >= 0 && op.operator != "n" && !hasClip && len(pathPts) >= 2 {
					minX, minY := math.Inf(1), math.Inf(1)
					maxX, maxY := math.Inf(-1), math.Inf(-1)
					for _, pt := range pathPts {
						if pt[0] < minX {
							minX = pt[0]
						}
						if pt[1] < minY {
							minY = pt[1]
						}
						if pt[0] > maxX {
							maxX = pt[0]
						}
						if pt[1] > maxY {
							maxY = pt[1]
						}
					}
					vectorPaths = append(vectorPaths, vectorPath{
						vStart:   pathStart,
						vEnd:     op.end,
						bbox:     [4]float64{minX, minY, maxX, maxY},
						ptsCount: len(pathPts),
						hasCurve: hasCurve,
						isFill:   isFillOp(op.operator),
					})
				}
				resetPath()
			}
		}
	}

	vecCands := detectVectorLogos(pageNr, pageW, pageH, segs, vectorPaths, textBoxes)
	plan.candidates = append(plan.candidates, vecCands...)
	return nil
}

func buildCandidate(
	pageNr int,
	name string,
	objNr int,
	subtype string,
	bbox [4]float64,
	pageW, pageH float64,
	pxW, pxH int,
	hasMask bool,
	hash string,
	spans []streamSpan,
	loc xobjLocation,
) candidate {
	score, reasons, isLogo := evaluateGeometryAndPosition(bbox, pageW, pageH, subtype, pxW, pxH, hasMask)
	return candidate{
		detection: Detection{
			Page:     pageNr,
			Name:     name,
			ObjectNr: objNr,
			Subtype:  subtype,
			BBox:     bbox,
			Score:    score,
			Reasons:  reasons,
			IsLogo:   isLogo,
		},
		spans:       spans,
		contentHash: hash,
		loc:         loc,
	}
}

func evaluateGeometryAndPosition(bbox [4]float64, pageW, pageH float64, subtype string, pxW, pxH int, hasMask bool) (float64, []string, bool) {
	if pageW <= 0 {
		pageW = 595
	}
	if pageH <= 0 {
		pageH = 842
	}
	bboxW := math.Abs(bbox[2] - bbox[0])
	bboxH := math.Abs(bbox[3] - bbox[1])
	pageArea := pageW * pageH
	areaRatio := (bboxW * bboxH) / pageArea

	if areaRatio > 0.30 || (bboxW > 0.85*pageW && bboxH > 0.40*pageH) {
		return 0, []string{"excluded:large_content_image"}, false
	}
	if subtype == "Image" && ((pxW > 0 && pxW <= 4) || (pxH > 0 && pxH <= 4)) {
		return 0, []string{"excluded:tiny_spacer"}, false
	}
	if bboxW < 6 || bboxH < 6 {
		return 0, []string{"excluded:sub_6pt_artifact"}, false
	}

	var score float64
	var reasons []string

	minX, minY, maxX, maxY := bbox[0], bbox[1], bbox[2], bbox[3]
	inHeader := minY >= pageH*0.72
	inFooter := maxY <= pageH*0.18
	inCorner := (minX <= pageW*0.28 || maxX >= pageW*0.72) && (minY >= pageH*0.65 || maxY <= pageH*0.24)
	if inHeader || inFooter || inCorner {
		score += 0.45
		reasons = append(reasons, "header_footer_or_corner")
	}

	aspect := bboxW / bboxH
	if areaRatio >= 0.0005 && areaRatio <= 0.15 && aspect >= 0.20 && aspect <= 10.0 {
		score += 0.30
		reasons = append(reasons, "logo_geometry")
	}

	if areaRatio <= 0.06 && bboxW >= 12 && bboxW <= 260 && bboxH >= 12 && bboxH <= 140 {
		score += 0.20
		reasons = append(reasons, "compact_brand_size")
	}

	if hasMask {
		score += 0.15
		reasons = append(reasons, "alpha_mask")
	}

	return score, reasons, score >= logoScoreThreshold
}

func scoreCandidates(plan *inspectionPlan) {
	// shortcut: geometric + multi-page repetition XObject heuristic; upgrade to Vision/CNN classifier when flattened raster scans require in-image redaction
	pagesByHash := make(map[string]map[int]bool)
	pagesByObj := make(map[int]map[int]bool)

	for _, c := range plan.candidates {
		if c.contentHash != "" {
			if pagesByHash[c.contentHash] == nil {
				pagesByHash[c.contentHash] = make(map[int]bool)
			}
			pagesByHash[c.contentHash][c.detection.Page] = true
		}
		if c.detection.ObjectNr > 0 {
			if pagesByObj[c.detection.ObjectNr] == nil {
				pagesByObj[c.detection.ObjectNr] = make(map[int]bool)
			}
			pagesByObj[c.detection.ObjectNr][c.detection.Page] = true
		}
	}

	for i := range plan.candidates {
		cand := &plan.candidates[i]
		if len(cand.detection.Reasons) == 1 && strings.HasPrefix(cand.detection.Reasons[0], "excluded:") {
			continue
		}
		repeated := len(pagesByHash[cand.contentHash]) >= 2 || (cand.detection.ObjectNr > 0 && len(pagesByObj[cand.detection.ObjectNr]) >= 2)
		if repeated {
			cand.detection.Score += 0.45
			cand.detection.Reasons = append(cand.detection.Reasons, "repeated_across_pages")
		}
		cand.detection.Score = math.Round(cand.detection.Score*100) / 100
		cand.detection.IsLogo = cand.detection.Score >= logoScoreThreshold
	}
}

func pageDimensions(inh *model.InheritedPageAttrs) (float64, float64) {
	if inh != nil {
		if inh.CropBox != nil && inh.CropBox.Width() > 0 && inh.CropBox.Height() > 0 {
			return inh.CropBox.Width(), inh.CropBox.Height()
		}
		if inh.MediaBox != nil && inh.MediaBox.Width() > 0 && inh.MediaBox.Height() > 0 {
			return inh.MediaBox.Width(), inh.MediaBox.Height()
		}
	}
	return 595, 842
}

func effectiveResources(ctx *model.Context, pageDict types.Dict, inh *model.InheritedPageAttrs) types.Dict {
	if res := resolveDictEntry(ctx, pageDict, "Resources"); res != nil {
		return res
	}
	if inh != nil && inh.Resources != nil {
		return inh.Resources
	}
	return nil
}

func resolveDictEntry(ctx *model.Context, d types.Dict, key string) types.Dict {
	if d == nil {
		return nil
	}
	obj, ok := d.Find(key)
	if !ok || obj == nil {
		return nil
	}
	res, err := ctx.DereferenceDict(obj)
	if err != nil {
		return nil
	}
	return res
}

func resolveXObject(ctx *model.Context, resDict types.Dict, name string) (*types.StreamDict, int, types.Dict, *types.IndirectRef, bool) {
	if resDict == nil {
		return nil, 0, nil, nil, false
	}
	xobjRaw, ok := resDict.Find("XObject")
	if !ok || xobjRaw == nil {
		return nil, 0, nil, nil, false
	}
	var xobjRef *types.IndirectRef
	if ir, isIR := xobjRaw.(types.IndirectRef); isIR {
		xobjRef = &ir
	}
	xobjDict, err := ctx.DereferenceDict(xobjRaw)
	if err != nil || xobjDict == nil {
		return nil, 0, nil, nil, false
	}
	entry, ok := xobjDict.Find(name)
	if !ok || entry == nil {
		return nil, 0, nil, nil, false
	}
	objNr := 0
	if ir, isIR := entry.(types.IndirectRef); isIR {
		objNr = ir.ObjectNumber.Value()
	}
	sd, _, err := ctx.DereferenceStreamDict(entry)
	if err != nil || sd == nil {
		return nil, 0, nil, nil, false
	}
	return sd, objNr, xobjDict, xobjRef, true
}

func collectPageStreams(ctx *model.Context, pageDict types.Dict) ([]streamTarget, error) {
	obj, ok := pageDict.Find("Contents")
	if !ok || obj == nil {
		return nil, nil
	}
	switch v := obj.(type) {
	case types.StreamDict:
		sd := v
		if err := ensureStreamDecoded(&sd); err != nil {
			return nil, err
		}
		return []streamTarget{{sd: &sd, parent: pageDict, rawBytes: sd.Content}}, nil
	case types.IndirectRef:
		resolved, err := ctx.Dereference(v)
		if err != nil {
			return nil, err
		}
		switch rv := resolved.(type) {
		case types.StreamDict:
			sd, _, err := ctx.DereferenceStreamDict(v)
			if err != nil {
				return nil, err
			}
			if err := ensureStreamDecoded(sd); err != nil {
				return nil, err
			}
			return []streamTarget{{sd: sd, objNr: v.ObjectNumber.Value(), rawBytes: sd.Content}}, nil
		case types.Array:
			return collectStreamArray(ctx, rv)
		default:
			return nil, fmt.Errorf("unexpected Contents ref type %T", rv)
		}
	case types.Array:
		return collectStreamArray(ctx, v)
	default:
		return nil, fmt.Errorf("unexpected Contents type %T", obj)
	}
}

func collectStreamArray(ctx *model.Context, arr types.Array) ([]streamTarget, error) {
	out := make([]streamTarget, 0, len(arr))
	for _, elem := range arr {
		ir, ok := elem.(types.IndirectRef)
		if !ok {
			continue
		}
		sd, _, err := ctx.DereferenceStreamDict(ir)
		if err != nil || sd == nil {
			return nil, err
		}
		if err := ensureStreamDecoded(sd); err != nil {
			return nil, err
		}
		out = append(out, streamTarget{sd: sd, objNr: ir.ObjectNumber.Value(), rawBytes: sd.Content})
	}
	return out, nil
}

func ensureStreamDecoded(sd *types.StreamDict) error {
	if sd == nil {
		return nil
	}
	if len(sd.Content) > 0 {
		return nil
	}
	if len(sd.Raw) == 0 {
		sd.Content = []byte{}
		return nil
	}
	return sd.Decode()
}

func hashStream(sd *types.StreamDict) string {
	data := sd.Raw
	if len(data) == 0 {
		data = sd.Content
	}
	return sha256Hex(data)
}

func formHasBodyText(content []byte) bool {
	ops := parseContentOps(content)
	textBytes := 0
	for _, op := range ops {
		switch op.operator {
		case "Tj", "'", `"`:
			for _, arg := range op.operands {
				if arg.kind == tokString || arg.kind == tokHex {
					textBytes += len(arg.val)
				}
			}
		case "TJ":
			for _, arg := range op.operands {
				if arg.kind == tokArray {
					textBytes += len(arg.val)
				}
			}
		}
		if textBytes > 32 {
			return true
		}
	}
	return false
}

func parseMatrixEntry(d types.Dict, key string) matrix {
	arr := d.ArrayEntry(key)
	if len(arr) != 6 {
		return identityMatrix()
	}
	var m matrix
	for i := 0; i < 6; i++ {
		val, ok := numberValue(arr[i])
		if !ok {
			return identityMatrix()
		}
		m[i] = val
	}
	return m
}

func parseBBoxEntry(d types.Dict, fallbackW, fallbackH float64) (float64, float64, float64, float64) {
	arr := d.ArrayEntry("BBox")
	if len(arr) != 4 {
		return 0, 0, fallbackW, fallbackH
	}
	var vals [4]float64
	for i := 0; i < 4; i++ {
		v, ok := numberValue(arr[i])
		if !ok {
			return 0, 0, fallbackW, fallbackH
		}
		vals[i] = v
	}
	return vals[0], vals[1], vals[2], vals[3]
}

func numberValue(obj types.Object) (float64, bool) {
	switch v := obj.(type) {
	case types.Integer:
		return float64(v.Value()), true
	case types.Float:
		return v.Value(), true
	default:
		if s := strings.TrimSpace(fmt.Sprintf("%v", obj)); s != "" {
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return f, true
			}
		}
		return 0, false
	}
}

func intVal(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
