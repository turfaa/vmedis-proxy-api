package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// ErrPageNotFound is returned for a page vmedis' menu doesn't link to.
var ErrPageNotFound = errors.New("vmedis' menu has no such page")

// ErrInvalidPage is returned for a page that isn't a menu link such as
// /apt-hutang-obat-v2.
var ErrInvalidPage = errors.New("invalid page: expected a vmedis menu link such as /apt-hutang-obat-v2")

// LookupError is a failure to read vmedis' menu or a page's code.
type LookupError struct {
	Message string
}

func (e *LookupError) Error() string { return e.Message }

// pageFetcher reads a vmedis (v1) page with the proxy's own session.
type pageFetcher interface {
	GetPageHTML(ctx context.Context, path string) ([]byte, error)
}

// Source of an endpoint in a page's code.
const (
	// SourcePage: the page's own code calls it.
	SourcePage = "page"
	// SourceShared: only the code every report page shares calls it (the
	// menu, the audit log, tokens...).
	SourceShared = "shared"
)

// pagePattern is a menu link to a v2 page.
var pagePattern = regexp.MustCompile(`^/[a-z0-9-]+-v2$`)

// menuHome is the vmedis page whose menu is read. It redirects to the
// user's home page, which has the full menu.
const menuHome = "/"

const (
	cacheTTL      = 24 * time.Hour
	chunkCacheTTL = 7 * 24 * time.Hour
	menuKey       = "vmedis-explorer:menu"
	pageKeyPrefix = "vmedis-explorer:page:"
	// chunkKeyPrefix caches what was found in one code file. Their names
	// carry a hash of their content, so a file never changes.
	chunkKeyPrefix = "vmedis-explorer:chunk:"
	// endpointPagesKey is a hash of every endpoint found in a page looked up
	// so far, to the pages that call it (rule 4).
	endpointPagesKey = "vmedis-explorer:endpoint-pages"

	maxCodeBytes   = 5 << 20
	maxCodeFiles   = 150
	excerptBefore  = 450
	excerptAfter   = 650
	maxExcerptSize = 1200
)

// allowedHosts are the only hosts the lookup downloads from, over HTTPS.
var allowedHosts = []string{"aulia.vmedis.com", "report.vmedis.com"}

// Lookup finds vmedis' v2 pages and the endpoints their code calls.
type Lookup struct {
	v1         pageFetcher
	redis      redis.UniversalClient
	httpClient *http.Client
	// reportBase is where the report app is served, https://report.vmedis.com.
	reportBase string
	redact     redactor
	now        func() time.Time
}

// NewLookup creates a Lookup.
func NewLookup(v1 pageFetcher, redisClient redis.UniversalClient, secrets []string) *Lookup {
	return &Lookup{
		v1:         v1,
		redis:      redisClient,
		httpClient: restrictedHTTPClient(allowedHosts),
		reportBase: "https://report.vmedis.com",
		redact:     newRedactor(secrets),
		now:        time.Now,
	}
}

// restrictedHTTPClient only follows redirects to hosts, over HTTPS.
func restrictedHTTPClient(hosts []string) *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if !allowedURL(req.URL, hosts) {
				return fmt.Errorf("redirect to %s is not allowed", req.URL.Host)
			}
			return nil
		},
	}
}

func allowedURL(u *url.URL, hosts []string) bool {
	return u.Scheme == "https" && slices.Contains(hosts, u.Hostname()) && u.Port() == ""
}

// MenuPage is a v2 page vmedis' menu links to.
type MenuPage struct {
	Page  string `json:"page"`
	Title string `json:"title"`
}

// Pages lists the v2 pages of vmedis' menu whose link or title contains q,
// ignoring case.
func (l *Lookup) Pages(ctx context.Context, q string) (pages []MenuPage, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.Pages")
	defer telemetry.EndSpan(span, &err)

	menu, err := l.menu(ctx)
	if err != nil {
		return nil, err
	}

	q = strings.ToLower(strings.TrimSpace(q))
	pages = []MenuPage{}
	for _, p := range menu {
		if q == "" || strings.Contains(strings.ToLower(p.Page), q) || strings.Contains(strings.ToLower(p.Title), q) {
			pages = append(pages, p)
		}
	}

	span.SetAttributes(attribute.Int("apotek.pages", len(pages)))
	return pages, nil
}

