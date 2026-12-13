package backup

import (
	"errors"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/backup/filetree"
	"github.com/uozi-tech/cosy"
	"github.com/uozi-tech/cosy/logger"
)

// The filetree package holds the dependency-free filesystem primitives of the
// restore pipeline. The wrappers below keep the historical unexported API of
// this package, including its Cosy errors and log lines, so restore code and
// tests stay unchanged.

// zipExtractionPolicy mirrors filetree.Policy with the original field names.
type zipExtractionPolicy struct {
	absoluteSymlinkRewriteRoot string
	allowedAbsoluteLinkRoots   []string
}

func extractZipArchive(zipPath, destDir string) error {
	return extractZipArchiveWithPolicy(zipPath, destDir, zipExtractionPolicy{})
}

func extractNginxZipArchive(zipPath, destDir, configRoot, modulesRoot string) error {
	policy := zipExtractionPolicy{
		absoluteSymlinkRewriteRoot: configRoot,
	}
	if strings.TrimSpace(modulesRoot) != "" {
		policy.allowedAbsoluteLinkRoots = []string{modulesRoot}
	}
	return extractZipArchiveWithPolicy(zipPath, destDir, policy)
}

func extractZipArchiveWithPolicy(zipPath, destDir string, policy zipExtractionPolicy) error {
	return filetree.ExtractZipWithPolicy(zipPath, destDir, filetree.Policy{
		AbsoluteSymlinkRewriteRoot: policy.absoluteSymlinkRewriteRoot,
		AllowedAbsoluteLinkRoots:   policy.allowedAbsoluteLinkRoots,
	})
}

func replaceDirectory(candidate, destination string) error {
	return filetree.ReplaceDirectory(candidate, destination)
}

// appliedDirectoryReplacement wraps the filetree change so callers keep the
// historical unexported type and its Commit/Rollback methods.
type appliedDirectoryReplacement struct {
	applied filetree.AppliedChange
}

func (replacement *appliedDirectoryReplacement) Commit() error {
	if replacement == nil || replacement.applied == nil {
		return nil
	}
	return replacement.applied.Commit()
}

func (replacement *appliedDirectoryReplacement) Rollback() error {
	if replacement == nil || replacement.applied == nil {
		return nil
	}
	return replacement.applied.Rollback()
}

func applyDirectoryWithRollback(candidate, destination string) (*appliedDirectoryReplacement, error) {
	applied, err := filetree.ApplyDirectoryWithRollback(candidate, destination)
	if err != nil {
		return nil, err
	}
	return &appliedDirectoryReplacement{applied: applied}, nil
}

func isMountPoint(path string) bool {
	return filetree.IsMountPoint(path)
}

func isDeviceBusyError(err error) bool {
	return filetree.IsDeviceBusyError(err)
}

func cleanDirectoryPreservingStructure(dir string) error {
	logger.Infof("Cleaning directory: %s", dir)
	if err := filetree.CleanDirectoryPreservingStructure(dir); err != nil {
		return err
	}
	logger.Infof("Successfully cleaned directory: %s", dir)
	return nil
}

func removeOrClearPath(path string, isDir bool) error {
	return filetree.RemoveOrClearPath(path, isDir)
}

func unescapeOctal(s string) string {
	return filetree.UnescapeOctal(s)
}

func tryParseOctal(s string, i int) (byte, int) {
	return filetree.TryParseOctal(s, i)
}

func clearDirectoryContents(dir string) error {
	return filetree.ClearDirectoryContents(dir)
}

func copyDirectory(src, dst string) error {
	err := filetree.CopyDirectory(src, dst)
	if err == nil {
		return nil
	}
	if errors.Is(err, filetree.ErrNotDirectory) {
		return cosy.WrapErrorWithParams(ErrCopyNginxConfigDir, "%s is not a directory", src)
	}
	return err
}

func copyFile(src, dst string) error {
	return filetree.CopyFile(src, dst)
}

func syncDirectory(path string) error {
	return filetree.SyncDirectory(path)
}
