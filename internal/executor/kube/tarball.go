package kube

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// paxDigest carries a regular file's SHA-256 in the staging archive.
const paxDigest = "AHEADLOOP.sha256"

const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// writeTree writes src (a directory, or a single file) under prefix:
// directories, regular files (with their digest) and symbolic links, in
// lexical order. Nothing else is staged.
func writeTree(tw *tar.Writer, prefix, src string) error {
	fi, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return writeEntry(tw, prefix+"/"+filepath.Base(src), src, fi)
	}
	if err := tw.WriteHeader(&tar.Header{Name: prefix + "/", Typeflag: tar.TypeDir, Mode: 0o775}); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == src {
			return nil
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return writeEntry(tw, prefix+"/"+filepath.ToSlash(rel), p, fi)
	})
}

func writeEntry(tw *tar.Writer, name, p string, fi fs.FileInfo) error {
	switch {
	case fi.IsDir():
		return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: 0o775})
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return err
		}
		return tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target})
	case fi.Mode().IsRegular():
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		mode := int64(0o664)
		if fi.Mode()&0o111 != 0 {
			mode = 0o775
		}
		hdr := &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: fi.Size(), PAXRecords: map[string]string{paxDigest: hex.EncodeToString(h.Sum(nil))}}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		n, err := io.Copy(tw, f)
		if err == nil && n != fi.Size() {
			err = fmt.Errorf("%s changed while it was staged", name)
		}
		return err
	}
	return nil // sockets, devices: never staged
}

// ExtractVerified writes a staging archive under roots (by first path
// element), verifying every regular file against its digest; anything
// that escapes its root, lacks a digest or does not match fails.
func ExtractVerified(r io.Reader, roots map[string]*os.Root) (files int, bytes int64, err error) {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, bytes, nil
		}
		if err != nil {
			return files, bytes, fmt.Errorf("input archive: %w", err)
		}
		name := path.Clean(h.Name)
		top, rest, _ := cutFirst(name)
		root := roots[top]
		if root == nil {
			return files, bytes, fmt.Errorf("unexpected entry %q", h.Name)
		}
		if rest == "" {
			continue
		}
		if !filepath.IsLocal(rest) {
			return files, bytes, fmt.Errorf("entry %q escapes its root", h.Name)
		}
		if d := path.Dir(rest); d != "." {
			if err := root.MkdirAll(d, 0o775); err != nil {
				return files, bytes, err
			}
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rest, 0o775); err != nil {
				return files, bytes, err
			}
		case tar.TypeSymlink:
			if err := root.Symlink(h.Linkname, rest); err != nil {
				return files, bytes, err
			}
		case tar.TypeReg:
			want := h.PAXRecords[paxDigest]
			if len(want) != 64 {
				return files, bytes, fmt.Errorf("entry %q has no digest", h.Name)
			}
			mode := os.FileMode(0o664)
			if h.Mode&0o111 != 0 {
				mode = 0o775
			}
			f, err := root.OpenFile(rest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
			if err != nil {
				return files, bytes, err
			}
			sum := sha256.New()
			n, err := io.Copy(io.MultiWriter(f, sum), io.LimitReader(tr, h.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err == nil && n != h.Size {
				err = fmt.Errorf("entry %q is truncated", h.Name)
			}
			if err == nil && hex.EncodeToString(sum.Sum(nil)) != want {
				err = fmt.Errorf("entry %q does not match its digest", h.Name)
			}
			if err != nil {
				return files, bytes, err
			}
			files++
			bytes += n
		default:
			return files, bytes, fmt.Errorf("entry %q has an unsupported type", h.Name)
		}
	}
}

func cutFirst(p string) (string, string, bool) {
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			return p[:i], p[i+1:], true
		}
	}
	return p, "", false
}
