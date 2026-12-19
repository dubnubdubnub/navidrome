// Package s3 implements a native S3-backed storage.Storage for Navidrome, allowing
// the music library to be read directly from S3-compatible object storage (AWS S3,
// MinIO, Garage, ...) without a FUSE mount.
//
// The library path is configured as an s3:// URI, e.g. "s3://music" (the host part of
// the URI is the bucket name). Endpoint, region, credentials and addressing style are
// taken from Navidrome configuration (the S3.* options) with environment-variable
// fallbacks so the backend can be configured without a full config file:
//
//	ND_S3_ENDPOINT, ND_S3_REGION, ND_S3_ACCESSKEY, ND_S3_SECRETKEY,
//	ND_S3_PATHSTYLE, ND_S3_USESSL, and the standard AWS_ACCESS_KEY_ID /
//	AWS_SECRET_ACCESS_KEY for credentials.
//
// This package only covers scanning + tag/embedded-cover-art reading (Phase 4a). It
// reuses the registered tag extractor (gotaglib by default) against the S3 fs.FS, since
// that extractor reads from an io.ReadSeeker and needs no local path.
package s3

import (
	"context"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/consts"
	"github.com/navidrome/navidrome/core/storage"
	"github.com/navidrome/navidrome/core/storage/local"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model/metadata"
)

// s3Storage implements storage.Storage backed by an S3-compatible bucket.
type s3Storage struct {
	u      url.URL
	bucket string

	once   sync.Once
	client *minio.Client
	initFS *s3FS
	initSt error
}

func newS3Storage(u url.URL) storage.Storage {
	// Determine the bucket. For "s3://music" the bucket is the URL host. For
	// "s3:///music" (used by some configs/tests) it ends up in the path.
	bucket := u.Host
	if bucket == "" {
		bucket = strings.Trim(u.Path, "/")
	}
	return &s3Storage{u: u, bucket: bucket}
}

func (s *s3Storage) connect() (*minio.Client, error) {
	u := s.u
	root := ""
	if u.Host == "" {
		root = "/" + s.bucket
	}
	if s.bucket == "" || strings.ContainsAny(s.bucket, "/:") || s.bucket == "." || s.bucket == ".." ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.EscapedPath() != root && u.EscapedPath() != root+"/") {
		return nil, fmt.Errorf("s3: expected a bucket root (s3://bucket)")
	}
	cfg := loadConfig()
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("s3: no endpoint configured (set S3.Endpoint or ND_S3_ENDPOINT)")
	}

	host, useSSL := normalizeEndpoint(cfg.Endpoint, cfg.UseSSL)
	opts := &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: useSSL,
		Region: cfg.Region,
	}
	if cfg.PathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	}
	client, err := minio.New(host, opts)
	if err != nil {
		return nil, fmt.Errorf("s3: creating client: %w", err)
	}
	return client, nil
}

func (s *s3Storage) FS() (storage.MusicFS, error) {
	s.once.Do(func() {
		client, err := s.connect()
		if err != nil {
			s.initSt = err
			return
		}
		s.client = client
		sfs := &s3FS{client: client, bucket: s.bucket}
		// Build the tag extractor against this fs.FS, mirroring local storage's
		// selection logic (fall back to the default if the configured one is missing).
		id := conf.Server().Scanner.Extractor
		ctor, ok := local.GetExtractor(id)
		if !ok || ctor == nil {
			if id != "" && id != consts.DefaultScannerExtractor {
				log.Warn("S3: Extractor not found, using default", "extractor", id, "default", consts.DefaultScannerExtractor)
			}
			ctor, _ = local.GetExtractor(consts.DefaultScannerExtractor)
		}
		if ctor == nil {
			s.initSt = fmt.Errorf("s3: no tag extractor registered (default %q missing)", consts.DefaultScannerExtractor)
			return
		}
		sfs.newExtractor = ctor
		sfs.extractor = ctor(sfs, "s3://"+s.bucket)
		s.initFS = sfs
	})
	if s.initSt != nil {
		return nil, s.initSt
	}
	return s.initFS, nil
}

// s3Config holds resolved connection settings.
type s3Config struct {
	Endpoint  string
	Region    string
	AccessKey string
	SecretKey string
	PathStyle bool
	UseSSL    bool
}

