package filetree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// AppliedChange is a completed filesystem change that keeps a rollback
// snapshot until it is committed or rolled back.
type AppliedChange interface {
	// Commit discards the rollback snapshot.
	Commit() error
	// Rollback restores the state from before the change.
	Rollback() error
}

// ReplaceDirectory replaces destination with candidate and commits the change
// immediately, discarding the rollback snapshot.
func ReplaceDirectory(candidate, destination string) error {
	applied, err := ApplyDirectoryWithRollback(candidate, destination)
	if err != nil {
		return err
	}
	return applied.Commit()
}

// ApplyDirectoryWithRollback replaces destination with candidate while keeping
// a rollback snapshot. The caller must Commit or Rollback the returned change.
// Mounted destinations are cleared and refilled instead of being renamed.
func ApplyDirectoryWithRollback(candidate, destination string) (AppliedChange, error) {
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}

	if _, err := os.Lstat(destination); os.IsNotExist(err) {
		if err := renamePath(candidate, destination); err != nil {
			return nil, err
		}
		if err := SyncDirectory(parent); err != nil {
			_ = removeAllPath(destination)
			return nil, err
		}
		return &appliedDirectoryReplacement{destination: destination}, nil
	} else if err != nil {
		return nil, err
	}

	if IsMountPoint(destination) {
		return applyMountedDirectoryWithRollback(candidate, destination)
	}

	rollbackDir, err := os.MkdirTemp(parent, ".nginx-ui-nginx-rollback-*")
	if err != nil {
		return nil, err
	}
	rollbackPath := filepath.Join(rollbackDir, "original")

	if err := renamePath(destination, rollbackPath); err != nil {
		if IsDeviceBusyError(err) {
			_ = removeAllPath(rollbackDir)
			return applyMountedDirectoryWithRollback(candidate, destination)
		}
		_ = removeAllPath(rollbackDir)
		return nil, err
	}
	if err := renamePath(candidate, destination); err != nil {
		rollbackErr := renamePath(rollbackPath, destination)
		_ = removeAllPath(rollbackDir)
		if rollbackErr != nil {
			return nil, errors.Join(err, rollbackErr)
		}
		return nil, err
	}
	if err := SyncDirectory(parent); err != nil {
		rollbackErr := removeAllPath(destination)
		if rollbackErr == nil {
			rollbackErr = renamePath(rollbackPath, destination)
		}
		_ = removeAllPath(rollbackDir)
		if rollbackErr != nil {
			return nil, errors.Join(err, rollbackErr)
		}
		return nil, err
	}
	return &appliedDirectoryReplacement{
		destination:  destination,
		rollbackDir:  rollbackDir,
		rollbackPath: rollbackPath,
		hadOriginal:  true,
	}, nil
}

func applyMountedDirectoryWithRollback(candidate, destination string) (*appliedDirectoryReplacement, error) {
	parent := filepath.Dir(destination)
	rollbackRoot, err := os.MkdirTemp(parent, ".nginx-ui-nginx-mounted-rollback-*")
	if err != nil {
		return nil, err
	}
	rollbackPath := filepath.Join(rollbackRoot, "original")

	if err := CopyDirectory(destination, rollbackPath); err != nil {
		_ = removeAllPath(rollbackRoot)
		return nil, fmt.Errorf("snapshot mounted Nginx directory: %w", err)
	}
	if err := CleanDirectoryPreservingStructure(destination); err != nil {
		_ = removeAllPath(rollbackRoot)
		return nil, fmt.Errorf("clear mounted Nginx directory: %w", err)
	}
	if err := CopyDirectory(candidate, destination); err == nil {
		return &appliedDirectoryReplacement{
			destination:  destination,
			rollbackDir:  rollbackRoot,
			rollbackPath: rollbackPath,
			mounted:      true,
			hadOriginal:  true,
		}, nil
	} else {
		applyErr := err
		rollbackErr := CleanDirectoryPreservingStructure(destination)
		if rollbackErr == nil {
			rollbackErr = CopyDirectory(rollbackPath, destination)
		}
		if rollbackErr != nil {
			_ = removeAllPath(rollbackRoot)
			return nil, errors.Join(applyErr, fmt.Errorf("rollback mounted Nginx directory: %w", rollbackErr))
		}
		_ = removeAllPath(rollbackRoot)
		return nil, applyErr
	}
}

type appliedDirectoryReplacement struct {
	destination  string
	rollbackDir  string
	rollbackPath string
	mounted      bool
	hadOriginal  bool
}

func (replacement *appliedDirectoryReplacement) Rollback() error {
	if replacement == nil || replacement.destination == "" {
		return nil
	}
	var err error
	if replacement.mounted {
		err = CleanDirectoryPreservingStructure(replacement.destination)
		if err == nil {
			err = CopyDirectory(replacement.rollbackPath, replacement.destination)
		}
	} else {
		err = removeAllPath(replacement.destination)
		if err == nil && replacement.hadOriginal {
			err = renamePath(replacement.rollbackPath, replacement.destination)
		}
	}
	cleanupErr := removeAllPath(replacement.rollbackDir)
	replacement.destination = ""
	if err != nil && cleanupErr != nil {
		return errors.Join(err, cleanupErr)
	}
	if err != nil {
		return err
	}
	return cleanupErr
}

func (replacement *appliedDirectoryReplacement) Commit() error {
	if replacement == nil || replacement.destination == "" {
		return nil
	}
	var err error
	if replacement.rollbackDir != "" {
		err = removeAllPath(replacement.rollbackDir)
	}
	replacement.destination = ""
	return err
}

// SyncDirectory flushes a directory's metadata to stable storage. It is a
// no-op on Windows, where syncing a directory handle is not supported.
func SyncDirectory(path string) error {
	return syncDirectory(path)
}
