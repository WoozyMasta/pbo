// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package svg

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/woozymasta/pbo/inventory"
)

const (
	svgChartRadiusOut = 188                                        // keeps the chart within the overview
	svgChartRadiusIn  = 40                                         // opening at the center of the ring
	svgChartRadius    = (svgChartRadiusOut + svgChartRadiusIn) / 2 // radius of the stroked arcs
	svgChartCenterX   = 300                                        // donut center above the legend
	svgChartCenterY   = 334                                        // donut center below the chart heading
	svgChartLegendY   = 540                                        // legend heading baseline below the donut
	svgChartRowStep   = 20                                         // vertical spacing between legend rows
	svgChartSources   = 10                                         // remaining sources are combined in one slice
	svgChartOther     = "#ad9f91"                                  // muted color for the combined tail
)

// svgChartColors assigns distinct colors to the leading sources in clockwise order.
var svgChartColors = [svgChartSources]string{
	"#52765f", "#386caa", "#a65331", "#765098", "#2e7674",
	"#8a651d", "#a74967", "#435a80", "#5a7028", "#92403a",
}

// svgSlice contains the visible legend row and the corresponding donut arc.
type svgSlice struct {
	Label     string // escaped source name
	Title     string // escaped detailed source sizes for the tooltip
	Color     string // shared legend and arc color
	Arc       string // SVG path for the visible donut segment
	Size      string // human-readable disk size in the legend
	Share     string // escaped percentage in the legend
	ID        string // escaped Steam ID in the legend
	IDLink    string // Steam store or Workshop URL for the ID
	SectorID  string // Steam ID on a sufficiently large sector
	Transform string // translation to the midpoint and upright radial rotation
	Y         int    // legend row text baseline
	BoxY      int    // legend swatch top
}

// sourceSize is a ranked source before it is converted to a chart slice.
type sourceSize struct {
	label     string // source name
	root      string // stable tie-breaker when names collide
	id        string // numeric Steam identifier displayed in the legend
	idLink    string // Steam store or Workshop URL for the identifier
	bytes     uint64 // physical size across all archives in the source
	sectorID  uint64 // Workshop ID or AppID for the sector label
	modSource bool   // source contains at least one archive classified as mod content
}

// addOverview summarizes the entire inventory, including archives without a prefix.
func (document *svgDocument) addOverview(archives []inventory.Archive, duration time.Duration) {
	var (
		game, mods, unknown, modGroups, shadowing, ebo, unmapped int
		size, eboBytes, unmappedBytes                            uint64
	)

	sourceTotals := make(map[string]*sourceSize)

	for index := range archives {
		archive := &archives[index]
		archiveSize := uint64(max(archive.SizeBytes, 0))
		size += archiveSize

		if archive.FSShadowing {
			shadowing++
		}

		if archive.Prefix == "" {
			unmapped++
			unmappedBytes += archiveSize
		}

		if archive.Kind == inventory.KindEBO {
			ebo++
			eboBytes += archiveSize
		} else {
			switch archive.Origin {
			case inventory.OriginGame:
				game++

			case inventory.OriginMod:
				mods++

			default:
				unknown++
			}
		}

		source := archive.Source
		if source == "" {
			source = "Unlabeled source"
		}

		totals := sourceTotals[source]
		if totals == nil {
			name, id, link, sectorID := parseSVGSource(source)
			totals = &sourceSize{
				label:    name,
				root:     source,
				id:       id,
				idLink:   link,
				sectorID: sectorID,
			}
			sourceTotals[source] = totals
		}

		totals.bytes += archiveSize
		if archive.Origin == inventory.OriginMod {
			totals.modSource = true
		}
	}

	sources := make([]sourceSize, 0, len(sourceTotals))
	for _, source := range sourceTotals {
		if source.modSource {
			modGroups++
		}

		if source.bytes != 0 {
			sources = append(sources, *source)
		}
	}

	summary := formatSVGSummary(game+mods+unknown, ebo, size, eboBytes, shadowing)
	if unmapped != 0 {
		summary += fmt.Sprintf(" | %d without prefix (%s)", unmapped, formatSVGSize(unmappedBytes))
	}

	breakdown := fmt.Sprintf("Game: %d PBO | Mods: %d PBO in %d groups", game, mods, modGroups)
	if unknown != 0 {
		breakdown += fmt.Sprintf(" | Unclassified: %d", unknown)
	}

	if duration > 0 {
		breakdown += " | Scan + tree: " + duration.Round(time.Millisecond).String()
	}

	document.Summary = escapeSVGText(summary)
	document.Breakdown = escapeSVGText(breakdown)
	document.HasEBO = ebo != 0
	document.Width = max(document.Width, 2*svgMargin+8*len(summary), 2*svgMargin+8*len(breakdown))

	if len(sources) > 1 {
		document.addSourceChart(sources, size)
	}
}

