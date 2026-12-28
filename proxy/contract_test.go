package proxy

import (
	"maps"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/docs"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
)

const module = "github.com/turfaa/vmedis-proxy-api"

var (
	analyzedOnce   sync.Once
	analyzedRoutes []apicontract.Route
	analyzeErr     error
)

// handlerChain is one route of a gin engine with its handlers.
type handlerChain struct {
	method, path string
	handlers     gin.HandlersChain
}

// routeChains lists every route of e with its whole handler chain, group
// middleware included. gin.Engine.Routes gives only the last handler, so
// this reads the engine's trees.
func routeChains(e *gin.Engine) []handlerChain {
	field := func(v reflect.Value, name string) reflect.Value {
		f := v.FieldByName(name)
		return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
	}
	var out []handlerChain
	var walk func(method string, n reflect.Value)
	walk = func(method string, n reflect.Value) {
		if hs := field(n, "handlers").Interface().(gin.HandlersChain); len(hs) > 0 {
			out = append(out, handlerChain{method, field(n, "fullPath").String(), hs})
		}
		children := field(n, "children")
		for i := range children.Len() {
			walk(method, children.Index(i).Elem())
		}
	}
	trees := field(reflect.ValueOf(e).Elem(), "trees")
	for i := range trees.Len() {
		t := trees.Index(i)
		walk(field(t, "method").String(), field(t, "root").Elem())
	}
	return out
}

func funcName(f any) string {
	return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name()
}

// analyzed is every route of the real router with the facts of its
// handlers, middleware such as auth.AllowedRoles included. Middleware every
// route shares (auth, telemetry, gzip, CORS) is left out.
func analyzed(t *testing.T) []apicontract.Route {
	t.Helper()
	analyzedOnce.Do(func() {
		a, err := apicontract.NewAnalyzer("..")
		if err != nil {
			analyzeErr = err
			return
		}
		e := (&ApiServer{}).GinEngine()
		global := map[uintptr]bool{}
		for _, h := range e.Handlers {
			global[reflect.ValueOf(h).Pointer()] = true
		}
		// gin.WrapF hides the net/http handler it wraps.
		wrapped := map[string]string{
			"/docs":              module + "/docs.RedocHandler",
			"/docs/openapi.yaml": module + "/docs.SpecHandler",
		}
		for _, r := range routeChains(e) {
			facts := apicontract.NewFacts()
			for _, h := range r.handlers {
				name := funcName(h)
				if global[reflect.ValueOf(h).Pointer()] {
					continue
				}
				if strings.HasPrefix(name, "github.com/gin-gonic/gin.WrapF") {
					name = wrapped[r.path]
				}
				if !strings.HasPrefix(name, module+"/") {
					continue // e.g. gin-cache's middleware
				}
				f, err := a.Analyze(name)
				if err != nil {
					analyzeErr = err
					return
				}
				facts.Merge(f)
			}
			analyzedRoutes = append(analyzedRoutes, apicontract.Route{Method: r.method, Path: apicontract.GinPath(r.path), Facts: facts})
		}
	})
	if analyzeErr != nil {
		t.Fatal(analyzeErr)
	}
	return analyzedRoutes
}

func mismatches(t *testing.T, specYAML []byte) []string {
	t.Helper()
	spec, err := apicontract.LoadSpec(specYAML)
	if err != nil {
		t.Fatal(err)
	}
	byOp := spec.Compare(analyzed(t))
	var out []string
	for _, op := range slices.Sorted(maps.Keys(byOp)) {
		for _, m := range byOp[op] {
			out = append(out, op+": "+m)
		}
	}
	return out
}

// TestSpecMatchesHandlers checks docs/openapi.yaml against what every
// handler really reads and writes: routes, path, query and header
// parameters, request and response fields with their types, status codes
// and response headers, in both directions. See pkg2/apicontract.
func TestSpecMatchesHandlers(t *testing.T) {
	for _, m := range mismatches(t, docs.OpenAPISpec) {
		t.Error(m)
	}
}

