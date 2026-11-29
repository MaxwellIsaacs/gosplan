package clean

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// IsCacheDir reports whether path is a regenerable build dir by clean's
// rules (cacheDirs by base name; target/ needs a sibling Cargo.toml). It does
// not ask git whether the dir is tracked: sizing wants the cheap answer.
func IsCacheDir(path string) bool {
	name := filepath.Base(path)
	if !cacheDirs[name] {
		return false
	}
	if name == "target" {
		_, err := os.Stat(filepath.Join(filepath.Dir(path), "Cargo.toml"))
		return err == nil
	}
	return true
}

// DiskUsageUntil is DiskUsage that stops walking at deadline (zero: never)
// and says so, in which case the size is a lower bound.
func DiskUsageUntil(path string, deadline time.Time) (n int64, truncated bool) {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if !deadline.IsZero() && time.Now().After(deadline) {
			truncated = true
			return fs.SkipAll
		}
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			n += st.Blocks * 512
		} else {
			n += fi.Size()
		}
		return nil
	})
	return n, truncated
}

// LargestCache finds the biggest single cache dir (IsCacheDir) under root,
// never following symlinks, and stops at deadline (truncated: the answer is
// a lower bound). A found cache dir is sized whole and not descended into.
func LargestCache(root string, deadline time.Time) (path string, bytes int64, truncated bool) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if !deadline.IsZero() && time.Now().After(deadline) {
			truncated = true
			return fs.SkipAll
		}
		if err != nil || !d.IsDir() || p == root {
			return nil
		}
		if d.Name() == ".git" {
			return fs.SkipDir
		}
		if !IsCacheDir(p) {
			return nil
		}
		n, cut := DiskUsageUntil(p, deadline)
		if n > bytes {
			path, bytes = p, n
		}
		if cut {
			truncated = true
			return fs.SkipAll
		}
		return fs.SkipDir
	})
	return path, bytes, truncated
}
