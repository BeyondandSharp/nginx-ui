package nginx

import (
	"bytes"
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/0xJacky/Nginx-UI/internal/pathutil"
	"github.com/0xJacky/Nginx-UI/settings"
	"github.com/pkg/sftp"
)

var ErrInvalidTargetFilesystem = errors.New("nginx target filesystem requires an explicit valid access mode")

type targetFile interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Writer
	io.Closer
}

type targetFilesystem interface {
	ReadFile(string) ([]byte, error)
	WriteFile(string, []byte, os.FileMode) error
	ReadDir(string) ([]os.DirEntry, error)
	Stat(string) (os.FileInfo, error)
	Lstat(string) (os.FileInfo, error)
	Readlink(string) (string, error)
	Symlink(string, string) error
	Remove(string) error
	RemoveAll(string) error
	Rename(string, string) error
	Mkdir(string, os.FileMode) error
	MkdirAll(string, os.FileMode) error
	Open(string) (targetFile, error)
	OpenFile(string, int, os.FileMode) (targetFile, error)
	Chown(string, int, int) error
	Chmod(string, os.FileMode) error
	Chtimes(string, time.Time, time.Time) error
	Glob(string) ([]string, error)
	EvalSymlinks(string) (string, error)
}

type localTargetFilesystem struct{}

// localWriteFileHook is installed by the plugin host so controller-local
// writes can be executed by the nginx-apply module. It is a seam, not a new
// filesystem: callers keep using internal/nginx unchanged.
var localWriteFileHook func(path string, data []byte, mode os.FileMode) error

// LocalMutation is one local filesystem mutation delegated to a module.
type LocalMutation struct {
	Type   string
	Path   string
	Target string
	From   string
	To     string
	Mode   os.FileMode
	UID    int
	GID    int
	Atime  time.Time
	Mtime  time.Time
}

var localMutationHook func(LocalMutation) error

var (
	localReadFileHook func(string) ([]byte, error)
	localStatHook     func(string) (os.FileInfo, error)
	localReadDirHook  func(string) ([]os.DirEntry, error)
	localGlobHook     func(string) ([]string, error)
	localEvalHook     func(string) (string, error)
	localOpenReadHook func(string) ([]byte, error)
)

// SetLocalReadHooks installs optional controller-local read executors.
func SetLocalReadHooks(readFile func(string) ([]byte, error), stat func(string) (os.FileInfo, error), readDir func(string) ([]os.DirEntry, error)) {
	localReadFileHook = readFile
	localStatHook = stat
	localReadDirHook = readDir
}

// SetLocalPathHooks installs optional controller-local path helpers.
func SetLocalPathHooks(glob func(string) ([]string, error), eval func(string) (string, error)) {
	localGlobHook = glob
	localEvalHook = eval
}

// SetLocalOpenReadHook installs an optional read-only Open executor.
func SetLocalOpenReadHook(hook func(string) ([]byte, error)) {
	localOpenReadHook = hook
}

type moduleReadFile struct{ *bytes.Reader }

func (m *moduleReadFile) Close() error { return nil }
func (m *moduleReadFile) Write([]byte) (int, error) {
	return 0, errors.New("module-read file is read-only")
}

// SetLocalWriteFileHook installs the controller-local write executor.
func SetLocalWriteFileHook(hook func(path string, data []byte, mode os.FileMode) error) {
	localWriteFileHook = hook
}

// SetLocalMutationHook installs the controller-local mutation executor.
func SetLocalMutationHook(hook func(LocalMutation) error) {
	localMutationHook = hook
}

func localMutation(m LocalMutation) bool {
	if localMutationHook == nil {
		return false
	}
	return localMutationHook(m) == nil
}

