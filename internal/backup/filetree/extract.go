package filetree

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const maxArchiveSymlinkTargetSize = 16 * 1024

var (
	// ErrArchiveTooLarge reports that the uncompressed size of an archive
	// exceeds Policy.MaxTotalUncompressedBytes.
	ErrArchiveTooLarge = errors.New("archive exceeds the uncompressed size limit")
	// ErrArchiveTooManyEntries reports that an archive has more entries than
	// Policy.MaxEntries allows.
	ErrArchiveTooManyEntries = errors.New("archive exceeds the entry count limit")
)

// InvalidArchiveError reports an archive that cannot be extracted because its
// own structure is malformed or unsafe. Callers can use errors.As to tell it
// apart from an I/O failure while extracting a valid archive.
type InvalidArchiveError struct {
	Err error
}

func (e *InvalidArchiveError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap exposes the underlying validation error.
func (e *InvalidArchiveError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type zipEntryKind uint8

const (
	zipEntryDirectory zipEntryKind = iota
	zipEntryRegular
	zipEntrySymlink
)

// Policy controls how archive paths and symlink targets are validated while
// extracting an archive.
type Policy struct {
	// AbsoluteSymlinkRewriteRoot, when non-empty, rewrites absolute symlink
	// targets inside this root into targets relative to the link itself.
	AbsoluteSymlinkRewriteRoot string
	// AllowedAbsoluteLinkRoots lists roots whose absolute symlink targets are
	// kept verbatim instead of being rejected.
	AllowedAbsoluteLinkRoots []string
	// MaxTotalUncompressedBytes bounds the sum of the uncompressed sizes
	// declared by the archive entries. Zero disables the bound. The check runs
	// before anything is written to disk and covers excluded entries too, so
	// an exclusion cannot be used to bypass the zip-bomb guard.
	MaxTotalUncompressedBytes uint64
	// MaxEntries bounds the number of entries in the archive. Zero disables
	// the bound. Like the size bound it runs before extraction and covers
	// excluded entries.
	MaxEntries int
	// Exclude lists archive-relative, '/'-separated entry names to drop before
	// extraction. The names are compared exactly after normalisation, so a
	// missing name is not an error. Empty means nothing is excluded.
	Exclude []string
}

// ExtractReport describes the entries an extraction dropped.
type ExtractReport struct {
	// Excluded lists the normalised names of the entries Policy.Exclude
	// dropped, in archive order.
	Excluded []string
}

type preparedZipEntry struct {
	file       *zip.File
	name       string
	kind       zipEntryKind
	linkTarget string
}

// ExtractZip extracts zipPath into the empty directory destDir and rejects
// entries that would escape the extraction root.
func ExtractZip(zipPath, destDir string) error {
	return ExtractZipWithPolicy(zipPath, destDir, Policy{})
}

// ExtractNginxZip extracts an nginx configuration archive into destDir.
// Absolute symlink targets inside configRoot are rewritten to relative
// targets; absolute targets inside modulesRoot are preserved.
func ExtractNginxZip(zipPath, destDir, configRoot, modulesRoot string) error {
	policy := Policy{
		AbsoluteSymlinkRewriteRoot: configRoot,
	}
	if strings.TrimSpace(modulesRoot) != "" {
		policy.AllowedAbsoluteLinkRoots = []string{modulesRoot}
	}
	return ExtractZipWithPolicy(zipPath, destDir, policy)
}

// ExtractZipWithPolicy extracts zipPath into the empty directory destDir while
// applying the given symlink policy.
func ExtractZipWithPolicy(zipPath, destDir string, policy Policy) error {
	_, err := ExtractZipWithReport(zipPath, destDir, policy)
	return err
}

// ExtractZipWithReport is ExtractZipWithPolicy with a report of the entries
// that Policy.Exclude dropped. The size and entry-count bounds of the policy,
// like the exclusion list, are applied before anything is written to disk.
func ExtractZipWithReport(zipPath, destDir string, policy Policy) (ExtractReport, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return ExtractReport{}, &InvalidArchiveError{Err: fmt.Errorf("open zip %q: %w", zipPath, err)}
	}
	defer reader.Close()

	excludeSet, err := archiveExclusionSet(policy.Exclude)
	if err != nil {
		return ExtractReport{}, err
	}

	entries, report, err := prepareZipEntries(reader.File, policy, excludeSet)
	if err != nil {
		return ExtractReport{}, archivePreparationError(err)
	}

	if err := ensureEmptyDirectory(destDir); err != nil {
		return ExtractReport{}, err
	}

	root, err := os.OpenRoot(destDir)
	if err != nil {
		return ExtractReport{}, fmt.Errorf("open extraction root %q: %w", destDir, err)
	}
	defer root.Close()

	for _, entry := range entries {
		if entry.kind != zipEntryDirectory {
			continue
		}
		if err := root.MkdirAll(filepath.FromSlash(entry.name), directoryMode(entry.file.Mode())); err != nil {
			return ExtractReport{}, fmt.Errorf("create archive directory %q: %w", entry.name, err)
		}
	}

	for _, entry := range entries {
		if entry.kind != zipEntryRegular {
			continue
		}
		if err := extractRegularZipEntry(root, entry); err != nil {
			return ExtractReport{}, err
		}
	}

	// Symlinks are deliberately created last. No subsequent archive entry can
	// therefore redirect a file or directory write through a link.
	for _, entry := range entries {
		if entry.kind != zipEntrySymlink {
			continue
		}
		name := filepath.FromSlash(entry.name)
		if parent := filepath.Dir(name); parent != "." {
			if err := root.MkdirAll(parent, 0o755); err != nil {
				return ExtractReport{}, fmt.Errorf("create parent for archive symlink %q: %w", entry.name, err)
			}
		}
		if err := root.Symlink(entry.linkTarget, name); err != nil {
			return ExtractReport{}, fmt.Errorf("create archive symlink %q: %w", entry.name, err)
		}
	}

	if err := validateExtractedEntries(root, entries); err != nil {
		return ExtractReport{}, err
	}
	return report, nil
}

// archivePreparationError keeps the limit sentinels visible and marks every
// other preparation failure as an invalid archive.
func archivePreparationError(err error) error {
	if errors.Is(err, ErrArchiveTooLarge) || errors.Is(err, ErrArchiveTooManyEntries) {
		return err
	}
	return &InvalidArchiveError{Err: err}
}

// prepareZipEntries validates the archive structure, applies the policy
// bounds and returns the entries that must be extracted. It writes nothing.
func prepareZipEntries(files []*zip.File, policy Policy, excludeSet map[string]struct{}) ([]preparedZipEntry, ExtractReport, error) {
	report := ExtractReport{}
	if err := checkArchiveBudget(files, policy); err != nil {
		return nil, report, err
	}

	entries := make([]preparedZipEntry, 0, len(files))
	byName := make(map[string]zipEntryKind, len(files))
	excludedSeen := make(map[string]struct{})

	for _, file := range files {
		name, err := normalizeArchiveEntryName(file.Name)
		if err != nil {
			return nil, report, err
		}
		if _, drop := excludeSet[name]; drop {
			if _, seen := excludedSeen[name]; !seen {
				excludedSeen[name] = struct{}{}
				report.Excluded = append(report.Excluded, name)
			}
			continue
		}

		kind, err := classifyZipEntry(file)
		if err != nil {
			return nil, report, fmt.Errorf("archive entry %q: %w", file.Name, err)
		}
		if _, exists := byName[name]; exists {
			return nil, report, fmt.Errorf("duplicate archive entry %q", name)
		}
		byName[name] = kind

		entry := preparedZipEntry{file: file, name: name, kind: kind}
		if kind == zipEntrySymlink {
			target, err := readZipSymlinkTarget(file)
			if err != nil {
				return nil, report, err
			}
			entry.linkTarget, err = normalizeArchiveSymlinkTarget(name, target, policy)
			if err != nil {
				return nil, report, err
			}
		}
		entries = append(entries, entry)
	}

	for name, kind := range byName {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if parentKind, exists := byName[parent]; exists && parentKind != zipEntryDirectory {
				return nil, report, fmt.Errorf("archive entry %q has non-directory ancestor %q", name, parent)
			}
		}
		if kind == zipEntryDirectory {
			continue
		}
		prefix := name + "/"
		for other := range byName {
			if strings.HasPrefix(other, prefix) {
				return nil, report, fmt.Errorf("archive entry %q conflicts with child entry %q", name, other)
			}
		}
	}

	sort.SliceStable(entries, func(i, j int) bool {
		leftDepth := strings.Count(entries[i].name, "/")
		rightDepth := strings.Count(entries[j].name, "/")
		if leftDepth != rightDepth {
			return leftDepth < rightDepth
		}
		return entries[i].name < entries[j].name
	})
	return entries, report, nil
}

