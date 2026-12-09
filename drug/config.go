package drug

import (
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

type ApiHandlerConfig struct {
	Service                    *Service
	StockOpnameLookupStartDate time.Time
}

type ConsumerConfig struct {
	DB           *gorm.DB
	RedisClient  redis.UniversalClient
	VmedisClient *vmedisv2.Client

	// PostgresDSN is used to LISTEN for new jobs. Without it (e.g. with
	// SQLite) the consumer only polls.
	PostgresDSN string

	// Concurrency is how many jobs run at once.
	Concurrency int
}
