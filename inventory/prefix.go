// SPDX-License-Identifier: MIT
// Copyright (c) 2026 WoozyMasta
// Source: github.com/woozymasta/pbo

package inventory

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/woozymasta/pbo"
)

// PrefixNode groups all archives mounted at one virtual prefix.
type PrefixNode struct {
	// Name is the virtual path segment. The root has an empty name.
	Name string `json:"name" yaml:"name"`

	// Children lists nested prefix segments, ordered by case-insensitive name.
	Children []*PrefixNode `json:"children,omitempty" yaml:"children,omitempty"`

	// Archives lists all archives at this exact prefix in catalog order.
	Archives []Archive `json:"archives,omitempty" yaml:"archives,omitempty"`
}

// prefixChild identifies one case-folded child under its parent node.
type prefixChild struct {
	parent *PrefixNode // keeps identically named nodes under different parents distinct
	name   string      // stores the segment's case-folded identity
}

// PrefixTree groups catalog archives by valid prefix without opening any archives.
// For case variants, the first spelling in catalog order is displayed.
func (catalog Catalog) PrefixTree() *PrefixNode {
	root := &PrefixNode{}
	nodes := make(map[prefixChild]*PrefixNode)
	for _, archive := range catalog.Archives {
		if archive.Prefix == "" {
			continue
		}

		parent := root
		for segment := range strings.SplitSeq(archive.Prefix, "/") {
			key := prefixChild{parent: parent, name: strings.ToLower(segment)}
			child, found := nodes[key]

			if !found {
				child = &PrefixNode{Name: segment}
				nodes[key] = child
				parent.Children = append(parent.Children, child)
			}

			parent = child
		}

		parent.Archives = append(parent.Archives, archive)
	}

	sortPrefixChildren(root)
	for _, node := range nodes {
		sortPrefixChildren(node)
	}

	return root
}

// sortPrefixChildren orders children by the same folded keys used to group them.
func sortPrefixChildren(node *PrefixNode) {
	slices.SortFunc(node.Children, func(left, right *PrefixNode) int {
		return cmp.Compare(strings.ToLower(left.Name), strings.ToLower(right.Name))
	})
}

// validPrefix checks that a header can represent a relative virtual path.
func validPrefix(value string) bool {
	return utf8.ValidString(value) &&
		!strings.ContainsFunc(value, unicode.IsControl) &&
		!strings.ContainsRune(value, ':') &&
		pbo.ValidateExtractPath(value) == nil
}
