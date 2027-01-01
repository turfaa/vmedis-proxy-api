package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// Planted secrets: none may appear in any answer.
const (
	secretKey   = "plantedGatewayKey0123456789abcdef"
	secretReg   = "plantedReg77"
	secretToken = "eyJplantedSessionToken0123456789ABCDEFGHIJ"
)

var secrets = []string{secretKey, secretReg}

type fakeCaller struct {
	answer string
	err    error
	calls  atomic.Int32
	params map[string]any
}

func (f *fakeCaller) CallRaw(_ context.Context, _ string, params map[string]any, _ vmedisv2.RawOptions) (json.RawMessage, error) {
	f.calls.Add(1)
	f.params = params
	if f.err != nil {
		return nil, f.err
	}
	return json.RawMessage(f.answer), nil
}

// The report app's dashboard lists its layout's code, which holds the menu:
// vmedis menu links and the app pages they open. Made up, like the real
// one's shape.
const dashboardHTML = `<html><script src="/_next/static/chunks/webpack-aaa.js"></script>
<script src="/_next/static/chunks/app/%5Bd%5D/dashboard/layout-ccc.js"></script></html>`

const layoutChunk = `let r={"/ap-hutang-obat":"dashboard/34/apt-hutang-obat","/apt-hutang-obat-v2":"dashboard/34/apt-hutang-obat",` +
	`"/laporan-retur-penjualan-obat":"dashboard/25/kl-lap-retur-penjualan-obat-v2","/apt-lap-returpenjualanobat-batch-v2":"dashboard/25/kl-lap-retur-penjualan-obat-v2",` +
	`"/kl-lap-retur-penjualan-obat-v2":"dashboard/25/kl-lap-retur-penjualan-obat-v2","/ap-hutang-obat":"dashboard/34/apt-hutang-obat"};` +
	`x({mutationUrl:"menu/menu3-v2",mutationParams:{a:t.app_id,reg:"` + secretReg + `"}})`

const reportHTML = `<html><script src="/_next/static/chunks/webpack-aaa.js"></script>
<script src="/_next/static/chunks/app/%5Bd%5D/dashboard/34/apt-hutang-obat/page-bbb.js"></script></html>`

const pageChunk = `x({apiUrl:"hutang-obat/index",requestParams:{a:r,reg:"` + secretReg + `",key:"` + secretKey + `",tgl:t}});` +
	`y({mutationUrl:"hutang-obat/create",mutationParams:{a:r,hutoid:e}});y({apiUrl:"backend-custom/customjson"})`

const sharedChunk = `z({apiUrl:"log-user/create-baru"});z({apiUrl:"hutang-obat/index"})`

type env struct {
	service *Service
	caller  *fakeCaller
	db      *gorm.DB
	report  *httptest.Server
	served  atomic.Int32
	// menuServed counts the dashboard's downloads: the menu is cached.
	menuServed atomic.Int32
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{
		caller: &fakeCaller{answer: `{"data":[]}`},
	}

	e.report = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.served.Add(1)
		switch r.URL.EscapedPath() {
		case "/aulia/dashboard/":
			e.menuServed.Add(1)
			_, _ = w.Write([]byte(dashboardHTML))
		case "/_next/static/chunks/app/%5Bd%5D/dashboard/layout-ccc.js":
			_, _ = w.Write([]byte(layoutChunk))
		case "/aulia/dashboard/34/apt-hutang-obat/":
			_, _ = w.Write([]byte(reportHTML))
		case "/_next/static/chunks/app/%5Bd%5D/dashboard/34/apt-hutang-obat/page-bbb.js":
			_, _ = w.Write([]byte(pageChunk))
		case "/_next/static/chunks/webpack-aaa.js":
			_, _ = w.Write([]byte(sharedChunk))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(e.report.Close)

	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	lookup := NewLookup("aulia", rdb, secrets)
	lookup.reportBase = e.report.URL

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.VmedisExplorerCall{}); err != nil {
		t.Fatal(err)
	}
	e.db = db
	e.service = NewService(lookup, e.caller, db, secrets)
	return e
}

func (e *env) router(t *testing.T) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := NewApiHandler(e.service)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		auth.SetGinContext(c, auth.User{Email: "admin@example.com", Role: auth.RoleAdmin})
	})
	r.Use(apicontract.Middleware(t, "/api/v1/vmedis/explorer"))
	r.GET("/pages", h.Pages)
	r.GET("/page", h.Page)
	r.GET("/endpoint", h.Endpoint)
	r.POST("/read", h.Read)
	r.POST("/approved-calls", h.ApprovedCall)
	return r
}

