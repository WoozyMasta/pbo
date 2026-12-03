// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

package pbo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// extractCopyBufferSize defines per-worker buffer size for file copy during extraction.
const extractCopyBufferSize = 64 * 1024

// extractWorkItem stores one selected entry with prepared output relative paths.
type extractWorkItem struct {
	relPath string
	relDir  string
	entry   EntryInfo
}

// Extract writes selected entries from the PBO to dstDir.
//
// Extraction is parallelized by MaxWorkers.
// Colliding output paths are rejected before entry writes begin.
// Compressed output is staged until decoding and checksum validation succeed.
//
// Full extraction writes the selected header properties to .pbo.json
// after all entries succeed; set SkipMetadata to disable this behavior.
// If writing .pbo.json fails, already extracted files are left in place.
//
// By default extraction is fail-fast;
// set ContinueOnError to keep processing and return the first encountered error at the end.
func (r *Reader) Extract(ctx context.Context, dstDir string, opts ExtractOptions) error {
	if r == nil || r.ra == nil {
		return ErrNilReader
	}

	r.mu.Lock()

	closed := r.closed
	r.mu.Unlock()

	if closed {
		return ErrClosed
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	entries := r.entries
	if opts.Entries != nil {
		entries = opts.Entries
	}

	writeMetadata := opts.Entries == nil && !opts.SkipMetadata

	if len(entries) == 0 && !writeMetadata {
		return nil
	}

	if !opts.RawNames {
		sanitizedEntries, sanitizeErr := SanitizeEntries(entries)
		if sanitizeErr != nil {
			return sanitizeErr
		}

		entries = sanitizedEntries
	}

	fileMode := opts.FileMode
	if fileMode == "" {
		fileMode = ExtractFileModeAuto
	}

	if writeMetadata {
		switch fileMode {
		case ExtractFileModeAuto, ExtractFileModeOverwriteSmart, ExtractFileModeTruncate,
			ExtractFileModeCreateOnly:

		default:
			return fmt.Errorf("unknown extract file mode %q", fileMode)
		}
	}

	dstRootAbs, err := filepath.Abs(dstDir)
	if err != nil {
		return fmt.Errorf("resolve output dir: %w", err)
	}

	if err := os.MkdirAll(dstRootAbs, 0o750); err != nil {
		return fmt.Errorf("create output dir: %w", err)
	}

	root, err := os.OpenRoot(dstRootAbs)
	if err != nil {
		return fmt.Errorf("open output root: %w", err)
	}

	defer func() { _ = root.Close() }()

	workItems, err := prepareExtractWorkItems(entries)
	if err != nil {
		return err
	}

	var metadataData []byte

	if writeMetadata {
		if err := validateMetadataOutputPaths(workItems); err != nil {
			return err
		}

		metadataData, err = marshalDirectoryMetadata(r.Metadata())
		if err != nil {
			return err
		}

		if err := validateMetadataDestination(root, fileMode == ExtractFileModeCreateOnly); err != nil {
			return err
		}
	}

	if len(workItems) == 0 {
		if !writeMetadata {
			return nil
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		return publishDirectoryMetadataToRoot(root, metadataData, fileMode == ExtractFileModeCreateOnly)
	}

	workers := extractWorkerCount(opts.MaxWorkers, len(workItems))
	if err := prepareExtractDirs(root, workItems); err != nil {
		return err
	}

	taskBufferSize := max(workers*2, 1)
	taskCh := make(chan extractWorkItem, taskBufferSize)
	ctx, cancel := context.WithCancel(ctx)

	defer cancel()

	var (
		firstErr     error
		firstErrOnce sync.Once
	)

	storeFirstErr := func(err error) {
		if err == nil {
			return
		}

		firstErrOnce.Do(func() {
			firstErr = err
		})
	}

	var wg sync.WaitGroup

	for range workers {
		wg.Go(func() {
			copyBuf := make([]byte, extractCopyBufferSize)
			for task := range taskCh {
				err := r.extractPreparedEntry(ctx, root, dstRootAbs, task, fileMode, copyBuf, opts.OnEntryDone)
				if err == nil {
					continue
				}

				storeFirstErr(err)

				if !opts.ContinueOnError {
					cancel()

					return
				}
			}
		})
	}

enqueueLoop:
	for _, task := range workItems {
		select {
		case <-ctx.Done():
			break enqueueLoop

		case taskCh <- task:
		}
	}

	close(taskCh)
	wg.Wait()

	if firstErr != nil {
		return firstErr
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if writeMetadata {
		return publishDirectoryMetadataToRoot(root, metadataData, fileMode == ExtractFileModeCreateOnly)
	}

	return nil
}

// validateMetadataOutputPaths reserves the root metadata filename for full extraction.
func validateMetadataOutputPaths(workItems []extractWorkItem) error {
	for _, item := range workItems {
		name := filepath.ToSlash(item.relPath)
		if len(name) < len(directoryMetadataFile) ||
			!asciiEqualFold(name[:len(directoryMetadataFile)], directoryMetadataFile) {
			continue
		}

		if len(name) == len(directoryMetadataFile) || name[len(directoryMetadataFile)] == '/' {
			return fmt.Errorf(
				"entry path %q conflicts with reserved metadata file %q: %w",
				item.entry.Path, directoryMetadataFile, ErrDuplicateEntryPath,
			)
		}
	}

	return nil
}

// extractWorkerCount bounds requested concurrency by the number of work items.
func extractWorkerCount(requested int, workItemCount int) int {
	if workItemCount <= 0 {
		return 0
	}

	if requested <= 0 {
		requested = runtime.GOMAXPROCS(0)
	}

	if requested < 1 {
		requested = 1
	}

	if requested > workItemCount {
		requested = workItemCount
	}

	return requested
}

// prepareExtractWorkItems validates selected entries and prepares relative fs paths.
func prepareExtractWorkItems(entries []EntryInfo) ([]extractWorkItem, error) {
	workItems := make([]extractWorkItem, 0, len(entries))
	// Track files and implicit directories using one case-folded path map.
	pathKinds := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if strings.TrimSpace(entry.Path) == "" {
			continue
		}

		normalizedPath, err := normalizeExtractEntryPath(entry.Path)
		if err != nil {
			return nil, fmt.Errorf("normalize entry path %s: %w", entry.Path, err)
		}

		relPath, err := filepath.Localize(normalizedPath)
		if err != nil {
			return nil, fmt.Errorf("localize entry path %s: %w: %w", entry.Path, ErrInvalidExtractPath, err)
		}

		if !filepath.IsLocal(relPath) {
			return nil, fmt.Errorf("entry path %s: %w", entry.Path, ErrExtractPathOutsideRoot)
		}

		collisionKey := strings.ToLower(filepath.ToSlash(relPath))
		if isFile, exists := pathKinds[collisionKey]; exists {
			if isFile {
				return nil, fmt.Errorf(
					"entry path %q resolves to a duplicate output path: %w",
					entry.Path, ErrDuplicateEntryPath,
				)
			}

			return nil, fmt.Errorf(
				"entry path %q conflicts with an entry directory: %w",
				entry.Path, ErrDuplicateEntryPath,
			)
		}

		parts := strings.Split(collisionKey, "/")
		parentKey := ""

		for _, part := range parts[:len(parts)-1] {
			if parentKey == "" {
				parentKey = part
			} else {
				parentKey += "/" + part
			}

			if isFile, exists := pathKinds[parentKey]; exists && isFile {
				return nil, fmt.Errorf(
					"entry path %q is nested under a file entry: %w",
					entry.Path, ErrDuplicateEntryPath,
				)
			}

			pathKinds[parentKey] = false
		}

		pathKinds[collisionKey] = true

		relDir := filepath.Dir(relPath)
		if relDir == "." || relDir == "" {
			relDir = ""
		}

		workItems = append(workItems, extractWorkItem{
			entry:   entry,
			relPath: relPath,
			relDir:  relDir,
		})
	}

	return workItems, nil
}

// prepareExtractDirs creates all unique parent directories needed by work items.
func prepareExtractDirs(root *os.Root, workItems []extractWorkItem) error {
	seen := make(map[string]struct{}, len(workItems))
	for _, task := range workItems {
		if task.relDir == "" {
			continue
		}

		if _, exists := seen[task.relDir]; exists {
			continue
		}

		seen[task.relDir] = struct{}{}
		if err := root.MkdirAll(task.relDir, 0o750); err != nil {
			return fmt.Errorf("create output directory %s: %w", task.relDir, err)
		}
	}

	return nil
}

// extractPreparedEntry writes one prepared work item to destination root.
func (r *Reader) extractPreparedEntry(
	ctx context.Context,
	root *os.Root,
	dstRootAbs string,
	task extractWorkItem,
	fileMode ExtractFileMode,
	copyBuf []byte,
	onEntryDone func(entry EntryInfo, written int64, outputPath string),
) error {
	select {
	case <-ctx.Done():
		return ctx.Err()

	default:
	}

	if task.entry.IsCompressed() {
		if task.entry.DataSize <= uint32(maxBufferedCompressedCopySize) &&
			task.entry.OriginalSize <= uint32(maxBufferedCompressedCopySize) {
			return r.extractBufferedCompressedPreparedEntry(ctx, root, dstRootAbs, task, fileMode, onEntryDone)
		}

		return r.extractCompressedPreparedEntry(ctx, root, dstRootAbs, task, fileMode, copyBuf, onEntryDone)
	}

	outPath := filepath.Join(dstRootAbs, task.relPath)

	expectedSize := int64(task.entry.DataSize)
	if task.entry.OriginalSize > 0 {
		expectedSize = int64(task.entry.OriginalSize)
	}

	file, needsTruncate, err := openExtractFile(root, task.relPath, fileMode, expectedSize)
	if err != nil {
		return fmt.Errorf("open %s: %w", task.entry.Path, err)
	}

	written, copyErr := r.copyEntryPayloadTo(&task.entry, file, copyBuf)
	if copyErr == nil && needsTruncate {
		if truncErr := file.Truncate(written); truncErr != nil {
			_ = file.Close()

			return fmt.Errorf("truncate %s: %w", task.entry.Path, truncErr)
		}
	}

	closeErr := file.Close()

	if copyErr != nil {
		return fmt.Errorf("write %s: %w", task.entry.Path, copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close %s: %w", task.entry.Path, closeErr)
	}

	if onEntryDone != nil {
		onEntryDone(task.entry, written, outPath)
	}

	return nil
}

// extractBufferedCompressedPreparedEntry validates a small LZSS entry before opening its output.
func (r *Reader) extractBufferedCompressedPreparedEntry(
	ctx context.Context,
	root *os.Root,
	dstRootAbs string,
	task extractWorkItem,
	fileMode ExtractFileMode,
	onEntryDone func(entry EntryInfo, written int64, outputPath string),
) error {
	var decoded bytes.Buffer

	written, err := r.copyEntryPayloadTo(&task.entry, &decoded, nil)
	if err != nil {
		return fmt.Errorf("decode entry: %w", err)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()

	default:
	}

	file, needsTruncate, err := openExtractFile(root, task.relPath, fileMode, written)
	if err != nil {
		return fmt.Errorf("open %s: %w", task.entry.Path, err)
	}

	counter := &entryOutputCounter{Writer: writerOnly{file}}
	writeErr := writePayloadBytes(counter, decoded.Bytes())

	if writeErr == nil && needsTruncate {
		writeErr = file.Truncate(counter.written)
	}

	closeErr := file.Close()

	if writeErr != nil {
		return fmt.Errorf("write %s: %w", task.entry.Path, writeErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close %s: %w", task.entry.Path, closeErr)
	}

	if onEntryDone != nil {
		onEntryDone(task.entry, counter.written, filepath.Join(dstRootAbs, task.relPath))
	}

	return nil
}

// extractCompressedPreparedEntry stages decoded bytes until the LZSS checksum succeeds.
func (r *Reader) extractCompressedPreparedEntry(
	ctx context.Context,
	root *os.Root,
	dstRootAbs string,
	task extractWorkItem,
	fileMode ExtractFileMode,
	copyBuf []byte,
	onEntryDone func(entry EntryInfo, written int64, outputPath string),
) error {
	stagePath, stage, err := openExtractStageFile(root, task.relDir)
	if err != nil {
		return fmt.Errorf("stage %s: %w", task.entry.Path, err)
	}

	defer func() { _ = root.Remove(stagePath) }()

	written, copyErr := r.copyEntryPayloadTo(&task.entry, stage, copyBuf)
	closeErr := stage.Close()

	if copyErr != nil {
		return fmt.Errorf("decode entry: %w", copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close staged %s: %w", task.entry.Path, closeErr)
	}

	select {
	case <-ctx.Done():
		return ctx.Err()

	default:
	}

	outPath := filepath.Join(dstRootAbs, task.relPath)
	if commitStagedExtract(root, stagePath, task.relPath, fileMode) {
		if onEntryDone != nil {
			onEntryDone(task.entry, written, outPath)
		}

		return nil
	}

	staged, err := root.Open(stagePath)
	if err != nil {
		return fmt.Errorf("open staged %s: %w", task.entry.Path, err)
	}

	defer func() { _ = staged.Close() }()

	file, needsTruncate, err := openExtractFile(root, task.relPath, fileMode, written)
	if err != nil {
		return fmt.Errorf("open %s: %w", task.entry.Path, err)
	}

	copied, copyErr := io.CopyBuffer(writerOnly{file}, readerOnly{staged}, copyBuf)
	if copyErr == nil && copied != written {
		copyErr = io.ErrUnexpectedEOF
	}

	if copyErr == nil && needsTruncate {
		copyErr = file.Truncate(copied)
	}

	closeErr = file.Close()

	if copyErr != nil {
		return fmt.Errorf("write %s: %w", task.entry.Path, copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close %s: %w", task.entry.Path, closeErr)
	}

	if onEntryDone != nil {
		onEntryDone(task.entry, written, outPath)
	}

	return nil
}

// commitStagedExtract atomically installs a staged file when the destination is absent.
func commitStagedExtract(root *os.Root, stagePath, outputPath string, fileMode ExtractFileMode) bool {
	if _, err := root.Lstat(outputPath); !errors.Is(err, os.ErrNotExist) {
		return false
	}

	switch fileMode {
	case ExtractFileModeCreateOnly:
		return root.Link(stagePath, outputPath) == nil

	case ExtractFileModeAuto, ExtractFileModeOverwriteSmart, ExtractFileModeTruncate:
		return root.Rename(stagePath, outputPath) == nil

	default:
		return false
	}
}

// openExtractStageFile creates a unique temporary file inside the destination root.
func openExtractStageFile(root *os.Root, relDir string) (string, *os.File, error) {
	var suffix [16]byte

	for range 8 {
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", nil, err
		}

		name := ".pbo-extract-" + hex.EncodeToString(suffix[:]) + ".tmp"
		path := name

		if relDir != "" {
			path = filepath.Join(relDir, name)
		}

		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return path, file, nil
		}

		if !errors.Is(err, os.ErrExist) {
			return "", nil, err
		}
	}

	return "", nil, fmt.Errorf("could not allocate a unique staging path: %w", os.ErrExist)
}

// openExtractFile opens output path according to selected extract file mode.
func openExtractFile(root *os.Root, path string, mode ExtractFileMode, expectedSize int64) (*os.File, bool, error) {
	switch mode {
	case ExtractFileModeAuto:
		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return file, false, nil
		}

		if !errors.Is(err, os.ErrExist) {
			return nil, false, err
		}

		file, truncErr := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)

		return file, false, truncErr

	case ExtractFileModeOverwriteSmart:
		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return nil, false, err
		}

		info, err := file.Stat()
		if err != nil {
			_ = file.Close()

			return nil, false, err
		}

		needsTruncate := info.Size() > expectedSize

		return file, needsTruncate, nil

	case ExtractFileModeTruncate:
		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)

		return file, false, err

	case ExtractFileModeCreateOnly:
		file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)

		return file, false, err

	default:
		return nil, false, fmt.Errorf("unknown extract file mode %q", mode)
	}
}