// checkArchiveBudget enforces the declared size and entry-count bounds before
// any entry is decompressed.
func checkArchiveBudget(files []*zip.File, policy Policy) error {
	if policy.MaxEntries > 0 && len(files) > policy.MaxEntries {
		return fmt.Errorf("%w: archive has %d entries, limit is %d",
			ErrArchiveTooManyEntries, len(files), policy.MaxEntries)
	}
	if policy.MaxTotalUncompressedBytes == 0 {
		return nil
	}
	var total uint64
	for _, file := range files {
		size := file.UncompressedSize64
		if size > policy.MaxTotalUncompressedBytes-total {
			return fmt.Errorf("%w: archive expands to more than %d bytes",
				ErrArchiveTooLarge, policy.MaxTotalUncompressedBytes)
		}
		total += size
	}
	return nil
}

// archiveExclusionSet normalises the exclude list. The names must already be
// archive-relative; an invalid name is a caller error, not an invalid archive.
func archiveExclusionSet(excludes []string) (map[string]struct{}, error) {
	if len(excludes) == 0 {
		return nil, nil
	}
	set := make(map[string]struct{}, len(excludes))
	for _, raw := range excludes {
		for _, segment := range strings.Split(raw, "/") {
			if segment == "" || segment == "." || segment == ".." {
				return nil, fmt.Errorf("invalid exclude path %q: path contains an invalid segment", raw)
			}
		}
		name, err := normalizeArchiveEntryName(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid exclude path %q: %w", raw, err)
		}
		set[name] = struct{}{}
	}
	return set, nil
}

