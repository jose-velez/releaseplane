package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jose-velez/releaseplane/internal/engine"
	"github.com/jose-velez/releaseplane/internal/local"
)

func TestDefaultSchedulerCapacityRunsMaximumManifestWeight(t *testing.T) {
	ran := false
	err := engine.NewScheduler(defaultSchedulerCapacity).Execute(context.Background(), engine.Job{
		ProjectID: "maximum-weight-project",
		Weight:    8,
		Run: func(context.Context) error {
			ran = true
			return nil
		},
	})
	if err != nil || !ran {
		t.Fatalf("maximum manifest weight did not run with default capacity: ran=%v err=%v", ran, err)
	}
}

func TestDaemonLockPrecedesStateInitialization(t *testing.T) {
	dataDir := t.TempDir()
	lock, err := local.AcquireDataDirLock(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	err = runDaemon([]string{"--data-dir", dataDir, "--listen", "127.0.0.1:17443"})
	if !errors.Is(err, local.ErrDaemonAlreadyRunning) {
		t.Fatalf("runDaemon() error = %v", err)
	}
	for _, relative := range []string{"api-token", "releaseplane.db", "worktrees", "runs"} {
		if _, statErr := os.Stat(filepath.Join(dataDir, relative)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("contending daemon touched %s: %v", relative, statErr)
		}
	}
}

func TestProjectRegistrationRequestCanonicalizesClientPaths(t *testing.T) {
	request, err := projectRegistrationRequest(".", "../operator-profile.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	wantRepository, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	wantProfile, err := filepath.Abs("../operator-profile.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if request["path"] != wantRepository || request["profilePath"] != wantProfile || request["approve"] != false {
		t.Fatalf("registration request = %#v", request)
	}
}
