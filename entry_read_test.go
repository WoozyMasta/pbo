// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"path/filepath"
	"testing"
)

// TestReadEntry_MatchesStreamingForRawCompressedAndEmpty compares memory and streaming reads across entry types.
func TestReadEntry_MatchesStreamingForRawCompressedAndEmpty(t *testing.T) {
	t.Parallel()

	compressed := bytes.Repeat([]byte("full-memory-read-compressed-payload"), 2048)
	openBytes := func(data []byte) func() (io.ReadCloser, error) {
		return func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}
	inputs := []Input{
		{
			Path:     "raw.bin",
			Open:     openBytes([]byte("raw payload")),
			SizeHint: int64(len("raw payload")),
		},
		{
			Path:     "compressed.bin",
			Open:     openBytes(compressed),
			SizeHint: int64(len(compressed)),
		},
		{Path: "empty.bin", Open: openBytes(nil)},
	}
	path := filepath.Join(t.TempDir(), "read-entry.pbo")

	if _, err := PackFile(context.Background(), path, inputs, PackOptions{
		Compress:        true,
		CompressRules:   includeRules("compressed.bin"),
		MinCompressSize: 1,
	}); err != nil {
		t.Fatalf("PackFile: %v", err)
	}

	for _, name := range []string{"raw.bin", "compressed.bin", "empty.bin"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, err := Open(path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}

			defer func() { _ = r.Close() }()

			stream, err := r.OpenEntry(name)
			if err != nil {
				t.Fatalf("OpenEntry: %v", err)
			}

			packedStream, err := r.OpenPackedEntryInfo(*r.findEntryByName(name))
			if err != nil {
				t.Fatalf("OpenPackedEntryInfo: %v", err)
			}

			packed, err := io.ReadAll(packedStream)
			_ = packedStream.Close()

			if err != nil {
				t.Fatalf("read packed stream: %v", err)
			}

			var copiedPacked bytes.Buffer

			if _, err := r.CopyPackedEntryInfoTo(*r.findEntryByName(name), &copiedPacked); err != nil {
				t.Fatalf("CopyPackedEntryInfoTo: %v", err)
			}

			if !bytes.Equal(packed, copiedPacked.Bytes()) {
				t.Fatalf("packed stream differs from copy: got %d bytes, want %d", len(packed), copiedPacked.Len())
			}

			packedPrefix := make([]byte, len(packed)+1)

			prefixSize, err := r.ReadPackedEntryInfoPrefix(*r.findEntryByName(name), packedPrefix)
			if err != nil {
				t.Fatalf("ReadPackedEntryInfoPrefix: %v", err)
			}

			if prefixSize != len(packed) || !bytes.Equal(packedPrefix[:prefixSize], packed) {
				t.Fatalf("packed prefix = %d bytes, want %d matching bytes", prefixSize, len(packed))
			}

			shortPrefix := make([]byte, min(3, len(packed)))

			shortSize, err := r.ReadPackedEntryInfoPrefix(*r.findEntryByName(name), shortPrefix)
			if err != nil {
				t.Fatalf("ReadPackedEntryInfoPrefix short buffer: %v", err)
			}

			if shortSize != len(shortPrefix) || !bytes.Equal(shortPrefix, packed[:shortSize]) {
				t.Fatalf("short packed prefix = %d bytes, want %d matching bytes", shortSize, len(shortPrefix))
			}

			want, err := io.ReadAll(stream)
			_ = stream.Close()

			if err != nil {
				t.Fatalf("read stream: %v", err)
			}

			got, err := r.ReadEntry(name)
			if err != nil {
				t.Fatalf("ReadEntry: %v", err)
			}

			if !bytes.Equal(got, want) {
				t.Fatalf("ReadEntry differs from stream: got %d bytes, want %d", len(got), len(want))
			}

			var copied bytes.Buffer

			written, err := r.CopyEntryTo(name, &copied, nil)
			if err != nil {
				t.Fatalf("CopyEntryTo: %v", err)
			}

			if written != int64(copied.Len()) {
				t.Fatalf("CopyEntryTo reported %d bytes, wrote %d", written, copied.Len())
			}

			if !bytes.Equal(copied.Bytes(), want) {
				t.Fatalf("CopyEntryTo differs from stream: got %d bytes, want %d", copied.Len(), len(want))
			}
		})
	}
}

// TestCheckedUint32ToInt verifies conversion succeeds in range and rejects values that overflow int.
func TestCheckedUint32ToInt(t *testing.T) {
	t.Parallel()

	for _, value := range []uint32{0, 1, math.MaxInt32, math.MaxUint32} {
		got, err := checkedUint32ToInt(value)
		if uint64(value) > uint64(math.MaxInt) {
			if !errors.Is(err, ErrSizeOverflow) {
				t.Errorf("checkedUint32ToInt(%d) error=%v, want ErrSizeOverflow", value, err)
			}

			continue
		}

		if err != nil {
			t.Errorf("checkedUint32ToInt(%d): %v", value, err)

			continue
		}

		if got != int(value) {
			t.Errorf("checkedUint32ToInt(%d)=%d, want %d", value, got, int(value))
		}
	}
}