// The check fails on spec errors like the ones it found: each case puts
// one back.
func TestSpecCheckCatchesOldErrors(t *testing.T) {
	cases := []struct {
		name string
		old  []string // replacements: old, new, ...
		want []string // each must be among the mismatches
	}{
		{
			// The sale lines HRIS reads for ED sales also take date and to.
			name: "query parameters left out",
			old: []string{`  /api/v1/sales/units:
    get:
      operationId: searchSaleLines
      tags: [Sales]
      summary: Search sale lines
      description: |
        Returns the lines of the sales sold in the given time range (at most
        31 days), most recent sale first, matching the invoice number or drug
        name. Used by apotek-hris to record ED sales. Never cached.
        Requires the ` + "`admin` or `staff`" + ` role.
      parameters:
        - $ref: '#/components/parameters/DateQuery'
        - $ref: '#/components/parameters/FromQuery'
        - $ref: '#/components/parameters/UntilQuery'
        - $ref: '#/components/parameters/ToQuery'
`, `  /api/v1/sales/units:
    get:
      operationId: searchSaleLines
      tags: [Sales]
      summary: Search sale lines
      description: |
        Returns the lines of the sales sold in the given time range (at most
        31 days), most recent sale first, matching the invoice number or drug
        name. Used by apotek-hris to record ED sales. Never cached.
        Requires the ` + "`admin` or `staff`" + ` role.
      parameters:
        - $ref: '#/components/parameters/FromQuery'
        - $ref: '#/components/parameters/UntilQuery'
`},
			want: []string{
				`GET /api/v1/sales/units: the handler reads query parameter "date", but the spec doesn't name it`,
				`GET /api/v1/sales/units: the handler reads query parameter "to", but the spec doesn't name it`,
			},
		},
		{
			name: "request field renamed",
			old: []string{`        templateId:
          type: string
        supplierVmedisId:
          type: integer
        includePharmacistSignature:`, `        templateID:
          type: string
        supplierVmedisId:
          type: integer
        includePharmacistSignature:`},
			want: []string{
				`POST /api/v1/procurements/purchase-orders: request body: $: the handler reads field "templateId", but the spec doesn't name it`,
				`POST /api/v1/procurements/purchase-orders: request body: $: the spec names field "templateID", but the handler never reads it`,
			},
		},
		{
			name: "response field renamed",
			old:  []string{`        idInSale: {type: integer}`, `        idInsale: {type: integer}`},
			want: []string{
				`GET /api/v1/sales/units: 200 response: $.lines[]: the handler writes field "idInSale", but the spec doesn't name it`,
				`GET /api/v1/sales/units: 200 response: $.lines[]: the spec names field "idInsale", but the handler never writes it`,
			},
		},
		{
			name: "error body field",
			old: []string{`    ErrorResponse:
      type: object
      properties:
        error:
          type: string
          description: A human-readable error message.
      required: [error]`, `    ErrorResponse:
      type: object
      properties:
        message:
          type: string
          description: A human-readable error message.
      required: [message]`},
			want: []string{
				`GET /api/v1/sales/units: 400 response: $: the handler writes field "error", but the spec doesn't name it`,
			},
		},
		{
			// The 500 was documented, but the refresh starts in the
			// background and always answers 200.
			name: "status that can't happen",
			old: []string{`        '403':
          $ref: '#/components/responses/Forbidden'

  /api/v2/vmedis/tokens/refresh/status:`, `        '403':
          $ref: '#/components/responses/Forbidden'
        '500':
          $ref: '#/components/responses/InternalServerError'

  /api/v2/vmedis/tokens/refresh/status:`},
			want: []string{
				`POST /api/v2/vmedis/tokens/refresh: the spec documents a 500 response, but the handler never writes one`,
			},
		},
		{
			name: "route renamed",
			old:  []string{`  /api/v2/shifts/dump:`, `  /api/v2/shifts/dump-gone:`},
			want: []string{
				`: POST /api/v2/shifts/dump is a route, but isn't in the spec`,
				`: POST /api/v2/shifts/dump-gone is in the spec, but isn't a route`,
			},
		},
		{
			name: "response header left out",
			old: []string{`          description: The unpaid invoices, oldest invoice first.
          headers:
            Cache-Control:
              description: Always ` + "`no-store`" + `.
              schema:
                type: string
`, `          description: The unpaid invoices, oldest invoice first.
`},
			want: []string{
				`GET /api/v1/debt-payments/debts: the handler sets response header "cache-control", but the spec doesn't name it`,
			},
		},
		{
			name: "field of the wrong type",
			old:  []string{`        idInSale: {type: integer}`, `        idInSale: {type: string}`},
			want: []string{
				`GET /api/v1/sales/units: 200 response: $.lines[].idInSale: the handler uses integer (int), but the spec says string`,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := string(docs.OpenAPISpec)
			for i := 0; i < len(tc.old); i += 2 {
				if strings.Count(spec, tc.old[i]) != 1 {
					t.Fatalf("the spec doesn't hold %q exactly once", tc.old[i])
				}
				spec = strings.Replace(spec, tc.old[i], tc.old[i+1], 1)
			}
			got := mismatches(t, []byte(spec))
			for _, w := range tc.want {
				if !slices.Contains(got, w) {
					t.Errorf("missing mismatch %q; got:\n%s", w, strings.Join(got, "\n"))
				}
			}
		})
	}
}
