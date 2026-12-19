package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/consts"
	"github.com/navidrome/navidrome/core/publicurl"
	"github.com/navidrome/navidrome/db"
	"github.com/navidrome/navidrome/log"
	"github.com/navidrome/navidrome/model"
	"github.com/navidrome/navidrome/model/request"
	"github.com/navidrome/navidrome/persistence"
	"github.com/navidrome/navidrome/tests"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

var _ = Describe("middlewares", func() {
	var ctx context.Context
	BeforeEach(func() {
		ctx = GinkgoT().Context()
	})

	Describe("robotsTXT", func() {
		var nextCalled bool
		next := func(w http.ResponseWriter, r *http.Request) {
			nextCalled = true
		}
		BeforeEach(func() {
			nextCalled = false
		})

		It("returns the robot.txt when requested from root", func() {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/robots.txt", nil)
			w := httptest.NewRecorder()

			robotsTXT(os.DirFS("tests/fixtures"))(http.HandlerFunc(next)).ServeHTTP(w, r)

			Expect(nextCalled).To(BeFalse())
			Expect(w.Body.String()).To(HavePrefix("User-agent:"))
		})

		It("allows prefixes", func() {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/app/robots.txt", nil)
			w := httptest.NewRecorder()

			robotsTXT(os.DirFS("tests/fixtures"))(http.HandlerFunc(next)).ServeHTTP(w, r)

			Expect(nextCalled).To(BeFalse())
			Expect(w.Body.String()).To(HavePrefix("User-agent:"))
		})

		It("passes through requests for other files", func() {
			r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/this_is_not_a_robots.txt_file", nil)
			w := httptest.NewRecorder()

			robotsTXT(os.DirFS("tests/fixtures"))(http.HandlerFunc(next)).ServeHTTP(w, r)

			Expect(nextCalled).To(BeTrue())
		})
	})

	Describe("serverAddressMiddleware", func() {
		var (
			nextHandler http.Handler
			middleware  http.Handler
			recorder    *httptest.ResponseRecorder
			req         *http.Request
			gotScheme   string
			gotHost     string
			gotOK       bool
		)

		BeforeEach(func() {
			gotScheme, gotHost, gotOK = "", "", false
			nextHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotScheme, gotHost, gotOK = request.ServerAddressFrom(r.Context())
				w.WriteHeader(http.StatusOK)
			})
			middleware = serverAddressMiddleware(nextHandler)
			recorder = httptest.NewRecorder()
		})

		Context("with no X-Forwarded headers", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
			})

			It("should not modify the request", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("example.com"))
				Expect(req.URL.Scheme).To(Equal("http"))
			})

			It("should record the address in the context", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(gotOK).To(BeTrue())
				Expect(gotScheme).To(Equal("http"))
				Expect(gotHost).To(Equal("example.com"))
			})
		})

		Context("with X-Forwarded-Host header", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
				req.Header.Set("X-Forwarded-Host", "forwarded.example.com")
			})

			It("should modify the request with the X-Forwarded-Host header value", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("forwarded.example.com"))
				Expect(req.URL.Scheme).To(Equal("http"))
			})
		})

		Context("with X-Forwarded-Proto header", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
				req.Header.Set("X-Forwarded-Proto", "https")
			})

			It("should modify the request with the X-Forwarded-Proto header value", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("example.com"))
				Expect(req.URL.Scheme).To(Equal("https"))
			})
		})

		Context("with X-Forwarded-Scheme header", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
				req.Header.Set("X-Forwarded-Scheme", "https")
			})

			It("should modify the request with the X-Forwarded-Scheme header value", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("example.com"))
				Expect(req.URL.Scheme).To(Equal("https"))
			})
		})

		Context("with multiple X-Forwarded headers", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
				req.Header.Set("X-Forwarded-Host", "forwarded.example.com")
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-Forwarded-Scheme", "http")
			})

			It("should modify the request with the first non-empty X-Forwarded header value", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("forwarded.example.com"))
				Expect(req.URL.Scheme).To(Equal("https"))
			})

			It("should record the forwarded address in the context", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(gotOK).To(BeTrue())
				Expect(gotScheme).To(Equal("https"))
				Expect(gotHost).To(Equal("forwarded.example.com"))
			})

			It("lets a handler build a public URL on the forwarded address", func() {
				var got string
				serverAddressMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got = publicurl.AbsoluteURL(r.Context(), "/share/img/token", nil)
				})).ServeHTTP(recorder, req)

				Expect(got).To(Equal("https://forwarded.example.com/share/img/token"))
			})
		})

		Context("with multiple values in X-Forwarded-Host header", func() {
			BeforeEach(func() {
				req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com", nil)
				req.Header.Set("X-Forwarded-Host", "forwarded1.example.com, forwarded2.example.com")
			})

			It("should modify the request with the first value in X-Forwarded-Host header", func() {
				middleware.ServeHTTP(recorder, req)
				Expect(req.Host).To(Equal("forwarded1.example.com"))
				Expect(req.URL.Scheme).To(Equal("http"))
			})
		})
	})

	Describe("clientUniqueIDMiddleware", func() {
		var (
			nextHandler http.Handler
			middleware  http.Handler
			req         *http.Request
			nextReq     *http.Request
			rec         *httptest.ResponseRecorder
		)

		BeforeEach(func() {
			nextHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				nextReq = r
			})
			middleware = clientUniqueIDMiddleware(nextHandler)
			req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			rec = httptest.NewRecorder()
		})

		Context("when the request header has the unique client ID", func() {
			BeforeEach(func() {
				req.Header.Set(consts.UIClientUniqueIDHeader, "123456")
				conf.Update(func(c *conf.Options) { c.BasePath = "/music" })
			})

			It("sets the unique client ID as a cookie and adds it to the request context", func() {
				middleware.ServeHTTP(rec, req)

				Expect(rec.Result().Cookies()).To(HaveLen(1))
				Expect(rec.Result().Cookies()[0].Name).To(Equal(consts.UIClientUniqueIDHeader))
				Expect(rec.Result().Cookies()[0].Value).To(Equal("123456"))
				Expect(rec.Result().Cookies()[0].MaxAge).To(Equal(consts.CookieExpiry))
				Expect(rec.Result().Cookies()[0].HttpOnly).To(BeTrue())
				Expect(rec.Result().Cookies()[0].Secure).To(BeTrue())
				Expect(rec.Result().Cookies()[0].SameSite).To(Equal(http.SameSiteStrictMode))
				Expect(rec.Result().Cookies()[0].Path).To(Equal("/music"))
				clientUniqueId, _ := request.ClientUniqueIdFrom(nextReq.Context())
				Expect(clientUniqueId).To(Equal("123456"))
			})
		})

		Context("when the request header does not have the unique client ID", func() {
			Context("when the request has the unique client ID in a cookie", func() {
				BeforeEach(func() {
					req.AddCookie(&http.Cookie{
						Name:  consts.UIClientUniqueIDHeader,
						Value: "123456",
					})
				})

				It("adds the unique client ID to the request context", func() {
					middleware.ServeHTTP(rec, req)

					Expect(rec.Result().Cookies()).To(BeEmpty())

					clientUniqueId, _ := request.ClientUniqueIdFrom(nextReq.Context())
					Expect(clientUniqueId).To(Equal("123456"))
				})
			})

			Context("when the request does not have the unique client ID in a cookie", func() {
				It("does not add the unique client ID to the request context", func() {
					middleware.ServeHTTP(rec, req)

					Expect(rec.Result().Cookies()).To(BeEmpty())

					clientUniqueId, _ := request.ClientUniqueIdFrom(nextReq.Context())
					Expect(clientUniqueId).To(BeEmpty())
				})
			})
		})
	})

	Describe("URLParamsMiddleware", func() {
		var (
			router      *chi.Mux
			middleware  http.Handler
			recorder    *httptest.ResponseRecorder
			testHandler http.HandlerFunc
		)

		BeforeEach(func() {
			router = chi.NewRouter()
			recorder = httptest.NewRecorder()
			testHandler = func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("OK"))
			}
		})

		Context("when request has no query parameters", func() {
			It("adds URL parameters to the request", func() {
				middleware = URLParamsMiddleware(testHandler)
				router.Mount("/", middleware)

				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/?user=1", nil)
				router.ServeHTTP(recorder, req)

				Expect(recorder.Code).To(Equal(http.StatusOK))
				Expect(recorder.Body.String()).To(Equal("OK"))
				Expect(req.URL.RawQuery).To(ContainSubstring("user=1"))
			})
		})

		Context("when request has query parameters", func() {
			It("merges URL parameters and query parameters", func() {
				router.Route("/{key}", func(r chi.Router) {
					r.Use(URLParamsMiddleware)
					r.Get("/", testHandler)
				})

				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/test?key=value", nil)
				router.ServeHTTP(recorder, req)
				Expect(recorder.Code).To(Equal(http.StatusOK))
				Expect(recorder.Body.String()).To(Equal("OK"))
				Expect(req.URL.RawQuery).To(ContainSubstring("key=value"))
				Expect(req.URL.RawQuery).To(ContainSubstring("%3Akey=test"))
			})
		})

		Context("when URL parameter has wildcard key", func() {
			It("does not include wildcard key in query parameters", func() {
				router.Route("/{t*}", func(r chi.Router) {
					r.Use(URLParamsMiddleware)
					r.Get("/", testHandler)
				})

				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/test?key=value", nil)
				router.ServeHTTP(recorder, req)

				Expect(recorder.Code).To(Equal(http.StatusOK))
				Expect(recorder.Body.String()).To(Equal("OK"))
				Expect(req.URL.RawQuery).To(ContainSubstring("key=value"))
			})
		})

		Context("when URL parameters require encoding", func() {
			It("encodes URL parameters correctly", func() {
				router.Route("/{key}", func(r chi.Router) {
					r.Use(URLParamsMiddleware)
					r.Get("/", testHandler)
				})

				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/test with space?key=another value", nil)
				router.ServeHTTP(recorder, req)

				Expect(recorder.Code).To(Equal(http.StatusOK))
				Expect(recorder.Body.String()).To(Equal("OK"))
				queryValues, _ := url.ParseQuery(req.URL.RawQuery)
				Expect(queryValues.Get(":key")).To(Equal("test with space"))
				Expect(queryValues.Get("key")).To(Equal("another value"))
			})
		})

		Context("when there are multiple URL parameters", func() {
			It("includes all URL parameters in the query string", func() {
				router.Route("/{key}/{value}", func(r chi.Router) {
					r.Use(URLParamsMiddleware)
					r.Get("/", testHandler)
				})

				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/test/value?key=other_value", nil)
				router.ServeHTTP(recorder, req)

				Expect(recorder.Code).To(Equal(http.StatusOK))
				Expect(recorder.Body.String()).To(Equal("OK"))

				queryValues, _ := url.ParseQuery(req.URL.RawQuery)
				Expect(queryValues.Get(":key")).To(Equal("test"))
				Expect(queryValues.Get(":value")).To(Equal("value"))
				Expect(queryValues.Get("key")).To(Equal("other_value"))
			})
		})
	})

	Describe("UpdateLastAccessMiddleware", func() {
		var (
			middleware     func(next http.Handler) http.Handler
			req            *http.Request
			ctx            context.Context
			ds             model.DataStore
			id             string
			lastAccessTime time.Time
		)

		callMiddleware := func(req *http.Request) {
			middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})).ServeHTTP(nil, req)
		}

		BeforeEach(func() {
			ctx = GinkgoT().Context()
			id = uuid.NewString()
			ds = persistence.New(db.Db())
			lastAccessTime = time.Now().Add(-time.Hour)
			Expect(ds.User().Put(ctx, &model.User{ID: id, UserName: "johndoe", LastAccessAt: &lastAccessTime})).
				To(Succeed())

			middleware = UpdateLastAccessMiddleware(ds)
			req, _ = http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			req = req.WithContext(request.WithUser(ctx, model.User{ID: id, UserName: "johndoe"}))
		})

		Context("when the request has a user", func() {
			It("does calls the next handler", func() {
				called := false
				middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
				})).ServeHTTP(nil, req)
				Expect(called).To(BeTrue())
			})

			It("updates the last access time", func() {
				time.Sleep(3 * time.Millisecond)

				callMiddleware(req)

				user, _ := ds.User().FindByUsername(ctx, "johndoe")
				Expect(*user.LastAccessAt).To(BeTemporally(">", lastAccessTime, time.Second))
			})

			It("skip fast successive requests", func() {
				// First request
				callMiddleware(req)
				user, _ := ds.User().FindByUsername(ctx, "johndoe")
				lastAccessTime = *user.LastAccessAt // Store the last access time

				// Second request
				time.Sleep(3 * time.Millisecond)
				callMiddleware(req)

				// The second request should not have changed the last access time
				user, _ = ds.User().FindByUsername(ctx, "johndoe")
				Expect(*user.LastAccessAt).To(BeTemporally("==", lastAccessTime))
			})
		})
		Context("when the request has no user", func() {
			It("does not update the last access time", func() {
				req = req.WithContext(ctx)
				callMiddleware(req)

				usr, _ := ds.User().FindByUsername(ctx, "johndoe")
				Expect(*usr.LastAccessAt).To(BeTemporally("==", lastAccessTime))
			})
		})
		Context("when the request is an internal call (e.g. from a plugin)", func() {
			BeforeEach(func() {
				req = req.WithContext(request.WithInternalAuth(req.Context(), "johndoe"))
			})

			It("calls the next handler", func() {
				called := false
				middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
				})).ServeHTTP(nil, req)
				Expect(called).To(BeTrue())
			})

			It("does not update the last access time", func() {
				time.Sleep(3 * time.Millisecond)

				callMiddleware(req)

				usr, _ := ds.User().FindByUsername(ctx, "johndoe")
				Expect(*usr.LastAccessAt).To(BeTemporally("==", lastAccessTime))
			})
		})
	})
	Describe("realIPMiddleware", func() {
		var resolved, remoteAddr, clientIP, extAuthUser string
		var proxyIP any
		next := func(w http.ResponseWriter, r *http.Request) {
			resolved = middleware.GetClientIP(r.Context())
			remoteAddr = r.RemoteAddr
			proxyIP = r.Context().Value(request.ReverseProxyIp)
			clientIP = ClientIP(r)
			extAuthUser = UsernameFromExtAuthHeader(r)
		}
		callWith := func(peer string, headers http.Header) {
			resolved, remoteAddr, clientIP, extAuthUser, proxyIP = "", "", "", "", nil
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/login", nil)
			r.RemoteAddr = peer
			for k, vs := range headers {
				for _, v := range vs {
					r.Header.Add(k, v)
				}
			}
			realIPMiddleware(http.HandlerFunc(next)).ServeHTTP(httptest.NewRecorder(), r)
		}
		call := func(peer string, headers map[string]string) {
			h := http.Header{}
			for k, v := range headers {
				h.Set(k, v)
			}
			callWith(peer, h)
		}

		Context("without a trusted proxy", func() {
			It("ignores client-supplied forwarding headers", func() {
				call("10.0.0.1:1234", map[string]string{
					"X-Forwarded-For": "203.0.113.5",
					"X-Real-IP":       "203.0.113.6",
					"True-Client-IP":  "203.0.113.7",
				})
				Expect(resolved).To(Equal("10.0.0.1"))
			})
			It("leaves RemoteAddr untouched", func() {
				call("10.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.5"})
				Expect(remoteAddr).To(Equal("10.0.0.1:1234"))
			})
		})

		Context("with a trusted proxy", func() {
			BeforeEach(func() {
				conf.Update(func(c *conf.Options) { c.ExtAuth.TrustedSources = "10.0.0.0/8" })
			})
			It("uses the forwarded client IP when the peer is a trusted proxy", func() {
				call("10.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.5, 10.0.0.1"})
				Expect(resolved).To(Equal("203.0.113.5"))
				Expect(remoteAddr).To(Equal("203.0.113.5"))
			})
			It("honours X-Real-IP from a trusted proxy", func() {
				call("10.0.0.1:1234", map[string]string{"X-Real-IP": "203.0.113.6"})
				Expect(resolved).To(Equal("203.0.113.6"))
			})
			It("ignores forwarding headers when the peer is not a trusted proxy", func() {
				call("198.51.100.9:1234", map[string]string{"X-Forwarded-For": "203.0.113.5"})
				Expect(resolved).To(Equal("198.51.100.9"))
				Expect(remoteAddr).To(Equal("198.51.100.9:1234"))
			})
			It("keeps the peer address in the context for external auth", func() {
				call("10.0.0.1:1234", map[string]string{"X-Forwarded-For": "203.0.113.5"})
				Expect(proxyIP).To(Equal("10.0.0.1:1234"))
			})
		})

		Context("with a trusted proxy on a unix socket", func() {
			DescribeTable("uses the forwarded client IP when the peer is the socket",
				func(trusted string) {
					conf.Update(func(c *conf.Options) {
						c.Address = "unix:/tmp/navidrome-test"
						c.ExtAuth.TrustedSources = trusted
					})
					call("@", map[string]string{"X-Forwarded-For": "203.0.113.5"})
					Expect(resolved).To(Equal("203.0.113.5"))
					Expect(remoteAddr).To(Equal("203.0.113.5"))
				},
				Entry("socket only", "@"),
				Entry("socket and a CIDR", "@,10.0.0.0/8"),
			)
		})

		Context("with a client IP header", func() {
			var clock time.Time
			BeforeEach(func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.Name = "CF-Connecting-IP"
					c.ClientIPHeader.TrustedProxies = "10.42.0.0/16"
				})
				saved := clientIPFallbackWarner
				clock = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
				clientIPFallbackWarner = &rateLimitedWarner{every: time.Minute, now: func() time.Time { return clock }}
				DeferCleanup(func() { clientIPFallbackWarner = saved })
			})
			entries := func(hook *logtest.Hook, level logrus.Level, message string) []*logrus.Entry {
				var found []*logrus.Entry
				for _, e := range hook.AllEntries() {
					if e.Level == level && strings.Contains(e.Message, message) {
						found = append(found, e)
					}
				}
				return found
			}

			It("uses the header IP when the peer is a trusted proxy", func() {
				call("10.42.1.5:40000", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
				Expect(resolved).To(Equal("203.0.113.5"))
				Expect(clientIP).To(Equal("203.0.113.5"))
				Expect(remoteAddr).To(Equal("203.0.113.5"))
				Expect(proxyIP).To(Equal("10.42.1.5:40000"))
			})

			It("accepts an IPv6 client and a v4-mapped trusted peer", func() {
				call("[::ffff:10.42.1.5]:40000", map[string]string{"CF-Connecting-IP": "2001:db8::7"})
				Expect(resolved).To(Equal("2001:db8::7"))
				Expect(remoteAddr).To(Equal("2001:db8::7"))
			})

			It("ignores the header when the peer is not a trusted proxy", func() {
				call("198.51.100.9:1234", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
				Expect(resolved).To(Equal("198.51.100.9"))
				Expect(clientIP).To(Equal("198.51.100.9"))
				Expect(remoteAddr).To(Equal("198.51.100.9:1234"))
			})

			It("ignores the header from a unix socket peer", func() {
				call("@", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
				Expect(resolved).To(BeEmpty())
				Expect(remoteAddr).To(Equal("@"))
			})

			It("ignores the other forwarding headers from a trusted proxy", func() {
				spoofs := map[string]string{
					"X-Forwarded-For": "203.0.113.5",
					"X-Real-IP":       "203.0.113.6",
					"True-Client-IP":  "203.0.113.7",
				}
				call("10.42.1.5:40000", spoofs)
				Expect(resolved).To(Equal("10.42.1.5"))
				Expect(remoteAddr).To(Equal("10.42.1.5:40000"))

				spoofs["CF-Connecting-IP"] = "198.51.100.20"
				call("10.42.1.5:40000", spoofs)
				Expect(resolved).To(Equal("198.51.100.20"))
			})

			It("does not enable header login", func() {
				call("10.42.1.5:40000", map[string]string{
					"CF-Connecting-IP": "203.0.113.5",
					"Remote-User":      "admin",
				})
				Expect(extAuthUser).To(BeEmpty())
			})

			DescribeTable("falls back to the peer when the header is not exactly one IP",
				func(values ...string) {
					callWith("10.42.1.5:40000", http.Header{"Cf-Connecting-Ip": values})
					Expect(resolved).To(Equal("10.42.1.5"))
					Expect(clientIP).To(Equal("10.42.1.5"))
					Expect(remoteAddr).To(Equal("10.42.1.5:40000"))
				},
				Entry("garbage", "not-an-ip"),
				Entry("empty", ""),
				Entry("a list", "203.0.113.5, 198.51.100.1"),
				Entry("an IP with a port", "203.0.113.5:443"),
				Entry("a CIDR", "203.0.113.0/24"),
				Entry("repeated headers", "203.0.113.5", "198.51.100.1"),
				Entry("a zoned IP", "fe80::1%eth0"),
			)

			DescribeTable("falls back to the peer when the header IP is not public",
				func(value string) {
					hook, cleanup := tests.LogHook()
					DeferCleanup(cleanup)
					log.SetLevel(log.LevelDebug)

					call("10.42.1.5:40000", map[string]string{"CF-Connecting-IP": value})
					Expect(resolved).To(Equal("10.42.1.5"))
					Expect(remoteAddr).To(Equal("10.42.1.5:40000"))
					Expect(entries(hook, logrus.DebugLevel, "Ignoring non-public client IP header")).To(HaveLen(1))
				},
				Entry("loopback", "127.0.0.1"),
				Entry("IPv6 loopback", "::1"),
				Entry("unspecified", "0.0.0.0"),
				Entry("IPv6 unspecified", "::"),
				Entry("RFC 1918 10/8", "10.1.1.6"),
				Entry("RFC 1918 172.16/12", "172.16.0.1"),
				Entry("RFC 1918 192.168/16", "192.168.1.10"),
				Entry("the pod CIDR", "10.42.0.9"),
				Entry("IPv6 ULA", "fd00::1"),
				Entry("link-local", "169.254.1.1"),
				Entry("IPv6 link-local", "fe80::1"),
				Entry("multicast", "224.0.0.1"),
				Entry("broadcast", "255.255.255.255"),
				Entry("CGNAT / Tailscale", "100.101.102.103"),
				Entry("this network", "0.1.2.3"),
				Entry("reserved", "240.0.0.1"),
				Entry("v4-mapped private", "::ffff:192.168.1.10"),
			)

			It("ignores a header IP inside TrustedProxies", func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.TrustedProxies = "10.42.0.0/16, 198.51.100.0/24"
				})
				call("10.42.1.5:40000", map[string]string{"CF-Connecting-IP": "198.51.100.7"})
				Expect(resolved).To(Equal("10.42.1.5"))
			})

			It("accepts a v4-mapped public header IP as plain IPv4", func() {
				call("10.42.1.5:40000", map[string]string{"CF-Connecting-IP": "::ffff:203.0.113.5"})
				Expect(resolved).To(Equal("203.0.113.5"))
			})

			It("never trusts a zoned link-local peer", func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.TrustedProxies = "fe80::/10"
				})
				call("[fe80::1%eth0]:40000", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
				Expect(resolved).To(Equal("fe80::1%eth0"))
			})

			Context("behind a loopback forwarder", func() {
				BeforeEach(func() {
					conf.Update(func(c *conf.Options) {
						c.ClientIPHeader.TrustedProxies = "127.0.0.1/32"
					})
				})
				It("trusts only connections from 127.0.0.1", func() {
					call("127.0.0.1:51000", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
					Expect(resolved).To(Equal("203.0.113.5"))

					for _, peer := range []string{"10.42.1.5:40000", "[::1]:51000", "127.0.0.2:51000", "100.101.102.103:443"} {
						call(peer, map[string]string{"CF-Connecting-IP": "203.0.113.5"})
						Expect(resolved).ToNot(Equal("203.0.113.5"), peer)
					}
				})
			})

			It("logs a rejected header at debug level", func() {
				hook, cleanup := tests.LogHook()
				DeferCleanup(cleanup)
				log.SetLevel(log.LevelDebug)

				callWith("10.42.1.5:40000", http.Header{"Cf-Connecting-Ip": {"203.0.113.5", "198.51.100.1"}})
				Expect(entries(hook, logrus.DebugLevel, "more than one value")).To(HaveLen(1))

				callWith("10.42.1.5:40000", http.Header{"Cf-Connecting-Ip": {"not-an-ip"}})
				Expect(entries(hook, logrus.DebugLevel, "malformed")).To(HaveLen(1))
			})

			Describe("falling back from a trusted proxy", func() {
				const warning = "Trusted proxy sent no usable client IP header"
				var hook *logtest.Hook
				BeforeEach(func() {
					var cleanup func()
					hook, cleanup = tests.LogHook() // Warn level, as in production at info
					DeferCleanup(cleanup)
				})

				DescribeTable("warns when a trusted proxy sends no usable header",
					func(problem string, values ...string) {
						h := http.Header{}
						for _, v := range values {
							h.Add("CF-Connecting-IP", v)
						}
						callWith("10.42.1.5:40000", h)
						Expect(resolved).To(Equal("10.42.1.5"))
						warns := entries(hook, logrus.WarnLevel, warning)
						Expect(warns).To(HaveLen(1))
						Expect(warns[0].Data).To(HaveKeyWithValue("problem", problem))
						Expect(warns[0].Data).To(HaveKeyWithValue("peer", "10.42.1.5:40000"))
						Expect(warns[0].Data).To(HaveKeyWithValue("header", "Cf-Connecting-Ip"))
					},
					Entry("missing (e.g. Remove visitor IP headers)", "missing"),
					Entry("Pseudo IPv4 = Overwrite Headers (240.0.0.0/4)", "not a public IP", "240.16.0.1"),
					Entry("malformed", "malformed", "garbage"),
					Entry("repeated", "more than one value", "203.0.113.5", "198.51.100.1"),
				)

				It("warns at most once a minute, then reports how many it held back", func() {
					for range 3 {
						call("10.42.1.5:40000", nil)
					}
					Expect(entries(hook, logrus.WarnLevel, warning)).To(HaveLen(1))

					clock = clock.Add(59 * time.Second)
					call("10.42.1.5:40000", nil)
					Expect(entries(hook, logrus.WarnLevel, warning)).To(HaveLen(1))

					clock = clock.Add(time.Second)
					call("10.42.1.5:40000", nil)
					warns := entries(hook, logrus.WarnLevel, warning)
					Expect(warns).To(HaveLen(2))
					Expect(warns[1].Data).To(HaveKeyWithValue("suppressedSinceLastWarning", 3))
				})

				It("does not warn for a usable header or an untrusted peer", func() {
					call("10.42.1.5:40000", map[string]string{"CF-Connecting-IP": "203.0.113.5"})
					call("198.51.100.9:1234", nil)
					call("198.51.100.9:1234", map[string]string{"CF-Connecting-IP": "garbage"})
					Expect(entries(hook, logrus.WarnLevel, warning)).To(BeEmpty())
				})
			})

			It("reads a custom header name", func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.Name = "X-Edge-Client"
				})
				call("10.42.1.5:40000", map[string]string{
					"X-Edge-Client":    "203.0.113.5",
					"CF-Connecting-IP": "198.51.100.1",
				})
				Expect(resolved).To(Equal("203.0.113.5"))
			})

			It("panics on an invalid TrustedProxies, which conf.Load rejects first", func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.TrustedProxies = "10.42.0.0"
				})
				Expect(func() { realIPMiddleware(http.HandlerFunc(next)) }).To(Panic())
			})

			Context("when ExtAuth.TrustedSources is also set", func() {
				BeforeEach(func() {
					conf.Update(func(c *conf.Options) {
						c.ExtAuth.TrustedSources = "10.0.0.0/8"
					})
				})
				It("prefers the header for a peer trusted by both", func() {
					call("10.42.1.5:40000", map[string]string{
						"CF-Connecting-IP": "203.0.113.5",
						"X-Real-IP":        "198.51.100.1",
					})
					Expect(resolved).To(Equal("203.0.113.5"))
					Expect(proxyIP).To(Equal("10.42.1.5:40000"))
				})
				It("keeps ExtAuth's forwarding headers without a valid header", func() {
					call("10.42.1.5:40000", map[string]string{"X-Real-IP": "198.51.100.1"})
					Expect(resolved).To(Equal("198.51.100.1"))
				})
				It("keeps ExtAuth's forwarding headers for a peer only ExtAuth trusts", func() {
					call("10.1.2.3:40000", map[string]string{
						"CF-Connecting-IP": "203.0.113.5",
						"X-Real-IP":        "198.51.100.1",
					})
					Expect(resolved).To(Equal("198.51.100.1"))
				})
			})
		})
	})

	Describe("client IP header startup log", func() {
		logged := func(trustedProxies string) bool {
			hook, cleanup := tests.LogHook()
			DeferCleanup(cleanup)
			log.SetLevel(log.LevelInfo)
			conf.Update(func(c *conf.Options) {
				c.ClientIPHeader.TrustedProxies = trustedProxies
			})
			(&Server{}).initRoutes()
			for _, e := range hook.AllEntries() {
				if e.Message == "Taking the client IP from a header set by trusted proxies" {
					return true
				}
			}
			return false
		}
		It("logs when there is a trusted proxy", func() {
			Expect(logged("127.0.0.1/32")).To(BeTrue())
		})
		It("does not log when the list parses to nothing", func() {
			Expect(logged(" , ")).To(BeFalse())
			Expect(logged("")).To(BeFalse())
		})
	})

	Describe("ClientAddr", func() {
		var ctx context.Context
		var addr, ip string
		BeforeEach(func() {
			ctx = GinkgoT().Context()
			conf.Update(func(c *conf.Options) { c.ExtAuth.TrustedSources = "10.0.0.0/8" })
		})
		call := func(h http.Handler, peer, xff string) {
			r := httptest.NewRequestWithContext(ctx, "POST", "/auth/login", nil)
			r.RemoteAddr = peer
			r.Header.Set("X-Forwarded-For", xff)
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
		capture := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addr, ip = ClientAddr(r), ClientIP(r)
		})

		It("returns the full resolved IPv6 address, while ClientIP keeps the /64 for rate limiting", func() {
			call(realIPMiddleware(capture), "10.0.0.1:1234", "2001:db8:1:2:3:4:5:6")
			Expect(addr).To(Equal("2001:db8:1:2:3:4:5:6"))
			Expect(ip).To(Equal("2001:db8:1:2::"))
		})

		It("falls back to the peer host without the middleware", func() {
			call(capture, "[2001:db8:1:2:3:4:5:6]:1234", "")
			Expect(addr).To(Equal("2001:db8:1:2:3:4:5:6"))
		})
	})

	Describe("ClientIPRateLimiter", func() {
		var handler http.Handler
		JustBeforeEach(func() {
			handler = realIPMiddleware(ClientIPRateLimiter(2, time.Minute)(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })))
		})
		attempt := func(peer string, header, value string) int {
			r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/auth/login", nil)
			r.RemoteAddr = peer
			r.Header.Set(header, value)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w.Code
		}

		DescribeTable("keeps one bucket per peer when the forwarding header is rotated",
			func(header string) {
				Expect(attempt("198.51.100.9:1", header, "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("198.51.100.9:2", header, "203.0.113.2")).To(Equal(http.StatusOK))
				Expect(attempt("198.51.100.9:3", header, "203.0.113.3")).To(Equal(http.StatusTooManyRequests))
			},
			Entry("X-Forwarded-For", "X-Forwarded-For"),
			Entry("X-Real-IP", "X-Real-IP"),
			Entry("True-Client-IP", "True-Client-IP"),
		)

		It("sends the X-RateLimit headers by default", func() {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequestWithContext(GinkgoT().Context(), "POST", "/auth/login", nil))
			Expect(w.Header().Get("X-RateLimit-Limit")).To(Equal("2"))
		})

		Context("behind a trusted proxy", func() {
			BeforeEach(func() {
				conf.Update(func(c *conf.Options) { c.ExtAuth.TrustedSources = "10.0.0.0/8" })
			})
			It("gives each real client its own bucket", func() {
				Expect(attempt("10.0.0.1:1", "X-Forwarded-For", "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("10.0.0.1:2", "X-Forwarded-For", "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("10.0.0.1:3", "X-Forwarded-For", "203.0.113.1")).To(Equal(http.StatusTooManyRequests))
				Expect(attempt("10.0.0.1:4", "X-Forwarded-For", "203.0.113.2")).To(Equal(http.StatusOK))
			})
		})

		Context("behind a proxy trusted for the client IP header", func() {
			BeforeEach(func() {
				conf.Update(func(c *conf.Options) {
					c.ClientIPHeader.Name = "CF-Connecting-IP"
					c.ClientIPHeader.TrustedProxies = "10.42.0.0/16"
				})
			})
			It("gives each real client its own bucket", func() {
				Expect(attempt("10.42.0.7:1", "CF-Connecting-IP", "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("10.42.1.8:2", "CF-Connecting-IP", "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("10.42.0.7:3", "CF-Connecting-IP", "203.0.113.1")).To(Equal(http.StatusTooManyRequests))
				Expect(attempt("10.42.0.7:4", "CF-Connecting-IP", "203.0.113.2")).To(Equal(http.StatusOK))
			})
			It("keeps one bucket per peer when an untrusted peer rotates the header", func() {
				Expect(attempt("198.51.100.9:1", "CF-Connecting-IP", "203.0.113.1")).To(Equal(http.StatusOK))
				Expect(attempt("198.51.100.9:2", "CF-Connecting-IP", "203.0.113.2")).To(Equal(http.StatusOK))
				Expect(attempt("198.51.100.9:3", "CF-Connecting-IP", "203.0.113.3")).To(Equal(http.StatusTooManyRequests))
			})
		})
	})
})

