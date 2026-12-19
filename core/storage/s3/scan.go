package s3

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/navidrome/navidrome/core/storage"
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
