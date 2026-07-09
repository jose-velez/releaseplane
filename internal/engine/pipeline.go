package engine

import (
	"context"
	"fmt"
	"io"
	"sort"
	"sync"
	"time"
)

type PipelineStatus string

const (
	PipelineSucceeded PipelineStatus = "succeeded"
	PipelineFailed    PipelineStatus = "failed"
	PipelineCancelled PipelineStatus = "cancelled"
)

type PipelineResult struct {
	Status     PipelineStatus `json:"status"`
	Steps      []StepResult   `json:"steps"`
	StartedAt  time.Time      `json:"startedAt"`
	FinishedAt time.Time      `json:"finishedAt"`
}

type PipelineRunner struct {
	Executor    Executor
	MaxParallel int
	Output      io.Writer
	OnResult    func(StepResult)
}

func (r PipelineRunner) Run(ctx context.Context, steps []Step) PipelineResult {
	started := time.Now().UTC()
	if r.Executor == nil {
		return PipelineResult{Status: PipelineFailed, StartedAt: started, FinishedAt: time.Now().UTC(), Steps: []StepResult{{StepID: "pipeline", Status: StepFailed, Error: "executor is required"}}}
	}
	maxParallel := r.MaxParallel
	if maxParallel <= 0 {
		maxParallel = 1
	}

	byID := make(map[string]Step, len(steps))
	for _, step := range steps {
		byID[step.ID] = step
	}
	pending := make(map[string]Step, len(byID))
	for id, step := range byID {
		pending[id] = step
	}
	results := make(map[string]StepResult, len(byID))
	resultCh := make(chan StepResult, maxParallel)
	running := 0
	var callbackMu sync.Mutex

	emit := func(result StepResult) {
		if r.OnResult != nil {
			callbackMu.Lock()
			r.OnResult(result)
			callbackMu.Unlock()
		}
	}

	for len(pending) > 0 || running > 0 {
		if ctx.Err() != nil && running == 0 {
			for id := range pending {
				result := StepResult{StepID: id, Status: StepCancelled, ExitCode: -1, Error: ctx.Err().Error(), FinishedAt: time.Now().UTC()}
				results[id] = result
				emit(result)
				delete(pending, id)
			}
			break
		}

		progress := false
		ids := sortedStepIDs(pending)
		for _, id := range ids {
			if running >= maxParallel || ctx.Err() != nil {
				break
			}
			step := pending[id]
			ready, blocked := dependencyState(step, results)
			if blocked != "" {
				result := StepResult{StepID: step.ID, Status: StepSkipped, ExitCode: -1, Error: "dependency " + blocked + " did not succeed", FinishedAt: time.Now().UTC()}
				results[id] = result
				emit(result)
				delete(pending, id)
				progress = true
				continue
			}
			if !ready {
				continue
			}
			delete(pending, id)
			running++
			progress = true
			go func(step Step) {
				resultCh <- r.Executor.Run(ctx, step, r.Output)
			}(step)
		}

		if running > 0 {
			result := <-resultCh
			running--
			results[result.StepID] = result
			emit(result)
			continue
		}
		if !progress && len(pending) > 0 {
			for id := range pending {
				result := StepResult{StepID: id, Status: StepFailed, ExitCode: -1, Error: "pipeline contains a dependency cycle or unknown dependency", FinishedAt: time.Now().UTC()}
				results[id] = result
				emit(result)
			}
			break
		}
	}

	ordered := make([]StepResult, 0, len(results))
	for _, step := range steps {
		if result, ok := results[step.ID]; ok {
			ordered = append(ordered, result)
		}
	}
	status := PipelineSucceeded
	if ctx.Err() != nil {
		status = PipelineCancelled
	}
	for _, step := range steps {
		result := results[step.ID]
		if step.Required && result.Status != StepSucceeded {
			if status != PipelineCancelled {
				status = PipelineFailed
			}
		}
	}
	return PipelineResult{Status: status, Steps: ordered, StartedAt: started, FinishedAt: time.Now().UTC()}
}

func dependencyState(step Step, results map[string]StepResult) (ready bool, blocked string) {
	for _, dependency := range step.Needs {
		result, exists := results[dependency]
		if !exists {
			return false, ""
		}
		if result.Status != StepSucceeded {
			return false, dependency
		}
	}
	return true, ""
}

func sortedStepIDs(steps map[string]Step) []string {
	ids := make([]string, 0, len(steps))
	for id := range steps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func ValidatePipeline(steps []Step) error {
	seen := make(map[string]struct{}, len(steps))
	for _, step := range steps {
		if step.ID == "" {
			return fmt.Errorf("step id is required")
		}
		if _, exists := seen[step.ID]; exists {
			return fmt.Errorf("duplicate step id %q", step.ID)
		}
		seen[step.ID] = struct{}{}
	}
	for _, step := range steps {
		for _, dependency := range step.Needs {
			if _, exists := seen[dependency]; !exists {
				return fmt.Errorf("step %q needs unknown step %q", step.ID, dependency)
			}
		}
	}
	return nil
}
