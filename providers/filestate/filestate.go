// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestate is a provider.StateStore in a directory (a home lab).
// It has no queue and no launcher code, so that the doctor of the jobvm CLI
// can read the state without them (the design notes).
package filestate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/provider"
)

// FileState is a provider.StateStore in a directory: one file for each
// key. It is for one controller process on one host (a home lab), next to
// the journal queue. The version is a hash of the file content; a mutex
// makes the check and the write one step.
//
// The file of a key is keys/ESCAPED.json, with the key escaped by
// url.PathEscape: two keys never have the same file. Before, the file was
// KEY.json in Dir, with "/" changed to "_", so the keys "a/b" and "a_b"
// had the same file. Get reads that old file when the new file does not
// exist. The next Put writes the new file and removes the old file.
type FileState struct {
	Dir string
	mu  sync.Mutex
}

var _ provider.StateStore = (*FileState)(nil)

// keysDir is the subdirectory of the files with escaped names. An old
// file is never in it, so an old name and a new name never mix.
const keysDir = "keys"

// paths returns the file of the key and the old file of the key.
func (f *FileState) paths(key string) (cur, old string, err error) {
	if key == "" || strings.Contains(key, "..") {
		return "", "", fmt.Errorf("state: bad key %q", key)
	}
	return filepath.Join(f.Dir, keysDir, url.PathEscape(key)+".json"),
		filepath.Join(f.Dir, strings.ReplaceAll(key, "/", "_")+".json"), nil
}

// read returns the content of the key: the new file, else the old file.
// ok is false when neither file exists.
func read(cur, old string) (b []byte, ok bool, err error) {
	for _, p := range []string{cur, old} {
		b, err := os.ReadFile(p)
		if err == nil {
			return b, true, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, false, err
		}
	}
	return nil, false, nil
}

// Get implements provider.StateStore.
func (f *FileState) Get(_ context.Context, key string) ([]byte, string, error) {
	cur, old, err := f.paths(key)
	if err != nil {
		return nil, "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok, err := read(cur, old)
	if err != nil || !ok {
		return nil, "", err
	}
	return b, provider.Version(b), nil
}

// Put implements provider.StateStore.
func (f *FileState) Put(_ context.Context, key string, value []byte, version string) error {
	p, old, err := f.paths(key)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, exists, err := read(p, old)
	if err != nil {
		return err
	}
	if (!exists && version != "") || (exists && version != provider.Version(cur)) {
		return fmt.Errorf("state %s: %w", key, provider.ErrStateConflict)
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(value)
	// Sync before the rename: after a power loss, the file has the old
	// value or the new value, not an empty file.
	serr := tmp.Sync()
	cerr := tmp.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	// The new file has the value now, so Get does not read the old file
	// again. The Put is done: an old file that stays does no harm.
	_ = os.Remove(old)
	return nil
}

var _ provider.StatePruner = (*FileState)(nil)

// pruneBatch is the count of directory entries that PruneOlder reads in
// one step.
const pruneBatch = 256

// PruneOlder implements provider.StatePruner. The last write of a key is
// the modification time of its file: Put writes a new file and renames
// it, and Get does not change the file. PruneOlder looks at the files in
// keys/ and at the old files in Dir. For each file of a key with a
// prefix, it holds the mutex, reads the modification time again and
// removes the file only when that time is before the time before. Thus a
// Put during the prune is never lost. It stops after max removed files.
func (f *FileState) PruneOlder(ctx context.Context, prefixes []string, before time.Time, max int) (int, error) {
	if max <= 0 || len(prefixes) == 0 {
		return 0, nil
	}
	n := 0
	// The new files: the name is the escaped key.
	cur, err := f.pruneDir(ctx, filepath.Join(f.Dir, keysDir), func(name string) bool {
		key, err := url.PathUnescape(name)
		return err == nil && hasAnyPrefix(key, prefixes)
	}, before, max)
	n += cur
	if err != nil || n >= max {
		return n, err
	}
	// The old files: the name is the key with "/" changed to "_".
	old := make([]string, len(prefixes))
	for i, p := range prefixes {
		old[i] = strings.ReplaceAll(p, "/", "_")
	}
	o, err := f.pruneDir(ctx, f.Dir, func(name string) bool { return hasAnyPrefix(name, old) }, before, max-n)
	return n + o, err
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// pruneDir removes at most max files NAME.json in dir that match and that
// are older than before. A missing dir is no error.
func (f *FileState) pruneDir(ctx context.Context, dir string, match func(name string) bool, before time.Time, max int) (int, error) {
	d, err := os.Open(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer d.Close()
	n := 0
	for n < max {
		if err := ctx.Err(); err != nil {
			return n, err
		}
		ents, rerr := d.ReadDir(pruneBatch)
		for _, e := range ents {
			name, ok := strings.CutSuffix(e.Name(), ".json")
			if !ok || !e.Type().IsRegular() || !match(name) {
				continue
			}
			removed, err := f.removeIfOlder(filepath.Join(dir, e.Name()), before)
			if err != nil {
				return n, err
			}
			if removed {
				if n++; n >= max {
					return n, nil
				}
			}
		}
		if errors.Is(rerr, io.EOF) {
			return n, nil
		}
		if rerr != nil {
			return n, rerr
		}
	}
	return n, nil
}

// removeIfOlder removes the file p when its modification time is before
// the time before. It holds the mutex, so no Put of the key runs between
// the check and the remove.
func (f *FileState) removeIfOlder(p string, before time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || !fi.ModTime().Before(before) {
		return false, nil
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return true, nil
}
