package redis

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	goredis "github.com/go-redis/redis/v8"
	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const (
	agentTrajectoryChannelPrefix = "firecortex:agent:trajectory:"
	agentTrajectorySubBuffer     = 256
)

// AgentTrajectoryBus 基于 Redis Pub/Sub 的多实例 Agent 轨迹实时广播总线。
type AgentTrajectoryBus struct {
	client *goredis.Client
}

// NewAgentTrajectoryBus 创建 Redis 轨迹事件总线。
func NewAgentTrajectoryBus(client *goredis.Client) *AgentTrajectoryBus {
	return &AgentTrajectoryBus{client: client}
}

type agentTrajectoryWireEvent struct {
	ID          uint      `json:"id"`
	RunID       string    `json:"runId"`
	Seq         int64     `json:"seq"`
	EventType   string    `json:"eventType"`
	PayloadJSON string    `json:"payloadJson"`
	CreatedAt   time.Time `json:"createdAt"`
}

// PublishTrajectoryEvent 将轨迹事件发布到对应运行的 Redis Pub/Sub 频道。
func (b *AgentTrajectoryBus) PublishTrajectoryEvent(ctx context.Context, event domainagent.TrajectoryEvent) error {
	runID := strings.TrimSpace(event.RunID)
	if b == nil || b.client == nil || runID == "" {
		return nil
	}
	raw, err := json.Marshal(agentTrajectoryWireEvent{
		ID:          event.ID,
		RunID:       runID,
		Seq:         event.Seq,
		EventType:   event.EventType,
		PayloadJSON: event.PayloadJSON,
		CreatedAt:   event.CreatedAt,
	})
	if err != nil {
		return err
	}
	return b.client.Publish(ctx, agentTrajectoryChannelPrefix+runID, raw).Err()
}

type redisTrajectorySub struct {
	pubsub    *goredis.PubSub
	ch        chan domainagent.TrajectoryEvent
	stopCh    chan struct{}
	closeOnce sync.Once
}

func (s *redisTrajectorySub) Events() <-chan domainagent.TrajectoryEvent {
	return s.ch
}

func (s *redisTrajectorySub) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		close(s.stopCh)
		if s.pubsub != nil {
			closeErr = s.pubsub.Close()
		}
	})
	return closeErr
}

// SubscribeTrajectoryEvents 订阅指定运行的 Redis Pub/Sub 频道。
func (b *AgentTrajectoryBus) SubscribeTrajectoryEvents(ctx context.Context, runID string) (repository.AgentTrajectorySubscription, error) {
	runID = strings.TrimSpace(runID)
	if b == nil || b.client == nil || runID == "" {
		return nil, repository.ErrInvalidInput
	}
	pubsub := b.client.Subscribe(ctx, agentTrajectoryChannelPrefix+runID)
	// 等待服务端确认订阅建立，避免调用方刚订阅就错失紧随其后的事件。
	if _, err := pubsub.Receive(ctx); err != nil {
		_ = pubsub.Close()
		return nil, err
	}
	sub := &redisTrajectorySub{
		pubsub: pubsub,
		ch:     make(chan domainagent.TrajectoryEvent, agentTrajectorySubBuffer),
		stopCh: make(chan struct{}),
	}
	msgCh := pubsub.Channel()
	go func() {
		defer close(sub.ch)
		for {
			select {
			case <-ctx.Done():
				_ = sub.Close()
				return
			case <-sub.stopCh:
				return
			case msg, ok := <-msgCh:
				if !ok {
					return
				}
				var wire agentTrajectoryWireEvent
				if err := json.Unmarshal([]byte(msg.Payload), &wire); err != nil {
					continue
				}
				event := domainagent.TrajectoryEvent{
					ID:          wire.ID,
					RunID:       wire.RunID,
					Seq:         wire.Seq,
					EventType:   wire.EventType,
					PayloadJSON: wire.PayloadJSON,
					CreatedAt:   wire.CreatedAt,
				}
				select {
				case sub.ch <- event:
				case <-sub.stopCh:
					return
				case <-ctx.Done():
					return
				default:
					// 满缓冲时跳过实时帧，重连可按 seq 游标重放。
				}
			}
		}
	}()
	return sub, nil
}
