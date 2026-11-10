package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"github.com/0xJacky/Nginx-UI/internal/nodedb/certshard"
)

// FileSHA256 returns the hex SHA-256 and the size of an existing regular file.
// It is the only place that opens a certificate file path, and it never returns
// the content.
func FileSHA256(path string) (string, int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s is not a regular file", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(digest.Sum(nil)), info.Size(), nil
}

// FillFileFingerprints returns a copy of files with the SHA-256 and size filled
// from the node filesystem whenever the recorded path is a readable regular
// file. An unreadable path keeps the empty fingerprint and is reported by the
// verification instead of failing the import.
func FillFileFingerprints(files []certshard.CertFile) []certshard.CertFile {
	out := make([]certshard.CertFile, len(files))
	for index, file := range files {
		out[index] = file
		digest, size, err := FileSHA256(file.Path)
		if err != nil {
			continue
		}
		out[index].SHA256 = digest
		out[index].Size = size
	}
	return out
}
