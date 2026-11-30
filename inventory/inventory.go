// SPDX-License-Identifier: MIT
// SPDX-FileCopyrightText: 2026 WoozyMasta
// Source: https://github.com/woozymasta/pbo

// Package inventory catalogs PBO and EBO files on disk and groups them by virtual prefix.
package inventory

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/woozymasta/pbo"
)

// Diagnostic codes describe incomplete scan results.
const (
	// DiagnosticReadDirectory reports an unreadable directory below the scan root.
	DiagnosticReadDirectory = "read-directory"
	// DiagnosticReadLink reports an unreadable target when following a link.
	DiagnosticReadLink = "read-link"
	// DiagnosticReadArchive reports an archive that could not be opened or inspected.
	DiagnosticReadArchive = "read-archive"
	// DiagnosticMissingPrefix reports a missing or empty archive prefix.
	DiagnosticMissingPrefix = "missing-prefix"
	// DiagnosticInvalidPrefix reports a prefix that cannot be represented as a relative virtual path.
	DiagnosticInvalidPrefix = "invalid-prefix"
)

const (
	// OriginGame identifies an archive classified as game content by the caller.
	OriginGame ArchiveOrigin = "game"
	// OriginMod identifies an archive classified as mod content by the caller.
	OriginMod ArchiveOrigin = "mod"
)

const (
	// KindPBO identifies a file discovered with the .pbo extension.
	KindPBO ArchiveKind = "pbo"
	// KindEBO identifies a file discovered with the .ebo extension.
	KindEBO ArchiveKind = "ebo"
)

// ArchiveOrigin is a caller-provided classification. The zero value is unknown.
type ArchiveOrigin string

// ArchiveKind records the on-disk extension. A zero value is treated as PBO in reports.
type ArchiveKind string

// Options controls traversal and header resource limits.
type Options struct {
	// SkipDirPatterns matches directory names with case-insensitive path.Match patterns.
	// The rules apply to descendants of the supplied root.
	SkipDirPatterns []string

	// Limits controls header parsing. Zero uses the standard PBO limits.
	Limits pbo.ReaderLimits

	// FollowLinks includes symlinks and junctions, including targets outside the supplied root.
	// Each physical directory and archive is visited through its first accepted path.
	FollowLinks bool

	// IncludeEBO inventories .ebo files through the same header-only reader as .pbo files.
	IncludeEBO bool

	// IncludeTrailerDigest parses archive tables to report a structural SHA1 trailer candidate.
	// It does not verify the digest and does not read payload contents.
	IncludeTrailerDigest bool
}

// Catalog contains the results of one metadata-only scan.
type Catalog struct {
	// Root is the absolute scan directory.
	Root string `json:"root" yaml:"root"`

	// Archives lists discovered archives in relative-path order, including files with unreadable headers.
	Archives []Archive `json:"archives" yaml:"archives"`

	// Diagnostics reports omissions and metadata issues encountered during traversal.
	Diagnostics []Diagnostic `json:"diagnostics,omitempty" yaml:"diagnostics,omitempty"`
}

// Archive describes one physical archive and its selected header properties.
type Archive struct {
	// Path is the absolute host path of the archive.
	Path string `json:"path" yaml:"path"`

	// RelativePath is the slash-separated path from the scanned root.
	RelativePath string `json:"relative_path" yaml:"relative_path"`

	// Prefix is the slash-separated virtual path, or empty when unavailable.
	Prefix string `json:"prefix,omitempty" yaml:"prefix,omitempty"`

	// Version is the opaque version label from the header.
	Version string `json:"version,omitempty" yaml:"version,omitempty"`

	// Product is the descriptive product label from the header.
	Product string `json:"product,omitempty" yaml:"product,omitempty"`

	// Source is the caller-supplied catalog label when this archive is added to a tree.
	Source string `json:"source,omitempty" yaml:"source,omitempty"`

	// Kind identifies the archive's filename extension.
	Kind ArchiveKind `json:"kind,omitempty" yaml:"kind,omitempty"`

	// Origin is the optional caller-supplied game or mod classification.
	Origin ArchiveOrigin `json:"origin,omitempty" yaml:"origin,omitempty"`

	// TrailerSHA1 is the structural trailer candidate in lowercase hexadecimal form.
	TrailerSHA1 string `json:"trailer_sha1,omitempty" yaml:"trailer_sha1,omitempty"`

	// SizeBytes is the physical archive size, including its header and any trailer.
	SizeBytes int64 `json:"size_bytes" yaml:"size_bytes"`

	// FSShadowing reports an explicit fsShadowing=1 property.
	FSShadowing bool `json:"fs_shadowing" yaml:"fs_shadowing"`
}

// Diagnostic reports a scan issue associated with one path.
type Diagnostic struct {
	// Path is the slash-separated path from the scanned root.
	Path string `json:"path" yaml:"path"`

	// Code identifies the failed operation or missing data.
	Code string `json:"code" yaml:"code"`

	// Message describes the issue for display.
	Message string `json:"message" yaml:"message"`
}

