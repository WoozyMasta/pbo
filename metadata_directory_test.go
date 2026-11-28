// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestDirectoryMetadataRoundTripAndPriority checks canonical JSON and source precedence.
func TestDirectoryMetadataRoundTripAndPriority(t *testing.T) {
	t.Parallel()

	missingDir := filepath.Join(t.TempDir(), "missing")
	if err := WriteDirectoryMetadata(missingDir, Metadata{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("WriteDirectoryMetadata(missing) error = %v, want fs.ErrNotExist", err)
	}

	if _, err := os.Stat(missingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writer created missing directory: stat error = %v", err)
	}

	dir := t.TempDir()
	if err := WriteDirectoryMetadata(dir, Metadata{}); err != nil {
		t.Fatalf("WriteDirectoryMetadata(empty): %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, directoryMetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != "{\n  \"prefix\": \"\",\n  \"fs_shadowing\": false\n}\n" {
		t.Fatalf("minimal JSON = %q", data)
	}

	got, err := ReadDirectoryMetadata(dir)
	if err != nil || got != (Metadata{}) {
		t.Fatalf("ReadDirectoryMetadata() = %+v, %v; want zero value", got, err)
	}

	want := Metadata{
		Prefix:      `MyMod\Scripts`,
		Version:     "1.0.0",
		Product:     "MyProduct",
		FSShadowing: true,
	}
	if err := WriteDirectoryMetadata(dir, want); err != nil {
		t.Fatalf("WriteDirectoryMetadata(full): %v", err)
	}

	got, err = ReadDirectoryMetadata(dir)
	if err != nil || got != want {
		t.Fatalf("ReadDirectoryMetadata() = %+v, %v; want %+v", got, err, want)
	}

	if err := os.WriteFile(filepath.Join(dir, "pbo.json"), []byte("invalid"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "$PBOPREFIX$"), []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err = ReadDirectoryMetadata(dir)
	if err != nil || got != want {
		t.Fatalf("owned metadata priority = %+v, %v; want %+v", got, err, want)
	}
}

// TestReadDirectoryMetadataPBOManager checks recognized headers and fallback behavior.
func TestReadDirectoryMetadataPBOManager(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name      string
		data      string
		legacy    string
		want      Metadata
		wantError bool
	}{
		{
			name: "recognized headers",
			data: `{
			  "headers": [
			    {"name": "PREFIX", "value": ""},
			    {"name": "prefix", "value": "later"},
			    {"name": "VERSION"},
			    {"name": "product", "value": "Pack"},
			    {"name": "fsShadowing", "value": "1"},
			    {"name": "custom", "value": "ignored"}
			  ],
			  "compress": {"unexpected": true}
			}`,
			legacy: "legacy-prefix",
			want: Metadata{
				Product:     "Pack",
				FSShadowing: true,
			},
		},
		{
			name: "no known headers falls back",
			data: `{
			  "headers": [{"name": "custom", "value": "ignored"}],
			  "compress": null
			}`,
			legacy: "legacy-prefix",
			want:   Metadata{Prefix: "legacy-prefix"},
		},
		{
			name:      "invalid selected source does not fall back",
			data:      `{"headers":{}}`,
			legacy:    "legacy-prefix",
			wantError: true,
		},
		{
			name:      "NUL in recognized value is rejected",
			data:      `{"headers":[{"name":"prefix","value":"bad\u0000value"}]}`,
			legacy:    "legacy-prefix",
			wantError: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "pbo.json"), []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}

			if tc.legacy != "" {
				legacyPath := filepath.Join(dir, "$PBOPREFIX$")
				if err := os.WriteFile(legacyPath, []byte(tc.legacy), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			got, err := ReadDirectoryMetadata(dir)
			if tc.wantError {
				if !errors.Is(err, ErrInvalidMetadata) {
					t.Fatalf("ReadDirectoryMetadata() error = %v, want ErrInvalidMetadata", err)
				}

				return
			}

			if err != nil || got != tc.want {
				t.Fatalf("ReadDirectoryMetadata() = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

// TestReadDirectoryMetadataLegacyFiles checks legacy aliases and conflict detection.
func TestReadDirectoryMetadataLegacyFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	files := map[string]string{
		"$PBOPREFIX$":    " DZ\\Scripts ",
		"pboprefix.txt":  "\uFEFF  DZ\\Scripts\r\n",
		"$prefix$":       "DZ\\Scripts",
		"$PBOVERSION$":   "1.2.3",
		"pboversion.txt": " 1.2.3\n",
		"$PBOPRODUCT$":   "DayZ Product",
		"pboproduct.txt": "DayZ Product",
	}

	for name, value := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	got, err := ReadDirectoryMetadata(dir)
	want := Metadata{
		Prefix:  `DZ\Scripts`,
		Version: "1.2.3",
		Product: "DayZ Product",
	}

	if err != nil || got != want {
		t.Fatalf("ReadDirectoryMetadata() = %+v, %v; want %+v", got, err, want)
	}

	if err := os.WriteFile(filepath.Join(dir, "$prefix$"), []byte("conflict"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadDirectoryMetadata(dir); !errors.Is(err, ErrMetadataConflict) {
		t.Fatalf("conflicting aliases error = %v, want ErrMetadataConflict", err)
	}
}

// TestDirectoryMetadataRejectsInvalidInputAndMissingSources checks malformed input handling.
func TestDirectoryMetadataRejectsInvalidInputAndMissingSources(t *testing.T) {
	t.Parallel()

	missingDir := filepath.Join(t.TempDir(), "missing")
	if _, err := ReadDirectoryMetadata(missingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing directory error = %v, want fs.ErrNotExist", err)
	}

	base := t.TempDir()
	dir := filepath.Join(base, "root")

	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	nestedPrefix := filepath.Join(dir, "nested", "$PBOPREFIX$")
	if err := os.WriteFile(nestedPrefix, []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(base, "$PBOPREFIX$"), []byte("parent"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadDirectoryMetadata(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recursive metadata lookup error = %v, want fs.ErrNotExist", err)
	}

	for _, tc := range []struct {
		name string
		data string
	}{
		{
			name: "empty object",
			data: `{}`,
		},
		{
			name: "null root",
			data: `null`,
		},
		{
			name: "null string field",
			data: `{"prefix":null}`,
		},
		{
			name: "wrong field type",
			data: `{"prefix":1}`,
		},
		{
			name: "wrong shadowing type",
			data: `{"fs_shadowing":"false"}`,
		},
		{
			name: "trailing data",
			data: `{"prefix":"ok"} trailing`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			current := t.TempDir()
			metadataPath := filepath.Join(current, directoryMetadataFile)

			if err := os.WriteFile(metadataPath, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}

			if _, err := ReadDirectoryMetadata(current); !errors.Is(err, ErrInvalidMetadata) {
				t.Fatalf("invalid JSON error = %v, want ErrInvalidMetadata", err)
			}
		})
	}

	invalidPrefix := Metadata{Prefix: "nul\x00value"}
	if _, err := marshalDirectoryMetadata(invalidPrefix); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("NUL metadata error = %v, want ErrInvalidMetadata", err)
	}

	invalidVersion := Metadata{Version: string([]byte{0xff})}
	if _, err := marshalDirectoryMetadata(invalidVersion); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("invalid UTF-8 metadata error = %v, want ErrInvalidMetadata", err)
	}
}

// TestDirectoryMetadataFilesAndSafeWrite checks recognized names and safe publication.
func TestDirectoryMetadataFilesAndSafeWrite(t *testing.T) {
	t.Parallel()

	if asciiEqualFold("\u00e9x", "\u00eax") {
		t.Fatal("asciiEqualFold ignored differing UTF-8 continuation bytes")
	}

	for _, tc := range []struct {
		name string
		want bool
	}{
		{
			name: ".pbo.json",
			want: true,
		},
		{
			name: "PBO.JSON",
			want: true,
		},
		{
			name: "$pboprefix$",
			want: true,
		},
		{
			name: "PBOPREFIX.TXT",
			want: true,
		},
		{
			name: "$prefix$",
			want: true,
		},
		{
			name: "$PBOVERSION$",
			want: true,
		},
		{
			name: "PBOVERSION.TXT",
			want: true,
		},
		{
			name: "$pboproduct$",
			want: true,
		},
		{
			name: "pboproduct.txt",
			want: true,
		},
		{
			name: "data/.pbo.json",
			want: false,
		},
		{
			name: ".pbo.json.bak",
			want: false,
		},
		{
			name: "ordinary.txt",
			want: false,
		},
	} {
		if got := IsMetadataFile(tc.name); got != tc.want {
			t.Errorf("IsMetadataFile(%q) = %t, want %t", tc.name, got, tc.want)
		}
	}

	variantDir := t.TempDir()
	variantPath := filepath.Join(variantDir, ".PBO.JSON")

	if err := os.WriteFile(variantPath, []byte(`{"prefix":"case"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, err := ReadDirectoryMetadata(variantDir); err != nil || got.Prefix != "case" {
		t.Fatalf("ReadDirectoryMetadata(case variant) = %+v, %v", got, err)
	}

	dir := t.TempDir()
	thirdPartyPath := filepath.Join(dir, "pbo.json")

	if err := os.WriteFile(thirdPartyPath, []byte("keep third-party data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := WriteDirectoryMetadata(dir, Metadata{Prefix: "updated"}); err != nil {
		t.Fatalf("WriteDirectoryMetadata: %v", err)
	}

	before, err := os.ReadFile(filepath.Join(dir, directoryMetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	thirdParty, err := os.ReadFile(thirdPartyPath)
	if err != nil || string(thirdParty) != "keep third-party data" {
		t.Fatalf("third-party metadata = %q, %v", thirdParty, err)
	}

	invalidProduct := Metadata{Product: "invalid\x00value"}
	if err := WriteDirectoryMetadata(dir, invalidProduct); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("invalid write error = %v, want ErrInvalidMetadata", err)
	}

	after, err := os.ReadFile(filepath.Join(dir, directoryMetadataFile))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("metadata file after invalid write = %q, %v; want unchanged", after, err)
	}

	invalidDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(invalidDir, directoryMetadataFile), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadDirectoryMetadata(invalidDir); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("directory metadata read error = %v, want ErrInvalidMetadata", err)
	}

	if err := WriteDirectoryMetadata(invalidDir, Metadata{}); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("directory metadata write error = %v, want ErrInvalidMetadata", err)
	}

	target := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(target, []byte("external"), 0o600); err != nil {
		t.Fatal(err)
	}

	symlinkDir := t.TempDir()
	if err := os.Symlink(target, filepath.Join(symlinkDir, directoryMetadataFile)); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}

	if _, err := ReadDirectoryMetadata(symlinkDir); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("symlink metadata read error = %v, want ErrInvalidMetadata", err)
	}

	insideMetadata := Metadata{Prefix: "inside"}
	if err := WriteDirectoryMetadata(symlinkDir, insideMetadata); !errors.Is(err, ErrInvalidMetadata) {
		t.Fatalf("symlink metadata write error = %v, want ErrInvalidMetadata", err)
	}

	if got, err := os.ReadFile(target); err != nil || string(got) != "external" {
		t.Fatalf("symlink target = %q, %v; want unchanged", got, err)
	}

	if runtime.GOOS == "linux" {
		if err := os.WriteFile(filepath.Join(dir, ".PBO.JSON"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}

		caseVariants := 0

		for _, entry := range entries {
			if asciiEqualFold(entry.Name(), directoryMetadataFile) {
				caseVariants++
			}
		}

		if caseVariants < 2 {
			t.Skip("filesystem does not preserve distinct case-variant filenames")
		}

		if _, err := ReadDirectoryMetadata(dir); !errors.Is(err, ErrMetadataConflict) {
			t.Fatalf("case-variant read error = %v, want ErrMetadataConflict", err)
		}

		if err := WriteDirectoryMetadata(dir, Metadata{}); !errors.Is(err, ErrMetadataConflict) {
			t.Fatalf("case-variant write error = %v, want ErrMetadataConflict", err)
		}
	}
}
