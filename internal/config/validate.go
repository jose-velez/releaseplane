package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	projectIDPattern         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	stepIDPattern            = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
	containerNamePattern     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]*(:[a-zA-Z0-9._-]+)?$`)
	composeServicePattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	environmentNamePattern   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	secretReferencePattern   = regexp.MustCompile(`^(keychain|env)://[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	digitalOceanAppIDPattern = regexp.MustCompile(`^[a-fA-F0-9]{8}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{4}-[a-fA-F0-9]{12}$`)
)

// reservedEnvironmentNames are interpreted by shells and language toolchains
// as authority-bearing filesystem or executable locations. ReleasePlane owns
// these values so manifest input cannot widen a host sandbox or redirect a
// privileged deployment client through an attacker-controlled path.
var reservedEnvironmentNames = map[string]struct{}{
	"PATH": {}, "HOME": {}, "CFFIXED_USER_HOME": {}, "TMPDIR": {}, "TMP": {}, "TEMP": {}, "TEMPDIR": {},
	"XDG_CACHE_HOME": {}, "XDG_CONFIG_HOME": {}, "XDG_DATA_HOME": {}, "XDG_STATE_HOME": {}, "XDG_RUNTIME_DIR": {},
	"GOCACHE": {}, "GOMODCACHE": {}, "GOPATH": {}, "GOROOT": {}, "GOENV": {}, "GOTOOLDIR": {},
	"CLANG_MODULE_CACHE_PATH": {}, "SWIFTPM_MODULECACHE_OVERRIDE": {},
	"NPM_CONFIG_CACHE": {}, "NPM_CONFIG_USERCONFIG": {}, "YARN_CACHE_FOLDER": {}, "PNPM_HOME": {}, "NODE_PATH": {},
	"CARGO_HOME": {}, "RUSTUP_HOME": {}, "GRADLE_USER_HOME": {}, "JAVA_HOME": {}, "SDKROOT": {}, "DEVELOPER_DIR": {},
	"PIP_CACHE_DIR": {}, "PIP_CONFIG_FILE": {}, "PYTHONPATH": {}, "VIRTUAL_ENV": {}, "BUNDLE_PATH": {}, "GEM_HOME": {},
	"DOCKER_CONFIG": {}, "DOCKER_HOST": {}, "COLIMA_HOME": {}, "SSH_AUTH_SOCK": {},
	"GIT_CONFIG_GLOBAL": {}, "GIT_CONFIG_SYSTEM": {}, "GIT_DIR": {}, "GIT_WORK_TREE": {}, "GIT_OBJECT_DIRECTORY": {}, "GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
}

// ValidationError reports all independently actionable manifest problems
// found during one validation pass.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Problems) == 0 {
		return "invalid ReleasePlane manifest"
	}

	var message strings.Builder
	message.WriteString("invalid ReleasePlane manifest:")
	for _, problem := range e.Problems {
		message.WriteString("\n  - ")
		message.WriteString(problem)
	}
	return message.String()
}

