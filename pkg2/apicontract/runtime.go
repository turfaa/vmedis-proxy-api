package apicontract

import (
	"bytes"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/docs"
)

// Checker checks real requests and responses against the spec, in tests
// that run handlers: parameters, request bodies with no undeclared field,
// statuses, response bodies with no undeclared field, and documented
// response headers. A request the handler refused with a 4xx may break the
// spec on purpose, so only its response is checked.
type Checker struct {
	t      testing.TB
	spec   *Spec
	prefix string

	mu   sync.Mutex
	seen map[string]bool
}

// NewChecker checks requests to a router mounted at prefix (e.g.
// "/api/v1" for routes registered as "/sales/units"; "" for the server's).
func NewChecker(t testing.TB, spec *Spec, prefix string) *Checker {
	return &Checker{t: t, spec: spec, prefix: prefix, seen: map[string]bool{}}
}

var (
	docsOnce sync.Once
	docsSpec *Spec
	docsErr  error
)

// Middleware checks every request the gin engine serves against
// docs/openapi.yaml, as if its routes were mounted at prefix. Add it right
// after gin.New(), before the routes:
//
//	router := gin.New()
//	router.Use(apicontract.Middleware(t, "/api/v1"))
func Middleware(t testing.TB, prefix string) gin.HandlerFunc {
	t.Helper()
	docsOnce.Do(func() { docsSpec, docsErr = LoadSpec(docs.OpenAPISpec) })
	if docsErr != nil {
		t.Fatal(docsErr)
	}
	c := NewChecker(t, docsSpec, prefix)
	return c.Gin
}

// Gin is the checker as gin middleware.
func (c *Checker) Gin(g *gin.Context) {
	body, _ := io.ReadAll(g.Request.Body)
	g.Request.Body = io.NopCloser(bytes.NewReader(body))
	rec := &recorder{ResponseWriter: g.Writer}
	g.Writer = rec
	g.Next()

	// The route's own template, not a match on the URL: a catch-all such
	// as *invoice_number may hold slashes.
	method, path := g.Request.Method, c.prefix+GinPath(g.FullPath())
	op, ok := c.spec.Operation(method, path)
	if !ok {
		c.t.Errorf("%s %s isn't in the spec", method, path)
		return
	}
	vars := map[string]string{}
	for _, p := range g.Params {
		vars[p.Key] = strings.TrimPrefix(p.Value, "/")
	}
	c.check(op, vars, g.Request, body, g.Writer.Status(), g.Writer.Header(), rec.body.Bytes())
}

var ginParam = regexp.MustCompile(`[:*]([A-Za-z0-9_]+)`)

// GinPath turns a gin route ("/files/:id", "/invoices/*number") into an
// OpenAPI path template ("/files/{id}", "/invoices/{number}").
func GinPath(route string) string {
	return ginParam.ReplaceAllString(route, "{$1}")
}

type recorder struct {
	gin.ResponseWriter
	body bytes.Buffer
}

func (r *recorder) Write(b []byte) (int, error) {
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

func (r *recorder) WriteString(s string) (int, error) {
	r.body.WriteString(s)
	return r.ResponseWriter.WriteString(s)
}

func (c *Checker) check(op Operation, vars map[string]string, r *http.Request, body []byte, status int, header http.Header, respBody []byte) {
	c.t.Helper()
	c.mu.Lock()
	c.seen[op.String()] = true
	c.mu.Unlock()

	var errs []string
	if status < 400 || status >= 500 {
		errs = append(errs, c.spec.CheckRequest(op, vars, r.URL.Query(), r.Header)...)
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") || len(body) > 0 {
			errs = append(errs, c.spec.CheckRequestBody(op, body)...)
		}
	}
	errs = append(errs, c.spec.CheckResponse(op, status, header, respBody)...)
	for _, e := range errs {
		c.t.Errorf("%s (%s): %s", op, r.URL, e)
	}
}

// Seen lists the operations requested so far.
func (c *Checker) Seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Sorted(maps.Keys(c.seen))
}
