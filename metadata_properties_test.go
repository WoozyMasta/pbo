// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPackOptionsProperties_RoundTrip verifies properties survive packing and reading unchanged.
func TestPackOptionsProperties_RoundTrip(t *testing.T) {
	t.Parallel()

	opts := PackOptions{Headers: []HeaderPair{
		{Key: "PREFIX", Value: "old"},
		{Key: "prefix", Value: "duplicate"},
		{Key: "custom", Value: "preserved"},
		{Key: "CUSTOM", Value: "second raw value"},
		{Key: "version", Value: "old"},
		{Key: "fsShadowing", Value: "0"},
	}}
	opts.SetPrefix("test/mod")
	opts.SetVersion("")
	opts.SetFSShadowing(true)
	opts.SetProperty("unknown", "opaque")

	path := filepath.Join(t.TempDir(), "properties.pbo")
	if _, err := PackFile(context.Background(), path, []Input{{
		Path: "entry.txt",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("data"))), nil
		},
	}}, opts); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	r, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	defer func() { _ = r.Close() }()

	if got, ok := r.Prefix(); !ok || got != `test\mod` {
		t.Fatalf("Prefix() = %q, %v; want %q, true", got, ok, `test\mod`)
	}

	if got, ok := r.Version(); !ok || got != "" {
		t.Fatalf("Version() = %q, %v; want empty, true", got, ok)
	}

	if !r.FSShadowing() {
		t.Fatal("FSShadowing() = false, want true")
	}

	if got, ok := r.Property("UNKNOWN"); !ok || got != "opaque" {
		t.Fatalf("Property(UNKNOWN) = %q, %v; want opaque, true", got, ok)
	}

	if got, ok := r.Property("custom"); !ok || got != "preserved" {
		t.Fatalf("Property(custom) = %q, %v; want preserved, true", got, ok)
	}

	if _, ok := r.Property("missing"); ok {
		t.Fatal("Property(missing) unexpectedly found a value")
	}

	headers := r.Headers()
	if len(headers) != 6 {
		t.Fatalf("Headers() returned %d pairs, want 6: %#v", len(headers), headers)
	}

	if headers[0].Key != "PREFIX" || headers[0].Value != `test\mod` {
		t.Fatalf("first header = %#v, want original key casing and normalized value", headers[0])
	}

	if headers[1] != (HeaderPair{Key: "custom", Value: "preserved"}) ||
		headers[2] != (HeaderPair{Key: "CUSTOM", Value: "second raw value"}) {
		t.Fatalf("unknown duplicate properties lost their raw order: %#v", headers[:3])
	}

	opts.SetFSShadowing(false)

	if _, ok := propertyValue(opts.Headers, PropertyFSShadowing); ok {
		t.Fatal("SetFSShadowing(false) did not remove the property")
	}

	disabledPath := filepath.Join(t.TempDir(), "properties-disabled.pbo")
	if _, err := PackFile(context.Background(), disabledPath, []Input{{
		Path: "entry.txt",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("data"))), nil
		},
	}}, opts); err != nil {
		t.Fatalf("PackFile after disabling fsShadowing: %v", err)
	}

	disabled, err := Open(disabledPath)
	if err != nil {
		t.Fatalf("Open disabled properties: %v", err)
	}

	defer func() { _ = disabled.Close() }()

	if disabled.FSShadowing() {
		t.Fatal("FSShadowing() = true after disabling the property")
	}
}