// Validate checks schema constraints plus the cross-field and graph invariants
// that JSON Schema cannot express.
func Validate(manifest *Manifest) error {
	if manifest == nil {
		return &ValidationError{Problems: []string{"manifest: must not be nil"}}
	}

	var problems []string
	if manifest.Version != 1 {
		problems = append(problems, fmt.Sprintf("version: must be 1, got %d", manifest.Version))
	}

	validateProject(manifest.Project, &problems)
	validatePipeline(manifest.Pipeline, &problems)
	validateDeployments(manifest.Deployments, &problems)
	validatePolicy(manifest.Policy, &problems)
	validatePrivilegedContainers(manifest, &problems)

	if len(problems) != 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func validateProject(project Project, problems *[]string) {
	if !projectIDPattern.MatchString(project.ID) {
		*problems = append(*problems,
			"project.id: must be 2-63 lowercase letters, digits, or hyphens, starting with a letter or digit")
	}
	if strings.TrimSpace(project.Name) == "" {
		*problems = append(*problems, "project.name: must not be empty")
	}
	if strings.TrimSpace(project.DefaultBranch) == "" {
		*problems = append(*problems, "project.defaultBranch: must not be empty")
	}
	if project.Forge != ForgeLocal && project.Forge != ForgeGitHub {
		*problems = append(*problems,
			fmt.Sprintf("project.forge: must be %q or %q, got %q", ForgeLocal, ForgeGitHub, project.Forge))
	}
	seenToolPaths := make(map[string]int, len(project.ToolPaths))
	for index, toolPath := range project.ToolPaths {
		path := fmt.Sprintf("project.toolPaths[%d]", index)
		if strings.TrimSpace(toolPath) == "" {
			*problems = append(*problems, path+": must not be empty")
		} else if !filepath.IsAbs(toolPath) {
			*problems = append(*problems, path+": must be an absolute path")
		}
		if first, exists := seenToolPaths[toolPath]; exists {
			*problems = append(*problems,
				fmt.Sprintf("%s: duplicate path %q (first declared at project.toolPaths[%d])", path, toolPath, first))
		} else {
			seenToolPaths[toolPath] = index
		}
	}
}

func validatePipeline(pipeline Pipeline, problems *[]string) {
	if pipeline.Review != nil {
		if pipeline.Review.Provider != ReviewProviderNone &&
			pipeline.Review.Provider != ReviewProviderCodex {
			*problems = append(*problems,
				fmt.Sprintf("pipeline.review.provider: must be %q or %q, got %q",
					ReviewProviderNone, ReviewProviderCodex, pipeline.Review.Provider))
		}
		if pipeline.Review.MaxRepairIterations < 0 || pipeline.Review.MaxRepairIterations > 10 {
			*problems = append(*problems,
				fmt.Sprintf("pipeline.review.maxRepairIterations: must be between 0 and 10, got %d",
					pipeline.Review.MaxRepairIterations))
		}
	}

	if pipeline.Checks == nil {
		*problems = append(*problems, "pipeline.checks: field is required (use [] when no checks are configured)")
		return
	}
	validateSteps("pipeline.checks", pipeline.Checks, problems)
	for i, step := range pipeline.Checks {
		if len(step.Secrets) != 0 {
			*problems = append(*problems,
				fmt.Sprintf("pipeline.checks[%d].secrets: validation checks cannot receive deployment secrets", i))
		}
	}
}

func validateDeployments(deployments map[string]Deployment, problems *[]string) {
	names := make([]string, 0, len(deployments))
	for name := range deployments {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		deployment := deployments[name]
		path := fmt.Sprintf("deployments[%q]", name)
		if strings.TrimSpace(name) == "" {
			*problems = append(*problems, "deployments: deployment name must not be empty")
		}

		switch deployment.Adapter {
		case DeploymentAdapterCommand, DeploymentAdapterSSHSystemd, DeploymentAdapterCloudflareWrangler:
			if strings.TrimSpace(deployment.Run) == "" {
				*problems = append(*problems,
					fmt.Sprintf("%s.run: is required for adapter %q", path, deployment.Adapter))
			}
		case DeploymentAdapterWebhook:
			if strings.TrimSpace(deployment.URL) == "" {
				*problems = append(*problems,
					fmt.Sprintf("%s.url: is required for adapter %q", path, deployment.Adapter))
			} else if parsed, err := url.Parse(deployment.URL); err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
				*problems = append(*problems,
					fmt.Sprintf("%s.url: must be an HTTPS URL without embedded credentials", path))
			}
		case DeploymentAdapterDigitalOceanApp:
			if strings.TrimSpace(deployment.AppID) == "" {
				*problems = append(*problems, fmt.Sprintf("%s.appId: is required for adapter %q", path, deployment.Adapter))
			} else if !digitalOceanAppIDPattern.MatchString(deployment.AppID) {
				*problems = append(*problems, fmt.Sprintf("%s.appId: is not a valid DigitalOcean app ID", path))
			}
		case "":
			*problems = append(*problems, fmt.Sprintf("%s.adapter: field is required", path))
		default:
			*problems = append(*problems,
				fmt.Sprintf("%s.adapter: unsupported adapter %q", path, deployment.Adapter))
		}

		if deployment.Approval != ApprovalNever &&
			deployment.Approval != ApprovalAlways &&
			deployment.Approval != ApprovalPolicy {
			*problems = append(*problems,
				fmt.Sprintf("%s.approval: must be %q, %q, or %q, got %q",
					path, ApprovalNever, ApprovalAlways, ApprovalPolicy, deployment.Approval))
		}

		if deployment.TimeoutSeconds < 1 || deployment.TimeoutSeconds > 86400 {
			*problems = append(*problems,
				fmt.Sprintf("%s.timeoutSeconds: must be between 1 and 86400, got %d",
					path, deployment.TimeoutSeconds))
		}

		if len(deployment.Verify) == 0 {
			*problems = append(*problems,
				fmt.Sprintf("%s.verify: must contain verification steps, including one proof: revision step", path))
		} else {
			validateSteps(path+".verify", deployment.Verify, problems)
			hasRevisionProof := false
			for index, step := range deployment.Verify {
				if step.Proof == ProofRevision {
					hasRevisionProof = true
					if !step.Required {
						*problems = append(*problems,
							fmt.Sprintf("%s.verify[%d].required: a proof: revision step must be required", path, index))
					}
				}
			}
			if !hasRevisionProof {
				*problems = append(*problems,
					fmt.Sprintf("%s.verify: must contain at least one step with proof: revision", path))
			}
		}
		validateSecretBindings(path+".secrets", deployment.Secrets, problems)
	}
}

