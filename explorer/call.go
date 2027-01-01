package explorer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/time/rate"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

// rawCaller calls any vmedis v2 endpoint (vmedisv2.Client).
type rawCaller interface {
	CallRaw(ctx context.Context, endpoint string, params map[string]any, opts vmedisv2.RawOptions) (json.RawMessage, error)
}

const (
	readTimeout     = 30 * time.Second
	approvedTimeout = 60 * time.Second
	maxAnswerBytes  = 8 << 20
	defaultMaxRows  = 20
	maxMaxRows      = 200
	maxResultChars  = 60_000
	maxFields       = 300
	maxConcurrent   = 2
)

// ValidationError is a request the explorer refuses as invalid.
type ValidationError struct {
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// NeedsApprovalError is a read of an endpoint that isn't classed read.
type NeedsApprovalError struct {
	Endpoint string
	Reason   string
}

func (e *NeedsApprovalError) Error() string {
	return fmt.Sprintf("%s needs an admin's approval (%s): request it instead of reading it", e.Endpoint, e.Reason)
}

// ErrAnswerTooLarge is returned when vmedis answers with more than 8 MB.
var ErrAnswerTooLarge = errors.New("vmedis answered with more than 8 MB: ask for less, e.g. a smaller limit or a shorter period")

// ErrNoAnswer is returned when vmedis doesn't answer a read in time.
var ErrNoAnswer = errors.New("vmedis didn't answer in 30 seconds: ask for less, or try again later")

// ErrBusy is returned when too many explorer calls run at once.
var ErrBusy = errors.New("too many vmedis explorer calls are running: try again in a moment")

// Service runs explorer calls.
type Service struct {
	lookup  *Lookup
	caller  rawCaller
	db      *gorm.DB
	redact  redactor
	limiter *rate.Limiter
	running chan struct{}
	now     func() time.Time
}

// NewService creates a Service. secrets are the values no result may show
// (vmedisv2.Client.SecretValues).
func NewService(lookup *Lookup, caller rawCaller, db *gorm.DB, secrets []string) *Service {
	return &Service{
		lookup: lookup,
		caller: caller,
		db:     db,
		redact: newRedactor(secrets),
		// Research calls are few: this keeps them from loading vmedis
		// alongside the scheduled dumps.
		limiter: rate.NewLimiter(rate.Every(2*time.Second), 5),
		running: make(chan struct{}, maxConcurrent),
		now:     time.Now,
	}
}

// Lookup is the service's page lookup.
func (s *Service) Lookup() *Lookup { return s.lookup }

// EndpointInfo is an endpoint's class.
type EndpointInfo struct {
	Endpoint    string   `json:"endpoint"`
	Class       string   `json:"class"`
	Reason      string   `json:"reason"`
	Warning     string   `json:"warning,omitempty"`
	UsedByProxy bool     `json:"usedByProxy"`
	Pages       []string `json:"pages"`
}

// Endpoint classes endpoint.
func (s *Service) Endpoint(ctx context.Context, endpoint string) (EndpointInfo, error) {
	if !ValidEndpoint(endpoint) {
		return EndpointInfo{}, ErrInvalidEndpoint
	}
	pages := s.lookup.endpointPages(ctx, endpoint)
	c, err := Classify(endpoint, len(pages) > 0)
	if err != nil {
		return EndpointInfo{}, err
	}
	if pages == nil {
		pages = []string{}
	}
	return EndpointInfo{Endpoint: endpoint, Class: c.Class, Reason: c.Reason, Warning: c.Warning, UsedByProxy: UsedByProxy(endpoint), Pages: pages}, nil
}

// ClassedEndpoint is a found endpoint with its class.
type ClassedEndpoint struct {
	FoundEndpoint
	Class       string `json:"class"`
	Reason      string `json:"reason"`
	Warning     string `json:"warning,omitempty"`
	UsedByProxy bool   `json:"usedByProxy"`
}

// PageResult is a page's endpoints with their classes.
type PageResult struct {
	Page      string            `json:"page"`
	Title     string            `json:"title"`
	AppPath   string            `json:"appPath"`
	FetchedAt time.Time         `json:"fetchedAt"`
	Endpoints []ClassedEndpoint `json:"endpoints"`
}

// Page looks up a page's endpoints and classes them. Classes are worked out
// now, not cached, so a reviewed endpoint takes its new class at once.
func (s *Service) Page(ctx context.Context, page string, refresh bool) (PageResult, error) {
	code, err := s.lookup.Page(ctx, page, refresh)
	if err != nil {
		return PageResult{}, err
	}

	res := PageResult{Page: code.Page, Title: code.Title, AppPath: code.AppPath, FetchedAt: code.FetchedAt, Endpoints: make([]ClassedEndpoint, 0, len(code.Endpoints))}
	for _, e := range code.Endpoints {
		// Found in this page, so known.
		c, err := Classify(e.Endpoint, true)
		if err != nil {
			continue
		}
		res.Endpoints = append(res.Endpoints, ClassedEndpoint{FoundEndpoint: e, Class: c.Class, Reason: c.Reason, Warning: c.Warning, UsedByProxy: UsedByProxy(e.Endpoint)})
	}
	return res, nil
}

// ReadRequest is a read of an endpoint classed read.
type ReadRequest struct {
	Endpoint string          `json:"endpoint" binding:"required"`
	Params   json.RawMessage `json:"params"`
	// MaxRows trims every list in the answer, 20 by default, 200 at most.
	MaxRows int `json:"maxRows"`
	// Path opens one part of the answer, e.g. data[0].detail.
	Path string `json:"path"`
}

// Field is a field of an answer, over every row received.
type Field struct {
	Path    string   `json:"path"`
	Types   []string `json:"types"`
	SeenIn  int      `json:"seenIn"`
	EmptyIn int      `json:"emptyIn"`
}

// ReadResult is vmedis' answer to a read, with real values, trimmed.
type ReadResult struct {
	Endpoint     string  `json:"endpoint"`
	DurationMs   int64   `json:"durationMs"`
	RowsReceived int     `json:"rowsReceived"`
	Trimmed      bool    `json:"trimmed"`
	Fields       []Field `json:"fields"`
	Response     any     `json:"response"`
	Note         string  `json:"note,omitempty"`
}

// Read runs an endpoint classed read once and returns its answer.
func (s *Service) Read(ctx context.Context, req ReadRequest) (res ReadResult, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Service.Read", attribute.String("vmedis.endpoint", req.Endpoint))
	defer telemetry.EndSpan(span, &err)

	params, err := parseParams(req.Params)
	if err != nil {
		return ReadResult{}, err
	}

	maxRows := req.MaxRows
	switch {
	case maxRows == 0:
		maxRows = defaultMaxRows
	case maxRows < 1 || maxRows > maxMaxRows:
		return ReadResult{}, &ValidationError{Message: fmt.Sprintf("maxRows must be 1 to %d", maxMaxRows)}
	}

	info, err := s.Endpoint(ctx, req.Endpoint)
	if err != nil {
		return ReadResult{}, err
	}
	if info.Class != ClassRead {
		return ReadResult{}, &NeedsApprovalError{Endpoint: req.Endpoint, Reason: info.Reason}
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return ReadResult{}, err
	}
	defer release()

	callCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()

	start := s.now()
	raw, err := s.caller.CallRaw(callCtx, req.Endpoint, params, vmedisv2.RawOptions{MaxBytes: maxAnswerBytes})
	duration := s.now().Sub(start)
	if err != nil {
		return ReadResult{}, s.readError(callCtx, err)
	}

	answer, err := decodeAnswer(raw)
	if err != nil {
		return ReadResult{}, err
	}
	answer = s.redact.value(answer)

	if req.Path != "" {
		answer, err = selectPath(answer, req.Path)
		if err != nil {
			return ReadResult{}, err
		}
	}

	res = ReadResult{Endpoint: req.Endpoint, DurationMs: duration.Milliseconds(), RowsReceived: rowCount(answer)}
	res.Fields, res.Note = summarize(answer)
	res.Response, res.Trimmed = trim(answer, maxRows)
	if response, note, cut := fit(res, maxRows); cut {
		res.Response, res.Note, res.Trimmed = response, note, true
	}

	span.SetAttributes(attribute.Int("apotek.rows_received", res.RowsReceived), attribute.Bool("apotek.trimmed", res.Trimmed))
	return res, nil
}

// readError turns a failed read into the error the caller sees.
func (s *Service) readError(ctx context.Context, err error) error {
	var (
		rejected *vmedisv2.RejectedError
		failed   *vmedisv2.UnknownOutcomeError
	)
	switch {
	case errors.As(err, &rejected):
		return &vmedisv2.RejectedError{Message: s.redact.text(rejected.Message)}
	case errors.As(err, &failed):
		// A read changes nothing, so its outcome doesn't matter: show
		// vmedis' message, e.g. the parameter it asks for.
		return &vmedisv2.RejectedError{Message: s.redact.text(failed.Message)}
	case errors.Is(err, vmedisv2.ErrTooLarge):
		return ErrAnswerTooLarge
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ErrNoAnswer
	default:
		return fmt.Errorf("vmedis could not be asked: %s", s.redact.code(err.Error()))
	}
}

// acquire waits for the rate limit and a free slot (2 per pod).
func (s *Service) acquire(ctx context.Context) (func(), error) {
	if !s.limiter.Allow() {
		return nil, ErrBusy
	}
	select {
	case s.running <- struct{}{}:
		return func() { <-s.running }, nil
	default:
		return nil, ErrBusy
	}
}

// parseParams reads a call's parameters: a JSON object without the
// parameters that say whose data is reached (vmedisv2.IdentityParams).
func parseParams(raw json.RawMessage) (map[string]any, error) {
	params := map[string]any{}
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return params, nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&params); err != nil {
		return nil, &ValidationError{Message: "params must be a JSON object"}
	}

	if path := identityParam(params, ""); path != "" {
		return nil, &ValidationError{Message: fmt.Sprintf("params may not contain %s: the server sets %s itself", path, strings.Join(vmedisv2.IdentityParams, ", "))}
	}
	return params, nil
}

