package drug

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/vmihailenco/msgpack/v5"
)

const (
	drugsKey = "drug:drugs"
	// The key name predates the queue, when request keys were marked after
	// the Kafka consumer processed them; keeping it carries the marks over.
	drugDetailsByVmedisCodeQueuedKey = "drug:drug-details-by-vmedis-code-processed:%s"

	queuedKeysExpiry = 30 * 24 * time.Hour
)

type Cache struct {
	redis redis.UniversalClient
}

func (c *Cache) GetDrugs(ctx context.Context) ([]Drug, error) {
	res, err := c.redis.Get(ctx, drugsKey).Result()
	if err != nil {
		return nil, fmt.Errorf("failed to get %s in redis: %w", drugsKey, err)
	}

	var drugs []Drug
	if err := msgpack.Unmarshal([]byte(res), &drugs); err != nil {
		return nil, fmt.Errorf("failed to unmarshal %s in redis: %w", drugsKey, err)
	}

	return drugs, nil
}

func (c *Cache) SetDrugs(ctx context.Context, drugs []Drug, ttl time.Duration) error {
	bytes, err := MarshalDrugs(drugs)
	if err != nil {
		return err
	}

	return c.SetMarshaledDrugs(ctx, bytes, ttl)
}

// MarshalDrugs encodes drugs for SetMarshaledDrugs.
func MarshalDrugs(drugs []Drug) ([]byte, error) {
	bytes, err := msgpack.Marshal(drugs)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal drugs: %w", err)
	}

	return bytes, nil
}

// SetMarshaledDrugs caches drugs encoded by MarshalDrugs.
func (c *Cache) SetMarshaledDrugs(ctx context.Context, bytes []byte, ttl time.Duration) error {
	if err := c.redis.Set(ctx, drugsKey, bytes, ttl).Err(); err != nil {
		return fmt.Errorf("failed to set %s in redis: %w", drugsKey, err)
	}

	return nil
}

// UnqueuedVmedisCodeRequestKeys returns the request keys that were never
// enqueued, so a sale, procurement or stock opname that later dumps read again
// refreshes its drugs once, not every time it is read.
func (c *Cache) UnqueuedVmedisCodeRequestKeys(ctx context.Context, requestKeys []string) ([]string, error) {
	pipe := c.redis.Pipeline()
	cmds := make([]*redis.IntCmd, len(requestKeys))
	for i, requestKey := range requestKeys {
		cmds[i] = pipe.Exists(ctx, fmt.Sprintf(drugDetailsByVmedisCodeQueuedKey, requestKey))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, fmt.Errorf("check %d queued request keys in redis: %w", len(requestKeys), err)
	}

	var unqueued []string
	for i, cmd := range cmds {
		if cmd.Val() == 0 {
			unqueued = append(unqueued, requestKeys[i])
		}
	}

	return unqueued, nil
}

// MarkVmedisCodeRequestKeysQueued records that the request keys were enqueued.
func (c *Cache) MarkVmedisCodeRequestKeysQueued(ctx context.Context, requestKeys []string) error {
	now := time.Now()
	pipe := c.redis.Pipeline()
	for _, requestKey := range requestKeys {
		pipe.SetEx(ctx, fmt.Sprintf(drugDetailsByVmedisCodeQueuedKey, requestKey), now, queuedKeysExpiry)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("mark %d request keys queued in redis: %w", len(requestKeys), err)
	}

	return nil
}

func NewCache(redisClient redis.UniversalClient) *Cache {
	return &Cache{
		redis: redisClient,
	}
}