// TestReadMetadata retains the first recognized properties from a noisy header.
func TestReadMetadata(t *testing.T) {
	t.Parallel()

	const unknownProperties = 100

	headers := make([]HeaderPair, 0, 8+unknownProperties)
	headers = append(headers, []HeaderPair{
		{Key: "PREFIX", Value: "DZ\\AI"},
		{Key: PropertyPrefix, Value: "duplicate"},
		{Key: " version ", Value: "unrecognized"},
		{Key: PropertyVersion, Value: ""},
		{Key: "VERSION", Value: "duplicate"},
		{Key: "Product", Value: "DayZ"},
		{Key: PropertyFSShadowing, Value: "true"},
		{Key: "FSSHADOWING", Value: "1"},
	}...)

	for range unknownProperties {
		headers = append(headers, HeaderPair{Key: "unknown", Value: strings.Repeat("\xff", 2048)})
	}

	data := makeReaderLimitFixture(headers, nil)
	// The fixture's final record is the table terminator.
	// A metadata-only read must succeed even if there is no entry table at all.
	data = data[:len(data)-headerSize]
	path := filepath.Join(t.TempDir(), "metadata.pbo")

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ReadMetadata(path, ReaderLimits{})
	if err != nil {
		t.Fatal(err)
	}

	want := Metadata{
		Prefix:  "DZ\\AI",
		Product: "DayZ",
	}
	if got != want {
		t.Fatalf("ReadMetadata() = %+v, want %+v", got, want)
	}

	raw, err := ReadHeaders(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(raw) != len(headers) || raw[len(raw)-1] != headers[len(headers)-1] {
		t.Fatal("ReadHeaders did not preserve the unknown properties")
	}
}

// TestReadMetadataEmptyPrefix checks that an empty first prefix wins over a duplicate.
func TestReadMetadataEmptyPrefix(t *testing.T) {
	t.Parallel()

	data := makeReaderLimitFixture([]HeaderPair{
		{Key: PropertyPrefix, Value: ""},
		{Key: "PREFIX", Value: "DZ"},
	}, nil)

	metadata, err := ReadMetadataFromReaderAt(bytes.NewReader(data), int64(len(data)), ReaderLimits{})
	if err != nil {
		t.Fatal(err)
	}

	if metadata.Prefix != "" {
		t.Fatalf("prefix = %q, want empty", metadata.Prefix)
	}
}

// TestReaderMetadataMatchesMetadataOnlyRead checks the parsed header metadata contract.
func TestReaderMetadataMatchesMetadataOnlyRead(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "metadata.pbo")
	headers := []HeaderPair{
		{
			Key:   "PREFIX",
			Value: `DZ\Raw Path`,
		},
		{
			Key:   PropertyPrefix,
			Value: "ignored",
		},
		{
			Key:   "Version",
			Value: " 1.0\r\n",
		},
		{
			Key:   "PRODUCT",
			Value: "DayZ",
		},
		{
			Key:   "fsShadowing",
			Value: "true",
		},
		{
			Key:   "FSSHADOWING",
			Value: "1",
		},
		{
			Key:   "custom",
			Value: "ignored",
		},
	}

	if _, err := PackFile(
		context.Background(),
		path,
		[]Input{
			{
				Path: "entry.txt",
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("payload")), nil
				},
			},
		},
		PackOptions{Headers: headers},
	); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	reader, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	defer func() { _ = reader.Close() }()

	want, err := ReadMetadata(path, ReaderLimits{})
	if err != nil {
		t.Fatalf("ReadMetadata: %v", err)
	}

	if got := reader.Metadata(); got != want {
		t.Fatalf("Reader.Metadata() = %+v, ReadMetadata() = %+v", got, want)
	}

	if want.Prefix != `DZ\Raw Path` ||
		want.Version != " 1.0\r\n" ||
		want.Product != "DayZ" ||
		want.FSShadowing {
		t.Fatalf("metadata = %+v, want first raw values and false shadowing", want)
	}

	if got := (*Reader)(nil).Metadata(); got != (Metadata{}) {
		t.Fatalf("nil Reader.Metadata() = %+v, want zero value", got)
	}

	data := makeReaderLimitFixture([]HeaderPair{
		{
			Key:   PropertyPrefix,
			Value: "",
		},
		{
			Key:   "PREFIX",
			Value: "later",
		},
		{
			Key:   PropertyFSShadowing,
			Value: "true",
		},
		{
			Key:   "FSSHADOWING",
			Value: "1",
		},
	}, nil)

	emptyPrefixReader, err := NewReaderFromReaderAt(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("NewReaderFromReaderAt: %v", err)
	}

	if got := emptyPrefixReader.Metadata(); got != (Metadata{}) {
		t.Fatalf("Reader.Metadata() = %+v, want first empty values", got)
	}
}

