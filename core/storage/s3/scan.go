package s3

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/minio/minio-go/v7"
	"github.com/navidrome/navidrome/core/storage"
	"github.com/navidrome/navidrome/model/metadata"
)

// scanFS keeps metadata for one scan. File contents still use ranged GETs.
type scanFS struct {
	*s3FS
	info     map[string]*s3FileInfo
	children map[string][]fs.DirEntry
}

// ForScan must finish every page before the scanner starts reconciling missing folders.
func (sfs *s3FS) ForScan(ctx context.Context) (storage.MusicFS, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	index := &scanFS{
		s3FS:     sfs,
		info:     map[string]*s3FileInfo{".": {name: ".", dir: true}},
		children: make(map[string][]fs.DirEntry),
	}
	for obj := range sfs.client.ListObjects(ctx, sfs.bucket, minio.ListObjectsOptions{Recursive: true}) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if obj.Err != nil {
			return nil, fmt.Errorf("s3: incomplete bucket listing: %w", obj.Err)
		}
		if err := index.add(obj); err != nil {
			return nil, err
		}
	}
	for _, entries := range index.children {
		slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return index, nil
}

func (s *scanFS) add(obj minio.ObjectInfo) error {
	key := strings.TrimSuffix(obj.Key, "/")
	if key == "." || !fs.ValidPath(key) {
		return fmt.Errorf("s3: object cannot be represented as a filesystem path")
	}
	fi := &s3FileInfo{name: path.Base(key), dir: key != obj.Key}
	if !fi.dir {
		fi.size, fi.modTime = obj.Size, obj.LastModified
	}
	// Parent markers are optional and can also appear explicitly on a later page.
	for key != "." {
		if old := s.info[key]; old != nil {
			if old.dir && fi.dir {
				return nil
			}
			return fmt.Errorf("s3: ambiguous object hierarchy")
		}
		s.info[key] = fi
		key = path.Dir(key)
		s.children[key] = append(s.children[key], &s3DirEntry{info: fi})
		fi = &s3FileInfo{name: path.Base(key), dir: true}
	}
	return nil
}

func (s *scanFS) lookup(op, name string) (*s3FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	fi := s.info[name]
	if fi == nil {
		return nil, &fs.PathError{Op: op, Path: name, Err: fs.ErrNotExist}
	}
	return fi, nil
}

func (s *scanFS) Stat(name string) (fs.FileInfo, error) {
	fi, err := s.lookup("stat", name)
	if err != nil {
		return nil, err
	}
	return fi, nil
}

func (s *scanFS) ReadDir(name string) ([]fs.DirEntry, error) {
	fi, err := s.lookup("readdir", name)
	if err != nil {
		return nil, err
	}
	if !fi.dir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	return slices.Clone(s.children[name]), nil
}

func (s *scanFS) Open(name string) (fs.File, error) {
	fi, err := s.lookup("open", name)
	if err != nil {
		return nil, err
	}
	if fi.dir {
		return &s3Dir{name: name, entries: slices.Clone(s.children[name]), read: true}, nil
	}
	return newS3File(s.s3FS, name, fi.size, fi.modTime), nil
}

// A tag extractor can ignore a broken file. A failed GET must still fail the batch
// so an unchanged folder can be retried on the next quick scan.
func (s *scanFS) ReadTags(paths ...string) (map[string]metadata.Info, error) {
	batch := &tagBatch{scanFS: s}
	tags, err := readTags(s, s.newExtractor(batch, "s3://"+s.bucket), paths...)
	if failure := batch.failure(); failure != nil {
		return nil, fmt.Errorf("%w: %w", storage.ErrIncompleteRead, failure)
	}
	return tags, err
}

type tagBatch struct {
	*scanFS
	mu  sync.Mutex
	err error
}

func (b *tagBatch) failure() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *tagBatch) fail(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err == nil {
		b.err = err
	}
}

func (b *tagBatch) Open(name string) (fs.File, error) {
	if err := b.failure(); err != nil {
		return nil, err
	}
	f, err := b.scanFS.Open(name)
	if err != nil {
		b.fail(err)
		return nil, err
	}
	if file, ok := f.(*s3File); ok {
		return &tagFile{s3File: file, batch: b}, nil
	}
	return f, nil
}

type tagFile struct {
	*s3File
	batch *tagBatch
}

func (f *tagFile) Read(p []byte) (int, error) {
	// TagLib can probe the same bytes repeatedly after an I/O failure.
	if err := f.batch.failure(); err != nil {
		return 0, err
	}
	n, err := f.s3File.Read(p)
	if err != nil && err != io.EOF {
		f.batch.fail(err)
	}
	return n, err
}
