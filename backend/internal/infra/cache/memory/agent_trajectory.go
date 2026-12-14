package memory

import (
	"context"
	"strings"
	"sync"

	domainagent "github.com/lieyanc/FireCortex/backend/internal/domain/agent"
	"github.com/lieyanc/FireCortex/backend/internal/repository"
)

const agentTrajectorySubscriberBuffer = 256

// AgentTrajectoryBus 是单进程内存实现的 Agent 轨迹事件实时广播总线。
type AgentTrajectoryBus struct {
	mu          sync.RWMutex
	subscribers map[string]map[*agentTrajectorySub]struct{}
}

// NewAgentTrajectoryBus 创建内存轨迹事件总线。
func NewAgentTrajectoryBus() *AgentTrajectoryBus {
	return &AgentTrajectoryBus{
		subscribers: make(map[string]map[*agentTrajectorySub]struct{}),
	}
}

type agentTrajectorySub struct {
	bus       *AgentTrajectoryBus
	runID     string
	ch        chan domainagent.TrajectoryEvent
	closeOnce sync.Once
	closed    bool
}

func (s *agentTrajectorySub) Events() <-chan domainagent.TrajectoryEvent {
	return s.ch
}

func (s *agentTrajectorySub) Close() error {
	s.closeOnce.Do(func() {
		s.bus.unsubscribe(s.runID, s)
	})
	return nil
}

// PublishTrajectoryEvent 向指定运行的所有活跃订阅者广播事件。
func (b *AgentTrajectoryBus) PublishTrajectoryEvent(_ context.Context, event domainagent.TrajectoryEvent) error {
	runID := strings.TrimSpace(event.RunID)
	if runID == "" {
		return nil
	}
	b.mu.RLock()
	subs := b.subscribers[runID]
	for sub := range subs {
		if sub.closed {
			continue
		}
		select {
		case sub.ch <- event:
		default:
			// 慢消费者跳过实时帧，断线重连后可按 last_event_id 从持久化轨迹完整补齐。
		}
	}
	b.mu.RUnlock()
	return nil
}

// SubscribeTrajectoryEvents 订阅指定运行的实时轨迹事件。
func (b *AgentTrajectoryBus) SubscribeTrajectoryEvents(_ context.Context, runID string) (repository.AgentTrajectorySubscription, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return nil, repository.ErrInvalidInput
	}
	sub := &agentTrajectorySub{
		bus:   b,
		runID: runID,
		ch:    make(chan domainagent.TrajectoryEvent, agentTrajectorySubscriberBuffer),
	}
	b.mu.Lock()
	if b.subscribers[runID] == nil {
		b.subscribers[runID] = make(map[*agentTrajectorySub]struct{})
	}
	b.subscribers[runID][sub] = struct{}{}
	b.mu.Unlock()
	return sub, nil
}

func (b *AgentTrajectoryBus) unsubscribe(runID string, sub *agentTrajectorySub) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if sub.closed {
		return
	}
	sub.closed = true
	if subs, ok := b.subscribers[runID]; ok {
		delete(subs, sub)
		if len(subs) == 0 {
			delete(b.subscribers, runID)
		}
	}
	close(sub.ch)
}
