// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"unicode/utf8"
)

// directoryMetadataFile is the canonical metadata filename owned by this package.
const directoryMetadataFile = ".pbo.json"

// maxDirectoryMetadataBytes bounds reads and writes of the metadata file.
const maxDirectoryMetadataBytes = defaultMaxHeaderSectionBytes

// recognizedMetadataFiles lists metadata basenames accepted by IsMetadataFile.
var recognizedMetadataFiles = [...]string{
	directoryMetadataFile,
	"pbo.json",
	"$PBOPREFIX$",
	"pboprefix.txt",
	"$prefix$",
	"$PBOVERSION$",
	"pboversion.txt",
	"$PBOPRODUCT$",
	"pboproduct.txt",
}

// ReadDirectoryMetadata reads PBO properties from immediate files in dir.
//
// It prefers .pbo.json, then PBO Manager JSON, then supported legacy text files.
// If no supported file exists, the returned error matches fs.ErrNotExist.
func ReadDirectoryMetadata(dir string) (Metadata, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Metadata{}, fmt.Errorf("open metadata directory %q: %w", dir, err)
	}

	defer func() { _ = root.Close() }()

	entries, err := readMetadataDirectoryEntries(root)
	if err != nil {
		return Metadata{}, fmt.Errorf("read metadata directory %q: %w", dir, err)
	}

	ownFile, err := selectMetadataFile(entries, directoryMetadataFile)
	if err != nil {
		return Metadata{}, err
	}

	if ownFile != "" {
		data, err := readMetadataFile(root, ownFile)
		if err != nil {
			return Metadata{}, err
		}

		metadata, err := parseDirectoryMetadataJSON(data)
		if err != nil {
			return Metadata{}, fmt.Errorf("read %q: %w", ownFile, err)
		}

		return metadata, nil
	}

	managerFile, err := selectMetadataFile(entries, "pbo.json")
	if err != nil {
		return Metadata{}, err
	}

	if managerFile != "" {
		data, err := readMetadataFile(root, managerFile)
		if err != nil {
			return Metadata{}, err
		}

		metadata, found, err := parsePBOManagerMetadata(data)
		if err != nil {
			return Metadata{}, fmt.Errorf("read %q: %w", managerFile, err)
		}

		if found {
			return metadata, nil
		}
	}

	metadata, found, err := readLegacyDirectoryMetadata(root, entries)
	if err != nil {
		return Metadata{}, err
	}

	if !found {
		return Metadata{}, fmt.Errorf("read metadata from %q: %w", dir, fs.ErrNotExist)
	}

	return metadata, nil
}

// WriteDirectoryMetadata writes or replaces the canonical .pbo.json file in an existing dir.
// Other files in dir are left unchanged.
func WriteDirectoryMetadata(dir string, metadata Metadata) error {
	data, err := marshalDirectoryMetadata(metadata)
	if err != nil {
		return err
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open metadata directory %q: %w", dir, err)
	}

	defer func() { _ = root.Close() }()

	return writeDirectoryMetadataToRoot(root, data, false)
}

// IsMetadataFile reports whether name is a recognized metadata basename, not a path.
func IsMetadataFile(name string) bool {
	for _, candidate := range recognizedMetadataFiles {
		if asciiEqualFold(name, candidate) {
			return true
		}
	}

	return false
}

// selectMetadataFile returns the sole case-insensitive match for one JSON format.
func selectMetadataFile(entries []os.DirEntry, expected string) (string, error) {
	var match string

	for _, entry := range entries {
		if !asciiEqualFold(entry.Name(), expected) {
			continue
		}

		if match != "" {
			return "", fmt.Errorf(
				"metadata files %q and %q: %w",
				match, entry.Name(), ErrMetadataConflict,
			)
		}

		match = entry.Name()
	}

	return match, nil
}

// readMetadataDirectoryEntries reads only immediate entries from the opened root.
func readMetadataDirectoryEntries(root *os.Root) ([]os.DirEntry, error) {
	directory, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open metadata directory: %w", err)
	}

	entries, readErr := directory.ReadDir(-1)
	closeErr := directory.Close()

	if readErr != nil {
		return nil, fmt.Errorf("read metadata directory: %w", readErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close metadata directory: %w", closeErr)
	}

	return entries, nil
}