func do(r http.Handler, method, path, body string, headers ...string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	r.ServeHTTP(w, req)
	return w
}

func assertNoSecrets(t *testing.T, body string) {
	t.Helper()
	for _, s := range []string{secretKey, secretReg, secretToken} {
		if strings.Contains(body, s) {
			t.Fatalf("a planted secret leaked: %s", body)
		}
	}
}

func TestPages(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	w := do(r, http.MethodGet, "/pages", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var res PagesResponse
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	want := []MenuPage{
		{Page: "/apt-hutang-obat-v2", Title: "Hutang obat", Aliases: []string{"/ap-hutang-obat", "/apt-hutang-obat-v2"}, AppPath: "/aulia/dashboard/34/apt-hutang-obat/"},
		{
			Page: "/apt-lap-returpenjualanobat-batch-v2", Title: "Laporan retur penjualan obat",
			Aliases: []string{"/apt-lap-returpenjualanobat-batch-v2", "/kl-lap-retur-penjualan-obat-v2", "/laporan-retur-penjualan-obat"},
			AppPath: "/aulia/dashboard/25/kl-lap-retur-penjualan-obat-v2/",
		},
	}
	if !reflect.DeepEqual(res.Pages, want) {
		t.Fatalf("pages = %+v, want %+v", res.Pages, want)
	}
	assertNoSecrets(t, w.Body.String())

	w = do(r, http.MethodGet, "/pages?q=retur", "")
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.Pages) != 1 || res.Pages[0].Page != want[1].Page {
		t.Fatalf("q=retur: %+v", res.Pages)
	}

	// Words find a page by its links too.
	w = do(r, http.MethodGet, "/pages?q=hutang+obat", "")
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if len(res.Pages) != 1 || res.Pages[0].Page != want[0].Page {
		t.Fatalf("q=hutang obat: %+v", res.Pages)
	}

	// The menu is cached.
	if e.menuServed.Load() != 1 {
		t.Fatalf("menu read %d times, want 1", e.menuServed.Load())
	}
}

func TestPageFindsEndpointsWithoutSecrets(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	w := do(r, http.MethodGet, "/page?page=/apt-hutang-obat-v2", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	var res PageResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.AppPath != "/aulia/dashboard/34/apt-hutang-obat/" || res.Title != "Hutang obat" {
		t.Fatalf("page = %+v", res)
	}

	got := map[string]ClassedEndpoint{}
	for _, ep := range res.Endpoints {
		got[ep.Endpoint] = ep
	}
	checks := []struct {
		endpoint, source, class string
		usedByProxy, warning    bool
	}{
		{"hutang-obat/index", SourcePage, ClassRead, true, false},
		{"hutang-obat/create", SourcePage, ClassNeedsApproval, false, false},
		{"backend-custom/customjson", SourcePage, ClassNeedsApproval, false, true},
		{"log-user/create-baru", SourceShared, ClassNeedsApproval, false, true},
	}
	if len(got) != len(checks) {
		t.Fatalf("endpoints = %+v", res.Endpoints)
	}
	for _, c := range checks {
		ep, ok := got[c.endpoint]
		if !ok || ep.Source != c.source || ep.Class != c.class || ep.UsedByProxy != c.usedByProxy || (ep.Warning != "") != c.warning {
			t.Errorf("%s = %+v, want %+v", c.endpoint, ep, c)
		}
	}
	if !strings.Contains(got["hutang-obat/index"].Excerpt, "requestParams") {
		t.Errorf("excerpt has no code around the name: %q", got["hutang-obat/index"].Excerpt)
	}

	// Cached: a second look downloads nothing; refresh does.
	served := e.served.Load()
	do(r, http.MethodGet, "/page?page=/apt-hutang-obat-v2", "")
	if e.served.Load() != served {
		t.Fatal("a cached page was downloaded again")
	}
	// Another of its links is the same page, from the same cache.
	w = do(r, http.MethodGet, "/page?page=/ap-hutang-obat", "")
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if e.served.Load() != served || res.Page != "/apt-hutang-obat-v2" {
		t.Fatalf("an alias: page %q, downloads %d→%d", res.Page, served, e.served.Load())
	}
	do(r, http.MethodGet, "/page?page=/apt-hutang-obat-v2&refresh=true", "")
	if e.served.Load() == served {
		t.Fatal("refresh didn't download the page")
	}

	// Found in a page, the endpoint now has its pages, and rule 4 no longer
	// applies to it.
	w = do(r, http.MethodGet, "/endpoint?name=hutang-obat/create", "")
	var info EndpointInfo
	_ = json.Unmarshal(w.Body.Bytes(), &info)
	if len(info.Pages) != 1 || info.Pages[0] != "/apt-hutang-obat-v2" || !strings.HasPrefix(info.Reason, "rule 5") {
		t.Fatalf("endpoint = %+v", info)
	}
}

func TestPageErrors(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)
	for path, status := range map[string]int{
		"/page?page=apt-hutang-obat-v2":                   http.StatusBadRequest,
		"/page?page=/../x-v2":                             http.StatusBadRequest,
		"/page?page=/Jurnal":                              http.StatusBadRequest,
		"/page?page=/apt-unknown-v2":                      http.StatusNotFound,
		"/page?page=/apt-lap-returpenjualanobat-batch-v2": http.StatusBadGateway,
		"/endpoint?name=a/b/c":                            http.StatusBadRequest,
	} {
		w := do(r, http.MethodGet, path, "")
		if w.Code != status {
			t.Errorf("%s: status %d, want %d: %s", path, w.Code, status, w.Body)
		}
	}
}