func normalizeArchiveEntryName(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("invalid empty or NUL-containing archive path")
	}
	normalized, ok := normalizeArchiveEntryNameSyntax(raw)
	if !ok {
		return "", fmt.Errorf("archive path %q contains a platform-dependent separator", raw)
	}
	raw = normalized
	if path.IsAbs(raw) || strings.HasPrefix(raw, "//") || hasWindowsVolumePrefix(raw) {
		return "", fmt.Errorf("archive path %q is absolute", raw)
	}

	clean := path.Clean(strings.TrimSuffix(raw, "/"))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("archive path %q escapes the extraction root", raw)
	}
	return clean, nil
}

func classifyZipEntry(file *zip.File) (zipEntryKind, error) {
	mode := file.Mode()
	if mode&os.ModeSymlink != 0 {
		if strings.HasSuffix(file.Name, "/") {
			return 0, fmt.Errorf("symlink is marked as a directory")
		}
		return zipEntrySymlink, nil
	}
	if file.FileInfo().IsDir() || strings.HasSuffix(file.Name, "/") {
		return zipEntryDirectory, nil
	}
	if mode&os.ModeType != 0 && !mode.IsRegular() {
		return 0, fmt.Errorf("unsupported special file mode %s", mode.String())
	}
	return zipEntryRegular, nil
}