func (localTargetFilesystem) ReadFile(path string) ([]byte, error) {
	if localReadFileHook != nil {
		if data, err := localReadFileHook(path); err == nil {
			return data, nil
		}
	}
	return os.ReadFile(path)
}
func (localTargetFilesystem) WriteFile(path string, data []byte, mode os.FileMode) error {
	if localWriteFileHook != nil {
		if err := localWriteFileHook(path, data, mode); err == nil {
			return nil
		}
	}
	return os.WriteFile(path, data, mode)
}
func (localTargetFilesystem) ReadDir(path string) ([]os.DirEntry, error) {
	if localReadDirHook != nil {
		if entries, err := localReadDirHook(path); err == nil {
			return entries, nil
		}
	}
	return os.ReadDir(path)
}
func (localTargetFilesystem) Stat(path string) (os.FileInfo, error) {
	if localStatHook != nil {
		if info, err := localStatHook(path); err == nil {
			return info, nil
		}
	}
	return os.Stat(path)
}
func (localTargetFilesystem) Lstat(path string) (os.FileInfo, error) { return os.Lstat(path) }
func (localTargetFilesystem) Readlink(path string) (string, error)   { return os.Readlink(path) }
func (localTargetFilesystem) Symlink(oldname, newname string) error {
	if localMutation(LocalMutation{Type: "symlink", Path: newname, Target: oldname}) {
		return nil
	}
	return os.Symlink(oldname, newname)
}
func (localTargetFilesystem) Remove(path string) error {
	if localMutation(LocalMutation{Type: "remove", Path: path}) {
		return nil
	}
	return os.Remove(path)
}
func (localTargetFilesystem) RemoveAll(path string) error {
	if localMutation(LocalMutation{Type: "remove_all", Path: path}) {
		return nil
	}
	return os.RemoveAll(path)
}
func (localTargetFilesystem) Rename(oldpath, newpath string) error {
	if localMutation(LocalMutation{Type: "rename", From: oldpath, To: newpath}) {
		return nil
	}
	return os.Rename(oldpath, newpath)
}
func (localTargetFilesystem) Mkdir(path string, mode os.FileMode) error {
	if localMutation(LocalMutation{Type: "mkdir", Path: path, Mode: mode}) {
		return nil
	}
	return os.Mkdir(path, mode)
}
func (localTargetFilesystem) MkdirAll(path string, mode os.FileMode) error {
	if localMutation(LocalMutation{Type: "mkdir", Path: path, Mode: mode}) {
		return nil
	}
	return os.MkdirAll(path, mode)
}
func (localTargetFilesystem) Open(path string) (targetFile, error) {
	if localOpenReadHook != nil {
		if data, err := localOpenReadHook(path); err == nil {
			return &moduleReadFile{bytes.NewReader(data)}, nil
		}
	}
	return os.Open(path)
}
func (localTargetFilesystem) OpenFile(path string, flag int, mode os.FileMode) (targetFile, error) {
	if flag == os.O_RDONLY && localOpenReadHook != nil {
		if data, err := localOpenReadHook(path); err == nil {
			return &moduleReadFile{bytes.NewReader(data)}, nil
		}
	}
	if flag&(os.O_WRONLY|os.O_RDWR) != 0 && localWriteFileHook != nil {
		var data []byte
		if flag&os.O_EXCL != 0 {
			if _, err := os.Stat(path); err == nil {
				return nil, os.ErrExist
			} else if !os.IsNotExist(err) {
				return nil, err
			}
		} else if flag&os.O_TRUNC == 0 {
			if existing, err := os.ReadFile(path); err == nil {
				data = existing
			} else if !os.IsNotExist(err) || flag&os.O_CREATE == 0 {
				return nil, err
			}
		}
		pos := int64(0)
		if flag&os.O_APPEND != 0 {
			pos = int64(len(data))
		}
		file := &moduleWriteFile{path: path, mode: mode, pos: pos}
		file.buf.Write(data)
		return file, nil
	}
	return os.OpenFile(path, flag, mode)
}

type moduleWriteFile struct {
	path string
	mode os.FileMode
	buf  bytes.Buffer
	pos  int64
}

func (m *moduleWriteFile) Read(p []byte) (int, error) {
	return m.ReadAt(p, m.pos)
}
func (m *moduleWriteFile) ReadAt(p []byte, off int64) (int, error) {
	r := bytes.NewReader(m.buf.Bytes())
	n, err := r.ReadAt(p, off)
	m.pos += int64(n)
	return n, err
}
func (m *moduleWriteFile) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekStart:
		m.pos = offset
	case io.SeekCurrent:
		m.pos += offset
	case io.SeekEnd:
		m.pos = int64(m.buf.Len()) + offset
	}
	return m.pos, nil
}
func (m *moduleWriteFile) Write(p []byte) (int, error) {
	n, err := m.buf.Write(p)
	m.pos += int64(n)
	return n, err
}
func (m *moduleWriteFile) Close() error {
	if localWriteFileHook != nil {
		if err := localWriteFileHook(m.path, m.buf.Bytes(), m.mode); err == nil {
			return nil
		}
	}
	return os.WriteFile(m.path, m.buf.Bytes(), m.mode)
}
func (localTargetFilesystem) Chown(path string, uid, gid int) error {
	if localMutation(LocalMutation{Type: "chown", Path: path, UID: uid, GID: gid}) {
		return nil
	}
	return os.Chown(path, uid, gid)
}
func (localTargetFilesystem) Chmod(path string, mode os.FileMode) error {
	if localMutation(LocalMutation{Type: "chmod", Path: path, Mode: mode}) {
		return nil
	}
	return os.Chmod(path, mode)
}
func (localTargetFilesystem) Chtimes(path string, atime, mtime time.Time) error {
	if localMutation(LocalMutation{Type: "chtimes", Path: path, Atime: atime, Mtime: mtime}) {
		return nil
	}
	return os.Chtimes(path, atime, mtime)
}
func (localTargetFilesystem) Glob(pattern string) ([]string, error) {
	if localGlobHook != nil {
		if matches, err := localGlobHook(pattern); err == nil {
			return matches, nil
		}
	}
	return filepath.Glob(pattern)
}
func (localTargetFilesystem) EvalSymlinks(path string) (string, error) {
	if localEvalHook != nil {
		if resolved, err := localEvalHook(path); err == nil {
			return resolved, nil
		}
	}
	return filepath.EvalSymlinks(path)
}

