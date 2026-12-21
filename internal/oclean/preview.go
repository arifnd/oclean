package oclean

import (
	"fmt"
	"strconv"
	"strings"
)

// VacuumEstimate is the single source of truth for shrink preview numbers and
// the minimum-reclaim gate decision.
type VacuumEstimate struct {
	CurrentSize      int64
	LiveBytes        int64
	ReclaimBytes     int64
	ReclaimPercent   float64
	EstimatedNewSize int64
	ThresholdPercent float64
	MeetsThreshold   bool
}

// EstimateVacuum computes page-based reclaim bytes and percentage once from
// read-only stats. CurrentSize displays FileSize; gate/display percentages use
// the page-based count so they can never disagree.
func EstimateVacuum(stats *Stats, minShrinkPercent float64) VacuumEstimate {
	est := VacuumEstimate{ThresholdPercent: minShrinkPercent}
	if stats == nil {
		return est
	}
	est.CurrentSize = stats.FileSize
	pageCount := stats.PageCount
	if pageCount < 0 {
		pageCount = 0
	}
	freelistCount := stats.FreelistCount
	if freelistCount < 0 {
		freelistCount = 0
	}
	if freelistCount > pageCount {
		freelistCount = pageCount
	}
	pageSize := stats.PageSize
	if pageSize < 0 {
		pageSize = 0
	}
	totalBytes := pageCount * pageSize
	est.ReclaimBytes = freelistCount * pageSize
	est.LiveBytes = totalBytes - est.ReclaimBytes
	if est.LiveBytes < 0 {
		est.LiveBytes = 0
	}
	est.EstimatedNewSize = est.LiveBytes
	if pageCount > 0 {
		est.ReclaimPercent = float64(freelistCount) / float64(pageCount) * 100
	}
	est.MeetsThreshold = minShrinkPercent >= 0 && minShrinkPercent <= 100 && est.ReclaimPercent >= minShrinkPercent
	return est
}

func formatPercentWhole(p float64) string {
	return fmt.Sprintf("%.0f%%", p)
}

func formatThresholdPercent(p float64) string {
	return strconv.FormatFloat(p, 'f', -1, 64) + "%"
}

func formatVacuumPreview(est VacuumEstimate) string {
	var b strings.Builder
	b.WriteString("Vacuum preview\n")
	fmt.Fprintf(&b, "  Current size        : %s\n", fmtBytes(est.CurrentSize))
	fmt.Fprintf(&b, "  Live data           : %s\n", fmtBytes(est.LiveBytes))
	fmt.Fprintf(&b, "  Freelist            : %s (%s reclaimable)\n", fmtBytes(est.ReclaimBytes), formatPercentWhole(est.ReclaimPercent))
	fmt.Fprintf(&b, "  Estimated new DB    : ~%s\n", fmtBytes(est.EstimatedNewSize))
	fmt.Fprintf(&b, "  Estimated reclaim   : ~%s (%s)\n", fmtBytes(est.ReclaimBytes), formatPercentWhole(est.ReclaimPercent))
	b.WriteString("\n")
	return b.String()
}