func TestDownloadOnlyFromAllowedHosts(t *testing.T) {
	l := NewLookup("aulia", nil, nil)
	for _, u := range []string{"http://report.vmedis.com/x", "https://evil.example.com/x", "https://report.vmedis.com:8443/x", "file:///etc/passwd"} {
		if _, err := l.download(context.Background(), u); err == nil || !strings.Contains(err.Error(), "not an allowed address") {
			t.Errorf("download(%s) = %v, want refused", u, err)
		}
	}
}

func TestRead(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	rows := make([]string, 30)
	for i := range rows {
		note := `"catatan"`
		if i%3 == 0 {
			note = `""`
		}
		rows[i] = `{"id":` + string(rune('0'+i%10)) + `,"note":` + note + `,"access_token":"` + secretToken + `","kunci":"` + secretKey + `"}`
	}
	e.caller.answer = `{"data":[` + strings.Join(rows, ",") + `],"total":30}`

	w := do(r, http.MethodPost, "/read", `{"endpoint":"hutang-obat/index","params":{"tgl":"2026-12-01","filter":{"q":"x"}},"maxRows":5}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	var res ReadResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.RowsReceived != 30 || !res.Trimmed {
		t.Fatalf("rowsReceived %d trimmed %v", res.RowsReceived, res.Trimmed)
	}
	if n := len(res.Response.(map[string]any)["data"].([]any)); n != 5 {
		t.Fatalf("rows shown %d, want 5", n)
	}
	var note Field
	for _, f := range res.Fields {
		if f.Path == "data[].note" {
			note = f
		}
	}
	if note.SeenIn != 30 || note.EmptyIn != 10 || len(note.Types) != 1 || note.Types[0] != "string" {
		t.Fatalf("note field = %+v (over every row, before trimming)", note)
	}

	// The caller's parameters reach vmedis as given.
	if e.caller.params["tgl"] != "2026-12-01" {
		t.Fatalf("params = %v", e.caller.params)
	}
}

func TestReadRefusals(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	cases := []struct {
		name, body string
		status     int
	}{
		{"invalid name", `{"endpoint":"a/b/c"}`, http.StatusBadRequest},
		{"change", `{"endpoint":"jurnal/create"}`, http.StatusForbidden},
		{"unknown", `{"endpoint":"x/list"}`, http.StatusForbidden},
		{"too many rows", `{"endpoint":"jurnal/list","maxRows":201}`, http.StatusBadRequest},
		{"params not an object", `{"endpoint":"jurnal/list","params":[1]}`, http.StatusBadRequest},
		{"a", `{"endpoint":"jurnal/list","params":{"a":"1"}}`, http.StatusBadRequest},
		{"login_a", `{"endpoint":"jurnal/list","params":{"login_a":"1"}}`, http.StatusBadRequest},
		{"reg", `{"endpoint":"jurnal/list","params":{"REG":"1"}}`, http.StatusBadRequest},
		{"uid", `{"endpoint":"jurnal/list","params":{"uid":1}}`, http.StatusBadRequest},
		{"login_uid", `{"endpoint":"jurnal/list","params":{"login_uid":1}}`, http.StatusBadRequest},
		{"nested", `{"endpoint":"jurnal/list","params":{"filter":{"a":"1"}}}`, http.StatusBadRequest},
		// Names PHP reads as an identity parameter.
		{"a[]", `{"endpoint":"jurnal/list","params":{"a[]":"1"}}`, http.StatusBadRequest},
		{"login.a", `{"endpoint":"jurnal/list","params":{"login.a":"1"}}`, http.StatusBadRequest},
		{"Login A", `{"endpoint":"jurnal/list","params":{" Login A ":"1"}}`, http.StatusBadRequest},
		{"uid[0]", `{"endpoint":"jurnal/list","params":{"x":{"uid[0]":"1"}}}`, http.StatusBadRequest},
		{"nested in a list", `{"endpoint":"jurnal/list","params":{"rows":[{"x":1},{"deep":{"reg":"1"}}]}}`, http.StatusBadRequest},
	}
	for _, name := range []string{
		"backend-custom/customapiredis", "backend-custom/customjson", "redisvmedis/getdomaininduk-redis",
		"redisvmedis/identitasapotek", "log-user/create-baru", "log-user/index", "penjualan-obat-v3/renew-token",
	} {
		cases = append(cases, struct {
			name, body string
			status     int
		}{"rule 2 " + name, `{"endpoint":"` + name + `"}`, http.StatusForbidden})
	}

	for _, c := range cases {
		w := do(r, http.MethodPost, "/read", c.body)
		if w.Code != c.status {
			t.Errorf("%s: status %d, want %d: %s", c.name, w.Code, c.status, w.Body)
		}
	}
	if e.caller.calls.Load() != 0 {
		t.Fatalf("vmedis was called %d times for refused reads", e.caller.calls.Load())
	}
}

func TestReadVmedisErrors(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	e.caller.err = &vmedisv2.RejectedError{Message: "tgl wajib diisi, key " + secretKey}
	w := do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list"}`)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "tgl wajib diisi") {
		t.Fatalf("rejected: %d %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	e.caller.err = vmedisv2.ErrTooLarge
	if w := do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list"}`); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("too large: %d %s", w.Code, w.Body)
	}

	e.caller.err = errors.New("dial tcp: " + secretToken)
	w = do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list"}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("unreachable: %d %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())
}

