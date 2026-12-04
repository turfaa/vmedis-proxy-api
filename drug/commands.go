package drug

import (
	"context"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func DumpDrugsFromVmedisToDB(
	ctx context.Context,
	redisClient redis.UniversalClient,
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	kafkaWriter *kafka.Writer,
) {
	service := NewService(redisClient, db, vmedisClient, kafkaWriter)

	if err := service.DumpDrugsFromVmedisToDB(ctx); err != nil {
		log.Fatalf("DumpDrugsFromVmedisToDB: %s", err)
	}
}

func RunUpdatedDrugsConsumer(ctx context.Context, config ConsumerConfig) {
	consumer := NewUpdatedDrugsConsumer(config)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		consumer.StartConsuming()
		wg.Done()
	}()

	done := make(chan os.Signal, 1)
	signal.Notify(done, os.Interrupt, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		sig := <-done

		telemetry.Printf(ctx, "%s signal received, shutting down consumers", sig)
		consumer.Close()
	}()

	go func() {
		<-ctx.Done()

		telemetry.Printf(ctx, "Context done [%s], shutting down consumers", ctx.Err())
		consumer.Close()
	}()

	wg.Wait()
	telemetry.Println(ctx, "Consumers shut down successfully")
}