// TestPackOptionsApplyMetadata checks property replacement and option preservation.
func TestPackOptionsApplyMetadata(t *testing.T) {
	t.Parallel()

	options := PackOptions{
		Compress: true,
		Headers: []HeaderPair{
			{
				Key:   "PREFIX",
				Value: "old",
			},
			{
				Key:   PropertyPrefix,
				Value: "duplicate",
			},
			{
				Key:   "version",
				Value: "old",
			},
			{
				Key:   "PRODUCT",
				Value: "old",
			},
			{
				Key:   PropertyFSShadowing,
				Value: "1",
			},
			{
				Key:   "custom",
				Value: "kept",
			},
		},
	}
	options.ApplyMetadata(Metadata{
		Prefix:  "DZ/Scripts",
		Version: "2.0",
		Product: "Product",
	})

	if got, ok := propertyValue(options.Headers, PropertyPrefix); !ok || got != `DZ\Scripts` {
		t.Fatalf("prefix = %q, %v; want normalized prefix", got, ok)
	}

	if got, ok := propertyValue(options.Headers, PropertyVersion); !ok || got != "2.0" {
		t.Fatalf("version = %q, %v; want 2.0", got, ok)
	}

	if got, ok := propertyValue(options.Headers, PropertyProduct); !ok || got != "Product" {
		t.Fatalf("product = %q, %v; want Product", got, ok)
	}

	if _, ok := propertyValue(options.Headers, PropertyFSShadowing); ok {
		t.Fatal("false metadata retained fsShadowing")
	}

	if got, ok := propertyValue(options.Headers, "custom"); !ok || got != "kept" {
		t.Fatalf("custom property = %q, %v; want preserved", got, ok)
	}

	if !options.Compress {
		t.Fatal("ApplyMetadata changed compression options")
	}

	if got := len(options.Headers); got != 4 {
		t.Fatalf("header count = %d, want four unique preserved properties", got)
	}

	options.SetProperty("version", "caller override")
	options.ApplyMetadata(Metadata{})

	if got, ok := propertyValue(options.Headers, PropertyPrefix); !ok || got != "" {
		t.Fatalf("empty prefix = %q, %v; want explicit empty prefix", got, ok)
	}

	if _, ok := propertyValue(options.Headers, PropertyVersion); ok {
		t.Fatal("empty metadata version did not remove existing property")
	}

	if _, ok := propertyValue(options.Headers, PropertyProduct); ok {
		t.Fatal("empty metadata product did not remove existing property")
	}

	if _, ok := propertyValue(options.Headers, PropertyFSShadowing); ok {
		t.Fatal("empty metadata retained fsShadowing")
	}

	var nilOptions *PackOptions

	nilOptions.ApplyMetadata(Metadata{Prefix: "ignored"})
}

// TestReadMetadataLimits checks that unknown trailing properties still count toward limits.
func TestReadMetadataLimits(t *testing.T) {
	t.Parallel()

	data := makeReaderLimitFixture([]HeaderPair{
		{Key: PropertyPrefix, Value: "DZ"},
		{Key: "unknown", Value: "opaque"},
	}, nil)
	limits := ReaderLimits{MaxHeaderProperties: 1}
	got, err := ReadMetadataFromReaderAt(bytes.NewReader(data), int64(len(data)), limits)

	if !errors.Is(err, ErrReaderLimitExceeded) || got != (Metadata{}) {
		t.Fatalf(
			"ReadMetadataFromReaderAt() = %+v, %v; want empty result and reader limit error",
			got, err,
		)
	}
}

// TestPropertyKeyEqual_UsesExactASCIIComparison checks byte-wise ASCII folding.
func TestPropertyKeyEqual_UsesExactASCIIComparison(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		left  string
		right string
		want  bool
	}{
		{
			left:  "PREFIX",
			right: "prefix",
			want:  true,
		},
		{
			left:  " prefix ",
			right: "prefix",
			want:  false,
		},
		{
			left:  "Key",
			right: "key",
			want:  false,
		},
		{
			left:  "\u00e9x",
			right: "\u00eax",
			want:  false,
		},
	}
	for _, tc := range testCases {
		if got := propertyKeyEqual(tc.left, tc.right); got != tc.want {
			t.Errorf("propertyKeyEqual(%q, %q) = %v, want %v", tc.left, tc.right, got, tc.want)
		}
	}
}