// readMetadataFile reads one immediate regular file with an actual-byte limit.
func readMetadataFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, fmt.Errorf("stat metadata file %q: %w", name, err)
	}

	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("metadata file %q is not a regular file: %w", name, ErrInvalidMetadata)
	}

	if info.Size() > maxDirectoryMetadataBytes {
		return nil, fmt.Errorf(
			"metadata file %q exceeds %d bytes: %w",
			name, maxDirectoryMetadataBytes, ErrReaderLimitExceeded,
		)
	}

	file, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open metadata file %q: %w", name, err)
	}

	closed := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
	}()

	openedInfo, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat opened metadata file %q: %w", name, err)
	}

	if !openedInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("metadata file %q is not a regular file: %w", name, ErrInvalidMetadata)
	}

	data, err := io.ReadAll(io.LimitReader(file, maxDirectoryMetadataBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read metadata file %q: %w", name, err)
	}

	if int64(len(data)) > maxDirectoryMetadataBytes {
		return nil, fmt.Errorf(
			"metadata file %q exceeds %d bytes: %w",
			name, maxDirectoryMetadataBytes, ErrReaderLimitExceeded,
		)
	}

	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("close metadata file %q: %w", name, err)
	}

	closed = true

	return data, nil
}

// marshalDirectoryMetadata creates the bounded canonical JSON representation.
func marshalDirectoryMetadata(metadata Metadata) ([]byte, error) {
	if err := validateDirectoryMetadata(metadata); err != nil {
		return nil, err
	}

	data, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal directory metadata: %w", err)
	}

	data = append(data, '\n')
	if int64(len(data)) > maxDirectoryMetadataBytes {
		return nil, fmt.Errorf(
			"directory metadata exceeds %d bytes: %w",
			maxDirectoryMetadataBytes, ErrReaderLimitExceeded,
		)
	}

	return data, nil
}

// validateDirectoryMetadata rejects values that JSON or PBO headers cannot preserve safely.
func validateDirectoryMetadata(metadata Metadata) error {
	for _, value := range []string{metadata.Prefix, metadata.Version, metadata.Product} {
		if !utf8.ValidString(value) || strings.ContainsRune(value, '\x00') {
			return fmt.Errorf("metadata contains invalid UTF-8 or NUL: %w", ErrInvalidMetadata)
		}
	}

	return nil
}

// parseDirectoryMetadataJSON parses only the four supported metadata fields.
func parseDirectoryMetadataJSON(data []byte) (Metadata, error) {
	if !utf8.Valid(data) {
		return Metadata{}, fmt.Errorf("metadata JSON is not valid UTF-8: %w", ErrInvalidMetadata)
	}

	var fields map[string]json.RawMessage

	if err := json.Unmarshal(data, &fields); err != nil {
		return Metadata{}, fmt.Errorf("decode metadata JSON: %w: %w", ErrInvalidMetadata, err)
	}

	if fields == nil {
		return Metadata{}, fmt.Errorf("metadata JSON must be an object: %w", ErrInvalidMetadata)
	}

	var metadata Metadata

	known := 0

	for _, field := range []struct {
		name   string
		target *string
	}{
		{
			name:   "prefix",
			target: &metadata.Prefix,
		},
		{
			name:   "version",
			target: &metadata.Version,
		},
		{
			name:   "product",
			target: &metadata.Product,
		},
	} {
		raw, ok := fields[field.name]
		if !ok {
			continue
		}

		known++

		value, err := decodeMetadataString(raw)
		if err != nil {
			return Metadata{}, fmt.Errorf("field %q: %w", field.name, err)
		}

		*field.target = value
	}

	if raw, ok := fields["fs_shadowing"]; ok {
		known++

		var value *bool

		if err := json.Unmarshal(raw, &value); err != nil || value == nil {
			return Metadata{}, fmt.Errorf("field fs_shadowing must be a boolean: %w", ErrInvalidMetadata)
		}

		metadata.FSShadowing = *value
	}

	if known == 0 {
		return Metadata{}, fmt.Errorf("metadata JSON has no supported fields: %w", ErrInvalidMetadata)
	}

	if err := validateDirectoryMetadata(metadata); err != nil {
		return Metadata{}, err
	}

	return metadata, nil
}

