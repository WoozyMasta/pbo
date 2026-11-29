// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

// Package svg renders inventory prefix trees as standalone SVG reports.
package svg

import (
	"embed"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"text/template"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/woozymasta/pbo"
	"github.com/woozymasta/pbo/inventory"
)

const (
	svgMargin      = 24  // space around the diagram
	svgHeader      = 120 // start of the tree section after the report summary
	svgIndent      = 32  // horizontal step per tree level
	svgRowHeight   = 28  // height of a node box
	svgRowStep     = 38  // vertical step including the gap between boxes
	svgMinWidth    = 820 // space for title, summary, and legend
	svgLabelIndent = 10  // space between the border and the node label
	svgLabelLimit  = 100 // maximum number of visible characters per node
)

// svgTemplates supplies the standalone SVG template at runtime.
//
//go:embed inventory.tmpl.svg
var svgTemplates embed.FS

// svgTemplate is shared by writers and takes only computed geometry and escaped text.
var svgTemplate = template.Must(template.ParseFS(svgTemplates, "inventory.tmpl.svg"))

// Options selects the part of a prefix tree shown in an SVG.
type Options struct {
	// Prefix selects a case-insensitive virtual subtree. Empty or "/" selects the root.
	Prefix string

	// MaxDepth limits levels below the selected node, including archive leaves.
	// Zero displays the entire subtree.
	MaxDepth int

	// BuildDuration adds the caller-measured scan and tree time to the full report.
	BuildDuration time.Duration
}

// svgDocument contains a complete diagram ready to write as XML.
type svgDocument struct {
	DuplicatePrefixes map[string]bool // normalized prefixes mounted by multiple archives
	OverrideArchives  map[string]bool // archives with prefixes overriding another source
	Summary           string          // escaped summary of the selected subtree or all sources
	Breakdown         string          // escaped game and mod counts and optional elapsed time
	Chart             []svgSlice      // largest sources by physical size
	Rows              []svgRow        // nodes in display order
	AuditTables       []svgAuditTable // prefix collisions and archive metadata tables
	ChartIDX          int             // right edge of the legend ID column
	ChartSizeX        int             // right edge of the legend size column
	ChartShareX       int             // right edge of the legend share column
	ChartLegendY      int             // baseline of the legend column headers
	ChartStroke       int             // radial thickness of each chart sector
	TreeHeadingY      int             // baseline of the prefix tree heading
	TreeLegendY       int             // top of the prefix tree legend swatches
	TreeLegendTextY   int             // baseline of the prefix tree legend labels
	Width             int             // canvas width in SVG units
	Height            int             // canvas height in SVG units
	RowHeight         int             // shared node box height
	TreeY             int             // first tree row below the optional overview
	HasEBO            bool            // displays the EBO legend swatch
}

// svgRow describes one node box and its incoming edge.
type svgRow struct {
	Kind      string // prefix or archive node
	BoxClass  string // archive or prefix styling
	Label     string // visible label, escaped during layout
	Title     string // escaped unabridged label and exact size
	Size      string // formatted physical size and optional share
	Edge      string // SVG path commands for the edge from the parent
	X         int    // box left
	Y         int    // box top
	Width     int    // box width
	LabelX    int    // label left
	LabelY    int    // text baseline
	SizeX     int    // size label left
	Shadowing bool   // highlights a shadowing archive or a branch containing one
	Override  bool   // adds a subdued hatch over an overriding archive
	Duplicate bool   // adds black hatching over an exact duplicate prefix
}

// svgBranch is a queued prefix node in the layout traversal.
type svgBranch struct {
	node       *inventory.PrefixNode // virtual prefix represented by this branch
	prefix     string                // normalized path from the virtual root
	parentSize uint64                // physical size of all archives in the parent prefix
	parent     int                   // incoming edge starts at this row, or -1 for the root
	depth      int                   // distance from the selected prefix
}

// svgAuditTable describes one aligned table in the report overview.
type svgAuditTable struct {
	Title    string           // escaped section heading
	Columns  []svgAuditColumn // escaped labels and text positions
	Rows     []svgAuditRow    // escaped cells and row positions
	HeadingY int              // heading baseline
	HeaderY  int              // column header baseline
}

// svgAuditColumn describes a table header and its cell alignment.
type svgAuditColumn struct {
	Label string // escaped column label
	X     int    // text position or right edge for end-aligned values
	End   bool   // aligns the text to the right edge
}

// svgAuditRow describes one row of escaped table cells.
type svgAuditRow struct {
	Kind  string         // duplicate-prefix rows are styled as errors
	Cells []svgAuditCell // escaped column values and optional links
	Y     int            // text baseline
}

// svgAuditCell contains one escaped value and an optional generated Steam URL.
type svgAuditCell struct {
	Text string // escaped cell text
	Link string // optional URL, generated from numeric Steam metadata
}