// TestPack_RawWhitespacePropertyKeyIsNotNormalized verifies raw property keys retain their original whitespace.
func TestPack_RawWhitespacePropertyKeyIsNotNormalized(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "raw-property.pbo")
	if _, err := PackFile(context.Background(), path, []Input{{
		Path: "entry.txt",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("payload")), nil
		},
	}}, PackOptions{Headers: []HeaderPair{
		{Key: " prefix ", Value: "raw/path"},
		{Key: PropertyFSShadowing, Value: "true"},
	}}); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	r, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	defer func() { _ = r.Close() }()

	if _, ok := r.Prefix(); ok {
		t.Fatal("whitespace-padded key matched the prefix property")
	}

	if _, ok := r.Version(); ok {
		t.Fatal("Version() found a property that was not present")
	}

	if r.FSShadowing() {
		t.Fatal("FSShadowing() accepted a value other than the enabled form")
	}

	if got := pboPrefixFromHeaders(r.Headers()); got != "" {
		t.Fatalf("signing prefix = %q, want empty", got)
	}

	headers := r.Headers()
	if len(headers) != 2 || headers[0].Key != " prefix " || headers[0].Value != "raw/path" ||
		headers[1] != (HeaderPair{Key: PropertyFSShadowing, Value: "true"}) {
		t.Fatalf("raw headers = %#v, want the exact original pairs", headers)
	}
}

// TestPackFile_RejectsInvalidWireFieldsBeforeTruncation verifies validation leaves an existing output untouched.
func TestPackFile_RejectsInvalidWireFieldsBeforeTruncation(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name    string
		input   Input
		opts    PackOptions
		wantErr error
	}{
		{
			name:    "NUL path",
			input:   Input{Path: "bad\x00path"},
			wantErr: ErrInvalidEntryPath,
		},
		{
			name:    "overlong path",
			input:   Input{Path: strings.Repeat("x", maxNameLen+1)},
			wantErr: ErrFileNameTooLong,
		},
		{
			name:    "empty property key",
			input:   Input{Path: "entry.txt"},
			opts:    PackOptions{Headers: []HeaderPair{{Value: "value"}}},
			wantErr: ErrInvalidHeaderProperty,
		},
		{
			name:    "NUL property key",
			input:   Input{Path: "entry.txt"},
			opts:    PackOptions{Headers: []HeaderPair{{Key: "key\x00tail", Value: "value"}}},
			wantErr: ErrInvalidHeaderProperty,
		},
		{
			name:    "NUL property value",
			input:   Input{Path: "entry.txt"},
			opts:    PackOptions{Headers: []HeaderPair{{Key: "key", Value: "value\x00tail"}}},
			wantErr: ErrInvalidHeaderProperty,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "existing.pbo")

			const original = "keep existing bytes"

			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}

			opened := false
			tc.input.Open = func() (io.ReadCloser, error) {
				opened = true

				return io.NopCloser(strings.NewReader("payload")), nil
			}
			_, err := PackFile(context.Background(), path, []Input{tc.input}, tc.opts)

			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("PackFile error = %v, want errors.Is(_, %v)", err, tc.wantErr)
			}

			if opened {
				t.Fatal("input Open was called for invalid wire fields")
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}

			if string(got) != original {
				t.Fatalf("target changed to %q", got)
			}
		})
	}
}

// TestPack_RejectsInvalidPropertiesBeforeWriting verifies invalid properties fail before output bytes are written.
func TestPack_RejectsInvalidPropertiesBeforeWriting(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "existing.pbo")

	const original = "keep existing bytes"

	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = f.Close() }()

	_, err = Pack(context.Background(), f, []Input{{
		Path: "entry.txt",
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("payload")), nil
		},
	}}, PackOptions{Headers: []HeaderPair{{Key: "key", Value: "bad\x00value"}}})
	if !errors.Is(err, ErrInvalidHeaderProperty) {
		t.Fatalf("Pack error = %v, want ErrInvalidHeaderProperty", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	if string(got) != original {
		t.Fatalf("target changed to %q", got)
	}
}