type sftpTargetFilesystem struct{}

func (sftpTargetFilesystem) client() (*sftp.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return sharedSSHClient().SFTP(ctx)
}

func (fs sftpTargetFilesystem) ReadFile(path string) ([]byte, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	file, err := client.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(file)
}

// WriteFile mirrors os.WriteFile: mode is applied only to a file this call
// creates, an existing file keeps its permissions and is truncated.
func (fs sftpTargetFilesystem) WriteFile(path string, data []byte, mode os.FileMode) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	file, isNew, err := openForWrite(func(flags int) (targetFile, error) {
		return client.OpenFile(path, flags)
	})
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if isNew {
		return client.Chmod(path, mode)
	}
	return nil
}

// openForWrite opens a file for a full rewrite and reports whether this call
// created it, without a separate Stat round trip. It first tries an exclusive
// create, which succeeds only for a new file; when that fails it reopens the
// existing file for truncation. SFTP servers answer O_EXCL on an existing file
// with the generic SSH_FX_FAILURE status rather than os.ErrExist, so any
// create failure is retried as a truncate. When the truncate open then reports
// the file missing, the create failure was the real error and is returned.
func openForWrite(open func(flags int) (targetFile, error)) (file targetFile, isNew bool, err error) {
	file, createErr := open(os.O_WRONLY | os.O_CREATE | os.O_EXCL)
	if createErr == nil {
		return file, true, nil
	}
	file, err = open(os.O_WRONLY | os.O_TRUNC)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, createErr
		}
		return nil, false, err
	}
	return file, false, nil
}
func (fs sftpTargetFilesystem) ReadDir(path string) ([]os.DirEntry, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	infos, err := client.ReadDir(path)
	if err != nil {
		return nil, err
	}
	entries := make([]os.DirEntry, 0, len(infos))
	for _, info := range infos {
		entries = append(entries, iofs.FileInfoToDirEntry(info))
	}
	return entries, nil
}
func (fs sftpTargetFilesystem) Stat(path string) (os.FileInfo, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	return client.Stat(path)
}
func (fs sftpTargetFilesystem) Lstat(path string) (os.FileInfo, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	return client.Lstat(path)
}
func (fs sftpTargetFilesystem) Readlink(path string) (string, error) {
	client, err := fs.client()
	if err != nil {
		return "", err
	}
	return client.ReadLink(path)
}
func (fs sftpTargetFilesystem) Symlink(oldname, newname string) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Symlink(oldname, newname)
}
func (fs sftpTargetFilesystem) Remove(path string) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Remove(path)
}
func (fs sftpTargetFilesystem) RemoveAll(path string) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.RemoveAll(path)
}
func (fs sftpTargetFilesystem) Rename(oldpath, newpath string) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Rename(oldpath, newpath)
}
func (fs sftpTargetFilesystem) Mkdir(path string, _ os.FileMode) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Mkdir(path)
}
func (fs sftpTargetFilesystem) MkdirAll(path string, _ os.FileMode) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.MkdirAll(path)
}
func (fs sftpTargetFilesystem) Open(path string) (targetFile, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	return client.Open(path)
}
func (fs sftpTargetFilesystem) OpenFile(path string, flag int, _ os.FileMode) (targetFile, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	return client.OpenFile(path, flag)
}
func (fs sftpTargetFilesystem) Chown(path string, uid, gid int) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Chown(path, uid, gid)
}
func (fs sftpTargetFilesystem) Chmod(path string, mode os.FileMode) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Chmod(path, mode)
}
func (fs sftpTargetFilesystem) Chtimes(path string, atime, mtime time.Time) error {
	client, err := fs.client()
	if err != nil {
		return err
	}
	return client.Chtimes(path, atime, mtime)
}
func (fs sftpTargetFilesystem) Glob(pattern string) ([]string, error) {
	client, err := fs.client()
	if err != nil {
		return nil, err
	}
	return client.Glob(pattern)
}
func (fs sftpTargetFilesystem) EvalSymlinks(path string) (string, error) {
	client, err := fs.client()
	if err != nil {
		return "", err
	}
	return client.RealPath(path)
}

