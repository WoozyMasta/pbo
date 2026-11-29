// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package svg

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/woozymasta/pbo"
	"github.com/woozymasta/pbo/inventory"
)

// addAudit reports prefix collisions without opening archive contents.
func (document *svgDocument) addAudit(archives []inventory.Archive) {
	document.DuplicatePrefixes = make(map[string]bool)
	document.OverrideArchives = make(map[string]bool)

	prefixes := make(map[string][]inventory.Archive)

	for index := range archives {
		archive := &archives[index]
		if archive.Kind == inventory.KindEBO || archive.Prefix == "" {
			continue
		}

		key := strings.ToLower(pbo.NormalizePath(archive.Prefix))
		prefixes[key] = append(prefixes[key], *archive)
	}

	document.appendPrefixAudit(prefixes)
	document.appendOverrideAudit(archives)
	document.appendShadowingAudit(archives)
}

// appendPrefixAudit adds sorted rows for prefixes mounted by multiple archives.
func (document *svgDocument) appendPrefixAudit(prefixes map[string][]inventory.Archive) {
	keys := make([]string, 0, len(prefixes))
	for key, archives := range prefixes {
		if len(archives) > 1 {
			keys = append(keys, key)
		}
	}

	slices.Sort(keys)

	if len(keys) == 0 {
		return
	}

	for _, key := range keys {
		archives := prefixes[key]
		displayPrefix := archives[0].Prefix
		slices.SortFunc(archives, compareArchives)

		rows := make([]svgAuditRow, 0, len(archives))
		for index := range archives {
			archive := &archives[index]
			source, id, link, _ := parseSVGSource(archive.Source)
			rows = append(rows, svgAuditRow{
				Kind: "duplicate",
				Cells: []svgAuditCell{
					{Text: source},
					{Text: id, Link: link},
					{Text: archive.RelativePath},
					{Text: formatSVGSize(uint64(max(archive.SizeBytes, 0)))},
				},
			})
		}

		document.DuplicatePrefixes[key] = true
		document.appendAuditTable(
			"Duplicate prefix: "+displayPrefix,
			[]string{"Source", "ID", "PBO", "Size"},
			rows,
		)
	}
}

// appendOverrideAudit groups strict prefix overrides into one table per target.
func (document *svgDocument) appendOverrideAudit(archives []inventory.Archive) {
	ordered := slices.Clone(archives)
	slices.SortFunc(ordered, compareArchives)

	groups := make(map[string]map[string]inventory.Archive)
	displayPrefixes := make(map[string]string)

	for index := range ordered {
		left := &ordered[index]
		if left.Kind == inventory.KindEBO || left.Prefix == "" {
			continue
		}

		for rightIndex := index + 1; rightIndex < len(ordered); rightIndex++ {
			right := &ordered[rightIndex]
			if right.Kind == inventory.KindEBO || right.Prefix == "" ||
				left.Source == right.Source ||
				left.Path == right.Path {
				continue
			}

			target, ok := prefixOverride(left.Prefix, right.Prefix)
			if !ok {
				continue
			}

			key := strings.ToLower(target)
			if groups[key] == nil {
				groups[key] = make(map[string]inventory.Archive)
				displayPrefixes[key] = target
			}

			groups[key][archiveIdentity(left)] = *left
			groups[key][archiveIdentity(right)] = *right

			overrideArchive := *left
			if !strings.EqualFold(pbo.NormalizePath(left.Prefix), target) {
				overrideArchive = *right
			}

			document.OverrideArchives[overrideArchive.Path] = true
		}
	}

	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	for _, key := range keys {
		group := groups[key]
		ordered := make([]inventory.Archive, 0, len(group))

		// Map values are not addressable, so materialize values for sorting.
		//nolint:gocritic // Each value must be copied into the sortable slice.
		for _, archive := range group {
			ordered = append(ordered, archive)
		}

		slices.SortFunc(ordered, compareArchives)

		rows := make([]svgAuditRow, 0, len(ordered))
		for index := range ordered {
			archive := &ordered[index]
			source, id, link, _ := parseSVGSource(archive.Source)
			rows = append(rows, svgAuditRow{
				Cells: []svgAuditCell{
					{Text: source},
					{Text: id, Link: link},
					{Text: archive.RelativePath},
					{Text: formatSVGSize(uint64(max(archive.SizeBytes, 0)))},
				},
			})
		}

		document.appendAuditTable(
			"Overriding prefix: "+displayPrefixes[key],
			[]string{"Source", "ID", "PBO", "Size"},
			rows,
		)
	}
}

