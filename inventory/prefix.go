// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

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

	// Archives lists all archives at this exact prefix in insertion order.
	Archives []Archive `json:"archives,omitempty" yaml:"archives,omitempty"`

	// PBOCount is the number of PBO files in this node and its descendants.
	PBOCount int `json:"pbo_count" yaml:"pbo_count"`

	// EBOCount is the number of EBO files in this node and its descendants.
	EBOCount int `json:"ebo_count" yaml:"ebo_count"`

	// FSShadowingCount is the number of archives with fsShadowing in this subtree.
	FSShadowingCount int `json:"fs_shadowing_count" yaml:"fs_shadowing_count"`

	// SizeBytes is the combined physical size of all archives in this subtree.
	SizeBytes uint64 `json:"size_bytes" yaml:"size_bytes"`
}

// Tree groups archives from one or more catalogs by virtual prefix.
// The zero value is ready to use. A Tree must not be copied after its first use.
type Tree struct {
	nodes map[prefixChild]*PrefixNode // case-folded child lookup
	root  PrefixNode                  // implicit virtual root
}

// prefixChild identifies one case-folded child under its parent node.
type prefixChild struct {
	parent *PrefixNode // keeps identically named nodes under different parents distinct
	name   string      // stores the segment's case-folded identity
}

// PrefixTree groups catalog archives by prefix without opening any archives.
// Archives without a valid prefix are retained in the root node.
// For case variants, the first spelling in catalog order is displayed.
func (catalog Catalog) PrefixTree() *PrefixNode {
	var tree Tree

	tree.Add("", catalog)

	// Keep the standalone tree independent of the merge indexes.
	root := tree.root

	return &root
}

// Add merges a catalog into the tree and labels its archive records with source.
// An empty source keeps any existing labels. The catalog is left intact.
func (tree *Tree) Add(source string, catalog Catalog) {
	if len(catalog.Archives) == 0 {
		return
	}

	if tree.nodes == nil {
		tree.nodes = make(map[prefixChild]*PrefixNode)
	}

	changedParents := make(map[*PrefixNode]struct{})

	for index := range catalog.Archives {
		archive := &catalog.Archives[index]
		size := uint64(max(archive.SizeBytes, 0))
		ebo := archive.Kind == KindEBO

		if source != "" {
			relabeledArchive := *archive
			relabeledArchive.Source = source
			archive = &relabeledArchive
		}

		tree.root.countArchive(size, archive.FSShadowing, ebo)

		if archive.Prefix == "" {
			tree.root.Archives = append(tree.root.Archives, *archive)

			continue
		}

		node := &tree.root
		for segment := range strings.SplitSeq(archive.Prefix, "/") {
			key := prefixChild{parent: node, name: strings.ToLower(segment)}
			child, found := tree.nodes[key]

			if !found {
				child = &PrefixNode{Name: segment}
				tree.nodes[key] = child
				node.Children = append(node.Children, child)
				changedParents[node] = struct{}{}
			}

			child.countArchive(size, archive.FSShadowing, ebo)

			node = child
		}

		node.Archives = append(node.Archives, *archive)
	}

	for node := range changedParents {
		sortPrefixChildren(node)
	}
}

// Root returns the live root node. Mutations affect the tree and may invalidate its indexes.
func (tree *Tree) Root() *PrefixNode {
	return &tree.root
}

// countArchive updates the totals shown even when a branch is collapsed.
func (node *PrefixNode) countArchive(size uint64, shadowing, ebo bool) {
	node.SizeBytes += size
	if ebo {
		node.EBOCount++
	} else {
		node.PBOCount++
	}

	if shadowing {
		node.FSShadowingCount++
	}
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
