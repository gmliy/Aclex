package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	QueueParse            = "aclex:queue:parse"
	QueueLiveMonitor      = "aclex:queue:live_monitor"
	QueueRecording        = "aclex:queue:recording"
	QueueMediaPostprocess = "aclex:queue:media_postprocess"
	ChannelTaskEvents     = "aclex:events:tasks"
)

type Client struct {
	RDB *redis.Client
}

type TaskEvent struct {
	UserID    string         `json:"user_id,omitempty"`
	TaskType  string         `json:"task_type"`
	TaskID    string         `json:"task_id"`
	EventType string         `json:"event_type"`
	Status    string         `json:"status,omitempty"`
	Progress  float64        `json:"progress,omitempty"`
	Speed     int64          `json:"speed_bytes_per_sec,omitempty"`
	Message   string         `json:"message,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
	Timestamp string         `json:"timestamp"`
}

func Connect(ctx context.Context, redisURL string) (*Client, error) {
	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("parse redis url: %w", err)
	}
	rdb := redis.NewClient(opts)
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("ping redis: %w", err)
	}
	return &Client{RDB: rdb}, nil
}

func (c *Client) Close() error {
	if c != nil && c.RDB != nil {
		return c.RDB.Close()
	}
	return nil
}

func (c *Client) Health(ctx context.Context) error {
	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.RDB.Ping(pingCtx).Err()
}

// dedupeTTL bounds how long a repeated enqueue of the same task is
// suppressed. It only absorbs double-clicks / duplicate submissions;
// explicit resume/retry clears the marker (see ClearTaskControl), and
// after the TTL a re-enqueue always goes through.
const dedupeTTL = 60 * time.Second

func dedupeKey(queueName, taskID string) string {
	return "aclex:queue:dedupe:" + queueName + ":" + taskID
}

// EnqueueForce pushes a job, bypassing the dedupe window entirely.
// Explicit user-triggered actions (manual "check now", adding a room,
// enabling monitoring) must run even when the periodic scheduler
// enqueued the same task moments ago — otherwise the scheduler's dedupe
// marker absorbs the manual request while the API still reports success,
// so the user sees "queued" but nothing ever happens.
func (c *Client) EnqueueForce(ctx context.Context, queueName string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.RDB.LPush(ctx, queueName, data).Err()
}

// payloadTaskID extracts the task identity used for enqueue dedupe.
func payloadTaskID(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	for _, k := range []string{"task_id", "session_id", "live_room_id"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// Enqueue pushes a job, suppressing a duplicate enqueue of the same
// task to the same queue within dedupeTTL. NOTE: this is not an ack /
// processing-queue guarantee — workers still BRPOP, so a worker crash
// after pop can lose the job; that needs worker-side changes.
func (c *Client) Enqueue(ctx context.Context, queueName string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if taskID := payloadTaskID(payload); taskID != "" {
		ok, err := c.RDB.SetNX(ctx, dedupeKey(queueName, taskID), "1", dedupeTTL).Result()
		if err != nil {
			return err
		}
		if !ok {
			return nil // duplicate within TTL: already queued
		}
		if err := c.RDB.LPush(ctx, queueName, data).Err(); err != nil {
			_ = c.RDB.Del(ctx, dedupeKey(queueName, taskID)).Err()
			return err
		}
		return nil
	}
	return c.RDB.LPush(ctx, queueName, data).Err()
}

func (c *Client) Dequeue(ctx context.Context, queueName string, timeout time.Duration) ([]byte, error) {
	res, err := c.RDB.BRPop(ctx, timeout, queueName).Result()
	if err != nil {
		return nil, err
	}
	if len(res) < 2 {
		return nil, redis.Nil
	}
	return []byte(res[1]), nil
}

func (c *Client) PublishEvent(ctx context.Context, ev TaskEvent) error {
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	return c.RDB.Publish(ctx, ChannelTaskEvents, data).Err()
}

func (c *Client) SubscribeEvents(ctx context.Context) *redis.PubSub {
	return c.RDB.Subscribe(ctx, ChannelTaskEvents)
}

func (c *Client) SetTaskControl(ctx context.Context, taskID, action string) error {
	return c.RDB.Set(ctx, "aclex:control:"+taskID, action, 24*time.Hour).Err()
}

func (c *Client) GetTaskControl(ctx context.Context, taskID string) string {
	val, err := c.RDB.Get(ctx, "aclex:control:"+taskID).Result()
	if err != nil {
		return ""
	}
	return val
}

func (c *Client) ClearTaskControl(ctx context.Context, taskID string) {
	keys := []string{"aclex:control:" + taskID}
	for _, q := range []string{QueueParse, QueueLiveMonitor, QueueRecording, QueueMediaPostprocess} {
		keys = append(keys, dedupeKey(q, taskID))
	}
	_ = c.RDB.Del(ctx, keys...).Err()
}

func (c *Client) QueueLengths(ctx context.Context) map[string]int64 {
	queues := []string{QueueParse, QueueLiveMonitor, QueueRecording, QueueMediaPostprocess}
	out := make(map[string]int64, len(queues))
	for _, q := range queues {
		n, err := c.RDB.LLen(ctx, q).Result()
		if err == nil {
			out[q] = n
		}
	}
	return out
}