func readZipSymlinkTarget(file *zip.File) (string, error) {
	if file.UncompressedSize64 > maxArchiveSymlinkTargetSize {
		return "", fmt.Errorf("archive symlink %q target is too large", file.Name)
	}
	source, err := file.Open()
	if err != nil {
		return "", fmt.Errorf("open archive symlink %q: %w", file.Name, err)
	}
	defer source.Close()

	target, err := io.ReadAll(io.LimitReader(source, maxArchiveSymlinkTargetSize+1))
	if err != nil {
		return "", fmt.Errorf("read archive symlink %q: %w", file.Name, err)
	}
	if len(target) > maxArchiveSymlinkTargetSize {
		return "", fmt.Errorf("archive symlink %q target is too large", file.Name)
	}
	return string(target), nil
}

func normalizeArchiveSymlinkTarget(entryName, rawTarget string, policy Policy) (string, error) {
	if rawTarget == "" || strings.ContainsRune(rawTarget, '\x00') {
		return "", fmt.Errorf("archive symlink %q has an invalid target", entryName)
	}
	normalizedTarget, ok := normalizeArchiveSymlinkTargetSyntax(rawTarget)
	if !ok {
		return "", fmt.Errorf("archive symlink %q has a platform-dependent target %q", entryName, rawTarget)
	}
	rawTarget = normalizedTarget

	if filepath.IsAbs(rawTarget) || path.IsAbs(rawTarget) {
		cleanTarget := filepath.Clean(rawTarget)
		if policy.AbsoluteSymlinkRewriteRoot != "" && isPathWithin(cleanTarget, policy.AbsoluteSymlinkRewriteRoot) {
			relativeToRoot, err := filepath.Rel(filepath.Clean(policy.AbsoluteSymlinkRewriteRoot), cleanTarget)
			if err != nil {
				return "", fmt.Errorf("resolve archive symlink %q target: %w", entryName, err)
			}
			return relativeArchiveSymlinkTarget(entryName, filepath.ToSlash(relativeToRoot))
		}
		for _, allowedRoot := range policy.AllowedAbsoluteLinkRoots {
			if allowedRoot != "" && isPathWithin(cleanTarget, allowedRoot) {
				return cleanTarget, nil
			}
		}
		return "", fmt.Errorf("archive symlink %q points outside allowed roots: %q", entryName, rawTarget)
	}

	return normalizeRelativeArchiveSymlinkTarget(entryName, rawTarget)
}

func normalizeRelativeArchiveSymlinkTarget(entryName, rawTarget string) (string, error) {
	cleanTarget := path.Clean(rawTarget)
	resolved := path.Clean(path.Join(path.Dir(entryName), cleanTarget))
	if resolved == "." || resolved == ".." || strings.HasPrefix(resolved, "../") {
		return "", fmt.Errorf("archive symlink %q escapes the extraction root: %q", entryName, rawTarget)
	}

	return relativeArchiveSymlinkTarget(entryName, resolved)
}

func relativeArchiveSymlinkTarget(entryName, targetWithinRoot string) (string, error) {
	relativeTarget, err := filepath.Rel(
		filepath.FromSlash(path.Dir(entryName)),
		filepath.FromSlash(targetWithinRoot),
	)
	if err != nil {
		return "", fmt.Errorf("normalize archive symlink %q target: %w", entryName, err)
	}
	if relativeTarget == "." {
		return "", fmt.Errorf("archive symlink %q creates a self-referential target", entryName)
	}
	return relativeTarget, nil
}

func hasWindowsVolumePrefix(value string) bool {
	return len(value) >= 2 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) && value[1] == ':'
}

func isPathWithin(candidate, root string) bool {
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(candidate))
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative))
}

