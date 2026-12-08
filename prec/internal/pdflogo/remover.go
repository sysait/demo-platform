package pdflogo

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"sort"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

type xobjDictKey struct {
	refObjNr int
	dictPtr  uintptr
}

type xobjEntryKey struct {
	dictKey xobjDictKey
	name    string
}

func makeDictKey(loc xobjLocation) xobjDictKey {
	if loc.xobjRef != nil {
		return xobjDictKey{refObjNr: loc.xobjRef.ObjectNumber.Value()}
	}
	return xobjDictKey{dictPtr: reflect.ValueOf(loc.xobjDict).Pointer()}
}

// ProcessBytes detects and permanently removes logo XObjects from the input PDF bytes.
func ProcessBytes(c context.Context, data []byte) ([]byte, *Report, error) {
	plan, err := buildInspectionPlan(c, bytes.NewReader(data))
	if err != nil {
		return nil, nil, err
	}

	report := &Report{
		PagesProcessed: plan.ctx.PageCount,
		Detections:     make([]Detection, 0, len(plan.candidates)),
	}

	rangesByStream := make(map[int][][2]int)
	keptNames := make(map[xobjEntryKey]bool)
	keptObjNrs := make(map[int]bool)
	removedEntries := make(map[xobjEntryKey]types.Dict)
	removedObjNrs := make(map[int]bool)

	for _, cand := range plan.candidates {
		hasXObj := cand.loc.name != ""
		var ek xobjEntryKey
		if hasXObj {
			ek = xobjEntryKey{dictKey: makeDictKey(cand.loc), name: cand.loc.name}
		}

		if !cand.detection.IsLogo {
			if hasXObj {
				keptNames[ek] = true
			}
			if cand.detection.ObjectNr > 0 {
				keptObjNrs[cand.detection.ObjectNr] = true
			}
			continue
		}

		for _, sp := range cand.spans {
			rangesByStream[sp.streamIdx] = append(rangesByStream[sp.streamIdx], [2]int{sp.start, sp.end})
		}
		if hasXObj && cand.loc.xobjDict != nil {
			removedEntries[ek] = cand.loc.xobjDict
		}
		if cand.detection.ObjectNr > 0 {
			removedObjNrs[cand.detection.ObjectNr] = true
		}
	}

	for streamIdx, ranges := range rangesByStream {
		sort.Slice(ranges, func(i, j int) bool {
			return ranges[i][0] < ranges[j][0]
		})
		st := plan.streams[streamIdx]
		st.sd.Content = stripByteRanges(st.rawBytes, ranges)
		if err := st.sd.Encode(); err != nil {
			return nil, nil, fmt.Errorf("encode updated stream %d: %w", st.objNr, err)
		}
		if st.objNr > 0 {
			if entry, ok := plan.ctx.XRefTable.FindTableEntry(st.objNr, 0); ok && entry != nil {
				entry.Object = *st.sd
			}
		} else if st.parent != nil {
			st.parent.Update("Contents", *st.sd)
		}
	}

	for ek, xobjDict := range removedEntries {
		if keptNames[ek] {
			continue
		}
		xobjDict.Delete(ek.name)
	}

	for objNr := range removedObjNrs {
		if keptObjNrs[objNr] {
			continue
		}
		_ = plan.ctx.XRefTable.FreeObject(objNr)
	}

	for _, cand := range plan.candidates {
		det := cand.detection
		if det.IsLogo {
			report.LogosDetected++
			det.Removed = true
			report.LogosRemoved++
		}
		report.Detections = append(report.Detections, det)
	}

	if report.LogosRemoved > 0 {
		_ = pdfcpu.OptimizeXRefTable(c, plan.ctx)
	}

	var out bytes.Buffer
	if err := api.WriteContext(c, plan.ctx, &out); err != nil {
		return nil, nil, fmt.Errorf("write cleaned pdf: %w", err)
	}
	return out.Bytes(), report, nil
}