var resolveTargetFilesystem = func() (targetFilesystem, error) {
	switch settings.NginxSettings.ControlMode() {
	case settings.ControlModeLocal, settings.ControlModeExternalContainer:
		return localTargetFilesystem{}, nil
	case settings.ControlModeHostViaSSH:
		switch settings.NginxSettings.HostAccessMode {
		case settings.HostAccessModeSFTP:
			return sftpTargetFilesystem{}, nil
		case settings.HostAccessModeMounted:
			return localTargetFilesystem{}, nil
		default:
			return nil, ErrInvalidTargetFilesystem
		}
	default:
		return nil, ErrInvalidTargetFilesystem
	}
}

func targetFS() (targetFilesystem, error) { return resolveTargetFilesystem() }

func UsesSFTPTarget() (bool, error) {
	switch settings.NginxSettings.ControlMode() {
	case settings.ControlModeLocal, settings.ControlModeExternalContainer:
		return false, nil
	case settings.ControlModeHostViaSSH:
		switch settings.NginxSettings.HostAccessMode {
		case settings.HostAccessModeSFTP:
			return true, nil
		case settings.HostAccessModeMounted:
			return false, nil
		default:
			return false, ErrInvalidTargetFilesystem
		}
	default:
		return false, ErrInvalidTargetFilesystem
	}
}

func ReadFile(path string) ([]byte, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.ReadFile(path)
}

func WriteFile(path string, data []byte, mode os.FileMode) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.WriteFile(path, data, mode)
}

func ReadDir(path string) ([]os.DirEntry, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.ReadDir(path)
}

func Stat(path string) (os.FileInfo, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.Stat(path)
}

// Exists reports whether path exists on the target, following symlinks. A name
// the local file system rejects, such as "*.example.com.conf" on Windows, is
// reported as missing rather than as an error (issue #2067).
func Exists(path string) (bool, error) {
	_, err := Stat(path)
	if err == nil {
		return true, nil
	}
	if pathutil.IsNonexistentPathError(err) {
		return false, nil
	}
	return false, err
}

// EntryExists reports whether any directory entry lives at path, including a
// dangling symlink. Exists follows symlinks and misses those, SymlinkExists
// misses regular files.
func EntryExists(path string) (bool, error) {
	_, err := Lstat(path)
	if err == nil {
		return true, nil
	}
	if pathutil.IsNonexistentPathError(err) {
		return false, nil
	}
	return false, err
}

func SymlinkExists(path string) (bool, error) {
	info, err := Lstat(path)
	if err == nil {
		return info.Mode()&os.ModeSymlink != 0, nil
	}
	if pathutil.IsNonexistentPathError(err) {
		return false, nil
	}
	return false, err
}

func Lstat(path string) (os.FileInfo, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.Lstat(path)
}

func Readlink(path string) (string, error) {
	fs, err := targetFS()
	if err != nil {
		return "", err
	}
	return fs.Readlink(path)
}

func Symlink(oldname, newname string) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Symlink(oldname, newname)
}

func Remove(path string) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Remove(path)
}

func RemoveAll(path string) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.RemoveAll(path)
}

func Rename(oldpath, newpath string) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Rename(oldpath, newpath)
}

func Mkdir(path string, mode os.FileMode) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Mkdir(path, mode)
}

func MkdirAll(path string, mode os.FileMode) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.MkdirAll(path, mode)
}

func Open(path string) (targetFile, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.Open(path)
}

func OpenFile(path string, flag int, mode os.FileMode) (targetFile, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.OpenFile(path, flag, mode)
}

func Chown(path string, uid, gid int) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Chown(path, uid, gid)
}

func Chmod(path string, mode os.FileMode) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Chmod(path, mode)
}

func Chtimes(path string, atime, mtime time.Time) error {
	fs, err := targetFS()
	if err != nil {
		return err
	}
	return fs.Chtimes(path, atime, mtime)
}

func Glob(pattern string) ([]string, error) {
	fs, err := targetFS()
	if err != nil {
		return nil, err
	}
	return fs.Glob(pattern)
}

func EvalSymlinks(path string) (string, error) {
	fs, err := targetFS()
	if err != nil {
		return "", err
	}
	return fs.EvalSymlinks(path)
}
