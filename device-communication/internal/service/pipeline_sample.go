package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
)

// The high watermark and committed offsets must cover exactly the same partitions.
func partitionLag(committed []kafka.OffsetFetchPartition, ends []kafka.PartitionOffsets) (int64, bool) {
	if len(committed) == 0 || len(committed) != len(ends) {
		return 0, false
	}
	offsets := make(map[int]int64, len(committed))
	for _, p := range committed {
		if p.Error != nil || p.CommittedOffset < 0 {
			return 0, false
		}
		offsets[p.Partition] = p.CommittedOffset
	}
	var total int64
	for _, p := range ends {
		offset, ok := offsets[p.Partition]
		if !ok || p.Error != nil || p.LastOffset < offset {
			return 0, false
		}
		total += p.LastOffset - offset
		delete(offsets, p.Partition)
	}
	return total, true
}

func groupLag(ctx context.Context, client *kafka.Client, group, topic string) (int64, bool) {
	meta, err := client.Metadata(ctx, &kafka.MetadataRequest{Topics: []string{topic}})
	if err != nil || len(meta.Topics) != 1 || meta.Topics[0].Error != nil || meta.Topics[0].Name != topic {
		return 0, false
	}
	var ids []int
	var requests []kafka.OffsetRequest
	for _, p := range meta.Topics[0].Partitions {
		if p.Error != nil {
			return 0, false
		}
		ids = append(ids, p.ID)
		requests = append(requests, kafka.LastOffsetOf(p.ID))
	}
	if len(ids) == 0 {
		return 0, false
	}
	committed, err := client.OffsetFetch(ctx, &kafka.OffsetFetchRequest{GroupID: group, Topics: map[string][]int{topic: ids}})
	if err != nil || committed.Error != nil || len(committed.Topics[topic]) != len(ids) {
		return 0, false
	}
	ends, err := client.ListOffsets(ctx, &kafka.ListOffsetsRequest{Topics: map[string][]kafka.OffsetRequest{topic: requests}})
	if err != nil {
		return 0, false
	}
	return partitionLag(committed.Topics[topic], ends.Topics[topic])
}

// Calculate the fleet rate atomically across workers, but use the consumer group
// lag just once. Redis time avoids clock skew when aging out stopped workers.
var publishSample = redis.NewScript(`
local now = tonumber(redis.call('TIME')[1])
local current = cjson.decode(ARGV[2])
redis.call('HSET', KEYS[1], ARGV[1], cjson.encode({now, current.message_rate}))
redis.call('EXPIRE', KEYS[1], 40)
local rows = redis.call('HGETALL', KEYS[1])
local sum = 0
for i=1,#rows,2 do
    local entry = cjson.decode(rows[i+1])
    if now-entry[1] >= 40 then
        redis.call('HDEL', KEYS[1], rows[i])
    else
        sum = sum + entry[2]
    end
end
current.message_rate = sum
redis.call('SET', KEYS[2], cjson.encode(current), 'EX', 40)
if current.kafka_lag then
    redis.call('SET', KEYS[3], current.kafka_lag, 'EX', 40)
else
    redis.call('DEL', KEYS[3])
end
return 1
`)

func (m *DeviceStateManager) publishPipelineSnapshot(ctx context.Context, worker string, payload []byte) error {
	keys := []string{"pipeline:metrics:workers", "pipeline:metrics:snapshot", "pipeline:kafka:lag:total"}
	return publishSample.Run(ctx, m.rdb, keys, worker, string(payload)).Err()
}

// Sample only when the Kafka workers are enabled. Never hold up ingestion.
func (m *DeviceStateManager) PublishPipelineSamples(ctx context.Context, brokers []string, parserGroup, telemetry, alarms string) {
	if m.rdb == nil {
		return
	}
	worker := rand.Text()
	client := &kafka.Client{Addr: kafka.TCP(brokers...), Timeout: 3 * time.Second}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	previous, at := m.ingestMetrics.processed.Load(), time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, now := m.ingestMetrics.processed.Load(), time.Now()
			snapshot := map[string]any{"message_rate": float64(n-previous) / now.Sub(at).Seconds(), "sample_time": now.UTC()}
			previous, at = n, now
			probe, cancel := context.WithTimeout(ctx, 7*time.Second)
			a, ok := groupLag(probe, client, parserGroup, telemetry)
			b, valid := groupLag(probe, client, "inv-device-server-alerts", alarms)
			cancel()
			if ok && valid {
				snapshot["kafka_lag"] = a + b
			}
			payload, err := json.Marshal(snapshot)
			if err != nil {
				continue
			}
			_ = m.publishPipelineSnapshot(ctx, worker, payload)
		}
	}
}