// WriteSVG writes a static diagram of the selected prefix tree to w.
// Archive boxes preserve their source labels, and shadowing archives are highlighted.
// The writer remains owned by the caller.
func WriteSVG(w io.Writer, tree *inventory.Tree, opts Options) error {
	if w == nil || tree == nil || opts.MaxDepth < 0 {
		return fmt.Errorf("write inventory SVG: %w: expected a writer, a tree, and a nonnegative depth", fs.ErrInvalid)
	}

	node, prefix, err := svgRoot(tree, opts.Prefix)
	if err != nil {
		return err
	}

	document := layoutSVG(tree, node, prefix, opts)
	if err := svgTemplate.Execute(w, document); err != nil {
		return fmt.Errorf("write inventory SVG: %w", err)
	}

	return nil
}

// svgRoot resolves the selected prefix using the same case folding as Tree.Add.
func svgRoot(tree *inventory.Tree, prefix string) (*inventory.PrefixNode, string, error) {
	node := tree.Root()
	if prefix == "" || prefix == "/" {
		return node, "", nil
	}

	if !validSVGPrefix(prefix) {
		return nil, "", fmt.Errorf("select SVG prefix %q: %w", prefix, fs.ErrInvalid)
	}

	parts := strings.Split(pbo.NormalizePath(prefix), "/")
	for index, name := range parts {
		var found *inventory.PrefixNode

		foldedName := strings.ToLower(name)

		for _, child := range node.Children {
			if strings.EqualFold(child.Name, foldedName) {
				found = child

				break
			}
		}

		if found == nil {
			return nil, "", fmt.Errorf("select SVG prefix %q: %w", prefix, fs.ErrNotExist)
		}

		node = found
		parts[index] = node.Name
	}

	return node, strings.Join(parts, "/"), nil
}

// validSVGPrefix accepts relative virtual paths that can select a tree node.
func validSVGPrefix(value string) bool {
	return utf8.ValidString(value) &&
		!strings.ContainsFunc(value, unicode.IsControl) &&
		!strings.ContainsRune(value, ':') &&
		pbo.ValidateExtractPath(value) == nil
}

// layoutSVG lays out the selected subtree in depth-first order.
func layoutSVG(tree *inventory.Tree, root *inventory.PrefixNode, prefix string, opts Options) svgDocument {
	document := svgDocument{
		Width:     svgMinWidth,
		RowHeight: svgRowHeight,
		TreeY:     svgHeader,
	}

	if prefix == "" {
		prefix = "/"
		archives := collectArchives(tree.Root())
		document.addOverview(archives, opts.BuildDuration)
		document.addAudit(archives)
	} else {
		eboBytes := sumEBOBytes(root)
		summary := formatSVGSummary(
			root.PBOCount,
			root.EBOCount,
			root.SizeBytes,
			eboBytes,
			root.FSShadowingCount,
		)
		document.Summary = escapeSVGText(summary)
		document.Width = max(document.Width, 2*svgMargin+8*len(summary))
		document.HasEBO = root.EBOCount != 0
	}

	document.addTreeHeader()

	pending := []svgBranch{{node: root, parent: -1}}
	for len(pending) != 0 {
		branch := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		row := len(document.Rows)
		name := branch.node.Name

		if branch.parent < 0 {
			name = prefix
		}

		label := name + " [" + formatSVGArchiveCounts(branch.node.PBOCount, branch.node.EBOCount) + "]"
		shadowing := branch.node.FSShadowingCount != 0

		if shadowing {
			label += fmt.Sprintf(" [%d fsShadowing]", branch.node.FSShadowingCount)
		}

		box := svgRow{
			Kind:      "prefix",
			BoxClass:  "prefix-box",
			Label:     label,
			Shadowing: shadowing,
		}

		duplicate := document.DuplicatePrefixes[strings.ToLower(branch.prefix)]
		if duplicate {
			box.BoxClass = "duplicate-prefix-box"
			box.Duplicate = true
		}

		share := ""
		if branch.parent >= 0 {
			share = formatSVGShare(branch.node.SizeBytes, branch.parentSize)
		}

		document.addRow(&box, branch.parent, branch.depth, branch.node.SizeBytes, share)

		if opts.MaxDepth != 0 && branch.depth >= opts.MaxDepth {
			continue
		}

		for index := range branch.node.Archives {
			archive := &branch.node.Archives[index]
			if archive.Prefix != "" {
				document.addArchive(archive, row, branch.depth+1)
			}
		}

		for _, child := range slices.Backward(branch.node.Children) {
			pending = append(pending, svgBranch{
				node:       child,
				prefix:     path.Join(branch.prefix, child.Name),
				parentSize: branch.node.SizeBytes,
				parent:     row,
				depth:      branch.depth + 1,
			})
		}
	}

	document.Height = document.TreeY + (len(document.Rows)-1)*svgRowStep + svgRowHeight + svgMargin

	return document
}