// paramName is the name a parameter key may reach vmedis as: PHP reads
// a[x] as a, and login.a or "login a" as login_a.
func paramName(key string) string {
	name, _, _ := strings.Cut(key, "[")
	name = strings.NewReplacer(".", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(name)))
	return strings.TrimSpace(name)
}

// identityParam is the path of the first identity parameter in v, at any
// depth, or "".
func identityParam(v any, path string) string {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			if slices.Contains(vmedisv2.IdentityParams, paramName(k)) {
				return p
			}
			if found := identityParam(x[k], p); found != "" {
				return found
			}
		}
	case []any:
		for i, item := range x {
			if found := identityParam(item, fmt.Sprintf("%s[%d]", path, i)); found != "" {
				return found
			}
		}
	}
	return ""
}

// decodeAnswer decodes vmedis' answer, keeping numbers exact.
func decodeAnswer(raw json.RawMessage) (any, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("vmedis' answer can't be read")
	}
	return v, nil
}

// selectPath opens one part of an answer: keys separated by dots, list items
// as [n], e.g. data[0].detail.
func selectPath(v any, path string) (any, error) {
	cur := v
	for _, part := range splitPath(path) {
		switch x := cur.(type) {
		case map[string]any:
			next, ok := x[part]
			if !ok {
				return nil, &ValidationError{Message: fmt.Sprintf("path %s: the answer has no %q here", path, part)}
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return nil, &ValidationError{Message: fmt.Sprintf("path %s: %q is not an item of a list of %d", path, part, len(x))}
			}
			cur = x[i]
		default:
			return nil, &ValidationError{Message: fmt.Sprintf("path %s: %q is inside a value that has no parts", path, part)}
		}
	}
	return cur, nil
}

