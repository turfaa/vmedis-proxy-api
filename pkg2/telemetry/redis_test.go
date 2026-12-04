package telemetry

import (
	"context"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRedisStatement(t *testing.T) {
	ctx := context.Background()
	c := redis.NewClient(&redis.Options{})
	defer c.Close()

	tests := []struct {
		cmd  redis.Cmder
		want string
	}{
		{redis.NewStringCmd(ctx, "get", "drug:drugs"), "get drug:drugs"},
		{redis.NewStatusCmd(ctx, "set", "user:a.b@example.com", `{"role":"admin"}`, "ex", 60), "set user:<email>"},
		{redis.NewStatusCmd(ctx, "set", "gin-cache:/api/v2/drugs?q=amox&page=2$$admin.zstd", "payload"), "set gin-cache:/api/v2/drugs?<query>$$admin.zstd"},
		{redis.NewStatusCmd(ctx, "set", "gin-cache:/api/v1/sales?date=2026-01-01.zstd", "payload"), "set gin-cache:/api/v1/sales?<query>.zstd"},
		{redis.NewBoolCmd(ctx, "set", "shift:dump:lock", "1", "nx"), "set shift:dump:lock"},
		{redis.NewStatusCmd(ctx, "auth", "user", "secret"), "auth"},
		{redis.NewStatusCmd(ctx, "hello", 3, "auth", "user", "secret"), "hello"},
		{redis.NewStatusCmd(ctx, "ping"), "ping"},
	}
	for _, tt := range tests {
		if got := RedisStatement(tt.cmd); got != tt.want {
			t.Errorf("RedisStatement(%v) = %q, want %q", tt.cmd.Args(), got, tt.want)
		}
	}
}

func TestRedisStatementHookOnRedisotelSpan(t *testing.T) {
	mr := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer c.Close()

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	if err := redisotel.InstrumentTracing(c, redisotel.WithTracerProvider(tp), redisotel.WithDBStatement(false)); err != nil {
		t.Fatal(err)
	}
	c.AddHook(RedisStatementHook{})

	ctx := context.Background()
	if err := c.Set(ctx, "user:a@example.com", "secret-value", 0).Err(); err != nil {
		t.Fatal(err)
	}

	var set string
	for _, s := range sr.Ended() {
		for _, a := range s.Attributes() {
			if strings.Contains(a.Value.Emit(), "secret") || strings.Contains(a.Value.Emit(), "example.com") {
				t.Errorf("span %s records %s=%q", s.Name(), a.Key, a.Value.Emit())
			}
			if s.Name() == "set" && a.Key == "db.query.text" {
				set = a.Value.AsString()
			}
		}
	}
	if want := "set user:<email>"; set != want {
		t.Errorf("set span's db.query.text = %q, want %q", set, want)
	}
}
