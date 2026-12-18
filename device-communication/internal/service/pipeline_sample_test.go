package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/require"
)

func TestPipelinePartitionLag(t *testing.T) {
	offs := []kafka.OffsetFetchPartition{{Partition: 1, CommittedOffset: 5}, {Partition: 0, CommittedOffset: 8}}
	ends := []kafka.PartitionOffsets{{Partition: 0, LastOffset: 10}, {Partition: 1, LastOffset: 10}}
	if n, ok := partitionLag(offs, ends); !ok || n != 7 {
		t.Fatal(n, ok)
	}
	if _, ok := partitionLag(offs[:1], ends); ok {
		t.Fatal("partial coverage")
	}
	offs[1].CommittedOffset = -1
	if _, ok := partitionLag(offs, ends); ok {
		t.Fatal("unknown commit")
	}
}

func TestPipelineReplicasShareLagAndSumOnlyLiveRates(t *testing.T) {
	srv := miniredis.RunT(t)
	now := time.Now()
	srv.SetTime(now)
	db := redis.NewClient(&redis.Options{Addr: srv.Addr()})
	defer db.Close()
	m := &DeviceStateManager{rdb: db}
	ctx := context.Background()
	send := func(id, sample, want string) {
		t.Helper()
		require.NoError(t, m.publishPipelineSnapshot(ctx, id, []byte(sample)))
		require.JSONEq(t, want, db.Get(ctx, "pipeline:metrics:snapshot").Val())
	}
	send("a", `{"message_rate":1.25,"kafka_lag":4}`, `{"message_rate":1.25,"kafka_lag":4}`)
	send("b", `{"message_rate":3,"kafka_lag":4}`, `{"message_rate":4.25,"kafka_lag":4}`)
	srv.SetTime(now.Add(25 * time.Second))
	send("a", `{"message_rate":2,"kafka_lag":0}`, `{"message_rate":5,"kafka_lag":0}`)
	require.Equal(t, "0", db.Get(ctx, "pipeline:kafka:lag:total").Val())
	srv.SetTime(now.Add(41 * time.Second))
	send("a", `{"message_rate":0}`, `{"message_rate":0}`)
	require.False(t, srv.Exists("pipeline:kafka:lag:total"))
	srv.FastForward(41 * time.Second)
	require.False(t, srv.Exists("pipeline:metrics:snapshot"))
	require.False(t, srv.Exists("pipeline:metrics:workers"))
}
