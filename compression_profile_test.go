// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// TestAutoCompressionMatchesFormat checks format sniffing across supported and rejected payloads.
func TestAutoCompressionMatchesFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		data string
		want bool
	}{
		{name: "text config", path: "config.cpp", data: "class CfgPatches {};", want: true},
		{name: "binary config", path: "config.cpp", data: "\x00\x01", want: false},
		{name: "text material", path: "materials/a.rvmat", data: "surface = 1;", want: true},
		{name: "compiled material", path: "materials/a.rvmat", data: "\x00raP\x00\x00\x00\x00\x08\x00", want: true},
		{name: "MLOD model", path: "models/a.p3d", data: "MLOD\x00", want: true},
		{name: "ODOL model", path: "models/a.p3d", data: "ODOL\x00", want: true},
		{name: "OPRW world", path: "world/a.wrp", data: "OPRW\x1c", want: true},
		{name: "8WVR world", path: "world/a.wrp", data: "8WVR", want: true},
		{name: "unsupported WRP variant", path: "world/a.wrp", data: "9VBW", want: false},
		{name: "texture header binary", path: "a.bin", data: "0DHT", want: true},
		{name: "compiled config binary", path: "config.bin", data: "\x00raP\x00\x00\x00\x00\x08\x00", want: true},
		{name: "unrecognized binary", path: "a.bin", data: "RAP\x00", want: false},
		{name: "texture excluded by profile", path: "a.paa", data: "any", want: false},
		{name: "unknown extension", path: "a.unknown", data: "text", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, got := autoCompressionBounds(tt.path, []byte(tt.data))
			if got != tt.want {
				t.Fatalf("autoCompressionBounds(%q) eligible=%v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// TestSelectCompressionInputReplaysSniffedPrefix verifies sniffing preserves bytes consumed from the source.
func TestSelectCompressionInputReplaysSniffedPrefix(t *testing.T) {
	t.Parallel()

	content := "MLOD\x00payload"
	input := Input{Path: "model.p3d", SizeHint: 512}
	opts := PackOptions{Compress: true}
	opts.applyDefaults()

	selection, err := selectCompressionInput(opts, nil, input, strings.NewReader(content))
	if err != nil {
		t.Fatalf("selectCompressionInput: %v", err)
	}

	if !selection.candidate {
		t.Fatal("useCompression=false, want true")
	}

	replayed, err := io.ReadAll(selection.source)
	if err != nil {
		t.Fatalf("read replayed source: %v", err)
	}

	if string(replayed) != content {
		t.Fatalf("replayed=%q, want %q", replayed, content)
	}
}

// TestSelectCompressionInputExplicitRulesSkipSniffing verifies explicit rules select entries without format sniffing.
func TestSelectCompressionInputExplicitRulesSkipSniffing(t *testing.T) {
	t.Parallel()

	content := "ODOL\x00payload"
	input := Input{Path: "model.p3d"}
	opts := PackOptions{Compress: true, CompressRules: includeRules("*.p3d")}
	opts.applyDefaults()

	matcher, err := newCompressMatcher(opts.CompressRules, opts.CompressMatcherOptions)
	if err != nil {
		t.Fatalf("newCompressMatcher: %v", err)
	}

	selection, err := selectCompressionInput(opts, matcher, input, strings.NewReader(content))
	if err != nil {
		t.Fatalf("selectCompressionInput: %v", err)
	}

	if !selection.candidate {
		t.Fatal("useCompression=false, want explicit rule to override profile")
	}

	replayed, err := io.ReadAll(selection.source)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}

	if string(replayed) != content {
		t.Fatalf("source=%q, want %q", replayed, content)
	}
}

// TestSelectCompressionInputExplicitRulesAllowTextureFormats verifies explicit rules can select PAA and PAC files.
func TestSelectCompressionInputExplicitRulesAllowTextureFormats(t *testing.T) {
	t.Parallel()

	for _, ext := range []string{"paa", "pac"} {
		t.Run(ext, func(t *testing.T) {
			t.Parallel()

			path := "texture." + ext
			opts := PackOptions{Compress: true, CompressRules: includeRules("*." + ext)}
			opts.applyDefaults()

			matcher, err := newCompressMatcher(opts.CompressRules, opts.CompressMatcherOptions)
			if err != nil {
				t.Fatalf("newCompressMatcher: %v", err)
			}

			selection, err := selectCompressionInput(
				opts,
				matcher,
				Input{Path: path, SizeHint: 1024},
				strings.NewReader("texture"),
			)
			if err != nil {
				t.Fatalf("selectCompressionInput: %v", err)
			}

			if !selection.candidate {
				t.Fatal("explicit rule did not select texture format")
			}
		})
	}
}

// TestSelectCompressionInputReplaysNonCandidate verifies skipped input remains readable from its first byte.
func TestSelectCompressionInputReplaysNonCandidate(t *testing.T) {
	t.Parallel()

	content := []byte("raw payload")
	input := Input{Path: "unknown.bin"}
	opts := PackOptions{Compress: true}
	opts.applyDefaults()

	selection, err := selectCompressionInput(opts, nil, input, bytes.NewReader(content))
	if err != nil {
		t.Fatalf("selectCompressionInput: %v", err)
	}

	if selection.candidate {
		t.Fatal("useCompression=true, want unknown format skipped")
	}

	replayed, err := io.ReadAll(selection.source)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}

	if !bytes.Equal(replayed, content) {
		t.Fatalf("source=%q, want %q", replayed, content)
	}
}

// TestAutomaticCompressionSizeBounds verifies automatic profiles honor profile and caller size limits.
func TestAutomaticCompressionSizeBounds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		data []byte
		size int64
		want bool
		min  uint32
		max  uint32
	}{
		{name: "small ODOL", path: "a.p3d", data: []byte("ODOL"), size: 64 << 10, want: true},
		{name: "ODOL over profile maximum", path: "a.p3d", data: []byte("ODOL"), size: 256 << 10, want: false},
		{name: "large MLOD", path: "a.p3d", data: []byte("MLOD"), size: 1 << 20, want: true},
		{name: "text below profile minimum", path: "a.cpp", data: []byte("text"), size: 127, want: false},
		{name: "text above profile minimum", path: "a.cpp", data: []byte("text"), size: 256, want: true},
		{name: "caller min limit", path: "a.cpp", data: []byte("text"), size: 256, want: false, min: 512},
		{name: "caller max limit", path: "a.cpp", data: []byte("text"), size: 1 << 20, want: false, max: 512 << 10},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			opts := PackOptions{Compress: true, MinCompressSize: tt.min, MaxCompressSize: tt.max}
			opts.applyDefaults()

			selection, err := selectCompressionInput(
				opts, nil, Input{Path: tt.path, SizeHint: tt.size}, bytes.NewReader(tt.data),
			)
			if err != nil {
				t.Fatalf("selectCompressionInput: %v", err)
			}

			if selection.candidate != tt.want {
				t.Fatalf("candidate=%v, want %v", selection.candidate, tt.want)
			}
		})
	}
}