func splitPath(path string) []string {
	path = strings.ReplaceAll(path, "[", ".")
	path = strings.ReplaceAll(path, "]", "")
	var parts []string
	for _, p := range strings.Split(path, ".") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// rowCount is the number of rows an answer holds: its length if it's a list,
// else the length of the longest list among its first two levels.
func rowCount(v any) int {
	switch x := v.(type) {
	case []any:
		return len(x)
	case map[string]any:
		longest := 0
		for _, val := range x {
			switch y := val.(type) {
			case []any:
				longest = max(longest, len(y))
			case map[string]any:
				for _, inner := range y {
					if list, ok := inner.([]any); ok {
						longest = max(longest, len(list))
					}
				}
			}
		}
		return longest
	}
	return 0
}

// summarize lists every field of an answer, with its types and how often it
// is empty, over every row.
func summarize(v any) ([]Field, string) {
	var order []string
	fields := map[string]*Field{}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		if path != "" {
			f, ok := fields[path]
			if !ok {
				f = &Field{Path: path}
				fields[path] = f
				order = append(order, path)
			}
			f.SeenIn++
			if t := typeOf(v); !slices.Contains(f.Types, t) {
				f.Types = append(f.Types, t)
			}
			if isEmpty(v) {
				f.EmptyIn++
			}
		}
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				p := k
				if path != "" {
					p = path + "." + k
				}
				walk(val, p)
			}
		case []any:
			for _, item := range x {
				walk(item, path+"[]")
			}
		}
	}
	walk(v, "")

	sort.Strings(order)
	note := ""
	if len(order) > maxFields {
		note = fmt.Sprintf("The answer has %d fields; the first %d are listed.", len(order), maxFields)
		order = order[:maxFields]
	}
	out := make([]Field, 0, len(order))
	for _, p := range order {
		sort.Strings(fields[p].Types)
		out = append(out, *fields[p])
	}
	return out, note
}

