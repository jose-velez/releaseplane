package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"
)

type StepStatus string

const (
	StepPending   StepStatus = "pending"
	StepRunning   StepStatus = "running"
	StepSucceeded StepStatus = "succeeded"
	StepFailed    StepStatus = "failed"
	StepSkipped   StepStatus = "skipped"
	StepCancelled StepStatus = "cancelled"
)

type Step struct {
	ID               string
	Name             string
	Command          string
	Needs            []string
	WorkingDirectory string
	Environment      map[string]string
	Timeout          time.Duration
	Required         bool
}

type StepResult struct {
	StepID     string     `json:"stepId"`
	Status     StepStatus `json:"status"`
	ExitCode   int        `json:"exitCode"`
	Output     string     `json:"output,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt,omitempty"`
	FinishedAt time.Time  `json:"finishedAt,omitempty"`
}

type Executor interface {
	Run(context.Context, Step, io.Writer) StepResult
}

type ShellExecutor struct {
	Shell              string
	MaxOutputBytes     int
	InheritEnvironment []string
}

func (e ShellExecutor) Run(ctx context.Context, step Step, output io.Writer) StepResult {
	result := StepResult{StepID: step.ID, Status: StepRunning, ExitCode: -1, StartedAt: time.Now().UTC()}
	if step.Command == "" {
		return finishStep(result, StepFailed, errors.New("step command is empty"), -1, "")
	}

	timeout := step.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell := e.Shell
	if shell == "" {
		shell = "/bin/zsh"
	}
	cmd := exec.Command(shell, "-lc", step.Command)
	cmd.Dir = step.WorkingDirectory
	cmd.Env = inheritedEnvironment(e.InheritEnvironment, step.Environment)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	limit := e.MaxOutputBytes
	if limit <= 0 {
		limit = 1 << 20
	}
	buffer := &limitedBuffer{limit: limit}
	writers := []io.Writer{buffer}
	if output != nil {
		writers = append(writers, output)
	}
	writer := &lockedWriter{writer: io.MultiWriter(writers...)}
	cmd.Stdout = writer
	cmd.Stderr = writer

	if err := cmd.Start(); err != nil {
		return finishStep(result, StepFailed, fmt.Errorf("start command: %w", err), -1, buffer.String())
	}

	done := make(chan struct{})
	go func(pid int) {
		select {
		case <-runCtx.Done():
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		case <-done:
		}
	}(cmd.Process.Pid)

	err := cmd.Wait()
	close(done)
	exitCode := cmd.ProcessState.ExitCode()
	if runCtx.Err() != nil {
		status := StepCancelled
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			status = StepFailed
		}
		return finishStep(result, status, runCtx.Err(), exitCode, buffer.String())
	}
	if err != nil {
		return finishStep(result, StepFailed, err, exitCode, buffer.String())
	}
	return finishStep(result, StepSucceeded, nil, exitCode, buffer.String())
}

func inheritedEnvironment(names []string, overrides map[string]string) []string {
	if names == nil {
		names = []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "SHELL", "USER", "LOGNAME", "SSH_AUTH_SOCK", "DOCKER_HOST", "COLIMA_HOME", "GOCACHE", "GOMODCACHE", "GOPATH", "CLANG_MODULE_CACHE_PATH", "SWIFTPM_MODULECACHE_OVERRIDE"}
	}
	values := make(map[string]string, len(names))
	for _, name := range names {
		if value, exists := os.LookupEnv(name); exists {
			values[name] = value
		}
	}
	for name, value := range overrides {
		values[name] = value
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	environment := make([]string, 0, len(keys))
	for _, key := range keys {
		environment = append(environment, key+"="+values[key])
	}
	return environment
}

func finishStep(result StepResult, status StepStatus, err error, exitCode int, output string) StepResult {
	result.Status = status
	result.ExitCode = exitCode
	result.Output = output
	result.FinishedAt = time.Now().UTC()
	if err != nil {
		result.Error = err.Error()
	}
	return result
}

type lockedWriter struct {
	mu     sync.Mutex
	writer io.Writer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}

type limitedBuffer struct {
	mu        sync.Mutex
	buffer    bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	written := len(p)
	remaining := b.limit - b.buffer.Len()
	if remaining > 0 {
		if len(p) > remaining {
			_, _ = b.buffer.Write(p[:remaining])
			b.truncated = true
		} else {
			_, _ = b.buffer.Write(p)
		}
	} else {
		b.truncated = true
	}
	return written, nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	value := b.buffer.String()
	if b.truncated {
		value += "\n[output truncated after " + strconv.Itoa(b.limit) + " bytes]\n"
	}
	return value
}
