package managed

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Extract only relative entries inside target. Runtime archives are signed as a
// whole by the plugin manifest; symlinks may refer only to files in that tree.
func extract(source, target string) error {
	f, err := os.Open(source)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.Contains(h.Name, "\\") {
			return errors.New("runtime archive contains backslash")
		}
		name := filepath.FromSlash(h.Name)
		clean := filepath.Clean(name)
		if filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return errors.New("runtime archive path invalid")
		}
		dest := filepath.Join(target, clean)
		// Disallow writes traversing a previously-created symlink.
		for p := filepath.Dir(dest); p != target && p != filepath.Dir(p); p = filepath.Dir(p) {
			st, e := os.Lstat(p)
			if e == nil && st.Mode()&os.ModeSymlink != 0 {
				return errors.New("runtime archive traverses symlink")
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err = os.MkdirAll(dest, 0700); err != nil {
				return err
			}
		case tar.TypeReg:
			total += h.Size
			if total > 800*1024*1024 {
				return errors.New("runtime archive exceeds limit")
			}
			if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				return err
			}
			o, e := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, (os.FileMode(h.Mode)&0700)|0600)
			if e != nil {
				return e
			}
			_, e = io.Copy(o, tr)
			ce := o.Close()
			if e != nil {
				return e
			}
			if ce != nil {
				return ce
			}
		case tar.TypeSymlink:
			link := filepath.FromSlash(h.Linkname)
			if filepath.IsAbs(link) {
				return errors.New("absolute runtime symlink")
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(clean), link))
			if resolved == ".." || strings.HasPrefix(resolved, ".."+string(filepath.Separator)) {
				return errors.New("runtime symlink outside tree")
			}
			if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
				return err
			}
			if err = os.Symlink(link, dest); err != nil {
				return err
			}
		case tar.TypeXHeader, tar.TypeXGlobalHeader:
			continue
		default:
			return errors.New("unsupported runtime archive entry")
		}
	}
}
