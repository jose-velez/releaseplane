package engine

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

type fakeExecutor struct {
	mu      sync.Mutex
	results map[string]StepResult
	started map[string]time.Time
}

func (f *fakeExecutor) Run(_ context.Context, step Step, _ io.Writer) StepResult {
	f.mu.Lock()
	if f.started == nil {
		f.started = map[string]time.Time{}
	}
	f.started[step.ID] = time.Now()
	result, ok := f.results[step.ID]
	f.mu.Unlock()
	if !ok {
		result = StepResult{StepID: step.ID, Status: StepSucceeded}
	}
	result.StepID = step.ID
	return result
}

func TestPipelineRunsDependenciesAndSkipsBlocked(t *testing.T) {
	executor := &fakeExecutor{results: map[string]StepResult{"test": {Status: StepFailed}}}
	result := (PipelineRunner{Executor: executor, MaxParallel: 2}).Run(context.Background(), []Step{
		{ID: "lint", Required: true},
		{ID: "test", Required: true},
		{ID: "build", Needs: []string{"lint", "test"}, Required: true},
	})
	if result.Status != PipelineFailed {
		t.Fatalf("expected failed pipeline, got %s", result.Status)
	}
	if got := result.Steps[2].Status; got != StepSkipped {
		t.Fatalf("expected build skipped, got %s", got)
	}
}

func TestValidatePipelineRejectsUnknownDependency(t *testing.T) {
	err := ValidatePipeline([]Step{{ID: "build", Needs: []string{"missing"}}})
	if err == nil {
		t.Fatal("expected validation error")
	}
}

func TestSchedulerSerializesSameProjectAndEnvironment(t *testing.T) {
	scheduler := NewScheduler(2)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	started := make(chan string, 2)
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	secondDone := make(chan error, 1)
	go func() {
		firstDone <- scheduler.Execute(ctx, Job{ProjectID: "one", Environment: "production", Weight: 1, Run: func(context.Context) error {
			started <- "first"
			<-release
			return nil
		}})
	}()
	if got := <-started; got != "first" {
		t.Fatalf("unexpected first job %q", got)
	}
	go func() {
		secondDone <- scheduler.Execute(ctx, Job{ProjectID: "two", Environment: "production", Weight: 1, Run: func(context.Context) error {
			started <- "second"
			return nil
		}})
	}()
	select {
	case got := <-started:
		t.Fatalf("environment lock allowed %q to start early", got)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if got := <-started; got != "second" {
		t.Fatalf("unexpected second job %q", got)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
}
