// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestExtractWritesHeaderMetadataByDefault checks metadata publication after extraction.
func TestExtractWritesHeaderMetadataByDefault(t *testing.T) {
	t.Parallel()

	archivePath := filepath.Join(t.TempDir(), "metadata.pbo")
	metadata := Metadata{
		Prefix:      `DZ\Scripts`,
		Version:     "1.2.3",
		Product:     "DayZ",
		FSShadowing: true,
	}
	inputs := []Input{
		{
			Path: "config.cpp",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("class CfgPatches {};")), nil
			},
		},
	}
	packOptions := PackOptions{
		Headers: []HeaderPair{
			{
				Key:   PropertyPrefix,
				Value: metadata.Prefix,
			},
			{
				Key:   PropertyVersion,
				Value: metadata.Version,
			},
			{
				Key:   PropertyProduct,
				Value: metadata.Product,
			},
			{
				Key:   PropertyFSShadowing,
				Value: "1",
			},
			{
				Key:   "custom",
				Value: "not in Metadata",
			},
		},
	}

	if _, err := PackFile(
		context.Background(), archivePath, inputs, packOptions,
	); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	reader, err := Open(archivePath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	defer func() { _ = reader.Close() }()

	destination := t.TempDir()
	callbackCount := 0

	err = reader.Extract(
		context.Background(),
		destination,
		ExtractOptions{
			MaxWorkers: 1,
			OnEntryDone: func(EntryInfo, int64, string) {
				callbackCount++
			},
		},
	)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}

	if callbackCount != 1 {
		t.Fatalf("OnEntryDone callbacks = %d, want one payload entry", callbackCount)
	}

	gotMetadata, err := ReadDirectoryMetadata(destination)
	if err != nil || gotMetadata != metadata {
		t.Fatalf("directory metadata = %+v, %v; want %+v", gotMetadata, err, metadata)
	}

	if _, err := os.Stat(filepath.Join(destination, "config.cpp")); err != nil {
		t.Fatalf("extracted payload: %v", err)
	}
}

// TestExtractMetadataOptionsAndCollisions checks selected extraction and reserved paths.
func TestExtractMetadataOptionsAndCollisions(t *testing.T) {
	t.Parallel()

	archivePath := packMetadataTestArchive(t, []string{"a.txt", "b.txt"})

	reader, err := Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = reader.Close() }()

	for _, options := range []ExtractOptions{
		{SkipMetadata: true},
		{Entries: reader.Entries()},
	} {
		destination := t.TempDir()
		path := filepath.Join(destination, directoryMetadataFile)

		if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := reader.Extract(context.Background(), destination, options); err != nil {
			t.Fatalf("Extract(%+v): %v", options, err)
		}

		got, err := os.ReadFile(path)
		if err != nil || string(got) != "keep" {
			t.Fatalf("metadata file after Extract(%+v) = %q, %v", options, got, err)
		}
	}

	emptyDestination := filepath.Join(t.TempDir(), "not-created")
	if err := reader.Extract(
		context.Background(), emptyDestination, ExtractOptions{Entries: []EntryInfo{}},
	); err != nil {
		t.Fatalf("Extract(empty selection): %v", err)
	}

	if _, err := os.Stat(emptyDestination); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty selection destination stat error = %v, want absent", err)
	}

	emptyArchive := createManualPBOWithNamedEntries(t, nil)

	emptyReader, err := Open(emptyArchive)
	if err != nil {
		t.Fatalf("Open empty PBO: %v", err)
	}

	defer func() { _ = emptyReader.Close() }()

	emptyOutput := filepath.Join(t.TempDir(), "empty-output")
	if err := emptyReader.Extract(context.Background(), emptyOutput, ExtractOptions{}); err != nil {
		t.Fatalf("Extract empty PBO: %v", err)
	}

	if got, err := ReadDirectoryMetadata(emptyOutput); err != nil || got != (Metadata{}) {
		t.Fatalf("empty PBO metadata = %+v, %v; want zero value", got, err)
	}

	collisionArchive := packMetadataTestArchive(t, []string{directoryMetadataFile, "payload.txt"})

	collisionReader, err := Open(collisionArchive)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = collisionReader.Close() }()

	collisionOutput := t.TempDir()
	err = collisionReader.Extract(context.Background(), collisionOutput, ExtractOptions{})

	if !errors.Is(err, ErrDuplicateEntryPath) {
		t.Fatalf("reserved path error = %v, want ErrDuplicateEntryPath", err)
	}

	if entries, err := os.ReadDir(collisionOutput); err != nil || len(entries) != 0 {
		t.Fatalf("files after reserved path error = %v, %v; want none", entries, err)
	}

	reservedArchive := packMetadataTestArchive(t, []string{directoryMetadataFile})

	reservedReader, err := Open(reservedArchive)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = reservedReader.Close() }()

	output := t.TempDir()
	if err := reservedReader.Extract(
		context.Background(), output, ExtractOptions{SkipMetadata: true},
	); err != nil {
		t.Fatalf("SkipMetadata extract of reserved payload: %v", err)
	}

	outputPath := filepath.Join(output, directoryMetadataFile)
	if got, err := os.ReadFile(outputPath); err != nil || string(got) != "a" {
		t.Fatalf("reserved payload = %q, %v; want ordinary payload", got, err)
	}
}

