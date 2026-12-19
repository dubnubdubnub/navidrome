package s3_test

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"sync/atomic"

	"github.com/navidrome/navidrome/core/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func prepare(ctx context.Context, mf storage.MusicFS) (storage.MusicFS, error) {
	GinkgoHelper()
	source, ok := mf.(storage.ScanSource)
	Expect(ok).To(BeTrue(), "S3 must enumerate before the scanner can mark files missing")
	return source.ForScan(ctx)
}

const firstPage = "<ListBucketResult><Name>music</Name><IsTruncated>true</IsTruncated><NextContinuationToken>more</NextContinuationToken><Contents><Key>artist/z.flac</Key><Size>32</Size></Contents></ListBucketResult>"

var _ = Describe("Scan listing", func() {
	It("rejects an unavailable first page", func(ctx SpecContext) {
		indexed, err := prepare(ctx, withServer("s3://music", rejectList))
		Expect(err).To(HaveOccurred())
		Expect(indexed).To(BeNil())
	})
	It("discards the whole index on a later page error", func(ctx SpecContext) {
		var rejected atomic.Bool
		var calls atomic.Int32
		mf := withServer("s3://music/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("continuation-token") == "more" {
				rejected.Store(true)
				rejectList(w, r)
				return
			}
			if calls.Add(1) != 1 {
				rejectList(w, r)
				return
			}
			_, _ = io.WriteString(w, firstPage)
		})
		indexed, err := prepare(ctx, mf)
		Expect(rejected.Load()).To(BeTrue())
		Expect(err).To(HaveOccurred())
		Expect(indexed).To(BeNil())
	})
	It("preserves cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		indexed, err := prepare(ctx, withServer("s3://music", rejectList))
		Expect(err).To(MatchError(context.Canceled))
		Expect(indexed).To(BeNil())
	})
	It("walks a complete sorted hierarchy without further lookups", func(ctx SpecContext) {
		var calls atomic.Int32
		mf := withServer("s3:///music", func(w http.ResponseWriter, r *http.Request) {
			switch calls.Add(1) {
			case 1:
				_, _ = io.WriteString(w, firstPage)
			case 2:
				_, _ = io.WriteString(w, "<ListBucketResult><Name>music</Name><IsTruncated>false</IsTruncated><Contents><Key>empty/</Key></Contents><Contents><Key>artist/</Key></Contents><Contents><Key>artist/album/a.flac</Key><Size>40</Size></Contents></ListBucketResult>")
			default:
				rejectList(w, r)
			}
		})
		indexed, err := prepare(ctx, mf)
		Expect(err).NotTo(HaveOccurred())
		var paths []string
		Expect(fs.WalkDir(indexed, ".", func(name string, e fs.DirEntry, err error) error {
			paths = append(paths, name)
			return err
		})).To(Succeed())
		Expect(paths).To(Equal([]string{".", "artist", "artist/album", "artist/album/a.flac", "artist/z.flac", "empty"}))
		info, err := fs.Stat(indexed, "artist/album/a.flac")
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Size()).To(Equal(int64(40)))
		_, err = fs.Stat(indexed, "artist/nonexistent")
		Expect(err).To(MatchError(fs.ErrNotExist))
		f, err := indexed.Open("artist")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(f.Close)
		entries, err := f.(fs.ReadDirFile).ReadDir(1)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
		Expect(entries[0].Name()).To(Equal("album"))
		Expect(calls.Load()).To(Equal(int32(2)))
	})
	DescribeTable("rejects ambiguous hierarchies", func(key string) {
		mf := withServer("s3://music", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "<ListBucketResult><Contents><Key>artist/record.flac</Key></Contents><Contents><Key>"+key+"</Key></Contents></ListBucketResult>")
		})
		indexed, err := prepare(context.Background(), mf)
		Expect(err).To(HaveOccurred())
		Expect(indexed).To(BeNil())
	}, Entry("directory shadowed by file", "artist"), Entry("file shadowed by directory", "artist/record.flac/child"), Entry("ambiguous relative key", "artist/../bad"))
})

var _ = Describe("Scan metadata reads", func() {
	DescribeTable("distinguishes object read failures from malformed audio",
		func(mode string, wantErr bool) {
			var reads atomic.Int32
			mf := withServer("s3://music", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("list-type") == "2" {
					_, _ = io.WriteString(w, "<ListBucketResult><Contents><Key>album/track.flac</Key><Size>1024</Size></Contents></ListBucketResult>")
					return
				}
				if r.Method == http.MethodHead {
					w.Header().Set("Content-Length", "1024")
					w.Header().Set("Last-Modified", "Tue, 17 Nov 2026 12:34:56 GMT")
					return
				}
				reads.Add(1)
				if mode == "denied" {
					rejectList(w, r)
					return
				}
				n := 1024
				if mode == "short" {
					n = 512
				}
				w.Header().Set("Last-Modified", "Tue, 17 Nov 2026 12:34:56 GMT")
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(make([]byte, n))
			})
			indexed, err := prepare(context.Background(), mf)
			Expect(err).NotTo(HaveOccurred())
			tags, err := indexed.ReadTags("album/track.flac")
			Expect(reads.Load()).To(BeNumerically(">", 0))
			if wantErr {
				Expect(reads.Load()).To(Equal(int32(1)))
				Expect(err).To(MatchError(storage.ErrIncompleteRead))
				Expect(tags).To(BeNil())
			} else {
				Expect(err).NotTo(HaveOccurred())
				Expect(tags).To(BeEmpty())
			}
		},
		Entry("denied GET", "denied", true),
		Entry("short GET", "short", true),
		Entry("unparseable audio", "malformed", false),
	)
})
