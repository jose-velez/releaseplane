package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

type Resolver interface {
	Resolve(context.Context, string) (string, error)
}

type LocalResolver struct {
	SecurityBinary string
}

var safeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)

func (r LocalResolver) Resolve(ctx context.Context, reference string) (string, error) {
	scheme, name, found := strings.Cut(reference, "://")
	if !found || !safeName.MatchString(name) {
		return "", fmt.Errorf("invalid secret reference %q", reference)
	}
	switch scheme {
	case "env":
		value, exists := os.LookupEnv(name)
		if !exists || value == "" {
			return "", fmt.Errorf("environment secret %s is unavailable", name)
		}
		return value, nil
	case "keychain":
		binary := r.SecurityBinary
		if binary == "" {
			binary = "/usr/bin/security"
		}
		command := exec.CommandContext(ctx, binary, "find-generic-password", "-s", "dev.releaseplane.secret."+name, "-w")
		output, err := command.Output()
		if err != nil {
			return "", fmt.Errorf("resolve Keychain secret %s: %w", name, err)
		}
		value := strings.TrimRight(string(output), "\r\n")
		if value == "" {
			return "", errors.New("Keychain returned an empty secret")
		}
		return value, nil
	default:
		return "", fmt.Errorf("unsupported secret scheme %q", scheme)
	}
}
