// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package inventory_test

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/woozymasta/pbo"
	"github.com/woozymasta/pbo/inventory"
)

// TestScan checks deterministic archive discovery and nonfatal header diagnostics.
func TestScan(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	base := filepath.Join(root, "Addons", "base.PBO")

	packArchive(
		t, base,
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "DZ\\UI"},
		pbo.HeaderPair{Key: pbo.PropertyVersion, Value: "127729"},
		pbo.HeaderPair{Key: pbo.PropertyProduct, Value: "DayZ"},
	)
	packArchive(
		t, filepath.Join(root, "patch.pbo"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "dz/ui"},
		pbo.HeaderPair{Key: pbo.PropertyFSShadowing, Value: "1"},
	)
	packArchive(
		t, filepath.Join(root, "invalid.pbo"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "D:relative"},
	)
	packArchive(
		t, filepath.Join(root, "empty.pbo"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: ""},
	)
	packArchive(t, filepath.Join(root, "missing.pbo"))
	packArchive(t, filepath.Join(root, "MoDs", "ignored.pbo"))
	packArchive(t, filepath.Join(root, "@Local", "ignored.pbo"))
	packArchive(t, filepath.Join(root, "world.ebo"))

	if err := os.WriteFile(
		filepath.Join(root, "broken.pbo"), []byte("invalid"), 0o600,
	); err != nil {
		t.Fatal(err)
	}

	opts := inventory.Options{SkipDirPatterns: []string{"mods", "@*"}}

	catalog, err := inventory.Scan(t.Context(), root, opts)
	if err != nil {
		t.Fatal(err)
	}

	wantPaths := []string{
		"Addons/base.PBO",
		"broken.pbo",
		"empty.pbo",
		"invalid.pbo",
		"missing.pbo",
		"patch.pbo",
	}
	if got := relativePaths(catalog); !slices.Equal(got, wantPaths) {
		t.Fatalf("archive paths = %v, want %v", got, wantPaths)
	}

	if catalog.Root != root {
		t.Fatalf("root = %q, want %q", catalog.Root, root)
	}

	info, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}

	wantArchive := inventory.Archive{
		Path:         base,
		RelativePath: "Addons/base.PBO",
		Prefix:       "DZ/UI",
		Version:      "127729",
		Product:      "DayZ",
		Kind:         inventory.KindPBO,
		SizeBytes:    info.Size(),
	}
	if got := catalog.Archives[0]; got != wantArchive {
		t.Fatalf("base archive = %+v, want %+v", got, wantArchive)
	}

	wantCodes := []string{
		inventory.DiagnosticReadArchive,
		inventory.DiagnosticMissingPrefix,
		inventory.DiagnosticInvalidPrefix,
		inventory.DiagnosticMissingPrefix,
	}
	gotCodes := make([]string, 0, len(catalog.Diagnostics))

	for _, diagnostic := range catalog.Diagnostics {
		gotCodes = append(gotCodes, diagnostic.Code)
	}

	if !slices.Equal(gotCodes, wantCodes) {
		t.Fatalf("diagnostics = %+v, want codes %v", catalog.Diagnostics, wantCodes)
	}

	tree := catalog.PrefixTree()
	if len(tree.Children) != 1 || tree.Children[0].Name != "DZ" {
		t.Fatalf("root children = %+v, want one DZ node", tree.Children)
	}

	if len(tree.Archives) != 4 ||
		tree.PBOCount != 6 ||
		tree.EBOCount != 0 ||
		tree.SizeBytes == 0 {
		t.Fatalf("root inventory = %+v, want four unprefixed and six total PBOs", tree)
	}

	dz := tree.Children[0]
	if len(dz.Children) != 1 || dz.Children[0].Name != "UI" {
		t.Fatalf("DZ children = %+v, want one UI node", dz.Children)
	}

	archives := dz.Children[0].Archives
	if len(archives) != 2 ||
		archives[0] != wantArchive ||
		!archives[1].FSShadowing ||
		archives[1].RelativePath != "patch.pbo" {
		t.Fatalf("DZ/UI archives = %+v, want base and shadowing patch", archives)
	}

	if dz.Children[0].PBOCount != 2 ||
		dz.Children[0].FSShadowingCount != 1 ||
		dz.Children[0].SizeBytes == 0 {
		t.Fatalf(
			"DZ/UI aggregates = %+v, want two PBOs and one shadowing archive",
			dz.Children[0],
		)
	}
}