var _ = Describe("DecodeJSONBody", func() {
	var ctx context.Context
	BeforeEach(func() {
		ctx = GinkgoT().Context()
	})

	type payload struct {
		Name string `json:"name"`
	}
	decode := func(body string, limit int64) (*httptest.ResponseRecorder, payload, bool) {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
		var v payload
		ok := DecodeJSONBody(w, r, limit, &v)
		return w, v, ok
	}

	It("decodes one JSON value, allowing trailing whitespace", func() {
		_, v, ok := decode("{\"name\":\"Mix\"}\r\n\t ", 1024)
		Expect(ok).To(BeTrue())
		Expect(v.Name).To(Equal("Mix"))
	})

	DescribeTable("answers 400 with the reason for a body that is not exactly one JSON value",
		func(body, reason string) {
			w, _, ok := decode(body, 1024)
			Expect(ok).To(BeFalse())
			Expect(w.Code).To(Equal(http.StatusBadRequest))
			Expect(w.Body.String()).To(Equal(reason + "\n"))
		},
		Entry("empty body", "", "Request body must not be empty"),
		Entry("truncated JSON", `{"name":`, "Request body contains badly-formed JSON"),
		Entry("a syntax error", `{"name":"Mix",}`, "Request body contains badly-formed JSON (at position 15)"),
		Entry("a wrong field type", `{"name":1}`, `Request body contains an invalid value for the "name" field (at position 9)`),
		Entry("trailing garbage", `{"name":"Mix"} x`, "Request body must only contain a single JSON value"),
		Entry("a second JSON value", `{"name":"Mix"}{"name":"Other"}`, "Request body must only contain a single JSON value"),
	)

	It("answers 413 with the limit for a body over it", func() {
		w, _, ok := decode(`{"name":"`+strings.Repeat("x", 64)+`"}`, 32)
		Expect(ok).To(BeFalse())
		Expect(w.Code).To(Equal(http.StatusRequestEntityTooLarge))
		Expect(w.Body.String()).To(Equal("Request body must not be larger than 32 bytes\n"))
	})
})
