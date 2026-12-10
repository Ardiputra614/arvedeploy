// Package files manages a project's persistent data directory
// (/var/lib/arvedeploy/apps/<key>) for the dashboard file manager.
//
// It runs as root (through sudo) while the directory is writable by the
// application, so every path is resolved one component at a time with
// openat(O_NOFOLLOW): a symlink planted by the application can never send an
// operation outside the project directory.
package files

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// MaxFileSize caps uploads, edits and downloads.
const MaxFileSize = 50 << 20

// marker is written by the runtime helper; it is hidden and protected.
const marker = ".arvedeploy-acl"

var (
	ErrInvalidPath = errors.New("invalid path")
	ErrNotFound    = errors.New("not found")
	ErrNoData      = errors.New("this project has no data directory yet; deploy it first")
	ErrTooLarge    = errors.New("file is too large")
	ErrNotRegular  = errors.New("not a regular file")
	ErrExists      = errors.New("already exists")

	validKey = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,15}$`)
)

// Root is one project's data directory.
type Root struct {
	Dir string
	// GID owns new files and directories (-1 keeps root's group). The
	// directory's default ACL normally grants the project group access too.
	GID int
}

// ForProject returns the data directory of a project key under base
// (normally /var/lib/arvedeploy/apps).
func ForProject(base, key string) (*Root, error) {
	if !validKey.MatchString(key) {
		return nil, ErrInvalidPath
	}
	r := &Root{Dir: base + "/" + key, GID: -1}
	if g, err := user.LookupGroup("arvedeploy-app-" + key); err == nil {
		if gid, err := strconv.Atoi(g.Gid); err == nil {
			r.GID = gid
		}
	}
	return r, nil
}

// Entry is one item of a directory listing.
type Entry struct {
	Name    string    `json:"name"`
	Type    string    `json:"type"` // file, dir, symlink, other
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"mod_time"`
}

// Clean validates a slash-separated path relative to the root and returns its
// components. "" and "/" are the root itself.
func Clean(p string) ([]string, error) {
	if strings.ContainsRune(p, 0) || len(p) > 4096 {
		return nil, ErrInvalidPath
	}
	p = strings.Trim(p, "/")
	if p == "" {
		return nil, nil
	}
	parts := strings.Split(p, "/")
	for _, c := range parts {
		if c == "" || c == "." || c == ".." || len(c) > 255 || c == marker {
			return nil, ErrInvalidPath
		}
	}
	return parts, nil
}

const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC

func (r *Root) openRoot() (int, error) {
	fd, err := syscall.Open(r.Dir, dirFlags, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) {
			return -1, ErrNoData
		}
		return -1, fmt.Errorf("open data directory: %w", err)
	}
	return fd, nil
}

// openDir walks comps from the root without following symlinks and returns
// a directory fd.
func (r *Root) openDir(comps []string) (int, error) {
	fd, err := r.openRoot()
	if err != nil {
		return -1, err
	}
	for _, c := range comps {
		next, err := syscall.Openat(fd, c, dirFlags, 0)
		syscall.Close(fd)
		if err != nil {
			return -1, mapErr(err)
		}
		fd = next
	}
	return fd, nil
}

// openParent returns the fd of the parent directory and the final name.
func (r *Root) openParent(p string) (int, string, error) {
	comps, err := Clean(p)
	if err != nil {
		return -1, "", err
	}
	if len(comps) == 0 {
		return -1, "", ErrInvalidPath
	}
	fd, err := r.openDir(comps[:len(comps)-1])
	if err != nil {
		return -1, "", err
	}
	return fd, comps[len(comps)-1], nil
}

func mapErr(err error) error {
	switch {
	case errors.Is(err, syscall.ENOENT):
		return ErrNotFound
	case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENOTDIR):
		return ErrInvalidPath
	case errors.Is(err, syscall.EEXIST):
		return ErrExists
	}
	return err
}