// menu is every v2 page of vmedis' menu, cached for a day.
func (l *Lookup) menu(ctx context.Context) (menu []MenuPage, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.menu")
	defer telemetry.EndSpan(span, &err)

	if cached, err := l.redis.Get(ctx, menuKey).Bytes(); err == nil && json.Unmarshal(cached, &menu) == nil && len(menu) > 0 {
		return menu, nil
	}

	body, err := l.v1.GetPageHTML(ctx, menuHome)
	if err != nil {
		return nil, &LookupError{Message: "could not read vmedis' menu: " + l.redact.code(err.Error())}
	}

	menu, err = parseMenu(body)
	if err != nil {
		return nil, &LookupError{Message: "could not read vmedis' menu: " + err.Error()}
	}

	if data, err := json.Marshal(menu); err == nil {
		l.redis.Set(ctx, menuKey, data, cacheTTL)
	}
	return menu, nil
}

// parseMenu reads the links to v2 pages from a vmedis page's menu.
func parseMenu(body []byte) ([]MenuPage, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("parse HTML: %w", err)
	}

	seen := map[string]int{}
	var menu []MenuPage
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		href = strings.TrimSpace(href)
		if !pagePattern.MatchString(href) {
			return
		}
		title := strings.Join(strings.Fields(a.Text()), " ")
		title = strings.TrimSpace(strings.TrimSuffix(title, "*"))
		if i, ok := seen[href]; ok {
			if menu[i].Title == "" {
				menu[i].Title = title
			}
			return
		}
		seen[href] = len(menu)
		menu = append(menu, MenuPage{Page: href, Title: title})
	})

	if len(menu) == 0 {
		return nil, errors.New("it links to no v2 page; the session may not have the v2 menu")
	}

	sort.Slice(menu, func(i, j int) bool { return menu[i].Page < menu[j].Page })
	return menu, nil
}

// FoundEndpoint is an endpoint found in a page's code.
type FoundEndpoint struct {
	Endpoint string `json:"endpoint"`
	Source   string `json:"source"`
	// Excerpt is the code around the endpoint's name, which usually builds
	// the request, with anything that may be a key hidden.
	Excerpt string `json:"excerpt"`
}

// PageCode is what a page's code calls.
type PageCode struct {
	Page      string          `json:"page"`
	Title     string          `json:"title"`
	AppPath   string          `json:"appPath"`
	FetchedAt time.Time       `json:"fetchedAt"`
	Endpoints []FoundEndpoint `json:"endpoints"`
}

// Page looks up the endpoints a menu page's code calls, from the cache of a
// day unless refresh.
func (l *Lookup) Page(ctx context.Context, page string, refresh bool) (code PageCode, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.Page",
		attribute.String("vmedis.page", page), attribute.Bool("apotek.refresh", refresh))
	defer telemetry.EndSpan(span, &err)

	if !pagePattern.MatchString(page) {
		return PageCode{}, ErrInvalidPage
	}

	if !refresh {
		if cached, err := l.redis.Get(ctx, pageKeyPrefix+page).Bytes(); err == nil && json.Unmarshal(cached, &code) == nil {
			return code, nil
		}
	}

	menu, err := l.menu(ctx)
	if err != nil {
		return PageCode{}, err
	}
	i := slices.IndexFunc(menu, func(p MenuPage) bool { return p.Page == page })
	if i < 0 {
		return PageCode{}, ErrPageNotFound
	}

	appPath, err := l.appPath(ctx, page)
	if err != nil {
		return PageCode{}, err
	}

	endpoints, err := l.pageEndpoints(ctx, appPath)
	if err != nil {
		return PageCode{}, err
	}

	code = PageCode{Page: page, Title: menu[i].Title, AppPath: appPath, FetchedAt: l.now(), Endpoints: endpoints}
	if data, err := json.Marshal(code); err == nil {
		l.redis.Set(ctx, pageKeyPrefix+page, data, cacheTTL)
	}
	l.recordSeen(ctx, page, endpoints)

	span.SetAttributes(attribute.Int("apotek.endpoints", len(endpoints)))
	return code, nil
}

