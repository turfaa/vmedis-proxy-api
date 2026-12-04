package gin2

import (
	"context"
	"errors"
	"time"

	"github.com/chenyahui/gin-cache/persist"
	"github.com/redis/go-redis/v9"
)

// RedisCacheAdapter is a gin-cache store in Redis. gin-cache's store
// interface has no context: use WithContext to get a store bound to the
// request's, so its Redis calls belong to the request's trace.
type RedisCacheAdapter struct {
	client redis.UniversalClient
	ctx    context.Context
}

func NewRedisCacheAdapter(client redis.UniversalClient) *RedisCacheAdapter {
	return &RedisCacheAdapter{client: client, ctx: context.Background()}
}

// WithContext returns the adapter making its Redis calls with ctx.
func (r *RedisCacheAdapter) WithContext(ctx context.Context) *RedisCacheAdapter {
	return &RedisCacheAdapter{client: r.client, ctx: ctx}
}

// Set put key value pair to redis, and expire after expireDuration
func (r *RedisCacheAdapter) Set(key string, value any, expire time.Duration) error {
	key = r.buildKey(key)

	payload, err := persist.Serialize(value)
	if err != nil {
		return err
	}

	return r.client.Set(r.ctx, key, payload, expire).Err()
}

func (r *RedisCacheAdapter) Delete(key string) error {
	key = r.buildKey(key)
	return r.client.Del(r.ctx, key).Err()
}

// Get retrieves an item from redis, if key doesn't exist, return ErrCacheMiss
func (r *RedisCacheAdapter) Get(key string, value any) error {
	key = r.buildKey(key)
	payload, err := r.client.Get(r.ctx, key).Bytes()

	if errors.Is(err, redis.Nil) {
		return persist.ErrCacheMiss
	}

	if err != nil {
		return err
	}
	return persist.Deserialize(payload, value)
}

func (r *RedisCacheAdapter) buildKey(key string) string {
	return "gin-cache:" + key
}