// List returns the entries of a directory, directories first.
func (r *Root) List(p string) ([]Entry, error) {
	comps, err := Clean(p)
	if err != nil {
		return nil, err
	}
	fd, err := r.openDir(comps)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), "dir")
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(names))
	for _, name := range names {
		if name == marker {
			continue
		}
		var st syscall.Stat_t
		if err := fstatat(fd, name, &st); err != nil {
			continue
		}
		e := Entry{Name: name, Size: st.Size, Mode: os.FileMode(st.Mode & 0o777).String(),
			ModTime: time.Unix(st.Mtim.Sec, st.Mtim.Nsec).UTC()}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			e.Type, e.Size = "dir", 0
		case syscall.S_IFREG:
			e.Type = "file"
		case syscall.S_IFLNK:
			e.Type = "symlink"
		default:
			e.Type = "other"
		}
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].Type == "dir") != (out[j].Type == "dir") {
			return out[i].Type == "dir"
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// fstatat is lstat relative to a directory fd (no symlink following).
func fstatat(dirfd int, name string, st *syscall.Stat_t) error {
	p, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	const atSymlinkNoFollow = 0x100
	_, _, errno := syscall.Syscall6(sysFstatat, uintptr(dirfd), uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(st)), atSymlinkNoFollow, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// Read copies a regular file to w.
func (r *Root) Read(p string, w io.Writer) error {
	dirfd, name, err := r.openParent(p)
	if err != nil {
		return err
	}
	defer syscall.Close(dirfd)
	fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return mapErr(err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return ErrNotRegular
	}
	if st.Size > MaxFileSize {
		return ErrTooLarge
	}
	_, err = io.Copy(w, io.LimitReader(f, MaxFileSize))
	return err
}

// ErrIncomplete means the upload ended before the announced size.
var ErrIncomplete = errors.New("upload incomplete")

// Write replaces (or creates) a regular file with the content of src,
// atomically through a temporary file in the same directory. When size is
// not negative the content must be exactly that long, so an interrupted
// upload never replaces a file.
func (r *Root) Write(p string, src io.Reader, size int64) error {
	if size > MaxFileSize {
		return ErrTooLarge
	}
	dirfd, name, err := r.openParent(p)
	if err != nil {
		return err
	}
	defer syscall.Close(dirfd)
	var st syscall.Stat_t
	if err := fstatat(dirfd, name, &st); err == nil && st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return ErrNotRegular
	}
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	tmp := ".arvedeploy-upload-" + suffix
	fd, err := syscall.Openat(dirfd, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o660)
	if err != nil {
		return mapErr(err)
	}
	f := os.NewFile(uintptr(fd), tmp)
	n, err := io.Copy(f, io.LimitReader(src, MaxFileSize+1))
	if err == nil && n > MaxFileSize {
		err = ErrTooLarge
	}
	if err == nil && size >= 0 && n != size {
		err = ErrIncomplete
	}
	if err == nil && r.GID >= 0 {
		err = syscall.Fchown(fd, 0, r.GID)
	}
	if err == nil {
		// Keep the group bits even with a restrictive umask.
		err = syscall.Fchmod(fd, 0o660)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = syscall.Renameat(dirfd, tmp, dirfd, name)
	}
	if err != nil {
		_ = syscall.Unlinkat(dirfd, tmp)
		return mapErr(err)
	}
	return nil
}

// Mkdir creates a directory.
func (r *Root) Mkdir(p string) error {
	dirfd, name, err := r.openParent(p)
	if err != nil {
		return err
	}
	defer syscall.Close(dirfd)
	if err := syscall.Mkdirat(dirfd, name, 0o770); err != nil {
		return mapErr(err)
	}
	fd, err := syscall.Openat(dirfd, name, dirFlags, 0)
	if err != nil {
		return mapErr(err)
	}
	defer syscall.Close(fd)
	if r.GID >= 0 {
		if err := syscall.Fchown(fd, 0, r.GID); err != nil {
			return err
		}
	}
	return syscall.Fchmod(fd, 0o770)
}

// Rename moves an entry inside the data directory.
func (r *Root) Rename(from, to string) error {
	ofd, oname, err := r.openParent(from)
	if err != nil {
		return err
	}
	defer syscall.Close(ofd)
	nfd, nname, err := r.openParent(to)
	if err != nil {
		return err
	}
	defer syscall.Close(nfd)
	var st syscall.Stat_t
	if err := fstatat(nfd, nname, &st); err == nil {
		return ErrExists
	}
	if err := syscall.Renameat(ofd, oname, nfd, nname); err != nil {
		return mapErr(err)
	}
	return nil
}

// Delete removes a file, symlink (not its target) or directory tree.
func (r *Root) Delete(p string) error {
	dirfd, name, err := r.openParent(p)
	if err != nil {
		return err
	}
	defer syscall.Close(dirfd)
	return removeAt(dirfd, name, 0)
}

const atRemoveDir = 0x200

func unlinkat(dirfd int, name string, flags int) error {
	ptr, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(syscall.SYS_UNLINKAT, uintptr(dirfd), uintptr(unsafe.Pointer(ptr)), uintptr(flags))
	if errno != 0 {
		return errno
	}
	return nil
}

func removeAt(dirfd int, name string, depth int) error {
	if depth > 64 {
		return errors.New("directory tree is too deep")
	}
	var st syscall.Stat_t
	if err := fstatat(dirfd, name, &st); err != nil {
		return mapErr(err)
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return mapErr(unlinkat(dirfd, name, 0))
	}
	fd, err := syscall.Openat(dirfd, name, dirFlags, 0)
	if err != nil {
		return mapErr(err)
	}
	d := os.NewFile(uintptr(fd), name)
	names, err := d.Readdirnames(-1)
	if err != nil {
		d.Close()
		return err
	}
	for _, child := range names {
		if err := removeAt(fd, child, depth+1); err != nil {
			d.Close()
			return err
		}
	}
	d.Close()
	return mapErr(unlinkat(dirfd, name, atRemoveDir))
}

// Join is a helper for building child paths in callers.
func Join(dir, name string) string { return path.Join("/", dir, name) }
