// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"
)

// legacyMetadataFile maps one legacy filename to its selected metadata field.
type legacyMetadataFile struct {
	name  string // accepted filename, compared using ASCII case folding
	field string // metadata property assigned from the file
}

// legacyMetadataFiles lists supported read-only text metadata files.
var legacyMetadataFiles = [...]legacyMetadataFile{
	{
		name:  "$PBOPREFIX$",
		field: PropertyPrefix,
	},
	{
		name:  "pboprefix.txt",
		field: PropertyPrefix,
	},
	{
		name:  "$prefix$",
		field: PropertyPrefix,
	},
	{
		name:  "$PBOVERSION$",
		field: PropertyVersion,
	},
	{
		name:  "pboversion.txt",
		field: PropertyVersion,
	},
	{
		name:  "$PBOPRODUCT$",
		field: PropertyProduct,
	},
	{
		name:  "pboproduct.txt",
		field: PropertyProduct,
	},
}

// readLegacyDirectoryMetadata combines compatible root-level text aliases.
func readLegacyDirectoryMetadata(
	root *os.Root,
	entries []os.DirEntry,
) (Metadata, bool, error) {
	var metadata Metadata

	found := false
	values := make(map[string]string, 3)
	valueFound := make(map[string]bool, 3)

	for _, candidate := range legacyMetadataFiles {
		for _, entry := range entries {
			if !asciiEqualFold(entry.Name(), candidate.name) {
				continue
			}

			data, err := readMetadataFile(root, entry.Name())
			if err != nil {
				return Metadata{}, false, err
			}

			value, err := parseLegacyMetadataText(data)
			if err != nil {
				return Metadata{}, false, fmt.Errorf("read %q: %w", entry.Name(), err)
			}

			found = true

			if valueFound[candidate.field] && values[candidate.field] != value {
				return Metadata{}, false, fmt.Errorf(
					"legacy files for %q disagree at %q: %w",
					candidate.field, entry.Name(), ErrMetadataConflict,
				)
			}

			valueFound[candidate.field] = true
			values[candidate.field] = value
		}
	}

	if value, ok := values[PropertyPrefix]; ok {
		metadata.Prefix = value
	}

	if value, ok := values[PropertyVersion]; ok {
		metadata.Version = value
	}

	if value, ok := values[PropertyProduct]; ok {
		metadata.Product = value
	}

	return metadata, found, nil
}

// parsePBOManagerMetadata reads only recognized headers from PBO Manager JSON.
func parsePBOManagerMetadata(data []byte) (Metadata, bool, error) {
	if !utf8.Valid(data) {
		return Metadata{}, false, fmt.Errorf("PBO Manager JSON is not valid UTF-8: %w", ErrInvalidMetadata)
	}

	var document map[string]json.RawMessage

	if err := json.Unmarshal(data, &document); err != nil {
		return Metadata{}, false, fmt.Errorf("decode PBO Manager JSON: %w: %w", ErrInvalidMetadata, err)
	}

	if document == nil {
		return Metadata{}, false, fmt.Errorf("PBO Manager JSON must be an object: %w", ErrInvalidMetadata)
	}

	headerData, ok := document["headers"]
	if !ok {
		return Metadata{}, false, nil
	}

	if bytes.Equal(bytes.TrimSpace(headerData), []byte("null")) {
		return Metadata{}, false, fmt.Errorf("PBO Manager headers must be an array: %w", ErrInvalidMetadata)
	}

	var headers []json.RawMessage

	if err := json.Unmarshal(headerData, &headers); err != nil || headers == nil {
		return Metadata{}, false, fmt.Errorf("PBO Manager headers must be an array: %w", ErrInvalidMetadata)
	}

	var state metadataAccumulator

	for index, headerData := range headers {
		var header map[string]json.RawMessage

		if err := json.Unmarshal(headerData, &header); err != nil || header == nil {
			return Metadata{}, false, fmt.Errorf(
				"PBO Manager header %d must be an object: %w", index, ErrInvalidMetadata,
			)
		}

		nameData, exists := header["name"]
		if !exists {
			return Metadata{}, false, fmt.Errorf(
				"PBO Manager header %d has no name: %w", index, ErrInvalidMetadata,
			)
		}

		name, err := decodeMetadataString(nameData)
		if err != nil {
			return Metadata{}, false, fmt.Errorf("PBO Manager header %d name: %w", index, err)
		}

		value := ""
		if valueData, exists := header["value"]; exists {
			value, err = decodeMetadataString(valueData)
			if err != nil {
				return Metadata{}, false, fmt.Errorf("PBO Manager header %d value: %w", index, err)
			}
		}

		state.add(name, value)
	}

	found := state.prefixSeen || state.versionSeen || state.productSeen || state.shadowingSeen
	if err := validateDirectoryMetadata(state.metadata); err != nil {
		return Metadata{}, false, err
	}

	return state.metadata, found, nil
}

// parseLegacyMetadataText returns one trimmed UTF-8 text value.
func parseLegacyMetadataText(data []byte) (string, error) {
	if !utf8.Valid(data) {
		return "", fmt.Errorf("legacy metadata is not valid UTF-8: %w", ErrInvalidMetadata)
	}

	if strings.HasPrefix(string(data), "\uFEFF") {
		data = data[len("\uFEFF"):]
	}

	value := strings.TrimSpace(string(data))
	if strings.ContainsAny(value, "\r\n") || strings.ContainsRune(value, '\x00') {
		return "", fmt.Errorf("legacy metadata must contain one line without NUL: %w", ErrInvalidMetadata)
	}

	return value, nil
}
