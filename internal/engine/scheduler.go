package engine

import (
	"context"
	"fmt"
	"sync"
)

type Scheduler struct {
	resources *weightedPool
	projects  *keyedLocker
	envs      *keyedLocker
}

type Job struct {
	ProjectID   string
	Environment string
	Weight      int
	Run         func(context.Context) error
}

func NewScheduler(capacity int) *Scheduler {
	if capacity < 1 {
		capacity = 1
	}
	return &Scheduler{resources: newWeightedPool(capacity), projects: newKeyedLocker(), envs: newKeyedLocker()}
}

func (s *Scheduler) Execute(ctx context.Context, job Job) error {
	if job.ProjectID == "" {
		return fmt.Errorf("project id is required")
	}
	if job.Run == nil {
		return fmt.Errorf("job function is required")
	}
	weight := job.Weight
	if weight < 1 {
		weight = 1
	}
	releaseResources, err := s.resources.acquire(ctx, weight)
	if err != nil {
		return err
	}
	defer releaseResources()

	releaseProject, err := s.projects.acquire(ctx, job.ProjectID)
	if err != nil {
		return err
	}
	defer releaseProject()

	if job.Environment != "" {
		releaseEnvironment, err := s.envs.acquire(ctx, job.Environment)
		if err != nil {
			return err
		}
		defer releaseEnvironment()
	}
	return job.Run(ctx)
}

type waiter struct {
	weight  int
	ready   chan struct{}
	granted bool
}

type weightedPool struct {
	mu       sync.Mutex
	capacity int
	used     int
	waiters  []*waiter
}

func newWeightedPool(capacity int) *weightedPool {
	return &weightedPool{capacity: capacity}
}

func (p *weightedPool) acquire(ctx context.Context, weight int) (func(), error) {
	if weight > p.capacity {
		return nil, fmt.Errorf("job weight %d exceeds scheduler capacity %d", weight, p.capacity)
	}
	w := &waiter{weight: weight, ready: make(chan struct{})}
	p.mu.Lock()
	p.waiters = append(p.waiters, w)
	p.wakeLocked()
	p.mu.Unlock()

	select {
	case <-w.ready:
		var once sync.Once
		return func() {
			once.Do(func() {
				p.mu.Lock()
				p.used -= weight
				p.wakeLocked()
				p.mu.Unlock()
			})
		}, nil
	case <-ctx.Done():
		p.mu.Lock()
		if w.granted {
			p.used -= weight
		} else {
			for i, candidate := range p.waiters {
				if candidate == w {
					p.waiters = append(p.waiters[:i], p.waiters[i+1:]...)
					break
				}
			}
		}
		p.wakeLocked()
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (p *weightedPool) wakeLocked() {
	for len(p.waiters) > 0 {
		w := p.waiters[0]
		if p.used+w.weight > p.capacity {
			return
		}
		p.waiters = p.waiters[1:]
		p.used += w.weight
		w.granted = true
		close(w.ready)
	}
}

type keyedLocker struct {
	mu    sync.Mutex
	locks map[string]chan struct{}
}

func newKeyedLocker() *keyedLocker {
	return &keyedLocker{locks: make(map[string]chan struct{})}
}

func (l *keyedLocker) acquire(ctx context.Context, key string) (func(), error) {
	l.mu.Lock()
	lock, exists := l.locks[key]
	if !exists {
		lock = make(chan struct{}, 1)
		lock <- struct{}{}
		l.locks[key] = lock
	}
	l.mu.Unlock()

	select {
	case <-lock:
		var once sync.Once
		return func() { once.Do(func() { lock <- struct{}{} }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
