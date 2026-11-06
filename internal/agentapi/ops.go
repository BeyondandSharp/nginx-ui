package agentapi

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// File operation types accepted by POST /agent/v1/apply.
const (
	OpWrite   = "write"
	OpDelete  = "delete"
	OpMkdir   = "mkdir"
	OpRename  = "rename"
	OpSymlink = "symlink"
	OpRemove  = "remove"
)

// Limits keep a single request bounded. The controller applies the same limits
// before sending, so a request that exceeds them is a bug, not operator input.
const (
	MaxOps               = 1000
	MaxFileContentBytes  = 16 << 20
	MaxApplyContentBytes = 64 << 20
	MaxPathLength        = 4096
)

// FileOp is one primitive operation in an apply plan. A single shape keeps the
// wire format stable and lets the runtime core validate every operation before
// touching the file system.
type FileOp struct {
	Type           string `json:"type"`
	Path           string `json:"path,omitempty"`
	Target         string `json:"target,omitempty"`
	From           string `json:"from,omitempty"`
	To             string `json:"to,omitempty"`
	Content        string `json:"content,omitempty"`
	Encoding       string `json:"encoding,omitempty"`
	Mode           string `json:"mode,omitempty"`
	MissingOK      bool   `json:"missing_ok,omitempty"`
	ExpectedSHA256 string `json:"expected_sha256,omitempty"`
	Replace        bool   `json:"replace,omitempty"`
	UID            int    `json:"uid,omitempty"`
	GID            int    `json:"gid,omitempty"`
	Atime          int64  `json:"atime,omitempty"`
	Mtime          int64  `json:"mtime,omitempty"`
}

// DecodeContent returns the raw bytes of a write operation.
func (op FileOp) DecodeContent() ([]byte, error) {
	switch op.Encoding {
	case "", "utf8":
		return []byte(op.Content), nil
	case "base64":
		decoded, err := base64.StdEncoding.DecodeString(op.Content)
		if err != nil {
			return nil, fmt.Errorf("decode base64 content: %w", err)
		}
		return decoded, nil
	default:
		return nil, fmt.Errorf("unsupported content encoding %q", op.Encoding)
	}
}

// ModeBits parses the octal file mode, defaulting to 0644 for writes and 0755
// for directories when the caller did not set one.
func (op FileOp) ModeBits() (os.FileMode, error) {
	raw := strings.TrimSpace(op.Mode)
	if raw == "" {
		if op.Type == OpMkdir {
			return 0o755, nil
		}
		return 0o644, nil
	}
	raw = strings.TrimPrefix(raw, "0o")
	raw = strings.TrimPrefix(raw, "0")
	if raw == "" {
		raw = "0"
	}
	value, err := strconv.ParseUint(raw, 8, 32)
	if err != nil || value > 0o777 {
		return 0, fmt.Errorf("invalid file mode %q", op.Mode)
	}
	return os.FileMode(value), nil
}

// TouchedPaths returns every path the operation may modify. The runtime core
// validates each one against its allowlist before applying anything.
func (op FileOp) TouchedPaths() []string {
	switch op.Type {
	case OpRename:
		return []string{op.From, op.To}
	case OpWrite, OpDelete, OpMkdir, OpSymlink, OpRemove:
		return []string{op.Path}
	default:
		return nil
	}
}

// Validate checks the structural contract of an apply request. Path allowlists
// are intentionally not checked here: they belong to the runtime core, which
// knows the configured roots.
func (r *ApplyRequest) Validate() error {
	if r == nil {
		return errors.New("apply request is required")
	}
	if len(r.Ops) > MaxOps {
		return fmt.Errorf("apply request has %d operations, limit is %d", len(r.Ops), MaxOps)
	}
	if len(r.Ops) == 0 && !r.Nginx.Test && !r.Nginx.Reload {
		return errors.New("apply request has no operations and no nginx action")
	}

	var total int64
	for i := range r.Ops {
		if err := r.Ops[i].Validate(); err != nil {
			return fmt.Errorf("operation %d: %w", i, err)
		}
		if r.Ops[i].Type == OpWrite {
			content, err := r.Ops[i].DecodeContent()
			if err != nil {
				return fmt.Errorf("operation %d: %w", i, err)
			}
			total += int64(len(content))
			if total > MaxApplyContentBytes {
				return fmt.Errorf("apply content exceeds %d bytes", MaxApplyContentBytes)
			}
		}
	}
	return nil
}

// Validate checks one operation.
func (op *FileOp) Validate() error {
	if op == nil {
		return errors.New("operation is required")
	}

	switch op.Type {
	case OpWrite:
		if err := validateAbsolutePath(op.Path); err != nil {
			return err
		}
		content, err := op.DecodeContent()
		if err != nil {
			return err
		}
		if len(content) > MaxFileContentBytes {
			return fmt.Errorf("file content exceeds %d bytes", MaxFileContentBytes)
		}
		if _, err := op.ModeBits(); err != nil {
			return err
		}
		if op.ExpectedSHA256 != "" {
			if _, err := hex.DecodeString(op.ExpectedSHA256); err != nil || len(op.ExpectedSHA256) != sha256.Size*2 {
				return errors.New("invalid expected sha256")
			}
		}
	case OpDelete, OpRemove:
		return validateAbsolutePath(op.Path)
	case OpMkdir:
		if err := validateAbsolutePath(op.Path); err != nil {
			return err
		}
		if _, err := op.ModeBits(); err != nil {
			return err
		}
	case OpRename:
		if err := validateAbsolutePath(op.From); err != nil {
			return fmt.Errorf("from: %w", err)
		}
		if err := validateAbsolutePath(op.To); err != nil {
			return fmt.Errorf("to: %w", err)
		}
	case OpSymlink:
		if err := validateAbsolutePath(op.Path); err != nil {
			return err
		}
		if strings.TrimSpace(op.Target) == "" {
			return errors.New("symlink target is required")
		}
		if strings.ContainsRune(op.Target, 0) {
			return errors.New("symlink target contains a NUL byte")
		}
		if len(op.Target) > MaxPathLength {
			return errors.New("symlink target is too long")
		}
	default:
		return fmt.Errorf("unsupported operation type %q", op.Type)
	}
	return nil
}

// FileSHA256 returns the hexadecimal SHA-256 of content, matching the value
// used by ExpectedSHA256 and the apply journal.
func FileSHA256(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func validateAbsolutePath(path string) error {
	if path == "" {
		return errors.New("path is required")
	}
	if strings.ContainsRune(path, 0) {
		return errors.New("path contains a NUL byte")
	}
	if len(path) > MaxPathLength {
		return errors.New("path is too long")
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("path %q must be absolute", path)
	}
	return nil
}