func ensureEmptyDirectory(directory string) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create extraction directory %q: %w", directory, err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("read extraction directory %q: %w", directory, err)
	}
	if len(entries) != 0 {
		return fmt.Errorf("extraction directory %q is not empty", directory)
	}
	return nil
}

func extractRegularZipEntry(root *os.Root, entry preparedZipEntry) error {
	name := filepath.FromSlash(entry.name)
	parent := filepath.Dir(name)
	if parent != "." {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("create parent for archive entry %q: %w", entry.name, err)
		}
	}

	destination, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, extractFileMode(entry.file.Mode()))
	if err != nil {
		return fmt.Errorf("create archive entry %q: %w", entry.name, err)
	}

	source, err := entry.file.Open()
	if err != nil {
		_ = destination.Close()
		return fmt.Errorf("open archive entry %q: %w", entry.name, err)
	}

	_, copyErr := io.Copy(destination, source)
	closeSourceErr := source.Close()
	closeDestinationErr := destination.Close()
	if copyErr != nil {
		return fmt.Errorf("copy archive entry %q: %w", entry.name, copyErr)
	}
	if closeSourceErr != nil {
		return fmt.Errorf("close archive entry %q: %w", entry.name, closeSourceErr)
	}
	if closeDestinationErr != nil {
		return fmt.Errorf("close extracted entry %q: %w", entry.name, closeDestinationErr)
	}
	return nil
}

func validateExtractedEntries(root *os.Root, entries []preparedZipEntry) error {
	for _, entry := range entries {
		info, err := root.Lstat(filepath.FromSlash(entry.name))
		if err != nil {
			return fmt.Errorf("validate extracted entry %q: %w", entry.name, err)
		}
		switch entry.kind {
		case zipEntryDirectory:
			if !info.IsDir() {
				return fmt.Errorf("extracted entry %q is not a directory", entry.name)
			}
		case zipEntryRegular:
			if !info.Mode().IsRegular() {
				return fmt.Errorf("extracted entry %q is not a regular file", entry.name)
			}
		case zipEntrySymlink:
			if info.Mode()&os.ModeSymlink == 0 {
				return fmt.Errorf("extracted entry %q is not a symlink", entry.name)
			}
			target, err := root.Readlink(filepath.FromSlash(entry.name))
			if err != nil {
				return fmt.Errorf("read extracted symlink %q: %w", entry.name, err)
			}
			if target != entry.linkTarget {
				return fmt.Errorf("extracted symlink %q target changed", entry.name)
			}
		}
	}
	return nil
}

func directoryMode(mode os.FileMode) os.FileMode {
	if permission := mode.Perm(); permission != 0 {
		return permission
	}
	return 0o755
}

func regularFileMode(mode os.FileMode) os.FileMode {
	if permission := mode.Perm(); permission != 0 {
		return permission
	}
	return 0o644
}

// windowsArchiveEntryNameSyntax converts native Windows separators in an
// archive entry name to the slash form the archive policy validates.
func windowsArchiveEntryNameSyntax(raw string) string {
	return strings.ReplaceAll(raw, `\`, "/")
}

// windowsSymlinkTargetSyntax converts native Windows separators in an archive
// symlink target to the slash form the archive policy validates. Windows
// drive-letter targets are rejected like Unix rejects backslashes.
func windowsSymlinkTargetSyntax(rawTarget string) (string, bool) {
	if hasWindowsVolumePrefix(rawTarget) {
		return "", false
	}
	return strings.ReplaceAll(rawTarget, `\`, "/"), true
}

// windowsExtractFileMode returns the permission bits used to create an
// extracted regular file on Windows. Windows has no Unix permission bits and
// maps a missing owner-write bit to the read-only attribute, so the write bit
// is always set to keep restored configuration files editable.
func windowsExtractFileMode(mode os.FileMode) os.FileMode {
	permission := mode.Perm()
	if permission == 0 {
		permission = 0o644
	}
	return permission | 0o200
}