// iframePattern is the report app's sign-in address a menu page embeds. Its
// token query parameter carries the session: only "menu" is read from it.
var iframePattern = regexp.MustCompile(`https://report\.vmedis\.com/([a-z0-9-]+)/auth\?([^"'\s<>]+)`)

var appMenuPattern = regexp.MustCompile(`^dashboard/[a-z0-9_/-]+$`)

// appPath is the report app's path of a menu page, e.g.
// /aulia/dashboard/34/apt-hutang-obat/: the menu page embeds the app's
// sign-in page, with the app path as its "menu" parameter.
func (l *Lookup) appPath(ctx context.Context, page string) (_ string, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.appPath", attribute.String("vmedis.page", page))
	defer telemetry.EndSpan(span, &err)

	body, err := l.v1.GetPageHTML(ctx, page)
	if err != nil {
		return "", &LookupError{Message: fmt.Sprintf("could not open %s in vmedis: %s", page, l.redact.code(err.Error()))}
	}

	m := iframePattern.FindSubmatch(body)
	if m == nil {
		return "", &LookupError{Message: fmt.Sprintf("%s in vmedis doesn't embed a report page", page)}
	}

	query, err := url.ParseQuery(html.UnescapeString(string(m[2])))
	if err != nil {
		return "", &LookupError{Message: fmt.Sprintf("%s in vmedis embeds a report page whose address can't be read", page)}
	}

	menu := query.Get("menu")
	menu, _, _ = strings.Cut(menu, "?")
	menu, _, _ = strings.Cut(menu, "#")
	menu = strings.Trim(menu, "/")
	if !appMenuPattern.MatchString(menu) {
		return "", &LookupError{Message: fmt.Sprintf("%s in vmedis embeds a report page this lookup doesn't understand", page)}
	}

	return "/" + string(m[1]) + "/" + menu + "/", nil
}

// scriptPattern is a code file a report page loads.
var scriptPattern = regexp.MustCompile(`["'](/_next/static/chunks/[A-Za-z0-9_%./\-\[\]]+\.js)["']`)

// pageEndpoints downloads the code files the report page at appPath lists and
// finds the endpoints they call.
func (l *Lookup) pageEndpoints(ctx context.Context, appPath string) (_ []FoundEndpoint, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.pageEndpoints", attribute.String("vmedis.app_path", appPath))
	defer telemetry.EndSpan(span, &err)

	body, err := l.download(ctx, l.reportBase+appPath)
	if err != nil {
		return nil, &LookupError{Message: fmt.Sprintf("could not open the report page: %s", err)}
	}

	var files []string
	for _, m := range scriptPattern.FindAllSubmatch(body, -1) {
		file := string(m[1])
		if !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return nil, &LookupError{Message: "the report page lists no code files"}
	}
	if len(files) > maxCodeFiles {
		files = files[:maxCodeFiles]
	}

	type result struct {
		found []FoundEndpoint
		err   error
	}
	results := make([]result, len(files))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i, file := range files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			found, err := l.fileEndpoints(ctx, file)
			results[i] = result{found, err}
		}()
	}
	wg.Wait()

	merged := map[string]FoundEndpoint{}
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		for _, f := range r.found {
			existing, ok := merged[f.Endpoint]
			if !ok || (existing.Source == SourceShared && f.Source == SourcePage) {
				merged[f.Endpoint] = f
			}
		}
	}

	endpoints := make([]FoundEndpoint, 0, len(merged))
	for _, f := range merged {
		endpoints = append(endpoints, f)
	}
	sort.Slice(endpoints, func(i, j int) bool {
		if endpoints[i].Source != endpoints[j].Source {
			return endpoints[i].Source == SourcePage
		}
		return endpoints[i].Endpoint < endpoints[j].Endpoint
	})
	return endpoints, nil
}

