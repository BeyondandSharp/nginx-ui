package agentupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

// VerifyReleaseFile checks the local release binary against its manifest entry
// and returns the absolute path to upload. The size and the SHA-256 are
// recomputed from the file itself: the manifest is a local trust anchor, but a
// truncated or replaced file must be caught before it reaches the node.
func VerifyReleaseFile(dir string, release *Release) (string, error) {
	if release == nil {
		return "", errReleaseFileInvalid("", errors.New("the release entry is empty"))
	}
	path, err := resolveInside(dir, release.File)
	if err != nil {
		return "", errReleaseFileInvalid(release.File, err)
	}

	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errReleaseFileMissing(release.File, dir)
	}
	if err != nil {
		return "", errReleaseFileInvalid(release.File, err)
	}
	if !info.Mode().IsRegular() {
		return "", errReleaseFileInvalid(release.File, errors.New("the file is not a regular file"))
	}
	if info.Size() != release.Size {
		return "", errReleaseFileSize(release.File, info.Size(), release.Size)
	}

	digest, err := fileSHA256(path)
	if err != nil {
		return "", errReleaseFileInvalid(release.File, err)
	}
	if digest != release.SHA256 {
		return "", errReleaseFileDigest(release.File, digest, release.SHA256)
	}
	return path, nil
}

// Verify checks the release file of this catalog and returns its path.
func (c *Catalog) Verify(release *Release) (string, error) {
	if c == nil || release == nil {
		return "", errReleaseFileInvalid("", errors.New("the catalog or the release entry is empty"))
	}
	return VerifyReleaseFile(c.dir, release)
}

// fileSHA256 streams a file through SHA-256 without loading it into memory.
func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", fmt.Errorf("read the release file: %w", err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
