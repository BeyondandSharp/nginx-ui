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
		if err := os.Rename(candidate, destination); err != nil {
			return nil, err
		}
		if err := SyncDirectory(parent); err != nil {
			_ = os.RemoveAll(destination)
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

	if err := os.Rename(destination, rollbackPath); err != nil {
		if IsDeviceBusyError(err) {
			_ = os.RemoveAll(rollbackDir)
			return applyMountedDirectoryWithRollback(candidate, destination)
		}
		_ = os.RemoveAll(rollbackDir)
		return nil, err
	}
	if err := os.Rename(candidate, destination); err != nil {
		rollbackErr := os.Rename(rollbackPath, destination)
		_ = os.RemoveAll(rollbackDir)
		if rollbackErr != nil {
			return nil, errors.Join(err, rollbackErr)
		}
		return nil, err
	}
	if err := SyncDirectory(parent); err != nil {
		rollbackErr := os.RemoveAll(destination)
		if rollbackErr == nil {
			rollbackErr = os.Rename(rollbackPath, destination)
		}
		_ = os.RemoveAll(rollbackDir)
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
		_ = os.RemoveAll(rollbackRoot)
		return nil, fmt.Errorf("snapshot mounted Nginx directory: %w", err)
	}
	if err := CleanDirectoryPreservingStructure(destination); err != nil {
		_ = os.RemoveAll(rollbackRoot)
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
			_ = os.RemoveAll(rollbackRoot)
			return nil, errors.Join(applyErr, fmt.Errorf("rollback mounted Nginx directory: %w", rollbackErr))
		}
		_ = os.RemoveAll(rollbackRoot)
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
		err = os.RemoveAll(replacement.destination)
		if err == nil && replacement.hadOriginal {
			err = os.Rename(replacement.rollbackPath, replacement.destination)
		}
	}
	cleanupErr := os.RemoveAll(replacement.rollbackDir)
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
		err = os.RemoveAll(replacement.rollbackDir)
	}
	replacement.destination = ""
	return err
}

// SyncDirectory flushes a directory's metadata to stable storage.
func SyncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