// decodeMetadataString rejects null and every non-string JSON value.
func decodeMetadataString(raw json.RawMessage) (string, error) {
	var value *string

	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return "", fmt.Errorf("metadata value must be a string: %w", ErrInvalidMetadata)
	}

	return *value, nil
}

// asciiEqualFold compares strings byte-wise with ASCII-only case folding.
func asciiEqualFold(left, right string) bool {
	if len(left) != len(right) {
		return false
	}

	for i := 0; i < len(left); i++ {
		leftChar := left[i]
		rightChar := right[i]

		if leftChar >= 'A' && leftChar <= 'Z' {
			leftChar += 'a' - 'A'
		}

		if rightChar >= 'A' && rightChar <= 'Z' {
			rightChar += 'a' - 'A'
		}

		if leftChar != rightChar {
			return false
		}
	}

	return true
}

// validateMetadataDestination checks the existing metadata filename and mode.
func validateMetadataDestination(root *os.Root, createOnly bool) error {
	entries, err := readMetadataDirectoryEntries(root)
	if err != nil {
		return fmt.Errorf("read metadata destination: %w", err)
	}

	var match string

	for _, entry := range entries {
		if !asciiEqualFold(entry.Name(), directoryMetadataFile) {
			continue
		}

		if match != "" {
			return fmt.Errorf("metadata files %q and %q: %w", match, entry.Name(), ErrMetadataConflict)
		}

		match = entry.Name()
	}

	if match == "" {
		return nil
	}

	if match != directoryMetadataFile {
		return fmt.Errorf("metadata filename %q is not canonical: %w", match, ErrMetadataConflict)
	}

	info, err := root.Lstat(match)
	if err != nil {
		return fmt.Errorf("stat existing metadata file %q: %w", match, err)
	}

	if !info.Mode().IsRegular() {
		return fmt.Errorf("existing metadata path %q is not a regular file: %w", match, ErrInvalidMetadata)
	}

	if createOnly {
		return fmt.Errorf("metadata file %q already exists: %w", match, fs.ErrExist)
	}

	return nil
}

// writeDirectoryMetadataToRoot publishes canonical JSON through an already opened root.
func writeDirectoryMetadataToRoot(root *os.Root, data []byte, createOnly bool) error {
	if err := validateMetadataDestination(root, createOnly); err != nil {
		return err
	}

	return publishDirectoryMetadataToRoot(root, data, createOnly)
}

// publishDirectoryMetadataToRoot installs metadata after the caller's initial destination check.
func publishDirectoryMetadataToRoot(root *os.Root, data []byte, createOnly bool) error {
	tempName, file, err := createMetadataTemp(root)
	if err != nil {
		return fmt.Errorf("create metadata temporary file: %w", err)
	}

	defer func() {
		_ = root.Remove(tempName)
	}()

	written, err := file.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}

	if err != nil {
		_ = file.Close()

		return fmt.Errorf("write metadata temporary file: %w", err)
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("close metadata temporary file: %w", err)
	}

	// Recheck before publication because another writer may have changed the target.
	if err := validateMetadataDestination(root, createOnly); err != nil {
		return err
	}

	if createOnly {
		if err := root.Link(tempName, directoryMetadataFile); err != nil {
			return fmt.Errorf("install metadata file: %w", err)
		}

		return nil
	}

	if err := root.Rename(tempName, directoryMetadataFile); err != nil {
		return fmt.Errorf("install metadata file: %w", err)
	}

	return nil
}

// createMetadataTemp creates a unique temporary file beneath the destination root.
func createMetadataTemp(root *os.Root) (string, *os.File, error) {
	var suffix [16]byte

	for range 8 {
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", nil, err
		}

		name := ".pbo-metadata-" + hex.EncodeToString(suffix[:]) + ".tmp"

		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return name, file, nil
		}

		if !errors.Is(err, fs.ErrExist) {
			return "", nil, err
		}
	}

	return "", nil, fmt.Errorf("could not allocate a unique metadata temporary file: %w", fs.ErrExist)
}