func typeOf(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case json.Number, float64, int:
		return "number"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return "unknown"
}

func isEmpty(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case string:
		return strings.TrimSpace(x) == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// trim cuts every list in v to maxRows items, reporting whether any was cut.
func trim(v any, maxRows int) (any, bool) {
	switch x := v.(type) {
	case []any:
		trimmed := len(x) > maxRows
		if trimmed {
			x = x[:maxRows]
		}
		out := make([]any, len(x))
		for i, item := range x {
			var t bool
			out[i], t = trim(item, maxRows)
			trimmed = trimmed || t
		}
		return out, trimmed
	case map[string]any:
		out := make(map[string]any, len(x))
		trimmed := false
		for k, val := range x {
			var t bool
			out[k], t = trim(val, maxRows)
			trimmed = trimmed || t
		}
		return out, trimmed
	}
	return v, false
}

// fit keeps the whole result within 60,000 characters: it cuts lists
// further, then long texts, and as a last resort leaves the answer out.
func fit(res ReadResult, maxRows int) (any, string, bool) {
	note := res.Note
	size := func(r ReadResult) int {
		data, _ := json.Marshal(r)
		return len(data)
	}
	if size(res) <= maxResultChars {
		return res.Response, note, false
	}

	for rows := maxRows / 2; rows >= 1; rows /= 2 {
		res.Response, _ = trim(res.Response, rows)
		if size(res) <= maxResultChars {
			return res.Response, joinNote(note, fmt.Sprintf("Lists were cut to %d rows to keep the answer under 60,000 characters.", rows)), true
		}
		if rows == 1 {
			break
		}
	}

	res.Response = shortenTexts(res.Response, 300)
	if size(res) <= maxResultChars {
		return res.Response, joinNote(note, "Lists were cut to 1 row and long texts to 300 characters to keep the answer under 60,000 characters."), true
	}

	return nil, joinNote(note, "The answer is too large to show even cut down: use path to open one part of it. fields still describes all of it."), true
}

func shortenTexts(v any, n int) any {
	switch x := v.(type) {
	case string:
		if len(x) > n {
			return x[:n] + "…"
		}
		return x
	case []any:
		for i := range x {
			x[i] = shortenTexts(x[i], n)
		}
		return x
	case map[string]any:
		for k := range x {
			x[k] = shortenTexts(x[k], n)
		}
		return x
	}
	return v
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	return a + " " + b
}

// Statuses of an approved call.
const (
	CallRunning   = "running"
	CallSucceeded = "succeeded"
	CallFailed    = "failed"
	CallUnknown   = "unknown"
)

// ApprovedRequest is a call an admin approved in apotek-mcp.
type ApprovedRequest struct {
	Endpoint string          `json:"endpoint" binding:"required"`
	Params   json.RawMessage `json:"params"`
}

// ApprovedResult is the outcome of an approved call.
type ApprovedResult struct {
	Status   string `json:"status"`
	Response any    `json:"response,omitempty"`
	Error    string `json:"error,omitempty"`
	// Replayed: the approval was used before; nothing was sent to vmedis,
	// and Status is the first call's.
	Replayed bool `json:"replayed,omitempty"`
}

// RunApproved runs an approved call once, with exactly its parameters and no
// retries. A second request with the same approval ID returns the first
// one's status without calling vmedis. The proxy can't verify the approval:
// apotek-mcp calls this only after one.
func (s *Service) RunApproved(ctx context.Context, approvalID, email string, req ApprovedRequest) (res ApprovedResult, err error) {
	ctx, span := telemetry.StartSpan(ctx, "explorer.Service.RunApproved", attribute.String("vmedis.endpoint", req.Endpoint))
	defer telemetry.EndSpan(span, &err)

	approvalID = strings.TrimSpace(approvalID)
	if approvalID == "" || len(approvalID) > 200 {
		return ApprovedResult{}, &ValidationError{Message: "the Idempotency-Key header must be the approval's ID"}
	}
	if !ValidEndpoint(req.Endpoint) {
		return ApprovedResult{}, ErrInvalidEndpoint
	}
	params, err := parseParams(req.Params)
	if err != nil {
		return ApprovedResult{}, err
	}

	// Claiming the approval ID first means two requests with it can't both
	// call vmedis.
	call := models.VmedisExplorerCall{ApprovalID: approvalID, Endpoint: req.Endpoint, Email: email, Status: CallRunning}
	created := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&call)
	if created.Error != nil {
		return ApprovedResult{}, fmt.Errorf("record the call: %w", created.Error)
	}
	if created.RowsAffected == 0 {
		var first models.VmedisExplorerCall
		if err := s.db.WithContext(ctx).Where("approval_id = ?", approvalID).First(&first).Error; err != nil {
			return ApprovedResult{}, fmt.Errorf("read the first call: %w", err)
		}
		span.SetAttributes(attribute.Bool("apotek.replayed", true))
		return ApprovedResult{Status: first.Status, Replayed: true}, nil
	}

	// The call runs to its end even if the caller goes away: stopping it
	// halfway would leave its outcome unknown.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), approvedTimeout)
	defer cancel()

	raw, callErr := s.caller.CallRaw(callCtx, req.Endpoint, params, vmedisv2.RawOptions{MaxBytes: maxAnswerBytes})

	var (
		rejected *vmedisv2.RejectedError
		unknown  *vmedisv2.UnknownOutcomeError
	)
	switch {
	case callErr == nil:
		res = ApprovedResult{Status: CallSucceeded}
		switch {
		case strings.HasSuffix(req.Endpoint, "/renew-token"):
			// Its answer is a session token.
			res.Response = Redacted
		default:
			if answer, err := decodeAnswer(raw); err == nil {
				res.Response = s.redact.answer(answer)
			}
		}
	case errors.Is(callErr, vmedisv2.ErrTooLarge):
		// The size is checked before the answer is read: it may be an error.
		res = ApprovedResult{Status: CallUnknown, Error: "vmedis answered with more than 8 MB, which wasn't read, so whether the call went through isn't known"}
	case errors.As(callErr, &rejected):
		res = ApprovedResult{Status: CallFailed, Error: s.redact.text(rejected.Message)}
	case errors.As(callErr, &unknown):
		// Vmedis says why it failed, but may have acted first. Its message
		// goes in the answer only, never in a log line or span.
		res = ApprovedResult{Status: CallUnknown, Error: "vmedis didn't confirm the call: " + unknown.Error() + ": " + s.redact.code(unknown.Message)}
	default:
		res = ApprovedResult{Status: CallUnknown, Error: "vmedis didn't confirm the call: " + s.redact.code(callErr.Error())}
	}

	if err := s.db.WithContext(context.WithoutCancel(ctx)).Model(&call).Update("status", res.Status).Error; err != nil {
		telemetry.Printf(ctx, "record the outcome of approved vmedis call %s: %v", approvalID, err)
	}

	span.SetAttributes(attribute.String("apotek.outcome", res.Status))
	return res, nil
}