func loadConfig() s3Config {
	current := conf.Server().S3
	c := s3Config{
		Endpoint:  current.Endpoint,
		Region:    current.Region,
		AccessKey: current.AccessKey,
		SecretKey: current.SecretKey,
		PathStyle: current.PathStyle,
		UseSSL:    current.UseSSL,
	}
	// Environment fallbacks (useful for test harnesses / containers).
	c.Endpoint = firstNonEmpty(c.Endpoint, os.Getenv("ND_S3_ENDPOINT"))
	c.Region = firstNonEmpty(c.Region, os.Getenv("ND_S3_REGION"))
	c.AccessKey = firstNonEmpty(c.AccessKey, os.Getenv("ND_S3_ACCESSKEY"), os.Getenv("AWS_ACCESS_KEY_ID"))
	c.SecretKey = firstNonEmpty(c.SecretKey, os.Getenv("ND_S3_SECRETKEY"), os.Getenv("AWS_SECRET_ACCESS_KEY"))
	if !c.PathStyle {
		c.PathStyle = parseBoolEnv("ND_S3_PATHSTYLE")
	}
	if !c.UseSSL {
		c.UseSSL = parseBoolEnv("ND_S3_USESSL")
	}
	return c
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func parseBoolEnv(key string) bool {
	v := os.Getenv(key)
	if v == "" {
		return false
	}
	b, _ := strconv.ParseBool(v)
	return b
}

// normalizeEndpoint strips a scheme from the endpoint (minio wants host:port only) and
// infers SSL from the scheme if present.
func normalizeEndpoint(endpoint string, defaultSSL bool) (host string, useSSL bool) {
	useSSL = defaultSSL
	host = endpoint
	if strings.Contains(endpoint, "://") {
		if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
			host = u.Host
			useSSL = u.Scheme == "https"
		}
	}
	return host, useSSL
}

// s3FS implements storage.MusicFS over a single S3 bucket.
type s3FS struct {
	client       *minio.Client
	bucket       string
	extractor    local.Extractor
	newExtractor local.ExtractorConstructor
}

var (
	_ storage.MusicFS     = (*s3FS)(nil)
	_ fs.ReadDirFS        = (*s3FS)(nil)
	_ fs.StatFS           = (*s3FS)(nil)
	_ storage.URLProvider = (*s3FS)(nil)
)

func (sfs *s3FS) ReadTags(paths ...string) (map[string]metadata.Info, error) {
	return readTags(sfs, sfs.extractor, paths...)
}

func readTags(source fs.FS, extractor local.Extractor, paths ...string) (map[string]metadata.Info, error) {
	res, err := extractor.Parse(paths...)
	if err != nil {
		return nil, err
	}
	for p, v := range res {
		if v.FileInfo == nil {
			info, err := fs.Stat(source, p)
			if err != nil {
				return nil, err
			}
			v.FileInfo = s3FileInfoWrapper{info}
			res[p] = v
		}
	}
	return res, nil
}

// s3FileInfoWrapper adds a BirthTime method so the info satisfies metadata.FileInfo.
type s3FileInfoWrapper struct {
	fs.FileInfo
}

func (w s3FileInfoWrapper) BirthTime() time.Time {
	return w.FileInfo.ModTime()
}

func (sfs *s3FS) ctx() context.Context { return context.Background() }

// presignedURLExpiry is how long a presigned GET URL stays valid. S3 checks the signature
// when a request starts, not while its body streams, and every consumer presigns afresh
// per use: each transcode/probe/art extraction (a seek restarts the transcode with a new
// URL), while raw streaming and ranged seeks never use a URL at all (they read through the
// FS). So the URL only has to outlive ffmpeg's opening requests, including the extra
// range GETs a demuxer makes up front (e.g. an MP4 whose moov atom is at the end). An hour
// leaves a wide margin for that while keeping a leaked URL short-lived. The one thing it
// does not cover is ffmpeg re-requesting the URL more than an hour into a single
// transcode, which it does not do without -reconnect.
const presignedURLExpiry = time.Hour

// PresignedURL implements storage.URLProvider. It returns a time-limited HTTP(S) URL that
// grants read access to the object at the given library-relative path, suitable for handing
// to ffmpeg as an input. This is what lets transcoding work against an s3:// library without
// a local file: ffmpeg fetches the object directly over HTTP via ranged GETs.
func (sfs *s3FS) PresignedURL(ctx context.Context, name string) (string, error) {
	if !fs.ValidPath(name) {
		return "", &fs.PathError{Op: "presign", Path: name, Err: fs.ErrInvalid}
	}
	u, err := sfs.client.PresignedGetObject(ctx, sfs.bucket, name, presignedURLExpiry, url.Values{})
	if err != nil {
		return "", fmt.Errorf("s3: presigning %s: %w", name, err)
	}
	return u.String(), nil
}

func init() {
	storage.Register("s3", newS3Storage)
}
