package s3_test

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func withServer(uri string, handler http.HandlerFunc) storage.MusicFS {
	GinkgoHelper()
	server := httptest.NewServer(handler)
	DeferCleanup(server.Close)
	orig := conf.Server().S3
	DeferCleanup(func() { conf.Update(func(c *conf.Options) { c.S3 = orig }) })
	conf.Update(func(c *conf.Options) {
		c.S3.Endpoint = server.URL
		c.S3.Region = "us-east-1"
		c.S3.PathStyle = true
		c.S3.AccessKey = "test"
		c.S3.SecretKey = "test"
	})
	st, err := storage.For(uri)
	Expect(err).NotTo(HaveOccurred())
	mf, err := st.FS()
	Expect(err).NotTo(HaveOccurred())
	return mf
}

func rejectList(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte("<Error><Code>AccessDenied</Code><Message>denied list</Message></Error>"))
}

var _ = Describe("Directory existence", func() {
	It("preserves list errors after a missing object", func() {
		mf := withServer("s3://music", rejectList)
		_, err := mf.Open("artist")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, fs.ErrNotExist)).To(BeFalse())
		Expect(err.Error()).To(ContainSubstring("denied list"))
		_, err = fs.Stat(mf, "artist")
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, fs.ErrNotExist)).To(BeFalse())
		Expect(err.Error()).To(ContainSubstring("denied list"))
	})
})