func TestReadKeepsUnder60000Characters(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	long := strings.Repeat("x", 2000)
	rows := make([]string, 200)
	for i := range rows {
		rows[i] = `{"text":"` + long + `"}`
	}
	e.caller.answer = `[` + strings.Join(rows, ",") + `]`

	w := do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list","maxRows":200}`)
	if w.Code != http.StatusOK || w.Body.Len() > maxResultChars {
		t.Fatalf("status %d, %d characters", w.Code, w.Body.Len())
	}
	var res ReadResult
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.RowsReceived != 200 || !res.Trimmed || res.Note == "" {
		t.Fatalf("result = %+v", res)
	}
}

func TestReadPath(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)
	e.caller.answer = `{"data":[{"detail":{"x":1}},{"detail":{"x":2}}]}`

	w := do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list","path":"data[1].detail"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"response":{"x":2}`) {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if w := do(r, http.MethodPost, "/read", `{"endpoint":"jurnal/list","path":"data[5]"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad path: %d", w.Code)
	}
}

func TestApprovedCallRunsOnce(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)
	e.caller.answer = `{"status":"ok","token":"` + secretToken + `"}`

	body := `{"endpoint":"jurnal/delete","params":{"jurid":7}}`
	w := do(r, http.MethodPost, "/approved-calls", body, "Idempotency-Key", "appr-1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	w = do(r, http.MethodPost, "/approved-calls", body, "Idempotency-Key", "appr-1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"replayed":true`) {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	if e.caller.calls.Load() != 1 {
		t.Fatalf("vmedis called %d times, want 1", e.caller.calls.Load())
	}

	var calls []models.VmedisExplorerCall
	e.db.Find(&calls)
	if len(calls) != 1 || calls[0].Status != CallSucceeded || calls[0].Email != "admin@example.com" || calls[0].Endpoint != "jurnal/delete" {
		t.Fatalf("recorded = %+v", calls)
	}
}

func TestApprovedCallOutcomes(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	if w := do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no key: %d", w.Code)
	}
	if w := do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete","params":{"x":{"uid":1}}}`, "Idempotency-Key", "k0"); w.Code != http.StatusBadRequest {
		t.Fatalf("identity param: %d", w.Code)
	}

	e.caller.err = &vmedisv2.RejectedError{Message: "data tidak ditemukan"}
	w := do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete"}`, "Idempotency-Key", "k1")
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), `"status":"failed"`) {
		t.Fatalf("rejected: %d %s", w.Code, w.Body)
	}

	e.caller.err = context.DeadlineExceeded
	w = do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete"}`, "Idempotency-Key", "k2")
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
		t.Fatalf("unknown: %d %s", w.Code, w.Body)
	}

	// A server error that says why: still unknown, but its message is shown,
	// without secrets.
	e.caller.err = &vmedisv2.UnknownOutcomeError{Status: 500, Message: "bulan wajib diisi, key " + secretKey + " " + secretToken}
	w = do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete"}`, "Idempotency-Key", "k2b")
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"status":"unknown"`) ||
		!strings.Contains(w.Body.String(), "HTTP 500") || !strings.Contains(w.Body.String(), "bulan wajib diisi") {
		t.Fatalf("server error: %d %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	// Never retried, even after an unknown outcome.
	w = do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/delete"}`, "Idempotency-Key", "k2")
	if !strings.Contains(w.Body.String(), `"replayed":true`) || e.caller.calls.Load() != 3 {
		t.Fatalf("replay of unknown: %s, %d calls", w.Body, e.caller.calls.Load())
	}

	// An answer too large to read may be an error: not a success.
	e.caller.err = vmedisv2.ErrTooLarge
	w = do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/create"}`, "Idempotency-Key", "k3")
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(w.Body.String(), `"status":"unknown"`) {
		t.Fatalf("too large: %d %s", w.Code, w.Body)
	}
}