// normalizeExtractEntryPath normalizes entry path and rejects absolute/traversal inputs.
func normalizeExtractEntryPath(entryPath string) (string, error) {
	raw := strings.TrimSpace(entryPath)
	if raw == "" {
		return "", ErrInvalidExtractPath
	}

	if strings.ContainsRune(raw, 0) {
		return "", ErrInvalidExtractPath
	}

	if strings.HasPrefix(raw, `/`) || strings.HasPrefix(raw, `\`) {
		return "", ErrInvalidExtractPath
	}

	raw = strings.ReplaceAll(raw, `\`, `/`)
	if hasWindowsAbsDrivePrefix(raw) {
		return "", ErrInvalidExtractPath
	}

	parts := strings.Split(raw, `/`)
	cleanParts := make([]string, 0, len(parts))

	for _, part := range parts {
		switch part {
		case "", ".":
			continue

		case "..":
			return "", ErrInvalidExtractPath

		default:
			cleanParts = append(cleanParts, part)
		}
	}

	if len(cleanParts) == 0 {
		return "", ErrInvalidExtractPath
	}

	return strings.Join(cleanParts, `/`), nil
}

// hasWindowsAbsDrivePrefix reports whether path starts with drive-root prefix like C:/.
func hasWindowsAbsDrivePrefix(path string) bool {
	if len(path) < 3 {
		return false
	}

	return isASCIIAlpha(path[0]) && path[1] == ':' && path[2] == '/'
}

// isASCIIAlpha reports whether byte is ASCII latin letter.
func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
