package backup

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/stretchr/testify/require"
	"github.com/uozi-tech/cosy"
	cosysettings "github.com/uozi-tech/cosy/settings"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const openBackupDatabaseName = "open-backup"

// openBackupFixture is one backup built by the package's own backup code, plus
// the keys and source paths needed to inspect what OpenBackup does with it.
type openBackupFixture struct {
	backupPath string
	workDir    string
	root       string
	nginxDir   string
	database   string
	key        []byte
	iv         []byte
}

type openBackupOptions struct {
	// appIni builds the source app.ini from the source nginx directory. The
	// default records only the database name.
	appIni func(nginxDir string) string
	// prepareNginx runs against the source nginx directory before the backup.
	prepareNginx func(t *testing.T, nginxDir string)
}

// newOpenBackupFixture builds a backup with the package's own backup code. All
// destinations are temporary, and the global settings are restored afterwards.
func newOpenBackupFixture(t *testing.T, options openBackupOptions) openBackupFixture {
	t.Helper()

	originalConfPath := cosysettings.ConfPath
	originalCrypto := settings.CryptoSettings.Secret
	originalDatabase := *settings.DatabaseSettings
	originalNginx := *settings.NginxSettings
	t.Cleanup(func() {
		cosysettings.ConfPath = originalConfPath
		settings.CryptoSettings.Secret = originalCrypto
		*settings.DatabaseSettings = originalDatabase
		*settings.NginxSettings = originalNginx
	})

	root := t.TempDir()
	nginxDir := filepath.Join(root, "nginx-source")
	require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "sites-available"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "nginx.conf"), []byte("events {}\nhttp {}\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(nginxDir, "sites-available", "example"), []byte("server {}\n"), 0o644))
	if options.prepareNginx != nil {
		options.prepareNginx(t, nginxDir)
	}

	appIni := "[database]\nName = " + openBackupDatabaseName + "\n"
	if options.appIni != nil {
		appIni = options.appIni(nginxDir)
	}
	confPath := filepath.Join(root, "app.ini")
	require.NoError(t, os.WriteFile(confPath, []byte(appIni), 0o600))

	databasePath := filepath.Join(root, openBackupDatabaseName+".db")
	database, err := gorm.Open(sqlite.Open(databasePath), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT)`).Error)
	connection, err := database.DB()
	require.NoError(t, err)
	require.NoError(t, connection.Close())

	cosysettings.ConfPath = confPath
	settings.CryptoSettings.Secret = "open-backup-test-signing-secret"
	settings.DatabaseSettings.Name = openBackupDatabaseName
	settings.NginxSettings.ConfigDir = nginxDir

	archive, err := Backup()
	require.NoError(t, err)
	backupPath := filepath.Join(root, "backup.zip")
	require.NoError(t, os.WriteFile(backupPath, archive.BackupContent, 0o600))

	key, err := base64.StdEncoding.DecodeString(archive.AESKey)
	require.NoError(t, err)
	iv, err := base64.StdEncoding.DecodeString(archive.AESIv)
	require.NoError(t, err)

	return openBackupFixture{
		backupPath: backupPath,
		workDir:    filepath.Join(root, "work"),
		root:       root,
		nginxDir:   nginxDir,
		database:   databasePath,
		key:        key,
		iv:         iv,
	}
}

// rewriteOpenBackupEntry copies a backup archive while transforming one entry.
func rewriteOpenBackupEntry(t *testing.T, sourcePath, targetPath, entryName string, transform func([]byte) []byte) {
	t.Helper()

	archive, err := zip.OpenReader(sourcePath)
	require.NoError(t, err)
	defer func() { require.NoError(t, archive.Close()) }()

	output, err := os.Create(targetPath)
	require.NoError(t, err)
	writer := zip.NewWriter(output)
	for _, file := range archive.File {
		if file.Name != entryName {
			require.NoError(t, writer.Copy(file))
			continue
		}
		content, err := file.Open()
		require.NoError(t, err)
		data, readErr := io.ReadAll(content)
		require.NoError(t, content.Close())
		require.NoError(t, readErr)

		header := file.FileHeader
		header.Method = zip.Deflate
		entry, err := writer.CreateHeader(&header)
		require.NoError(t, err)
		_, err = entry.Write(transform(data))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	require.NoError(t, output.Close())
}

func TestOpenBackupExtractsWithoutApplying(t *testing.T) {
	fixture := newOpenBackupFixture(t, openBackupOptions{})

	appIniBefore, err := os.ReadFile(filepath.Join(fixture.root, "app.ini"))
	require.NoError(t, err)
	databaseBefore, err := os.ReadFile(fixture.database)
	require.NoError(t, err)
	nginxBefore, err := os.ReadFile(filepath.Join(fixture.nginxDir, "nginx.conf"))
	require.NoError(t, err)

	opened, err := OpenBackup(fixture.backupPath, fixture.key, fixture.iv, fixture.workDir)
	require.NoError(t, err)

	require.Equal(t, ManifestTrustCurrentServer, opened.TrustLevel)
	require.Equal(t, filepath.Join(fixture.workDir, NginxUIZipName), opened.NginxUIZip)
	require.Equal(t, filepath.Join(fixture.workDir, NginxZipName), opened.NginxZip)
	require.Equal(t, filepath.Join(opened.NginxUIDir, openBackupDatabaseName+".db"), opened.DatabasePath)
	require.FileExists(t, opened.DatabasePath)
	require.FileExists(t, filepath.Join(opened.NginxUIDir, "app.ini"))
	require.FileExists(t, filepath.Join(opened.NginxDir, "nginx.conf"))
	require.FileExists(t, filepath.Join(opened.NginxDir, "sites-available", "example"))

	// The decrypted inner archives are real, plain zip files.
	for _, zipPath := range []string{opened.NginxUIZip, opened.NginxZip} {
		archive, err := zip.OpenReader(zipPath)
		require.NoError(t, err)
		require.NotEmpty(t, archive.File)
		require.NoError(t, archive.Close())
	}

	// Nothing was applied: the live configuration, database and nginx tree are
	// untouched.
	appIniAfter, err := os.ReadFile(filepath.Join(fixture.root, "app.ini"))
	require.NoError(t, err)
	require.Equal(t, appIniBefore, appIniAfter)
	databaseAfter, err := os.ReadFile(fixture.database)
	require.NoError(t, err)
	require.Equal(t, databaseBefore, databaseAfter)
	nginxAfter, err := os.ReadFile(filepath.Join(fixture.nginxDir, "nginx.conf"))
	require.NoError(t, err)
	require.Equal(t, nginxBefore, nginxAfter)

	opened.Cleanup()
	require.NoDirExists(t, fixture.workDir)
}

func TestOpenBackupVerifiesPortableSignature(t *testing.T) {
	fixture := newOpenBackupFixture(t, openBackupOptions{})
	// A backup of another instance is only portable when the controller secret
	// of the source does not match this one.
	settings.CryptoSettings.Secret = "another-controller-signing-secret"

	opened, err := OpenBackup(fixture.backupPath, fixture.key, fixture.iv, fixture.workDir)
	require.NoError(t, err)
	require.Equal(t, ManifestTrustPortable, opened.TrustLevel)
	opened.Cleanup()
	require.NoDirExists(t, fixture.workDir)
}

func TestOpenBackupRejectsTamperedManifest(t *testing.T) {
	fixture := newOpenBackupFixture(t, openBackupOptions{})
	tamperedPath := filepath.Join(fixture.root, "tampered-manifest.zip")
	rewriteOpenBackupEntry(t, fixture.backupPath, tamperedPath, ManifestFile, func(data []byte) []byte {
		return bytes.Replace(data, []byte(`"created_at":"`), []byte(`"created_at":"tampered-`), 1)
	})

	_, err := OpenBackup(tamperedPath, fixture.key, fixture.iv, fixture.workDir)
	require.Error(t, err)
	requireBackupErrorCode(t, err, ErrInvalidManifestSig)
	require.NoDirExists(t, fixture.workDir)
}

func TestOpenBackupRejectsTamperedArchiveAndWrongKey(t *testing.T) {
	t.Run("tampered inner archive", func(t *testing.T) {
		fixture := newOpenBackupFixture(t, openBackupOptions{})
		tamperedPath := filepath.Join(fixture.root, "tampered-nginx.zip")
		rewriteOpenBackupEntry(t, fixture.backupPath, tamperedPath, NginxZipName, func(data []byte) []byte {
			return append(data, 'x')
		})

		_, err := OpenBackup(tamperedPath, fixture.key, fixture.iv, fixture.workDir)
		require.Error(t, err)
		requireBackupErrorCode(t, err, ErrBackupIntegrity)
		require.NoDirExists(t, fixture.workDir)
	})

	t.Run("wrong key", func(t *testing.T) {
		fixture := newOpenBackupFixture(t, openBackupOptions{})
		// With another controller secret the server signature cannot match,
		// so the portable signature of the wrong key is the only one left.
		settings.CryptoSettings.Secret = "wrong-key-controller-secret"

		_, err := OpenBackup(fixture.backupPath, make([]byte, 32), fixture.iv, fixture.workDir)
		require.Error(t, err)
		requireBackupErrorCode(t, err, ErrInvalidManifestSig)
		require.NoDirExists(t, fixture.workDir)
	})
}

func TestOpenBackupUsesBackupConfigDirForSymlinks(t *testing.T) {
	prepareAbsoluteSymlink := func(t *testing.T, nginxDir string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(nginxDir, "sites-enabled"), 0o755))
		require.NoError(t, os.Symlink(
			filepath.Join(nginxDir, "sites-available", "example"),
			filepath.Join(nginxDir, "sites-enabled", "example"),
		))
	}

	t.Run("backup config dir", func(t *testing.T) {
		fixture := newOpenBackupFixture(t, openBackupOptions{
			prepareNginx: prepareAbsoluteSymlink,
			appIni: func(nginxDir string) string {
				return "[database]\nName = " + openBackupDatabaseName + "\n" +
					"[nginx]\nConfigDir = " + nginxDir + "\n"
			},
		})
		// Point the controller at an unrelated tree: only the root recorded in
		// the backup can make sense of the absolute source symlink.
		unrelated := filepath.Join(fixture.root, "unrelated-nginx")
		require.NoError(t, os.MkdirAll(unrelated, 0o755))
		settings.NginxSettings.ConfigDir = unrelated

		opened, err := OpenBackup(fixture.backupPath, fixture.key, fixture.iv, fixture.workDir)
		require.NoError(t, err)
		link, err := os.Readlink(filepath.Join(opened.NginxDir, "sites-enabled", "example"))
		require.NoError(t, err)
		require.Equal(t, "../sites-available/example", link)
		opened.Cleanup()
	})

	t.Run("controller config dir fallback", func(t *testing.T) {
		fixture := newOpenBackupFixture(t, openBackupOptions{prepareNginx: prepareAbsoluteSymlink})
		// The source app.ini names no nginx root, so the controller's own
		// configuration root is used to rewrite the absolute link.
		opened, err := OpenBackup(fixture.backupPath, fixture.key, fixture.iv, fixture.workDir)
		require.NoError(t, err)
		link, err := os.Readlink(filepath.Join(opened.NginxDir, "sites-enabled", "example"))
		require.NoError(t, err)
		require.Equal(t, "../sites-available/example", link)
		opened.Cleanup()
	})
}

func TestBackupDatabasePathRequiresAppIni(t *testing.T) {
	_, err := backupDatabasePath(t.TempDir())
	require.Error(t, err)
	requireBackupErrorCode(t, err, ErrOpenBackupConfig)
}

// requireBackupErrorCode asserts that err carries the code of want. The Cosy
// error helpers build a fresh error instead of wrapping, so errors.Is cannot
// see through them.
func requireBackupErrorCode(t *testing.T, err, want error) {
	t.Helper()
	var gotError *cosy.Error
	require.ErrorAs(t, err, &gotError)
	var wantError *cosy.Error
	require.ErrorAs(t, want, &wantError)
	require.Equal(t, wantError.Code, gotError.Code, "err = %v", err)
}