// scanner owns traversal state for one scan.
type scanner struct {
	ctx         context.Context                // checked between filesystem operations
	open        func(string) (*os.File, error) // opens a path relative to catalog.Root
	catalog     Catalog                        // accumulated results
	directories []fs.FileInfo                  // visited directory identities when following links
	archives    []fs.FileInfo                  // accepted archive identities when following links
	opts        Options                        // validated traversal and parsing policy
}

// Scan inventories regular .pbo files and optionally .ebo files under an explicit directory.
// An unreadable root, invalid option or canceled context returns an error.
// Failures below the root are recorded in the catalog.
func Scan(ctx context.Context, root string, opts Options) (Catalog, error) {
	if ctx == nil {
		return Catalog{}, fmt.Errorf("scan PBO inventory: %w: nil context", fs.ErrInvalid)
	}

	if err := ctx.Err(); err != nil {
		return Catalog{}, err
	}

	patterns, err := compileDirPatterns(opts.SkipDirPatterns)
	if err != nil {
		return Catalog{}, err
	}

	opts.SkipDirPatterns = patterns

	if root == "" {
		return Catalog{}, fmt.Errorf("scan PBO inventory: %w: empty root", fs.ErrInvalid)
	}

	absolute, err := filepath.Abs(root)
	if err != nil {
		return Catalog{}, fmt.Errorf("resolve PBO inventory root %q: %w", root, err)
	}

	state := scanner{
		ctx:     ctx,
		opts:    opts,
		catalog: Catalog{Root: absolute, Archives: make([]Archive, 0)},
	}
	if opts.FollowLinks {
		state.open = func(relative string) (*os.File, error) {
			// #nosec G304 // The caller explicitly allows reading link targets outside the root.
			return os.Open(filepath.Join(absolute, relative))
		}
	} else {
		// An explicitly selected root may itself be a symlink or junction.
		// Stat follows that root; the confined walk still skips nested links.
		info, err := os.Stat(absolute)
		if err != nil {
			return Catalog{}, fmt.Errorf("stat PBO inventory root %q: %w", absolute, err)
		}

		if !info.IsDir() {
			return Catalog{}, fmt.Errorf(
				"open PBO inventory root %q: %w: expected a directory",
				absolute, fs.ErrInvalid,
			)
		}

		directory, err := os.OpenRoot(absolute)
		if err != nil {
			return Catalog{}, fmt.Errorf("open PBO inventory root %q: %w", absolute, err)
		}

		defer func() { _ = directory.Close() }()

		state.open = directory.Open
	}

	if err := state.walk("."); err != nil {
		return Catalog{}, fmt.Errorf("scan PBO inventory root %q: %w", absolute, err)
	}

	slices.SortFunc(state.catalog.Archives, func(left, right Archive) int {
		return cmp.Compare(left.RelativePath, right.RelativePath)
	})

	return state.catalog, nil
}

// walk visits one directory in name order and collects archive rows.
func (state *scanner) walk(relative string) error {
	if err := state.ctx.Err(); err != nil {
		return err
	}

	entries, err := state.readDirectory(relative)
	if err != nil {
		return err
	}

	slices.SortFunc(entries, func(left, right fs.DirEntry) int {
		return cmp.Compare(left.Name(), right.Name())
	})

	for _, entry := range entries {
		if err := state.ctx.Err(); err != nil {
			return err
		}

		name := filepath.Join(relative, entry.Name())
		mode := entry.Type()

		if state.opts.FollowLinks && mode&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			mode, err = state.linkTargetMode(name, mode)
			if err != nil {
				state.report(name, DiagnosticReadLink, err.Error())

				continue
			}
		}

		switch {
		case mode.IsDir():
			if state.skipDirectory(entry.Name()) {
				continue
			}

			if err := state.walk(name); err != nil {
				if contextErr := state.ctx.Err(); contextErr != nil {
					return contextErr
				}

				state.report(name, DiagnosticReadDirectory, err.Error())
			}

		case mode.IsRegular():
			if kind := scanArchiveKind(entry.Name(), state.opts.IncludeEBO); kind != "" {
				state.readArchive(name, kind)
			}
		}
	}

	return state.ctx.Err()
}

// readDirectory closes the directory before traversal moves to its descendants.
func (state *scanner) readDirectory(relative string) ([]fs.DirEntry, error) {
	file, err := state.open(relative)
	if err != nil {
		return nil, fmt.Errorf("open directory: %w", err)
	}

	defer func() { _ = file.Close() }()

	if state.opts.FollowLinks {
		info, err := file.Stat()
		if err != nil {
			return nil, fmt.Errorf("stat directory: %w", err)
		}

		if alreadyVisited(state.directories, info) {
			return nil, nil
		}

		state.directories = append(state.directories, info)
	}

	entries, err := file.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	return entries, nil
}

