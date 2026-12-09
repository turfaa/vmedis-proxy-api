package drug

import (
	"context"
	"log"
	"os/signal"
	"syscall"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func DumpDrugsFromVmedisToDB(
	ctx context.Context,
	redisClient redis.UniversalClient,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
) {
	service := NewService(redisClient, db, vmedisClient)

	if err := service.DumpDrugsFromVmedisToDB(ctx); err != nil {
		log.Fatalf("DumpDrugsFromVmedisToDB: %s", err)
	}
}

// RunUpdatedDrugsConsumer works through the drug refresh jobs until SIGTERM,
// SIGINT or ctx is done, then waits for the jobs in flight.
func RunUpdatedDrugsConsumer(ctx context.Context, config ConsumerConfig) {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	telemetry.Printf(ctx, "Running the drug refresh consumer with %d workers", config.Concurrency)
	NewUpdatedDrugsConsumer(config).Run(ctx)
	telemetry.Println(context.Background(), "Drug refresh consumer shut down")
}