// TestTreeAdd combines case variants and preserves archive provenance.
func TestTreeAdd(t *testing.T) {
	t.Parallel()

	stock := inventory.Catalog{Archives: []inventory.Archive{
		{Prefix: "DZ/UI", RelativePath: "dta/gui.pbo"},
	}}
	patch := inventory.Catalog{Archives: []inventory.Archive{
		{Prefix: "dz/ui", RelativePath: "addons/patch.pbo", FSShadowing: true},
		{Prefix: "Core", RelativePath: "addons/core.pbo"},
		{Prefix: "DZ/aa", RelativePath: "addons/aa.pbo"},
	}}

	var tree inventory.Tree

	tree.Add("DayZ", stock)

	root := tree.Root()
	tree.Add("Workshop", patch)

	if len(root.Children) != 2 ||
		root.Children[0].Name != "Core" ||
		root.Children[1].Name != "DZ" {
		t.Fatalf("root children = %+v, want Core and DZ", root.Children)
	}

	children := root.Children[1].Children
	if len(children) != 2 ||
		children[0].Name != "aa" ||
		children[1].Name != "UI" {
		t.Fatalf("DZ children = %+v, want aa and UI", children)
	}

	archives := children[1].Archives
	if len(archives) != 2 ||
		archives[0].Source != "DayZ" ||
		archives[1].Source != "Workshop" ||
		!archives[1].FSShadowing {
		t.Fatalf("UI archives = %+v, want DayZ and Workshop with shadowing", archives)
	}

	if stock.Archives[0].Source != "" ||
		patch.Archives[0].Source != "" {
		t.Fatal("Tree.Add modified an input catalog")
	}
}

// TestScanTrailerDigest reports a structural candidate without verifying it.
func TestScanTrailerDigest(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	archivePath := filepath.Join(root, "candidate.pbo")
	packArchive(t, archivePath, pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "sample"})

	reader, err := pbo.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	want, ok := reader.SHA1TrailerCandidate()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}

	if !ok {
		t.Fatal("SHA1TrailerCandidate() not found")
	}

	catalog, err := inventory.Scan(t.Context(), root, inventory.Options{IncludeTrailerDigest: true})
	if err != nil {
		t.Fatal(err)
	}

	if got := catalog.Archives[0].TrailerSHA1; got != hex.EncodeToString(want[:]) {
		t.Fatalf("TrailerSHA1 = %q, want %x", got, want)
	}
}