// TestPackAutomaticCompressionProfile verifies eligible text is compressed and round-trips unchanged.
func TestPackAutomaticCompressionProfile(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte("class CfgPatches {};\n"), 128)
	input := Input{
		Path: "config.cpp",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payload)), nil
		},
	}
	out := &memWriteSeeker{}

	if _, err := Pack(t.Context(), out, []Input{input}, PackOptions{Compress: true}); err != nil {
		t.Fatalf("Pack: %v", err)
	}

	r, err := NewReaderFromReaderAt(bytes.NewReader(out.buf), int64(len(out.buf)))
	if err != nil {
		t.Fatalf("NewReaderFromReaderAt: %v", err)
	}

	defer func() { _ = r.Close() }()

	entries := r.Entries()
	if len(entries) != 1 {
		t.Fatalf("entries=%d, want 1", len(entries))
	}

	if !entries[0].IsCompressed() {
		t.Fatal("entry is not compressed by automatic profile")
	}

	got, err := r.ReadEntry("config.cpp")
	if err != nil {
		t.Fatalf("ReadEntry: %v", err)
	}

	if !bytes.Equal(got, payload) {
		t.Fatal("round-trip payload differs")
	}
}

// TestPackAutomaticCompressionProfileBoundsUnknownSizeODOL verifies unknown-size ODOL entries respect profile limits.
func TestPackAutomaticCompressionProfileBoundsUnknownSizeODOL(t *testing.T) {
	t.Parallel()

	inputs := make([]Input, 0, 2)
	wantCompressed := map[string]bool{
		"small.p3d": true,
		"large.p3d": false,
	}
	wantPayloads := make(map[string][]byte, 2)

	for path, size := range map[string]int{"small.p3d": 64 << 10, "large.p3d": 256 << 10} {
		payload := append([]byte("ODOL"), bytes.Repeat([]byte("repetitive model payload\n"), size/25)...)
		sourcePayload := payload
		wantPayloads[path] = payload
		inputs = append(inputs, Input{
			Path: path,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(bytes.NewReader(sourcePayload)), nil
			},
		})
	}

	completed := make(map[string]PackEntryProgress, len(inputs))
	out := &memWriteSeeker{}

	_, err := Pack(t.Context(), out, inputs, PackOptions{
		Compress: true,
		OnEntryDone: func(entry PackEntryProgress) {
			completed[entry.Path] = entry
		},
	})
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}

	reader, err := NewReaderFromReaderAt(bytes.NewReader(out.buf), int64(len(out.buf)))
	if err != nil {
		t.Fatalf("NewReaderFromReaderAt: %v", err)
	}

	defer func() { _ = reader.Close() }()

	entries := reader.Entries()
	if len(entries) != len(wantCompressed) {
		t.Fatalf("entries=%d, want %d", len(entries), len(wantCompressed))
	}

	for _, entry := range entries {
		if got := entry.IsCompressed(); got != wantCompressed[entry.Path] {
			t.Errorf("%s compressed=%v, want %v", entry.Path, got, wantCompressed[entry.Path])
		}

		if !completed[entry.Path].CompressionCandidate {
			t.Errorf("%s was not classified as a compression candidate", entry.Path)
		}

		got, err := reader.ReadEntry(entry.Path)
		if err != nil {
			t.Errorf("ReadEntry(%s): %v", entry.Path, err)

			continue
		}

		if !bytes.Equal(got, wantPayloads[entry.Path]) {
			t.Errorf("%s decoded payload differs from source", entry.Path)
		}
	}
}
