package llm

import (
	"context"
	"sync"
)

// 优先级（数值越小越优先）。§5.6：对话轨 > 被 steer 触发的 Run > 普通 Run > 子 Agent。
const (
	PrioChat    = 0
	PrioSteered = 1
	PrioRun     = 2
	PrioSub     = 3
)

// Scheduler 是带优先级的调用闸门（带权信号量）。
// 默认给对话轨预留 2 个槽，其余共享 4 个（可配）。
type Scheduler struct {
	chatSlots  int // 只给 PrioChat 用（预留）
	otherSlots int // 其余优先级共享

	mu      sync.Mutex
	cond    *sync.Cond
	chatIn  int
	otherIn int
	// waiters 记录每个优先级的等待数，用于「同级 FIFO、低级不插队」。
	waiting [4]int
}

// NewScheduler 建调度器。chat=2, other=4 为默认。
func NewScheduler(chat, other int) *Scheduler {
	if chat <= 0 {
		chat = 2
	}
	if other <= 0 {
		other = 4
	}
	s := &Scheduler{chatSlots: chat, otherSlots: other}
	s.cond = sync.NewCond(&s.mu)
	return s
}

// Acquire 按优先级申请一个槽；返回释放函数。ctx 取消时返回 ctx.Err()。
func (s *Scheduler) Acquire(ctx context.Context, prio int) (func(), error) {
	if prio < 0 {
		prio = 0
	}
	if prio > 3 {
		prio = 3
	}
	s.mu.Lock()
	s.waiting[prio]++
	// ctx 取消时唤醒所有等待者重新检查。
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.cond.Broadcast()
			s.mu.Unlock()
		case <-stop:
		}
	}()

	for {
		if ctx.Err() != nil {
			s.waiting[prio]--
			s.mu.Unlock()
			close(stop)
			return nil, ctx.Err()
		}
		if s.canRun(prio) {
			s.waiting[prio]--
			if prio == PrioChat {
				s.chatIn++
			} else {
				s.otherIn++
			}
			s.mu.Unlock()
			close(stop)
			var once sync.Once
			return func() {
				once.Do(func() {
					s.mu.Lock()
					if prio == PrioChat {
						s.chatIn--
					} else {
						s.otherIn--
					}
					s.cond.Broadcast()
					s.mu.Unlock()
				})
			}, nil
		}
		s.cond.Wait()
	}
}

// canRun 判断该优先级现在能否拿到槽。
// 规则：对话轨有自己的预留槽；其它优先级共享 otherSlots；
// 且有更低优先级在等时，不能插队（等待数更大的优先级先来）。
func (s *Scheduler) canRun(prio int) bool {
	if prio == PrioChat {
		return s.chatIn < s.chatSlots
	}
	if s.otherIn >= s.otherSlots {
		return false
	}
	// 不允许低优先级插到正在等待的高优先级前面。
	for p := 0; p < prio; p++ {
		if p == PrioChat {
			// 对话轨有自己的槽，不阻塞其它轨
			continue
		}
		if s.waiting[p] > 0 {
			return false
		}
	}
	return true
}

// Snapshot 返回当前占用情况（断言/调试用）。
func (s *Scheduler) Snapshot() (chat int, other int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chatIn, s.otherIn
}

// PriorityFor 把请求的用途映射成优先级数字。
func PriorityFor(purpose string) int {
	switch purpose {
	case "chat":
		return PrioChat
	case "steer":
		return PrioSteered
	case "sub":
		return PrioSub
	default:
		return PrioRun
	}
}