// parseSVGSource extracts display-only Steam metadata from the source label.
func parseSVGSource(source string) (name, id, link string, numericID uint64) {
	if source == "" || source == "Unlabeled source" {
		return "Unlabeled source", "", "", 0
	}

	nameParts := make([]string, 0, 3)

	for part := range strings.SplitSeq(source, " | ") {
		kind, value, found := strings.Cut(part, " ")
		if !found || (kind != "AppID" && kind != "Workshop") {
			nameParts = append(nameParts, part)

			continue
		}

		parsed, err := strconv.ParseUint(value, 10, 64)
		if err != nil || parsed == 0 {
			nameParts = append(nameParts, part)

			continue
		}

		if kind == "Workshop" || id == "" {
			id, numericID = value, parsed
			if kind == "Workshop" {
				link = "https://steamcommunity.com/sharedfiles/filedetails/?id=" + value
			} else {
				link = "https://store.steampowered.com/app/" + value + "/"
			}
		}
	}

	name = strings.Join(nameParts, " | ")
	if name == "" {
		name = "Unlabeled source"
	}

	return name, id, link, numericID
}

// formatSVGSummary displays the physical size next to the count for each format.
func formatSVGSummary(pboCount, eboCount int, size, eboBytes uint64, shadowing int) string {
	summary := fmt.Sprintf("%d PBO (%s)", pboCount, formatSVGSize(size-eboBytes))
	if eboCount != 0 {
		summary += fmt.Sprintf(" | %d EBO (%s)", eboCount, formatSVGSize(eboBytes))
	}

	return summary + fmt.Sprintf(" | %d with fsShadowing", shadowing)
}

// formatSVGArchiveCounts displays PBO and EBO files separately.
func formatSVGArchiveCounts(pbo, ebo int) string {
	if ebo != 0 {
		return fmt.Sprintf("%d PBO | %d EBO", pbo, ebo)
	}

	return fmt.Sprintf("%d PBO", pbo)
}

// addSourceChart ranks sources by size and keeps the legend compact.
func (document *svgDocument) addSourceChart(sources []sourceSize, total uint64) {
	slices.SortFunc(sources, func(left, right sourceSize) int {
		return cmp.Or(
			cmp.Compare(right.bytes, left.bytes),
			cmp.Compare(left.label, right.label),
			cmp.Compare(left.root, right.root),
		)
	})

	document.ChartLegendY = svgChartLegendY
	document.ChartStroke = svgChartRadiusOut - svgChartRadiusIn
	start := -math.Pi / 2

	for index, source := range sources[:min(len(sources), svgChartSources)] {
		title := source.label + " | " + formatSVGSize(source.bytes)
		if source.id != "" {
			title = source.label + " | ID " + source.id + " | " + formatSVGSize(source.bytes)
		}

		start = document.addSlice(source, title, svgChartColors[index], total, start)
	}

	if len(sources) > svgChartSources {
		other := sources[svgChartSources:]

		var size uint64

		details := make([]string, 0, len(other))

		for _, source := range other {
			size += source.bytes
			detail := source.label

			if source.id != "" {
				detail += " | ID " + source.id
			}

			details = append(details, detail+" | "+formatSVGSize(source.bytes))
		}

		remainder := sourceSize{
			label: fmt.Sprintf("Other (%d sources)", len(other)),
			bytes: size,
		}

		document.addSlice(remainder, strings.Join(details, "\n"), svgChartOther, total, start)
	}

	document.ChartShareX = document.ChartSizeX + 96
	document.Width = max(document.Width, document.ChartShareX+svgMargin)
	document.TreeY = document.ChartLegendY + svgChartRowStep*len(document.Chart) + 28
}

