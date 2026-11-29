//go:build ignore

// archive writes a deterministic .tar.gz for scripts/release-build.sh:
// entries in the order given, under one top-level directory, owner 0:0 with
// no user or group names, one fixed modification time, no extended
// attributes and a gzip header without a name or time. The same inputs and
// Go version give the same bytes on every platform.
//
//	go run scripts/release/archive.go -out X.tar.gz -dir NAME -mtime EPOCH \
//	    NAME_IN_ARCHIVE=SOURCE_PATH[:MODE] ...
package main

import (
	"archive/tar"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

func main() {
	out := flag.String("out", "", "output .tar.gz")
	dir := flag.String("dir", "", "top-level directory name inside the archive")
	mtime := flag.Int64("mtime", 0, "modification time of every entry (Unix seconds, e.g. SOURCE_DATE_EPOCH)")
	flag.Parse()
	if *out == "" || *dir == "" || flag.NArg() == 0 || strings.ContainsAny(*dir, "/\\") {
		fmt.Fprintln(os.Stderr, "usage: archive -out X.tar.gz -dir NAME -mtime EPOCH NAME=SOURCE[:MODE]...")
		os.Exit(2)
	}
	if err := write(*out, *dir, time.Unix(*mtime, 0).UTC(), flag.Args()); err != nil {
		os.Remove(*out)
		fmt.Fprintln(os.Stderr, "archive:", err)
		os.Exit(1)
	}
}

func write(out, dir string, mt time.Time, entries []string) error {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, _ := gzip.NewWriterLevel(f, gzip.BestCompression) // no Name, ModTime zero
	tw := tar.NewWriter(gz)
	hdr := func(name string, mode int64, typ byte, size int64) *tar.Header {
		return &tar.Header{Typeflag: typ, Name: name, Mode: mode, Size: size, ModTime: mt, Format: tar.FormatUSTAR}
	}
	dirs := map[string]bool{}
	mkdir := func(d string) error {
		if dirs[d] {
			return nil
		}
		dirs[d] = true
		return tw.WriteHeader(hdr(d+"/", 0o755, tar.TypeDir, 0))
	}
	if err := mkdir(dir); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, e := range entries {
		name, src, ok := strings.Cut(e, "=")
		mode := int64(0o644)
		if i := strings.LastIndex(src, ":"); i >= 0 {
			m, err := strconv.ParseInt(src[i+1:], 8, 32)
			if err != nil {
				return fmt.Errorf("%s: bad mode", e)
			}
			src, mode = src[:i], m
		}
		clean := path.Clean(name)
		if !ok || clean != name || strings.HasPrefix(clean, "../") || path.IsAbs(clean) || seen[clean] {
			return fmt.Errorf("%s: invalid or duplicate entry name", e)
		}
		seen[clean] = true
		for d, parts := dir, strings.Split(path.Dir(clean), "/"); path.Dir(clean) != "."; parts = parts[1:] {
			if len(parts) == 0 {
				break
			}
			d = d + "/" + parts[0]
			if err := mkdir(d); err != nil {
				return err
			}
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		fi, err := in.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			in.Close()
			return fmt.Errorf("%s: not a regular file", src)
		}
		if err := tw.WriteHeader(hdr(dir+"/"+clean, mode, tar.TypeReg, fi.Size())); err != nil {
			in.Close()
			return err
		}
		n, err := io.Copy(tw, in)
		in.Close()
		if err != nil || n != fi.Size() {
			return fmt.Errorf("%s: changed while archiving", src)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Sync()
}
