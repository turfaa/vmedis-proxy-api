package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"gorm.io/gorm"
)

type Service struct {
	cache *Cache
	db    *Database
}

func (s *Service) GetUserByEmail(ctx context.Context, email string) (User, error) {
	user, err := s.cache.GetUser(ctx, email)
	if err == nil {
		return user, nil
	}

	userDB, err := s.db.GetUserByEmail(ctx, email)
	if err != nil {
		return User{}, fmt.Errorf("get user by email: %w", err)
	}

	user = User{
		Email: userDB.Email,
		Role:  Role(userDB.Role),
	}

	// The goroutine outlives the call: keep its trace, not its cancellation.
	cacheCtx := context.WithoutCancel(ctx)
	go func() {
		if err := s.cache.SetUser(cacheCtx, user, time.Minute); err != nil {
			telemetry.Printf(cacheCtx, "failed to set user to cache: %s", err)
		}
	}()

	return user, nil
}

func (s *Service) GetOrCreateUser(ctx context.Context, email string) (User, error) {
	user, err := s.cache.GetUser(ctx, email)
	if err == nil {
		return user, nil
	}

	userDB, err := s.db.GetOrCreateUser(ctx, email)
	if err != nil {
		return User{}, fmt.Errorf("get or create user: %w", err)
	}

	user = User{
		Email: userDB.Email,
		Role:  Role(userDB.Role),
	}

	// The goroutine outlives the call: keep its trace, not its cancellation.
	cacheCtx := context.WithoutCancel(ctx)
	go func() {
		if err := s.cache.SetUser(cacheCtx, user, time.Minute); err != nil {
			telemetry.Printf(cacheCtx, "failed to set user to cache: %s", err)
		}
	}()

	return user, nil
}

func NewService(redisClient redis.UniversalClient, db *gorm.DB) *Service {
	return &Service{
		cache: NewCache(redisClient),
		db:    NewDatabase(db),
	}
}
