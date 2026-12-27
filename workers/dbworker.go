package workers

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/coDing-Knight99/GoChat/models"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	consumerGroup    = "db-workers"
	deadLetterStream = "chat_msgs:dead_letter:stream"
	batchSize        = 100
	claimIdle        = time.Minute
)

type DBWorker struct {
	RDB       *redis.Client
	MongoColl *mongo.Collection
	consumer  string
}

func NewDBWorker(rdb *redis.Client, mongoColl *mongo.Collection) *DBWorker {
	host, _ := os.Hostname()
	return &DBWorker{
		RDB:       rdb,
		MongoColl: mongoColl,
		consumer:  fmt.Sprintf("%s-%s", host, bson.NewObjectID().Hex()),
	}
}

// Start reads new entries and periodically reclaims entries abandoned by other consumers.
func (w *DBWorker) Start() {
	if w.RDB == nil || w.MongoColl == nil {
		log.Println("DB worker cannot start without Redis and MongoDB")
		return
	}
	ctx := context.Background()
	log.Println("Starting DB worker", w.consumer)
	for {
		err := w.RDB.XGroupCreateMkStream(ctx, models.ChatStream, consumerGroup, "0").Err()
		if err == nil || strings.HasPrefix(err.Error(), "BUSYGROUP") {
			break
		}
		log.Println("Cannot create Redis consumer group:", err)
		time.Sleep(5 * time.Second)
	}

	claimCursor := "0-0"
	nextMigration := time.Time{}
	for {
		// Keep checking while older producers may still be running.
		if time.Now().After(nextMigration) {
			drained, err := w.migrateLegacy(ctx)
			if err != nil {
				log.Println("Legacy queue migration failed:", err)
			}
			nextMigration = time.Now().Add(5 * time.Second)
			if !drained && err == nil {
				nextMigration = time.Now()
			}
		}

		entries, next, err := w.RDB.XAutoClaim(ctx, &redis.XAutoClaimArgs{
			Stream: models.ChatStream, Group: consumerGroup, Consumer: w.consumer,
			MinIdle: claimIdle, Start: claimCursor, Count: batchSize,
		}).Result()
		if err != nil {
			log.Println("Redis pending recovery failed:", err)
			if strings.HasPrefix(err.Error(), "NOGROUP") {
				w.restoreGroup(ctx)
				claimCursor = "0-0"
			}
			time.Sleep(5 * time.Second)
			continue
		}
		claimCursor = next
		if len(entries) > 0 {
			w.process(ctx, entries)
		}

		streams, err := w.RDB.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group: consumerGroup, Consumer: w.consumer,
			Streams: []string{models.ChatStream, ">"}, Count: batchSize, Block: time.Second,
		}).Result()
		if err == redis.Nil {
			continue
		}
		if err != nil {
			log.Println("Redis stream read failed:", err)
			if strings.HasPrefix(err.Error(), "NOGROUP") {
				w.restoreGroup(ctx)
				claimCursor = "0-0"
			}
			time.Sleep(5 * time.Second)
			continue
		}
		for _, stream := range streams {
			w.process(ctx, stream.Messages)
		}
	}
}

func (w *DBWorker) restoreGroup(ctx context.Context) {
	err := w.RDB.XGroupCreateMkStream(ctx, models.ChatStream, consumerGroup, "0").Err()
	if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
		log.Println("Cannot restore Redis consumer group:", err)
	}
}

// Persist a batch before acknowledging it. Replays use the same MongoDB _id.
func (w *DBWorker) process(ctx context.Context, entries []redis.XMessage) {
	var writes []mongo.WriteModel
	var ids []string
	for _, entry := range entries {
		raw, ok := entry.Values["message"].(string)
		var msg models.Message
		if !ok || json.Unmarshal([]byte(raw), &msg) != nil || msg.ID.IsZero() {
			if err := w.deadLetter(ctx, entry, "invalid message or missing ID"); err != nil {
				log.Println("Failed to dead-letter stream entry:", err)
			}
			continue
		}
		writes = append(writes, mongo.NewReplaceOneModel().
			SetFilter(bson.M{"_id": msg.ID}).SetReplacement(msg).SetUpsert(true))
		ids = append(ids, entry.ID)
	}
	if len(writes) == 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	_, err := w.MongoColl.BulkWrite(writeCtx, writes)
	cancel()
	if err != nil {
		log.Println("MongoDB write failed; entries remain pending:", err)
		return
	}
	if err := ackScript.Run(ctx, w.RDB, []string{models.ChatStream}, append([]interface{}{consumerGroup}, stringInterfaces(ids)...)...).Err(); err != nil {
		log.Println("Redis acknowledgement failed; entries may be replayed:", err)
	}
}

// This stream is dedicated to the database group, so acknowledged entries can be removed.
var ackScript = redis.NewScript(`
local count = redis.call('XACK', KEYS[1], unpack(ARGV))
for i = 2, #ARGV do redis.call('XDEL', KEYS[1], ARGV[i]) end
return count
`)

func stringInterfaces(values []string) []interface{} {
	result := make([]interface{}, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}

var deadLetterScript = redis.NewScript(`
redis.call('XADD', KEYS[2], '*', 'source_id', ARGV[2], 'message', ARGV[3], 'reason', ARGV[4])
local count = redis.call('XACK', KEYS[1], ARGV[1], ARGV[2])
redis.call('XDEL', KEYS[1], ARGV[2])
return count
`)

func (w *DBWorker) deadLetter(ctx context.Context, entry redis.XMessage, reason string) error {
	raw := fmt.Sprint(entry.Values["message"])
	return deadLetterScript.Run(ctx, w.RDB, []string{models.ChatStream, deadLetterStream},
		consumerGroup, entry.ID, raw, reason).Err()
}

// Move each legacy list entry atomically so a restart cannot lose it.
var migrateScript = redis.NewScript(`
local value = redis.call('LINDEX', KEYS[1], -1)
if not value then return 0 end
redis.call('XADD', KEYS[2], '*', 'message', value)
redis.call('RPOP', KEYS[1])
return 1
`)

func (w *DBWorker) migrateLegacy(ctx context.Context) (bool, error) {
	drained := true
	for _, key := range []string{"chat_msgs:processing", "chat_msgs"} {
		for i := 0; i < batchSize; i++ {
			moved, err := migrateScript.Run(ctx, w.RDB, []string{key, models.ChatStream}).Int()
			if err != nil {
				return false, err
			}
			if moved == 0 {
				break
			}
			if i == batchSize-1 {
				drained = false
			}
		}
	}
	return drained, nil
}