// TestExtractAndPackDirectoryMetadataRoundTrip checks metadata preservation through repacking.
func TestExtractAndPackDirectoryMetadataRoundTrip(t *testing.T) {
	t.Parallel()

	firstArchive := filepath.Join(t.TempDir(), "first.pbo")
	firstInputs := []Input{
		{
			Path: "config.cpp",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("class CfgPatches {};")), nil
			},
		},
	}
	packOptions := PackOptions{
		Headers: []HeaderPair{
			{
				Key:   PropertyPrefix,
				Value: "DZ/Example",
			},
			{
				Key:   PropertyVersion,
				Value: "1.0",
			},
			{
				Key:   PropertyProduct,
				Value: "Example",
			},
			{
				Key:   PropertyFSShadowing,
				Value: "1",
			},
			{
				Key:   "custom",
				Value: "not preserved by Metadata",
			},
		},
	}

	if _, err := PackFile(
		context.Background(), firstArchive, firstInputs, packOptions,
	); err != nil {
		t.Fatalf("PackFile first: %v", err)
	}

	reader, err := Open(firstArchive)
	if err != nil {
		t.Fatal(err)
	}

	directory := t.TempDir()
	if err := reader.Extract(
		context.Background(), directory, ExtractOptions{},
	); err != nil {
		_ = reader.Close()

		t.Fatalf("Extract first: %v", err)
	}

	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}

	metadata, err := ReadDirectoryMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	secondArchive := filepath.Join(t.TempDir(), "second.pbo")
	options := PackOptions{}
	options.ApplyMetadata(metadata)

	inputs := []Input{
		{
			Path: "config.cpp",
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("class CfgPatches {};")), nil
			},
		},
	}
	if _, err := PackFile(
		context.Background(), secondArchive, inputs, options,
	); err != nil {
		t.Fatalf("PackFile second: %v", err)
	}

	second, err := Open(secondArchive)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = second.Close() }()

	if got := second.Metadata(); got != metadata {
		t.Fatalf("repacked metadata = %+v, want %+v", got, metadata)
	}

	if _, ok := second.Property("custom"); ok {
		t.Fatal("arbitrary header was unexpectedly reconstructed from Metadata")
	}

	lowLevelArchive := filepath.Join(t.TempDir(), "explicit-metadata.pbo")
	if _, err := PackFile(
		context.Background(),
		lowLevelArchive,
		[]Input{
			{
				Path: directoryMetadataFile,
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("payload")), nil
				},
			},
		},
		PackOptions{},
	); err != nil {
		t.Fatalf("PackFile explicit metadata payload: %v", err)
	}

	lowLevel, err := Open(lowLevelArchive)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = lowLevel.Close() }()

	foundMetadataFile := false

	for _, entry := range lowLevel.Entries() {
		if entry.Path == directoryMetadataFile {
			foundMetadataFile = true

			break
		}
	}

	if !foundMetadataFile {
		t.Fatal("low-level Pack filtered an explicitly supplied .pbo.json payload")
	}
}

// packMetadataTestArchive creates a small PBO with the selected payload paths.
func packMetadataTestArchive(t *testing.T, paths []string) string {
	t.Helper()

	inputs := make([]Input, len(paths))
	for index, path := range paths {
		inputs[index] = Input{
			Path: path,
			Open: func() (io.ReadCloser, error) {
				return io.NopCloser(strings.NewReader("a")), nil
			},
		}
	}

	archivePath := filepath.Join(t.TempDir(), "metadata-test.pbo")
	if _, err := PackFile(
		context.Background(), archivePath, inputs, PackOptions{},
	); err != nil {
		t.Fatalf("PackFile metadata fixture: %v", err)
	}

	return archivePath
}