func validatePolicy(policy Policy, problems *[]string) {
	switch policy.Autonomy {
	case AutonomyObserve, AutonomyValidate, AutonomyPrepare, AutonomyShip, AutonomyAutopilot:
	default:
		*problems = append(*problems,
			fmt.Sprintf("policy.autonomy: must be %q, %q, %q, %q, or %q, got %q",
				AutonomyObserve, AutonomyValidate, AutonomyPrepare, AutonomyShip, AutonomyAutopilot,
				policy.Autonomy))
	}
	if policy.ResourceWeight < 1 || policy.ResourceWeight > 8 {
		*problems = append(*problems,
			fmt.Sprintf("policy.resourceWeight: must be between 1 and 8, got %d", policy.ResourceWeight))
	}
}

func validateSteps(path string, steps []Step, problems *[]string) {
	indices := make(map[string]int, len(steps))
	hasDuplicateIDs := false
	for i, step := range steps {
		stepPath := fmt.Sprintf("%s[%d]", path, i)
		if !stepIDPattern.MatchString(step.ID) {
			*problems = append(*problems,
				fmt.Sprintf("%s.id: must start with a letter or digit and contain only letters, digits, underscores, or hyphens", stepPath))
		}
		if first, exists := indices[step.ID]; exists {
			hasDuplicateIDs = true
			*problems = append(*problems,
				fmt.Sprintf("%s.id: duplicate step ID %q (first declared at %s[%d])", stepPath, step.ID, path, first))
		} else {
			indices[step.ID] = i
		}
		if strings.TrimSpace(step.Run) == "" {
			*problems = append(*problems, fmt.Sprintf("%s.run: must not be empty", stepPath))
		}
		switch step.Runtime {
		case RuntimeHost:
		case RuntimeDocker:
			if strings.TrimSpace(step.Image) == "" {
				*problems = append(*problems, fmt.Sprintf("%s.image: is required for docker runtime", stepPath))
			} else if !containerNamePattern.MatchString(step.Image) {
				*problems = append(*problems, fmt.Sprintf("%s.image: is not a safe container image reference", stepPath))
			}
		case RuntimeCompose:
			if strings.TrimSpace(step.ComposeService) == "" {
				*problems = append(*problems, fmt.Sprintf("%s.composeService: is required for compose runtime", stepPath))
			} else if !composeServicePattern.MatchString(step.ComposeService) {
				*problems = append(*problems, fmt.Sprintf("%s.composeService: is not a safe service name", stepPath))
			}
		default:
			*problems = append(*problems,
				fmt.Sprintf("%s.runtime: must be %q, %q, or %q, got %q",
					stepPath, RuntimeHost, RuntimeDocker, RuntimeCompose, step.Runtime))
		}
		validateEnvironmentBindings(stepPath+".env", step.Env, true, problems)
		if step.TimeoutSeconds < 1 || step.TimeoutSeconds > 86400 {
			*problems = append(*problems,
				fmt.Sprintf("%s.timeoutSeconds: must be between 1 and 86400, got %d",
					stepPath, step.TimeoutSeconds))
		}
		switch step.Proof {
		case ProofNone, ProofRevision, ProofReadiness, ProofSmoke:
		default:
			*problems = append(*problems,
				fmt.Sprintf("%s.proof: must be %q, %q, or %q, got %q",
					stepPath, ProofRevision, ProofReadiness, ProofSmoke, step.Proof))
		}
		validateSecretBindings(stepPath+".secrets", step.Secrets, problems)

		seenNeeds := make(map[string]int, len(step.Needs))
		for needIndex, need := range step.Needs {
			if firstNeed, exists := seenNeeds[need]; exists {
				*problems = append(*problems,
					fmt.Sprintf("%s.needs[%d]: duplicate dependency %q (first listed at needs[%d])",
						stepPath, needIndex, need, firstNeed))
			} else {
				seenNeeds[need] = needIndex
			}
		}
	}

	for i, step := range steps {
		for needIndex, need := range step.Needs {
			if _, exists := indices[need]; !exists {
				*problems = append(*problems,
					fmt.Sprintf("%s[%d].needs[%d]: references unknown step %q", path, i, needIndex, need))
			}
		}
	}

	if !hasDuplicateIDs {
		validateStepCycles(path, steps, indices, problems)
	}
}