// BenchmarkScanTrailerDigest compares ordinary and trailer-aware discovery on a game PBO.
func BenchmarkScanTrailerDigest(b *testing.B) {
	root := filepath.Join("..", "testdata", "dayz", "filebank")

	for _, include := range []bool{false, true} {
		name := "without-digest"
		if include {
			name = "with-digest"
		}

		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()

			for range b.N {
				if _, err := inventory.Scan(context.Background(), root, inventory.Options{
					IncludeTrailerDigest: include,
				}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestScanIncludeEBO keeps an unreadable header in the inventory alongside valid EBO metadata.
func TestScanIncludeEBO(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	packArchive(
		t,
		filepath.Join(root, "world.EBO"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "DZ\\world"},
	)

	invalid := []byte("bad header")

	if err := os.WriteFile(
		filepath.Join(root, "invalid.ebo"), invalid, 0o600,
	); err != nil {
		t.Fatal(err)
	}

	catalog, err := inventory.Scan(
		t.Context(), root, inventory.Options{IncludeEBO: true},
	)
	if err != nil {
		t.Fatal(err)
	}

	if len(catalog.Archives) != 2 || len(catalog.Diagnostics) != 1 {
		t.Fatalf("want two EBOs and one diagnostic, got %+v", catalog)
	}

	bad, good := catalog.Archives[0], catalog.Archives[1]
	if bad.Kind != inventory.KindEBO ||
		bad.Prefix != "" ||
		bad.SizeBytes != int64(len(invalid)) {
		t.Fatalf("invalid EBO must retain its kind and physical size, got %+v", bad)
	}

	if good.Kind != inventory.KindEBO ||
		good.Prefix != "DZ/world" ||
		good.SizeBytes <= 0 {
		t.Fatalf("valid EBO must include its prefix and physical size, got %+v", good)
	}

	if diagnostic := catalog.Diagnostics[0]; diagnostic.Path != "invalid.ebo" ||
		diagnostic.Code != inventory.DiagnosticReadArchive {
		t.Fatalf("unexpected diagnostic %+v", diagnostic)
	}

	tree := catalog.PrefixTree()
	wantSize := uint64(max(bad.SizeBytes, 0)) + uint64(max(good.SizeBytes, 0))

	if tree.PBOCount != 0 ||
		tree.EBOCount != 2 ||
		len(tree.Archives) != 1 ||
		tree.SizeBytes != wantSize {
		t.Fatalf("EBO tree inventory = %+v, want two EBOs including the unprefixed file", tree)
	}
}

// TestScanLinks covers explicit link traversal and independent directory filtering.
func TestScanLinks(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()
	packArchive(
		t, filepath.Join(root, "base.pbo"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "base"},
	)
	packArchive(
		t, filepath.Join(outside, "extra.pbo"),
		pbo.HeaderPair{Key: pbo.PropertyPrefix, Value: "extra"},
	)

	for _, link := range []struct {
		target string // existing directory or file to open through the link
		name   string // host path of the link
	}{
		{target: outside, name: filepath.Join(root, "@Workshop")},
		{target: outside, name: filepath.Join(root, "alias")},
		{target: root, name: filepath.Join(outside, "cycle")},
		{target: filepath.Join(root, "base.pbo"), name: filepath.Join(root, "z-copy.pbo")},
	} {
		if err := os.Symlink(link.target, link.name); err != nil {
			t.Skipf("symlink creation is unavailable: %v", err)
		}
	}

	selectedRoot := filepath.Join(root, "selected-root")
	if err := os.Symlink(outside, selectedRoot); err != nil {
		t.Skipf("root symlink creation is unavailable: %v", err)
	}

	selectedCatalog, err := inventory.Scan(t.Context(), selectedRoot, inventory.Options{})
	if err != nil {
		t.Fatalf("scan explicitly selected symlink root: %v", err)
	}

	if got := relativePaths(selectedCatalog); !slices.Equal(got, []string{"extra.pbo"}) {
		t.Fatalf("explicit symlink root paths=%v, want [extra.pbo]", got)
	}

	cases := []struct {
		name string            // subtest name
		opts inventory.Options // requested traversal policy
		want []string          // expected archive paths in catalog order
	}{
		{name: "default", want: []string{"base.pbo"}},
		{
			name: "follow",
			opts: inventory.Options{FollowLinks: true},
			want: []string{"@Workshop/extra.pbo", "base.pbo"},
		},
		{
			name: "follow with filter",
			opts: inventory.Options{FollowLinks: true, SkipDirPatterns: []string{"@*"}},
			want: []string{"alias/extra.pbo", "base.pbo"},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			catalog, err := inventory.Scan(t.Context(), root, test.opts)
			if err != nil {
				t.Fatal(err)
			}

			if got := relativePaths(catalog); !slices.Equal(got, test.want) ||
				len(catalog.Diagnostics) != 0 {
				t.Fatalf(
					"paths = %v, diagnostics = %v; want %v without diagnostics",
					got, catalog.Diagnostics, test.want,
				)
			}
		})
	}
}

// TestScanInvalidInputs checks fatal errors before the scan returns any catalog.
func TestScanInvalidInputs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := inventory.Scan(
		ctx, root, inventory.Options{},
	); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan = %v, want context.Canceled", err)
	}

	opts := inventory.Options{SkipDirPatterns: []string{"["}}
	if _, err := inventory.Scan(t.Context(), root, opts); err == nil {
		t.Fatal("invalid skip pattern was accepted")
	}

	if _, err := inventory.Scan(
		t.Context(), filepath.Join(root, "missing"), inventory.Options{},
	); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing root = %v, want fs.ErrNotExist", err)
	}
}

// TestScanTrailerDigestReportsMalformedArchive verifies trailer-aware scans keep malformed files diagnostic.
func TestScanTrailerDigestReportsMalformedArchive(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "broken.pbo"), []byte("not a PBO"), 0o600); err != nil {
		t.Fatal(err)
	}

	catalog, err := inventory.Scan(t.Context(), root, inventory.Options{IncludeTrailerDigest: true})
	if err != nil {
		t.Fatal(err)
	}

	if len(catalog.Archives) != 1 || catalog.Archives[0].TrailerSHA1 != "" || len(catalog.Diagnostics) == 0 {
		t.Fatalf("malformed archive result = %+v", catalog)
	}
}

// relativePaths returns scan order without comparing absolute fixture paths.
func relativePaths(catalog inventory.Catalog) []string {
	paths := make([]string, 0, len(catalog.Archives))
	for index := range catalog.Archives {
		paths = append(paths, catalog.Archives[index].RelativePath)
	}

	return paths
}

// packArchive creates one valid archive for scan fixtures.
func packArchive(t *testing.T, path string, headers ...pbo.HeaderPair) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}

	inputs := []pbo.Input{
		{
			Path: "example.txt",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("example")), nil
			},
		},
	}

	if _, err := pbo.PackFile(
		t.Context(), path, inputs, pbo.PackOptions{Headers: headers},
	); err != nil {
		t.Fatal(err)
	}
}
