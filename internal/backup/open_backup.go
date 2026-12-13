package backup

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/0xJacky/Nginx-UI/internal/nginx"
	"github.com/uozi-tech/cosy"
	"gopkg.in/ini.v1"
)

var (
	ErrOpenBackupWorkDir  = e.New(4531, "Failed to prepare the backup work directory: {0}")
	ErrOpenBackupConfig   = e.New(4532, "Failed to read the backup Nginx UI configuration: {0}")
	ErrOpenBackupDatabase = e.New(4533, "Failed to locate the backup database: {0}")
)

// OpenedBackup is a decrypted, extracted backup that nothing has applied yet.
// All paths live below the work directory passed to OpenBackup.
type OpenedBackup struct {
	TrustLevel   ManifestTrust
	NginxUIZip   string // Decrypted plain nginx-ui.zip
	NginxZip     string // Decrypted plain nginx.zip
	NginxUIDir   string // Extracted nginx-ui directory
	NginxDir     string // Extracted nginx directory
	DatabasePath string // The .db named by the backup's app.ini
	Cleanup      func() // Removes every temporary directory of this backup
}

// OpenBackup extracts the outer archive into workDir, verifies the manifest,
// decrypts and unpacks both inner archives. It applies nothing: the
// controller's own nginx configuration, app.ini and database are never
// touched, so the result is safe to inspect before an operator confirms a
// restore.
//
// workDir is the scratch directory of this backup. It must be empty or absent,
// and it is removed as a whole by Cleanup. Every error path removes it too, so
// a failed call leaves no partially usable result behind.
func OpenBackup(backupPath string, aesKey, aesIv []byte, workDir string) (OpenedBackup, error) {
	if strings.TrimSpace(workDir) == "" {
		return OpenedBackup{}, cosy.WrapErrorWithParams(ErrOpenBackupWorkDir, "the work directory is empty")
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return OpenedBackup{}, cosy.WrapErrorWithParams(ErrOpenBackupWorkDir, err.Error())
	}
	cleanup := func() {
		_ = os.RemoveAll(workDir)
	}
	fail := func(cause error) (OpenedBackup, error) {
		cleanup()
		return OpenedBackup{}, cause
	}

	if err := extractZipArchive(backupPath, workDir); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrExtractArchive, err.Error()))
	}

	trustLevel, err := verifyBackupManifest(workDir, aesKey)
	if err != nil {
		return fail(err)
	}

	nginxUIZipPath := filepath.Join(workDir, NginxUIZipName)
	nginxZipPath := filepath.Join(workDir, NginxZipName)
	nginxUIDir := filepath.Join(workDir, NginxUIDir)
	nginxDir := filepath.Join(workDir, NginxDir)

	if err := decryptFile(nginxUIZipPath, aesKey, aesIv); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrDecryptNginxUIDir, err.Error()))
	}
	if err := os.MkdirAll(nginxUIDir, 0o755); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrCreateDir, err.Error()))
	}
	if err := extractZipArchive(nginxUIZipPath, nginxUIDir); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrExtractArchive, err.Error()))
	}

	databasePath, err := backupDatabasePath(nginxUIDir)
	if err != nil {
		return fail(err)
	}
	// Symlinks of the source instance are absolute paths under its own nginx
	// configuration root. The backup app.ini names that root, so the extracted
	// tree can rewrite them to relative links. When the source file has no
	// value, the controller's own configuration root is the best guess.
	configRoot := backupNginxConfigRoot(nginxUIDir)
	if configRoot == "" {
		configRoot = nginx.GetConfPath()
	}

	if err := decryptFile(nginxZipPath, aesKey, aesIv); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrDecryptNginxDir, err.Error()))
	}
	if err := os.MkdirAll(nginxDir, 0o755); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrCreateDir, err.Error()))
	}
	if err := extractNginxZipArchive(nginxZipPath, nginxDir, configRoot, nginx.GetModulesPath()); err != nil {
		return fail(cosy.WrapErrorWithParams(ErrExtractArchive, err.Error()))
	}

	return OpenedBackup{
		TrustLevel:   trustLevel,
		NginxUIZip:   nginxUIZipPath,
		NginxZip:     nginxZipPath,
		NginxUIDir:   nginxUIDir,
		NginxDir:     nginxDir,
		DatabasePath: databasePath,
		Cleanup:      cleanup,
	}, nil
}

// backupDatabasePath derives the database file path from the app.ini stored in
// the extracted nginx-ui directory. The backup names its database the way the
// source instance did, which need not match the controller's own name.
func backupDatabasePath(nginxUIDir string) (string, error) {
	configPath := filepath.Join(nginxUIDir, "app.ini")
	configContent, err := os.ReadFile(configPath)
	if err != nil {
		return "", cosy.WrapErrorWithParams(ErrOpenBackupConfig, err.Error())
	}
	databaseName, err := restoredDatabaseName(configContent)
	if err != nil {
		return "", cosy.WrapErrorWithParams(ErrOpenBackupDatabase, err.Error())
	}
	return filepath.Join(nginxUIDir, databaseName+".db"), nil
}

// backupNginxConfigRoot returns the nginx configuration root recorded in the
// backup app.ini, or "" when the file does not name one.
func backupNginxConfigRoot(nginxUIDir string) string {
	config, err := ini.Load(filepath.Join(nginxUIDir, "app.ini"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(config.Section("nginx").Key("ConfigDir").String())
}