// addSlice lays out a slice and its legend row, then returns the next starting angle.
func (document *svgDocument) addSlice(source sourceSize, title, color string, total uint64, start float64) float64 {
	angle := 2 * math.Pi * float64(source.bytes) / float64(total)
	y := document.ChartLegendY + svgChartRowStep*(len(document.Chart)+1)
	visible := compactSVGLabel(source.label)
	sectorID, transform := chartSectorLabel(source.sectorID, start, angle)

	document.Chart = append(document.Chart, svgSlice{
		Label:     escapeSVGText(visible),
		Title:     escapeSVGText(title),
		Color:     color,
		Arc:       chartArc(start, angle),
		Size:      formatSVGSize(source.bytes),
		Share:     escapeSVGText(formatSVGShare(source.bytes, total)),
		ID:        escapeSVGText(source.id),
		IDLink:    source.idLink,
		SectorID:  sectorID,
		Transform: transform,
		Y:         y,
		BoxY:      y - 10,
	})

	document.ChartIDX = max(document.ChartIDX, 350, 46+8*len(visible)+24+8*len(source.id))
	document.ChartSizeX = document.ChartIDX + 112
	document.ChartShareX = document.ChartSizeX + 96

	return start + angle
}

// chartSectorLabel centers an ID along a radius and keeps its reading angle upright.
func chartSectorLabel(id uint64, start, angle float64) (string, string) {
	if id == 0 {
		return "", ""
	}

	label := strconv.FormatUint(id, 10)
	// The inner end of the label has the least space between the sector boundaries.
	innerEnd := svgChartRadius - float64(7*len(label))/2 - 4
	if innerEnd < svgChartRadiusIn || angle < 2*math.Atan2(8, innerEnd) {
		return "", ""
	}

	middle := start + angle/2
	rotation := math.Remainder(middle*180/math.Pi, 180)
	transform := fmt.Sprintf(
		"translate(%.2f %.2f) rotate(%.2f)",
		svgChartCenterX+svgChartRadius*math.Cos(middle),
		svgChartCenterY+svgChartRadius*math.Sin(middle),
		rotation,
	)

	return label, transform
}

// chartArc draws a clockwise segment in one or two arcs.
func chartArc(start, angle float64) string {
	path := "M " + chartPoint(start)
	command := fmt.Sprintf(" A %d %d 0 0 1 ", svgChartRadius, svgChartRadius)

	// A single arc can disappear when its nearly coincident ends round to the same point.
	if angle > math.Pi {
		path += command + chartPoint(start+angle/2)
	}

	return path + command + chartPoint(start+angle)
}

// chartPoint formats the point at angle on the chart circumference.
func chartPoint(angle float64) string {
	return fmt.Sprintf(
		"%.5f %.5f",
		svgChartCenterX+svgChartRadius*math.Cos(angle),
		svgChartCenterY+svgChartRadius*math.Sin(angle),
	)
}

// formatSVGShare reports a size share when its parent has a known nonzero size.
func formatSVGShare(size, parent uint64) string {
	if parent == 0 {
		return ""
	}

	percent := 100 * float64(size) / float64(parent)
	if size > 0 && percent < 0.1 {
		return "<0.1%"
	}

	return fmt.Sprintf("%.1f%%", percent)
}
