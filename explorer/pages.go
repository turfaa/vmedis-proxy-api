package explorer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// ErrPageNotFound is returned for a page the report app's menu doesn't link
// to.
var ErrPageNotFound = errors.New("vmedis' report app has no such page")

// ErrInvalidPage is returned for a page that isn't a menu link such as
// /jurnal-v2.
var ErrInvalidPage = errors.New("invalid page: expected a vmedis menu link such as /jurnal-v2")

// LookupError is a failure to read vmedis' menu or a page's code.
type LookupError struct {
	Message string
}

func (e *LookupError) Error() string { return e.Message }

// Source of an endpoint in a page's code.
const (
	// SourcePage: the page's own code calls it.
	SourcePage = "page"
	// SourceShared: only the code every report page shares calls it (the
	// menu, the audit log, tokens...).
	SourceShared = "shared"
)

// pagePattern is a vmedis menu link, such as /jurnal-v2.
var pagePattern = regexp.MustCompile(`^/[a-z0-9-]+$`)

// layoutPattern is the code file of the report app's dashboard layout,
// which holds its menu: the vmedis menu links it opens, and where.
var layoutPattern = regexp.MustCompile(`["'](/_next/static/chunks/app/(?:%5Bd%5D|\[d\])/dashboard/layout-[A-Za-z0-9]+\.js)["']`)

// menuLinkPattern is one entry of the report app's menu: a vmedis menu link
// and the app page it opens, e.g. "/jurnal-v2":"dashboard/34/jurnal-v2".
var menuLinkPattern = regexp.MustCompile(`"(/[a-z0-9-]+)"\s*:\s*"(dashboard/[0-9]+/[a-z0-9-]+)"`)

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
var allowedHosts = []string{"report.vmedis.com"}

// Lookup finds vmedis' v2 pages and the endpoints their code calls.
type Lookup struct {
	// domain is the pharmacy's name in the report app's addresses, e.g.
	// aulia for https://report.vmedis.com/aulia/dashboard/.
	domain     string
	redis      redis.UniversalClient
	httpClient *http.Client
	// reportBase is where the report app is served, https://report.vmedis.com.
	reportBase string
	redact     redactor
	now        func() time.Time
}

// ReportDomain is the pharmacy's name in the report app's addresses: the
// first label of its vmedis address, aulia for https://aulia.vmedis.com.
func ReportDomain(vmedisURL string) string {
	u, err := url.Parse(vmedisURL)
	if err != nil {
		return ""
	}
	label, _, _ := strings.Cut(u.Hostname(), ".")
	if !domainPattern.MatchString(label) {
		return ""
	}
	return label
}

var domainPattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// NewLookup creates a Lookup of the report app pages of domain (see
// ReportDomain). It needs no vmedis session: the report app's menu and code
// are public.
func NewLookup(domain string, redisClient redis.UniversalClient, secrets []string) *Lookup {
	return &Lookup{
		domain:     domain,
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

// MenuPage is a v2 page of vmedis: a report app page its menu opens.
type MenuPage struct {
	// Page is its vmedis menu link, e.g. /jurnal-v2.
	Page string `json:"page"`
	// Title is made from the app page's name, e.g. "Jurnal": the app's menu
	// holds no titles.
	Title string `json:"title"`
	// Aliases are every menu link that opens it, Page included.
	Aliases []string `json:"aliases"`
	// AppPath is its report app path, e.g. /aulia/dashboard/34/jurnal-v2/.
	AppPath string `json:"appPath"`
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
	slug := strings.Join(strings.Fields(q), "-")
	pages = []MenuPage{}
	for _, p := range menu {
		if q == "" || strings.Contains(strings.ToLower(p.Title), q) || strings.Contains(p.AppPath, slug) ||
			slices.ContainsFunc(p.Aliases, func(a string) bool { return strings.Contains(a, slug) }) {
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

	if l.domain == "" {
		return nil, &LookupError{Message: "the report app's address for this pharmacy is unknown: set base_url"}
	}

	home, err := l.download(ctx, l.reportBase+"/"+l.domain+"/dashboard/")
	if err != nil {
		return nil, &LookupError{Message: fmt.Sprintf("could not open the report app: %s", err)}
	}
	m := layoutPattern.FindSubmatch(home)
	if m == nil {
		return nil, &LookupError{Message: "the report app's dashboard lists no menu code"}
	}
	code, err := l.download(ctx, l.reportBase+string(m[1]))
	if err != nil {
		return nil, &LookupError{Message: fmt.Sprintf("could not download the report app's menu: %s", err)}
	}

	menu = parseMenu(string(code), l.domain)
	if len(menu) == 0 {
		return nil, &LookupError{Message: "the report app's menu links to no page"}
	}

	if data, err := json.Marshal(menu); err == nil {
		l.redis.Set(ctx, menuKey, data, cacheTTL)
	}
	return menu, nil
}

// parseMenu reads the report app's menu from its code: each app page, with
// the vmedis menu links that open it.
func parseMenu(code, domain string) []MenuPage {
	links := map[string][]string{}
	var order []string
	for _, m := range menuLinkPattern.FindAllStringSubmatch(code, -1) {
		link, target := m[1], m[2]
		if _, ok := links[target]; !ok {
			order = append(order, target)
		}
		if !slices.Contains(links[target], link) {
			links[target] = append(links[target], link)
		}
	}

	menu := make([]MenuPage, 0, len(order))
	for _, target := range order {
		aliases := links[target]
		sort.Strings(aliases)
		slug := target[strings.LastIndex(target, "/")+1:]
		menu = append(menu, MenuPage{
			Page:    mainLink(aliases, slug),
			Title:   titleOf(slug),
			Aliases: aliases,
			AppPath: "/" + domain + "/" + target + "/",
		})
	}
	sort.Slice(menu, func(i, j int) bool { return menu[i].Page < menu[j].Page })
	return menu
}

// mainLink picks the link vmedis' own menu most likely uses: a -v2 link
// other than the app page's name, then any -v2 link, then the first.
func mainLink(aliases []string, slug string) string {
	for _, a := range aliases {
		if strings.HasSuffix(a, "-v2") && a != "/"+slug {
			return a
		}
	}
	for _, a := range aliases {
		if strings.HasSuffix(a, "-v2") {
			return a
		}
	}
	return aliases[0]
}

// titleOf makes a title from an app page's name: kl-lap-retur-penjualan-obat-v2
// is "Laporan retur penjualan obat".
func titleOf(slug string) string {
	words := strings.Split(strings.TrimSuffix(slug, "-v2"), "-")
	if len(words) > 1 && (words[0] == "apt" || words[0] == "kl" || words[0] == "ap") {
		words = words[1:]
	}
	for i, w := range words {
		if w == "lap" {
			words[i] = "laporan"
		}
	}
	title := strings.Join(words, " ")
	if title == "" {
		return slug
	}
	return strings.ToUpper(title[:1]) + title[1:]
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

	menu, err := l.menu(ctx)
	if err != nil {
		return PageCode{}, err
	}
	i := slices.IndexFunc(menu, func(p MenuPage) bool { return slices.Contains(p.Aliases, page) })
	if i < 0 {
		return PageCode{}, ErrPageNotFound
	}
	// One page, whichever of its links was asked for.
	page, appPath := menu[i].Page, menu[i].AppPath

	if !refresh {
		if cached, err := l.redis.Get(ctx, pageKeyPrefix+page).Bytes(); err == nil && json.Unmarshal(cached, &code) == nil {
			return code, nil
		}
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
