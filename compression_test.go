// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/woozymasta/lzss"
	"github.com/woozymasta/pathrules"
)

// TestCompressMatcherMatch checks extension, directory, anchored, and unmatched compression rules.
func TestCompressMatcherMatch(t *testing.T) {
	t.Parallel()

	matcher, err := newCompressMatcher(includeRules(
		"*.paa",
		"textures/",
		"/addons/sounds/**/*.ogg",
	), pathrules.MatcherOptions{
		CaseInsensitive: true,
		DefaultAction:   pathrules.ActionExclude,
	})
	if err != nil {
		t.Fatalf("new matcher: %v", err)
	}

	cases := []struct {
		name string
		path string
		want bool
	}{
		{name: "extension rule", path: `foo\bar\a.paa`, want: true},
		{name: "dir-only rule", path: "addons/textures/a.bin", want: true},
		{name: "anchored root match", path: "addons/sounds/music/a.ogg", want: true},
		{name: "anchored root miss", path: "x/addons/sounds/music/a.ogg", want: false},
		{name: "no match", path: "addons/scripts/config.bin", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := matcher.Match(tc.path)
			if err != nil {
				t.Fatalf("matcher.Match(%q): %v", tc.path, err)
			}

			if got != tc.want {
				t.Fatalf("Match(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

// TestShouldCompressPolicy verifies compression requires an enabled rule and an allowed size.
func TestShouldCompressPolicy(t *testing.T) {
	t.Parallel()

	opts := PackOptions{
		Compress:        true,
		CompressRules:   includeRules("*.bin"),
		MinCompressSize: 100,
		MaxCompressSize: 1000,
	}
	opts.applyDefaults()

	matcher, err := newCompressMatcher(opts.CompressRules, opts.CompressMatcherOptions)
	if err != nil {
		t.Fatalf("new matcher: %v", err)
	}

	should := func(path string, size uint32) bool {
		t.Helper()

		got, err := shouldCompress(opts, matcher, path, size)
		if err != nil {
			t.Fatalf("shouldCompress(%q, %d): %v", path, size, err)
		}

		return got
	}

	if should("a.bin", 99) {
		t.Fatal("expected false for file below min size")
	}

	if should("a.bin", 1001) {
		t.Fatal("expected false for file above max size")
	}

	if should("a.txt", 500) {
		t.Fatal("expected false for unmatched path")
	}

	if !should("a.bin", 500) {
		t.Fatal("expected true for matched path in size range")
	}
}

// TestCompressMatcherIncludeExcludeRules verifies later include and exclude rules override earlier matches.
func TestCompressMatcherIncludeExcludeRules(t *testing.T) {
	t.Parallel()

	matcher, err := newCompressMatcher([]pathrules.Rule{
		{Action: pathrules.ActionInclude, Pattern: "scripts/**"},
		{Action: pathrules.ActionExclude, Pattern: "scripts/tmp/**"},
		{Action: pathrules.ActionInclude, Pattern: "scripts/tmp/keep/**"},
	}, pathrules.MatcherOptions{
		CaseInsensitive: true,
		DefaultAction:   pathrules.ActionExclude,
	})
	if err != nil {
		t.Fatalf("new matcher: %v", err)
	}

	matched, err := matcher.Match("scripts/main.c")
	if err != nil {
		t.Fatalf("matcher.Match: %v", err)
	}

	if !matched {
		t.Fatal("scripts/main.c must be included by rules")
	}

	matched, err = matcher.Match("scripts/tmp/a.c")
	if err != nil {
		t.Fatalf("matcher.Match: %v", err)
	}

	if matched {
		t.Fatal("scripts/tmp/a.c must be excluded by rules")
	}

	matched, err = matcher.Match("SCRIPTS/TMP/keep/a.c")
	if err != nil {
		t.Fatalf("matcher.Match: %v", err)
	}

	if !matched {
		t.Fatal("SCRIPTS/TMP/keep/a.c must be re-included by rules")
	}
}

// TestCompressMatcherPreservesPatternEscapes verifies Rule.Pattern syntax reaches pathrules unchanged.
func TestCompressMatcherPreservesPatternEscapes(t *testing.T) {
	t.Parallel()

	matcher, err := newCompressMatcher([]pathrules.Rule{
		{Action: pathrules.ActionInclude, Pattern: `literal\*.paa`},
	}, pathrules.MatcherOptions{
		CaseInsensitive: true,
		DefaultAction:   pathrules.ActionExclude,
	})
	if err != nil {
		t.Fatalf("new matcher: %v", err)
	}

	matched, err := matcher.Match("literal*.paa")
	if err != nil {
		t.Fatalf("matcher.Match: %v", err)
	}

	if !matched {
		t.Fatal("escaped wildcard must match a literal asterisk")
	}

	matched, err = matcher.Match("literalx.paa")
	if err != nil {
		t.Fatalf("matcher.Match: %v", err)
	}

	if matched {
		t.Fatal("escaped wildcard must not match another character")
	}
}

// TestSelectCompressionInputReturnsMatcherPathErrors verifies invalid candidates are not silently skipped.
func TestSelectCompressionInputReturnsMatcherPathErrors(t *testing.T) {
	t.Parallel()

	opts := PackOptions{Compress: true, CompressRules: includeRules("*.paa")}
	opts.applyDefaults()

	matcher, err := newCompressMatcher(opts.CompressRules, opts.CompressMatcherOptions)
	if err != nil {
		t.Fatalf("new matcher: %v", err)
	}

	for _, path := range []string{"", "invalid\x00path"} {
		_, err = selectCompressionInput(
			opts,
			matcher,
			Input{Path: path},
			strings.NewReader("payload"),
		)
		if !errors.Is(err, pathrules.ErrInvalidPath) {
			t.Fatalf("selectCompressionInput(%q) error = %v, want ErrInvalidPath", path, err)
		}
	}
}

// TestCompressMatcherInvalidRule verifies unsupported rule actions return ErrInvalidCompressPattern.
func TestCompressMatcherInvalidRule(t *testing.T) {
	t.Parallel()

	_, err := newCompressMatcher([]pathrules.Rule{
		{
			Action:  pathrules.ActionUnknown,
			Pattern: "*.paa",
		},
	}, pathrules.MatcherOptions{
		DefaultAction: pathrules.ActionExclude,
	})
	if !errors.Is(err, ErrInvalidCompressPattern) {
		t.Fatalf("expected ErrInvalidCompressPattern, got %v", err)
	}
}

// TestCompressLZSSStreamMatchesSlice verifies streaming compression matches the slice encoder output.
func TestCompressLZSSStreamMatchesSlice(t *testing.T) {
	t.Parallel()

	random := make([]byte, 8192)
	rng := rand.New(rand.NewSource(42)) //nolint:gosec // A fixed seed keeps test input reproducible.

	if _, err := rng.Read(random); err != nil {
		t.Fatalf("generate test input: %v", err)
	}

	testCases := []struct {
		name string
		data []byte
	}{
		{name: "repetitive", data: bytes.Repeat([]byte("abcabcabc"), 700)},
		{name: "text", data: []byte("class CfgPatches { class X { units[] = {}; }; };")},
		{name: "random", data: random},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stream bytes.Buffer

			inSize, outSize, err := lzss.CompressToWriter(&stream, bytes.NewReader(tc.data), nil)
			if err != nil {
				t.Fatalf("lzss.CompressToWriter: %v", err)
			}

			if inSize != int64(len(tc.data)) {
				t.Fatalf("input size = %d, want %d", inSize, len(tc.data))
			}

			want, err := compressLZSS(tc.data)
			if err != nil {
				t.Fatalf("compressLZSS: %v", err)
			}

			if outSize != int64(len(want)) {
				t.Fatalf("output size = %d, want %d", outSize, len(want))
			}

			if !bytes.Equal(stream.Bytes(), want) {
				t.Fatalf("stream output differs from slice output")
			}
		})
	}
}

// TestPack_CompressUnknownSizeHintBranch verifies unknown-size inputs follow the compression policy.
func TestPack_CompressUnknownSizeHintBranch(t *testing.T) {
	t.Parallel()

	outPath := filepath.Join(t.TempDir(), "out.pbo")
	payload := bytes.Repeat([]byte("abcdef"), 2048)
	inputs := []Input{
		{
			Path: "data/a.txt",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(payload)), nil
			},
		},
	}

	opts := PackOptions{
		Compress:        true,
		CompressRules:   includeRules("*.txt"),
		MinCompressSize: 1,
		MaxCompressSize: 8 * 1024 * 1024,
	}

	if _, err := PackFile(t.Context(), outPath, inputs, opts); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	r, err := Open(outPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	defer func() { _ = r.Close() }()

	entries := r.Entries()
	if len(entries) != 1 {
		t.Fatalf("len(entries)=%d, want 1", len(entries))
	}

	if entries[0].IsCompressed() {
		t.Fatal("entry must stay uncompressed for unknown SizeHint scenario")
	}

	got, err := r.ReadEntry("data/a.txt")
	if err != nil {
		t.Fatalf("ReadEntry: %v", err)
	}

	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch after roundtrip")
	}
}
