package s3_test

import (
	"net/url"
	"strings"
	"testing"

	_ "github.com/navidrome/navidrome/adapters/gotaglib"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/storage"
	_ "github.com/navidrome/navidrome/core/storage/s3"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// TestRegistration verifies the s3 backend registers itself under the "s3" scheme and
// that storage.For resolves it. This runs without any network access.
func TestRegistration(t *testing.T) {
	st, err := storage.For("s3://music")
	if err != nil {
		t.Fatalf("storage.For(s3://music): %v", err)
	}
	if st == nil {
		t.Fatal("storage.For returned nil Storage")
	}
}

// TestFSRequiresEndpoint verifies that FS() fails clearly when no endpoint is configured,
// rather than silently succeeding (per repo convention: prefer errors over silent failure).
func TestFSRequiresEndpoint(t *testing.T) {
	// Ensure no endpoint configured for this case.
	prev := conf.Server().S3.Endpoint
	conf.Update(func(c *conf.Options) {
		c.S3.Endpoint = ""
	})
	t.Setenv("ND_S3_ENDPOINT", "")
	defer conf.Update(func(c *conf.Options) { c.S3.Endpoint = prev })

	u, _ := url.Parse("s3://music")
	_ = u
	st, err := storage.For("s3://music")
	if err != nil {
		t.Fatalf("storage.For: %v", err)
	}
	_, err = st.FS()
	if err == nil {
		t.Fatal("expected FS() to fail with no endpoint configured")
	}
	if !strings.Contains(err.Error(), "endpoint") {
		t.Errorf("expected endpoint error, got: %v", err)
	}
}

func TestS3Backend(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "S3 backend")
}

var _ = Describe("Library root", func() {
	BeforeEach(func() {
		orig := conf.Server().S3
		DeferCleanup(func() { conf.Update(func(c *conf.Options) { c.S3 = orig }) })
		conf.Update(func(c *conf.Options) { c.S3.Endpoint = "http://127.0.0.1:1" })
	})
	DescribeTable("rejects unsupported roots instead of widening the library",
		func(uri string) {
			st, err := storage.For(uri)
			Expect(err).NotTo(HaveOccurred())
			mf, err := st.FS()
			Expect(err).To(MatchError("s3: expected a bucket root (s3://bucket)"))
			Expect(mf).To(BeNil())
		},
		Entry("prefix", "s3://music/artist"),
		Entry("path-only prefix", "s3:///music/artist/"),
		Entry("query", "s3://music?prefix=artist"),
		Entry("fragment", "s3://music#other"),
		Entry("userinfo", "s3://unused:example@music"),
		Entry("port", "s3://music:9000"),
		Entry("empty", "s3://"),
	)
})