// linkTargetMode follows a symlink or a junction recognized by the Go runtime.
func (state *scanner) linkTargetMode(relative string, mode fs.FileMode) (fs.FileMode, error) {
	name := filepath.Join(state.catalog.Root, relative)
	if mode&fs.ModeIrregular != 0 {
		// Windows junctions are irregular entries.
		// Readlink distinguishes them from other irregular files
		// without treating every reparse point as a link.
		_, err := os.Readlink(name)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return mode, nil
		}

		if err != nil {
			return mode, err
		}
	}

	info, err := os.Stat(name)
	if err != nil {
		return mode, fmt.Errorf("stat link target: %w", err)
	}

	return info.Mode().Type(), nil
}

// readArchive records physical metadata even if its header cannot be read.
func (state *scanner) readArchive(relative string, kind ArchiveKind) {
	file, err := state.open(relative)
	if err != nil {
		state.report(relative, DiagnosticReadArchive, err.Error())

		return
	}

	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		state.report(relative, DiagnosticReadArchive, err.Error())

		return
	}

	if !info.Mode().IsRegular() {
		state.report(relative, DiagnosticReadArchive, "archive is not a regular file")

		return
	}

	if state.opts.FollowLinks {
		if alreadyVisited(state.archives, info) {
			return
		}

		state.archives = append(state.archives, info)
	}

	archive := Archive{
		Path:         filepath.Join(state.catalog.Root, relative),
		RelativePath: filepath.ToSlash(relative),
		Kind:         kind,
		SizeBytes:    info.Size(),
	}

	metadata, err := pbo.ReadMetadataFromReaderAt(file, info.Size(), state.opts.Limits)
	if err != nil {
		state.report(relative, DiagnosticReadArchive, err.Error())
	} else {
		archive.Version = metadata.Version
		archive.Product = metadata.Product
		archive.FSShadowing = metadata.FSShadowing
		archive.Prefix = state.archivePrefix(relative, metadata.Prefix)
	}

	if state.opts.IncludeTrailerDigest && kind == KindPBO {
		reader, err := pbo.NewReaderFromReaderAtWithOptions(
			file,
			info.Size(),
			pbo.ReaderOptions{Limits: state.opts.Limits},
		)
		if err != nil {
			state.report(relative, DiagnosticReadArchive, err.Error())
		} else if digest, ok := reader.SHA1TrailerCandidate(); ok {
			archive.TrailerSHA1 = hex.EncodeToString(digest[:])
		}

		if reader != nil {
			_ = reader.Close()
		}
	}

	state.catalog.Archives = append(state.catalog.Archives, archive)
}

// scanArchiveKind selects extensions enabled by the scan policy.
func scanArchiveKind(name string, includeEBO bool) ArchiveKind {
	extension := filepath.Ext(name)
	switch {
	case strings.EqualFold(extension, ".pbo"):
		return KindPBO

	case includeEBO && strings.EqualFold(extension, ".ebo"):
		return KindEBO

	default:
		return ""
	}
}

// archivePrefix validates the authored path before any normalization can erase invalid segments.
func (state *scanner) archivePrefix(relative, prefix string) string {
	if prefix == "" {
		state.report(
			relative,
			DiagnosticMissingPrefix,
			"archive has no nonempty prefix",
		)

		return ""
	}

	if !validPrefix(prefix) {
		state.report(
			relative,
			DiagnosticInvalidPrefix,
			"archive prefix must be a nonempty relative virtual path",
		)

		return ""
	}

	return pbo.NormalizePath(prefix)
}

// skipDirectory matches the encountered directory name with the configured patterns.
func (state *scanner) skipDirectory(name string) bool {
	name = strings.ToLower(name)
	for _, pattern := range state.opts.SkipDirPatterns {
		if matched, _ := path.Match(pattern, name); matched {
			return true
		}
	}

	return false
}

// report associates a nonfatal issue with its path within the scan root.
func (state *scanner) report(relative, code, message string) {
	state.catalog.Diagnostics = append(state.catalog.Diagnostics, Diagnostic{
		Path:    filepath.ToSlash(relative),
		Code:    code,
		Message: message,
	})
}

// compileDirPatterns validates and folds a private copy of the basename patterns.
func compileDirPatterns(patterns []string) ([]string, error) {
	folded := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		if pattern == "" || strings.ContainsRune(pattern, '/') {
			return nil, fmt.Errorf(
				"directory pattern %q: %w: expected a name pattern",
				pattern, fs.ErrInvalid,
			)
		}

		pattern = strings.ToLower(pattern)
		if _, err := path.Match(pattern, ""); err != nil {
			return nil, fmt.Errorf("directory pattern %q: %w", pattern, err)
		}

		folded = append(folded, pattern)
	}

	return folded, nil
}

// alreadyVisited tests filesystem identity to avoid link cycles and duplicate results.
func alreadyVisited(visited []fs.FileInfo, info fs.FileInfo) bool {
	return slices.ContainsFunc(visited, func(previous fs.FileInfo) bool {
		return os.SameFile(previous, info)
	})
}