// Tokens in an approved call's answer are hidden whatever their field's
// name, and a token renewal's answer isn't shown at all.
func TestApprovedCallHidesTokens(t *testing.T) {
	e := newEnv(t)
	r := e.router(t)

	e.caller.answer = `{"data":{"jwt":"` + secretToken + `","nomor":"JRL-0001"}}`
	w := do(r, http.MethodPost, "/approved-calls", `{"endpoint":"jurnal/create"}`, "Idempotency-Key", "t1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "JRL-0001") {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	assertNoSecrets(t, w.Body.String())

	e.caller.answer = `{"data":"shortish"}`
	w = do(r, http.MethodPost, "/approved-calls", `{"endpoint":"penjualan-obat-v3/renew-token"}`, "Idempotency-Key", "t2")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "shortish") {
		t.Fatalf("renew-token: %d %s", w.Code, w.Body)
	}
}

// The apotek's numbers are hidden too, whether vmedis sends them as strings
// or numbers.
func TestRedactNumbers(t *testing.T) {
	r := newRedactor([]string{"98765"})
	got := r.value(map[string]any{"reg": json.Number("98765"), "f": float64(98765), "s": "reg 98765", "other": json.Number("12")})
	want := map[string]any{"reg": Redacted, "f": Redacted, "s": "reg " + Redacted, "other": json.Number("12")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRedactCode(t *testing.T) {
	r := newRedactor([]string{secretKey, "ab"})
	in := `f({apiUrl:"hutang-obat/index",key:"` + secretKey + `",t:"QWERTYUIOPASDFGHJKLZXCVBNM123",p:"a.b.c.d.e.f.g.h.i.j.k.l.m",ab:1})`
	out := r.code(in)
	if strings.Contains(out, secretKey) || strings.Contains(out, "QWERTYUIOPASDFGHJKLZXCVBNM123") {
		t.Fatalf("not redacted: %s", out)
	}
	for _, keep := range []string{"hutang-obat/index", "a.b.c.d.e.f.g.h.i.j.k.l.m", "ab:1"} {
		if !strings.Contains(out, keep) {
			t.Errorf("%q was hidden: %s", keep, out)
		}
	}
}

func TestReportDomain(t *testing.T) {
	for in, want := range map[string]string{
		"https://aulia.vmedis.com":     "aulia",
		"https://aulia.vmedis.com/":    "aulia",
		"https://Evil/../x.vmedis.com": "",
		"":                             "",
		"not a url":                    "",
	} {
		if got := ReportDomain(in); got != want {
			t.Errorf("ReportDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without a known domain, the lookup says so and downloads nothing.
func TestLookupWithoutDomain(t *testing.T) {
	e := newEnv(t)
	e.service.lookup.domain = ""
	if _, err := e.service.lookup.Pages(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "base_url") {
		t.Fatalf("err = %v", err)
	}
	if e.served.Load() != 0 {
		t.Fatal("downloaded without a domain")
	}
}