// fileEndpoints finds the endpoints one code file calls, from the cache if it
// was read before.
func (l *Lookup) fileEndpoints(ctx context.Context, file string) (found []FoundEndpoint, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.fileEndpoints", attribute.String("vmedis.file", file))
	defer telemetry.EndSpan(span, &err)

	if cached, err := l.redis.Get(ctx, chunkKeyPrefix+file).Bytes(); err == nil && json.Unmarshal(cached, &found) == nil {
		return found, nil
	}

	code, err := l.download(ctx, l.reportBase+file)
	if err != nil {
		return nil, &LookupError{Message: fmt.Sprintf("could not download the page's code: %s", err)}
	}

	source := SourceShared
	if strings.Contains(file, "/chunks/app/") && strings.HasPrefix(file[strings.LastIndex(file, "/")+1:], "page-") {
		source = SourcePage
	}
	found = extractEndpoints(string(code), source, l.redact)

	if data, err := json.Marshal(found); err == nil {
		l.redis.Set(ctx, chunkKeyPrefix+file, data, chunkCacheTTL)
	}
	return found, nil
}

// endpointInCode is an endpoint's name given as a request's address in the
// report app's code, e.g. apiUrl:"hutang-obat/index" or
// mutationUrl:"hutang-obat/create".
var endpointInCode = regexp.MustCompile("[A-Za-z_$]*[Uu]rl\\s*:\\s*[\"'`]([a-z0-9-]+/[a-z0-9-]+)[\"'`]")

// extractEndpoints finds the endpoints code calls, each with the code around
// its first use.
func extractEndpoints(code, source string, r redactor) []FoundEndpoint {
	var found []FoundEndpoint
	seen := map[string]bool{}
	for _, m := range endpointInCode.FindAllStringSubmatchIndex(code, -1) {
		endpoint := code[m[2]:m[3]]
		if seen[endpoint] || !ValidEndpoint(endpoint) {
			continue
		}
		seen[endpoint] = true

		start := max(0, m[0]-excerptBefore)
		end := min(len(code), m[1]+excerptAfter)
		excerpt := r.code(code[start:end])
		if len(excerpt) > maxExcerptSize {
			excerpt = excerpt[:maxExcerptSize]
		}
		found = append(found, FoundEndpoint{Endpoint: endpoint, Source: source, Excerpt: excerpt})
	}
	return found
}

// download GETs an allowed URL, reading at most 5 MB.
func (l *Lookup) download(ctx context.Context, rawURL string) (_ []byte, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Lookup.download")
	defer telemetry.EndSpan(span, &err)

	u, err := url.Parse(rawURL)
	if err != nil || !allowedURL(u, allowedHosts) && !l.isTestBase(u) {
		return nil, fmt.Errorf("%s is not an allowed address", rawURL)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	res, err := l.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", u.Path, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", u.Path, res.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(res.Body, maxCodeBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", u.Path, err)
	}
	if len(body) > maxCodeBytes {
		return nil, fmt.Errorf("%s is larger than 5 MB", u.Path)
	}
	return body, nil
}

// isTestBase allows the report base a test set.
func (l *Lookup) isTestBase(u *url.URL) bool {
	return l.reportBase != "https://report.vmedis.com" && strings.HasPrefix(u.String(), l.reportBase)
}

// recordSeen remembers which pages call each endpoint (rule 4).
func (l *Lookup) recordSeen(ctx context.Context, page string, endpoints []FoundEndpoint) {
	for _, e := range endpoints {
		pages := l.endpointPages(ctx, e.Endpoint)
		if slices.Contains(pages, page) {
			continue
		}
		pages = append(pages, page)
		sort.Strings(pages)
		if data, err := json.Marshal(pages); err == nil {
			l.redis.HSet(ctx, endpointPagesKey, e.Endpoint, data)
		}
	}
}

// endpointPages are the pages looked up so far whose code calls endpoint.
func (l *Lookup) endpointPages(ctx context.Context, endpoint string) []string {
	var pages []string
	if data, err := l.redis.HGet(ctx, endpointPagesKey, endpoint).Bytes(); err == nil {
		_ = json.Unmarshal(data, &pages)
	}
	return pages
}
