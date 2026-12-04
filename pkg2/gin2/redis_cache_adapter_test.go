package gin2_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	cache "github.com/chenyahui/gin-cache"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// The cache's Redis calls belong to the request's trace, and Redis work
// outside any trace (dials, startup pings) records no span.
func TestRedisCacheAdapterJoinsRequestTrace(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	if err := redisotel.InstrumentTracing(client, redisotel.WithTracerProvider(telemetry.ChildOnly(nil))); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(context.Background()).Err(); err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(telemetry.GinMiddleware())
	store := gin2.NewRedisCacheAdapter(client)
	r.GET("/drugs", cache.Cache(store, time.Minute, cache.WithCacheStrategyByRequest(func(c *gin.Context) (bool, cache.Strategy) {
		return true, cache.Strategy{CacheKey: c.Request.RequestURI, CacheStore: store.WithContext(c.Request.Context())}
	})), func(c *gin.Context) { c.String(http.StatusOK, "drugs") })
	h := telemetry.HTTPHandler(r)

	for range 2 { // a miss (get, set), then a hit (get)
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/drugs", nil))
	}

	servers := map[string]bool{}
	for _, s := range exporter.GetSpans() {
		if s.Name == "GET /drugs" {
			servers[s.SpanContext.SpanID().String()] = true
		}
	}
	var redisSpans int
	for _, s := range exporter.GetSpans() {
		if s.Name == "GET /drugs" {
			continue
		}
		redisSpans++
		if !servers[s.Parent.SpanID().String()] {
			t.Errorf("span %q is not a child of a request: parent %s", s.Name, s.Parent.SpanID())
		}
	}
	if len(servers) != 2 || redisSpans != 3 {
		t.Errorf("got %d requests and %d Redis spans, want 2 and 3 (get, set, get)", len(servers), redisSpans)
	}
}
