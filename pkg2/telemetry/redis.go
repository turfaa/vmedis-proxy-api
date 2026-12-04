package telemetry

import (
	"context"
	"strings"

	"github.com/redis/go-redis/v9"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// RedisStatementHook records what each Redis command did on the span
// redisotel started for it, as db.query.text: the command and its key, such
// as "get drug:drugs" or "set gin-cache:/api/v2/drugs?<query>$$admin.zstd".
// Never the values (cached responses, the users cache's entries) nor any other
// argument, which redisotel.WithDBStatement(true) would record in full.
// Emails in keys (the users cache's) and query strings in cache keys are
// masked.
//
// Add it after redisotel.InstrumentTracing, so that it runs inside the span:
// it starts no span of its own.
type RedisStatementHook struct{}

var _ redis.Hook = RedisStatementHook{}

func (RedisStatementHook) DialHook(next redis.DialHook) redis.DialHook {
	return next
}

func (RedisStatementHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if span := trace.SpanFromContext(ctx); span.IsRecording() {
			span.SetAttributes(semconv.DBQueryText(RedisStatement(cmd)))
		}
		return next(ctx, cmd)
	}
}

func (RedisStatementHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		if span := trace.SpanFromContext(ctx); span.IsRecording() {
			statements := make([]string, len(cmds))
			for i, cmd := range cmds {
				statements[i] = RedisStatement(cmd)
			}
			span.SetAttributes(semconv.DBQueryText(strings.Join(statements, "\n")))
		}
		return next(ctx, cmds)
	}
}

// redisKeyless are the commands whose second argument is not a key. Their
// arguments are left out.
var redisKeyless = map[string]bool{
	"auth": true, "hello": true, "client": true, "config": true, "acl": true,
	"sentinel": true, "info": true, "ping": true, "echo": true, "select": true,
	"command": true, "cluster": true, "readonly": true, "eval": true,
	"evalsha": true, "fcall": true, "script": true, "function": true,
	"publish": true, "subscribe": true, "psubscribe": true, "multi": true,
	"exec": true, "discard": true, "scan": true, "dbsize": true,
	"flushdb": true, "flushall": true, "memory": true, "debug": true,
	"object": true, "wait": true, "time": true, "role": true, "quit": true,
	"reset": true,
}

// RedisStatement is a command's name and, for commands on a key, its first
// key, masked: never any other argument.
func RedisStatement(cmd redis.Cmder) string {
	name := cmd.Name()
	args := cmd.Args()
	if redisKeyless[name] || len(args) < 2 {
		return name
	}
	key, ok := args[1].(string)
	if !ok {
		return name
	}
	return name + " " + maskRedisKey(key)
}

// maskRedisKey replaces the query string of a cached request URI with
// "?<query>", and every part of the key that holds an email with "<email>".
func maskRedisKey(key string) string {
	if i := strings.IndexByte(key, '?'); i >= 0 {
		end := strings.Index(key[i:], "$$")
		if end < 0 {
			end = len(key) - i
			if strings.HasSuffix(key, ".zstd") {
				end -= len(".zstd")
			}
		}
		key = key[:i] + "?<query>" + key[i+end:]
	}
	if !strings.Contains(key, "@") {
		return key
	}
	parts := strings.FieldsFunc(key, func(r rune) bool { return r == ':' || r == '/' })
	for _, p := range parts {
		if strings.Contains(p, "@") {
			key = strings.Replace(key, p, "<email>", 1)
		}
	}
	return key
}
