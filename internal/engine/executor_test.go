package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestShellExecutorSuccessAndEnvironment(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID:          "hello",
		Command:     `printf "hello-$RELEASEPLANE_TEST"`,
		Environment: map[string]string{"RELEASEPLANE_TEST": "world"},
		Timeout:     time.Second,
	}, nil)
	if result.Status != StepSucceeded || result.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", result)
	}
	if result.Output != "hello-world" {
		t.Fatalf("unexpected output %q", result.Output)
	}
}

func TestShellExecutorFailure(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{ID: "fail", Command: "exit 7", Timeout: time.Second}, nil)
	if result.Status != StepFailed || result.ExitCode != 7 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestShellExecutorTimeout(t *testing.T) {
	result := (ShellExecutor{}).Run(context.Background(), Step{ID: "timeout", Command: "sleep 5", Timeout: 25 * time.Millisecond}, nil)
	if result.Status != StepFailed || !strings.Contains(result.Error, "deadline exceeded") {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestShellExecutorTruncatesCapturedOutput(t *testing.T) {
	result := (ShellExecutor{MaxOutputBytes: 5}).Run(context.Background(), Step{ID: "large", Command: "printf 123456789", Timeout: time.Second}, nil)
	if !strings.Contains(result.Output, "output truncated") {
		t.Fatalf("expected truncation marker, got %q", result.Output)
	}
}

func TestShellExecutorDoesNotInheritArbitrarySecrets(t *testing.T) {
	t.Setenv("RELEASEPLANE_SECRET_THAT_MUST_NOT_LEAK", "sensitive")
	result := (ShellExecutor{}).Run(context.Background(), Step{
		ID: "environment", Command: `test -z "$RELEASEPLANE_SECRET_THAT_MUST_NOT_LEAK" && printf safe`, Timeout: time.Second,
	}, nil)
	if result.Status != StepSucceeded || result.Output != "safe" {
		t.Fatalf("unexpected result: %+v", result)
	}
}