// archiveIdentity distinguishes records that share a physical path across sources.
func archiveIdentity(archive *inventory.Archive) string {
	return archive.Source + "\x00" + archive.Path + "\x00" + archive.RelativePath
}

// prefixOverride reports a strict parent-child relationship between virtual prefixes.
func prefixOverride(left, right string) (string, bool) {
	left = pbo.NormalizePath(left)
	right = pbo.NormalizePath(right)
	leftKey := strings.ToLower(left)
	rightKey := strings.ToLower(right)

	if leftKey == rightKey || leftKey == "" || rightKey == "" {
		return "", false
	}

	if strings.HasPrefix(rightKey, leftKey+"/") {
		return right, true
	}

	if strings.HasPrefix(leftKey, rightKey+"/") {
		return left, true
	}

	return "", false
}

// compareArchives orders records by source and then by path.
//
//nolint:gocritic // slices.SortFunc requires a comparator that accepts Archive values.
func compareArchives(left, right inventory.Archive) int {
	return cmp.Or(
		cmp.Compare(left.Source, right.Source),
		cmp.Compare(left.Path, right.Path),
	)
}

// appendShadowingAudit lists archives that declare filesystem shadowing.
func (document *svgDocument) appendShadowingAudit(archives []inventory.Archive) {
	shadowing := make([]inventory.Archive, 0)

	for index := range archives {
		archive := &archives[index]
		if archive.FSShadowing {
			shadowing = append(shadowing, *archive)
		}
	}

	if len(shadowing) == 0 {
		return
	}

	slices.SortFunc(shadowing, compareArchives)

	rows := make([]svgAuditRow, 0, len(shadowing))

	for index := range shadowing {
		archive := &shadowing[index]
		source, id, link, _ := parseSVGSource(archive.Source)
		rows = append(rows, svgAuditRow{
			Cells: []svgAuditCell{
				{Text: source},
				{Text: id, Link: link},
				{Text: archive.RelativePath},
				{Text: formatSVGSize(uint64(max(archive.SizeBytes, 0)))},
			},
		})
	}

	document.appendAuditTable("fsShadowing archives", []string{"Source", "ID", "PBO", "Size"}, rows)
}

// appendAuditTable lays out one compact, column-aligned audit table.
func (document *svgDocument) appendAuditTable(title string, headers []string, rows []svgAuditRow) {
	const (
		headingGap = 25
		rowGap     = 20
		columnGap  = 24
	)

	widths := make([]int, len(headers))
	for index, header := range headers {
		widths[index] = utf8.RuneCountInString(header)
	}

	for _, row := range rows {
		for index, cell := range row.Cells {
			widths[index] = max(widths[index], utf8.RuneCountInString(cell.Text))
		}
	}

	document.TreeY += headingGap
	table := svgAuditTable{
		Title:    escapeSVGText(title),
		HeadingY: document.TreeY,
		HeaderY:  document.TreeY + rowGap,
		Rows:     make([]svgAuditRow, 0, len(rows)),
	}

	columnX := svgMargin
	for index, header := range headers {
		column := svgAuditColumn{
			Label: escapeSVGText(header),
			X:     columnX,
		}
		if header == "ID" || header == "Size" {
			column.End = true
		}

		if column.End {
			column.X += 8 * widths[index]
		}

		table.Columns = append(table.Columns, column)
		columnX += 8*widths[index] + columnGap
	}

	rowY := table.HeaderY + rowGap

	for _, row := range rows {
		for index := range row.Cells {
			row.Cells[index].Text = escapeSVGText(row.Cells[index].Text)
		}

		row.Y = rowY
		table.Rows = append(table.Rows, row)
		rowY += rowGap
	}

	document.AuditTables = append(document.AuditTables, table)
	document.TreeY = rowY + headingGap
	document.Width = max(document.Width, columnX, 2*svgMargin+8*utf8.RuneCountInString(title))
}