func validatePrivilegedContainers(manifest *Manifest, problems *[]string) {
	if manifest.Policy.AllowPrivilegedContainers {
		return
	}
	for i, step := range manifest.Pipeline.Checks {
		if step.Runtime == RuntimeCompose {
			*problems = append(*problems,
				fmt.Sprintf("pipeline.checks[%d].runtime: compose trusts repository-controlled mounts and requires policy.allowPrivilegedContainers: true", i))
		}
	}
	for name, deployment := range manifest.Deployments {
		for i, step := range deployment.Verify {
			if step.Runtime == RuntimeCompose {
				*problems = append(*problems,
					fmt.Sprintf("deployments[%q].verify[%d].runtime: compose trusts repository-controlled mounts and requires policy.allowPrivilegedContainers: true", name, i))
			}
		}
	}
}

func validateEnvironmentBindings(path string, bindings map[string]string, reserveReleasePlane bool, problems *[]string) {
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !environmentNamePattern.MatchString(key) {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: environment name must contain uppercase letters, digits, and underscores", path, key))
		}
		if reserveReleasePlane && strings.HasPrefix(key, "RELEASEPLANE_") {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: RELEASEPLANE_* names are reserved for control-plane provenance", path, key))
		}
		if isReservedEnvironmentName(key) {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: environment name is reserved for the ReleasePlane execution boundary", path, key))
		}
	}
}

func validateSecretBindings(path string, bindings map[string]string, problems *[]string) {
	keys := make([]string, 0, len(bindings))
	for key := range bindings {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !environmentNamePattern.MatchString(key) {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: environment name must contain uppercase letters, digits, and underscores", path, key))
		}
		if strings.HasPrefix(key, "RELEASEPLANE_") {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: RELEASEPLANE_* names are reserved for control-plane provenance", path, key))
		}
		if isReservedEnvironmentName(key) {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: environment name is reserved for the ReleasePlane execution boundary", path, key))
		}
		if !secretReferencePattern.MatchString(bindings[key]) {
			*problems = append(*problems, fmt.Sprintf("%s[%q]: must use keychain:// or env:// with a safe name", path, key))
		}
	}
}

func isReservedEnvironmentName(name string) bool {
	if strings.HasPrefix(name, "SWIFTPM_PLATFORM_PATH_") || strings.HasPrefix(name, "SWIFTPM_SDKROOT_") {
		return true
	}
	_, reserved := reservedEnvironmentNames[name]
	return reserved
}

func validateStepCycles(path string, steps []Step, indices map[string]int, problems *[]string) {
	const (
		unvisited = iota
		visiting
		visited
	)

	state := make(map[string]int, len(steps))
	stack := make([]string, 0, len(steps))
	stackIndex := make(map[string]int, len(steps))
	reported := make(map[string]struct{})

	var visit func(string)
	visit = func(id string) {
		state[id] = visiting
		stackIndex[id] = len(stack)
		stack = append(stack, id)

		step := steps[indices[id]]
		for _, dependency := range step.Needs {
			if _, exists := indices[dependency]; !exists {
				continue
			}
			switch state[dependency] {
			case unvisited:
				visit(dependency)
			case visiting:
				start := stackIndex[dependency]
				cycle := append(append([]string(nil), stack[start:]...), dependency)
				description := strings.Join(cycle, " -> ")
				if _, exists := reported[description]; !exists {
					reported[description] = struct{}{}
					*problems = append(*problems,
						fmt.Sprintf("%s: dependency cycle detected: %s", path, description))
				}
			}
		}

		stack = stack[:len(stack)-1]
		delete(stackIndex, id)
		state[id] = visited
	}

	for _, step := range steps {
		if state[step.ID] == unvisited {
			visit(step.ID)
		}
	}
}
