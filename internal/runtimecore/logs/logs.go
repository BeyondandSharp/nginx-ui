// Package logs provides bounded, allowlisted log file access for the minimal
// agent. It deliberately owns its small tail loop instead of importing the
// controller's log indexing stack.
package logs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/pathutil"
)

const (
	// DefaultMaxBytes bounds one page read.
	DefaultMaxBytes = 2 << 20
	// DefaultMaxLines bounds one page read.
	DefaultMaxLines = 2000
	// MaxLineBytes bounds a single line accepted by the reader.
	MaxLineBytes = 64 << 10
	// DefaultPoll is how often a followed file is checked for new data.
	DefaultPoll = 250 * time.Millisecond
)

var (
	ErrPathNotAllowed = errors.New("log path is outside the allowed directories")
	ErrNotRegularFile = errors.New("log path is not a regular file")
)

// Reader reads log files below a fixed set of directories.
type Reader struct {
	dirs     []string
	maxBytes int64
}

// New creates a reader. An empty dirs list rejects every path.
func New(dirs []string) *Reader {
	return &Reader{dirs: cleanDirs(dirs), maxBytes: DefaultMaxBytes}
}

// SetMaxBytes overrides the per-read byte limit. Non-positive values keep the
// default.
func (r *Reader) SetMaxBytes(limit int64) {
	if limit > 0 {
		r.maxBytes = limit
	}
}

// Read returns at most limit lines starting at byte offset. It also returns the
// offset to continue from and the current file size.
func (r *Reader) Read(path string, offset int64, limit int) (lines []string, next int64, size int64, err error) {
	if limit <= 0 || limit > DefaultMaxLines {
		limit = DefaultMaxLines
	}
	file, info, err := r.open(path)
	if err != nil {
		return nil, 0, 0, err
	}
	defer file.Close()

	size = info.Size()
	if offset < 0 {
		offset = 0
	}
	if offset > size {
		offset = size
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, size, fmt.Errorf("seek log: %w", err)
	}

	reader := bufio.NewReaderSize(file, 64<<10)
	var consumed int64
	lines = make([]string, 0, limit)
	for len(lines) < limit && consumed < r.maxBytes {
		line, readErr := readLineBounded(reader)
		if len(line) > 0 {
			if consumed+int64(len(line)) > r.maxBytes {
				break
			}
			consumed += int64(len(line))
			lines = append(lines, strings.TrimRight(string(line), "\r\n"))
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return lines, offset + consumed, size, readErr
		}
	}
	return lines, offset + consumed, size, nil
}

// Tail streams data appended to path. When follow is false it returns after the
// current end of file. The writer is flushed after every chunk when it supports
// http.Flusher.
func (r *Reader) Tail(ctx context.Context, path string, writer io.Writer, follow bool) error {
	file, _, err := r.open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return fmt.Errorf("seek log end: %w", err)
	}

	buffer := make([]byte, 32<<10)
	poll := time.NewTicker(DefaultPoll)
	defer poll.Stop()
	var lastSize int64
	if info, err := file.Stat(); err == nil {
		lastSize = info.Size()
	}

	for {
		n, readErr := file.Read(buffer)
		if n > 0 {
			if _, err := writer.Write(buffer[:n]); err != nil {
				return err
			}
			flush(writer)
			lastSize += int64(n)
		}
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if !follow {
			return nil
		}
		if errors.Is(readErr, io.EOF) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-poll.C:
			}
			// A rotated or truncated file must be reopened instead of waiting
			// forever on the old descriptor.
			if info, statErr := os.Stat(path); statErr == nil && info.Size() < lastSize {
				_ = file.Close()
				file, _, err = r.open(path)
				if err != nil {
					return err
				}
				lastSize = 0
			}
		}
	}
}

func (r *Reader) open(path string) (*os.File, os.FileInfo, error) {
	if err := r.check(path); err != nil {
		return nil, nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, ErrNotRegularFile
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return file, info, nil
}

func (r *Reader) check(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%w: path must be absolute", ErrPathNotAllowed)
	}
	for _, dir := range r.dirs {
		if pathutil.IsUnderDirectory(path, dir) {
			return nil
		}
	}
	return ErrPathNotAllowed
}

func readLineBounded(reader *bufio.Reader) ([]byte, error) {
	line, err := reader.ReadBytes('\n')
	if len(line) > MaxLineBytes {
		return line[:MaxLineBytes], nil
	}
	return line, err
}

func flush(writer io.Writer) {
	if flusher, ok := writer.(interface{ Flush() }); ok {
		flusher.Flush()
	}
}

func cleanDirs(dirs []string) []string {
	seen := make(map[string]struct{}, len(dirs))
	out := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		dir = filepath.Clean(dir)
		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		out = append(out, dir)
	}
	return out
}