// collectArchives gathers inventory records for SVG-only summaries and audits.
func collectArchives(root *inventory.PrefixNode) []inventory.Archive {
	var archives []inventory.Archive

	pending := []*inventory.PrefixNode{root}

	for len(pending) != 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]

		archives = append(archives, node.Archives...)
		pending = append(pending, node.Children...)
	}

	return archives
}

// addTreeHeader reserves space for the tree title and its classification legend.
func (document *svgDocument) addTreeHeader() {
	document.TreeHeadingY = document.TreeY + 24
	document.TreeLegendY = document.TreeHeadingY + 17
	document.TreeLegendTextY = document.TreeLegendY + 11
	document.TreeY = document.TreeLegendY + 36
}

// sumEBOBytes totals EBO sizes below a selected prefix for the SVG summary.
func sumEBOBytes(root *inventory.PrefixNode) uint64 {
	var size uint64

	pending := []*inventory.PrefixNode{root}

	for len(pending) != 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]

		for index := range node.Archives {
			archive := &node.Archives[index]
			if archive.Kind == inventory.KindEBO {
				size += uint64(max(archive.SizeBytes, 0))
			}
		}

		pending = append(pending, node.Children...)
	}

	return size
}

// addArchive gives a leaf its provenance and a text label for shadowing.
func (document *svgDocument) addArchive(archive *inventory.Archive, parent, depth int) {
	label := archive.RelativePath
	if archive.Source != "" {
		label = archive.Source + " | " + label
	}

	if archive.FSShadowing {
		label = "[fsShadowing] " + label
	}

	box := svgRow{
		Kind:      "archive",
		BoxClass:  archiveBoxClass(archive),
		Label:     label,
		Shadowing: archive.FSShadowing,
		Override:  document.OverrideArchives[archive.Path],
	}

	document.addRow(&box, parent, depth, uint64(max(archive.SizeBytes, 0)), "")
}

// addRow sizes a label and connects its box to the parent box with an elbow.
func (document *svgDocument) addRow(row *svgRow, parent, depth int, size uint64, share string) {
	visible := compactSVGLabel(row.Label)
	row.Title = escapeSVGText(fmt.Sprintf("%s | %d bytes", row.Label, size))
	row.Label = escapeSVGText(visible)
	formattedSize := formatSVGSize(size)

	if share != "" {
		formattedSize += " | " + share
	}

	row.Size = escapeSVGText(formattedSize)
	row.X = svgMargin + depth*svgIndent
	row.Y = document.TreeY + len(document.Rows)*svgRowStep
	row.LabelX = row.X + svgLabelIndent
	row.LabelY = row.Y + 18
	row.SizeX = row.LabelX + 8*len(visible) + 20
	row.Width = row.SizeX - row.X + 8*len(formattedSize) + svgLabelIndent

	if parent >= 0 {
		box := document.Rows[parent]
		row.Edge = fmt.Sprintf(
			"M %d %d V %d H %d",
			box.X+svgLabelIndent, box.Y+svgRowHeight, row.Y+svgRowHeight/2, row.X,
		)
	}

	document.Width = max(document.Width, row.X+row.Width+svgMargin)
	document.Rows = append(document.Rows, *row)
}

// archiveBoxClass gives EBO its own style and uses provenance for PBOs.
func archiveBoxClass(archive *inventory.Archive) string {
	if archive.Kind == inventory.KindEBO {
		return "ebo-box"
	}

	switch archive.Origin {
	case inventory.OriginGame:
		return "game-box"

	case inventory.OriginMod:
		return "mod-box"

	default:
		return "archive-box"
	}
}

// formatSVGSize displays bytes with binary units and keeps the full value in the tooltip.
func formatSVGSize(size uint64) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}

	units := [...]string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	value := float64(size) / 1024
	unit := 0

	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}

	return fmt.Sprintf("%.1f %s", value, units[unit])
}

// compactSVGLabel keeps labels on one line and leaves the full spelling in the tooltip.
func compactSVGLabel(label string) string {
	label = strings.Map(func(value rune) rune {
		if unicode.IsControl(value) {
			return ' '
		}

		return value
	}, label)

	count, cut := 0, 0
	for index := range label {
		if count == svgLabelLimit-3 {
			cut = index
		}

		if count == svgLabelLimit {
			return label[:cut] + "..."
		}

		count++
	}

	return label
}

// escapeSVGText escapes untrusted archive labels for use in XML character data.
func escapeSVGText(value string) string {
	var escaped strings.Builder

	_ = xml.EscapeText(&escaped, []byte(value))

	return escaped.String()
}
