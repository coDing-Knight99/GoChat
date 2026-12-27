package db

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

func ConnectRedis() *redis.Client {
	var rdb *redis.Client
	if os.Getenv("Environment") == "Production" {
		opt, err := redis.ParseURL(os.Getenv("Redis_url"))
		if err != nil {
			log.Println("Invalid Redis_url:", err)
			return nil
		}
		rdb = redis.NewClient(opt)
	} else {
		rdb = redis.NewClient(&redis.Options{
			Addr:     os.Getenv("Redis_Client"),
			Username: os.Getenv(("Redis_Username")),
			Password: os.Getenv("Redis_Password"),
			DB:       0,
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		// go-redis reconnects on subsequent commands. Keep the client so the app
		// can serve traffic and queued writes can recover when Redis returns.
		log.Println("Redis is unavailable at startup; the client will retry:", err)
		return rdb
	}
	log.Println("Redis connected successfully")
	return rdb
}
