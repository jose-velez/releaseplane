package importer

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/releaseplane/releaseplane/internal/config"
	"github.com/releaseplane/releaseplane/internal/gitguard"
	"gopkg.in/yaml.v3"
)

type Report struct {
	SourceFiles    []string `json:"sourceFiles"`
	ImportedChecks int      `json:"importedChecks"`
	Issues         []Issue  `json:"issues"`
}

type Issue struct {
	File    string `json:"file"`
	Path    string `json:"path,omitempty"`
	Feature string `json:"feature"`
	Message string `json:"message"`
}

type Result struct {
	Manifest *config.Manifest
	Report   Report
}

func FromRepository(root string) (Result, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return Result{}, err
	}
	manifest := &config.Manifest{
		Version: 1,
		Project: config.Project{
			ID:            projectID(filepath.Base(absolute)),
			Name:          humanName(filepath.Base(absolute)),
			DefaultBranch: "main",
			Forge:         config.ForgeLocal,
		},
		Pipeline: config.Pipeline{Review: &config.Review{Provider: config.ReviewProviderCodex, MaxRepairIterations: 3}, Checks: []config.Step{}},
		Policy:   config.Policy{Autonomy: config.AutonomyShip, ResourceWeight: 1, RequireCleanTree: true},
	}
	if remote, _ := gitRemote(absolute); strings.Contains(remote, "github.com") {
		manifest.Project.Forge = config.ForgeGitHub
	}
	if branch, _ := defaultBranch(absolute); branch != "" {
		manifest.Project.DefaultBranch = branch
	}

	result := Result{Manifest: manifest}
	workflowFiles, _ := filepath.Glob(filepath.Join(absolute, ".github", "workflows", "*.y*ml"))
	sort.Strings(workflowFiles)
	seenCommandStepIDs := map[string]string{}
	for _, path := range workflowFiles {
		relative, _ := filepath.Rel(absolute, path)
		result.Report.SourceFiles = append(result.Report.SourceFiles, relative)
		if err := importWorkflow(path, relative, manifest, &result.Report, seenCommandStepIDs); err != nil {
			return Result{}, err
		}
	}
	if len(manifest.Pipeline.Checks) == 0 {
		importPackageScripts(absolute, manifest, &result.Report, seenCommandStepIDs)
	}
	if len(manifest.Pipeline.Checks) == 0 {
		manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
			ID: "git-diff-check", Name: "Git whitespace check", Run: "git diff --check", Runtime: config.RuntimeHost, TimeoutSeconds: 300, Required: true,
		})
		result.Report.Issues = append(result.Report.Issues, Issue{Feature: "fallback", Message: "No portable workflow commands were found; added git diff --check as a safe starting gate."})
	}
	result.Report.ImportedChecks = len(manifest.Pipeline.Checks)
	if result.Report.ImportedChecks > 1 {
		result.Report.Issues = append(result.Report.Issues, Issue{
			Feature: "parallelism",
			Message: "Hosted jobs were serialized because imported local commands share one isolated worktree; split them into explicit container checks before enabling parallel execution.",
		})
	}
	if err := config.Validate(manifest); err != nil {
		return Result{}, fmt.Errorf("generated manifest is invalid: %w", err)
	}
	return result, nil
}

func Write(root string, result Result, force bool) (string, string, error) {
	directory := filepath.Join(root, ".releaseplane")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", "", err
	}
	manifestPath := filepath.Join(directory, "project.yaml")
	reportPath := filepath.Join(directory, "import-report.json")
	if !force {
		if _, err := os.Stat(manifestPath); err == nil {
			return "", "", fmt.Errorf("%s already exists; use --force to replace it", manifestPath)
		}
	}
	manifestData, err := yaml.Marshal(result.Manifest)
	if err != nil {
		return "", "", err
	}
	reportData, err := json.MarshalIndent(result.Report, "", "  ")
	if err != nil {
		return "", "", err
	}
	if err := atomicWrite(manifestPath, manifestData, 0o600); err != nil {
		return "", "", err
	}
	if err := atomicWrite(reportPath, append(reportData, '\n'), 0o600); err != nil {
		return "", "", err
	}
	return manifestPath, reportPath, nil
}

type workflow struct {
	On          yaml.Node              `yaml:"on"`
	Env         map[string]any         `yaml:"env"`
	Defaults    workflowDefaults       `yaml:"defaults"`
	Permissions any                    `yaml:"permissions"`
	Concurrency any                    `yaml:"concurrency"`
	Jobs        map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Name            string           `yaml:"name"`
	If              string           `yaml:"if"`
	Uses            string           `yaml:"uses"`
	Needs           any              `yaml:"needs"`
	Strategy        map[string]any   `yaml:"strategy"`
	Services        map[string]any   `yaml:"services"`
	Container       any              `yaml:"container"`
	Env             map[string]any   `yaml:"env"`
	Defaults        workflowDefaults `yaml:"defaults"`
	Permissions     any              `yaml:"permissions"`
	Concurrency     any              `yaml:"concurrency"`
	TimeoutMinutes  any              `yaml:"timeout-minutes"`
	ContinueOnError any              `yaml:"continue-on-error"`
	Steps           []workflowStep   `yaml:"steps"`
}

type workflowStep struct {
	Name             string         `yaml:"name"`
	If               string         `yaml:"if"`
	Run              string         `yaml:"run"`
	Uses             string         `yaml:"uses"`
	With             map[string]any `yaml:"with"`
	Env              map[string]any `yaml:"env"`
	Shell            string         `yaml:"shell"`
	WorkingDirectory string         `yaml:"working-directory"`
	TimeoutMinutes   any            `yaml:"timeout-minutes"`
	ContinueOnError  any            `yaml:"continue-on-error"`
}

type workflowDefaults struct {
	Run workflowRunDefaults `yaml:"run"`
}

type workflowRunDefaults struct {
	Shell            string `yaml:"shell"`
	WorkingDirectory string `yaml:"working-directory"`
}

func importWorkflow(path, relative string, manifest *config.Manifest, report *Report, seen map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var parsed workflow
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("parse %s: %w", relative, err)
	}
	for _, trigger := range workflowTriggerNames(parsed.On) {
		if trigger == "schedule" {
			report.Issues = append(report.Issues, Issue{
				File: relative, Path: "on.schedule", Feature: "schedule",
				Message: "Cron schedules are not installed automatically; keep this command as a manual check or attach a local scheduler.",
			})
		}
	}
	workflowEnvironment := importLiteralEnvironment(relative, "env", parsed.Env, report)
	workflowDefaultsUnsupported := reportRunDefaults(relative, "defaults.run", parsed.Defaults.Run, report)
	reportUnsupportedValue(relative, "permissions", "permissions", parsed.Permissions, "Workflow token permissions have no local equivalent and must be reviewed.", report)
	reportUnsupportedValue(relative, "concurrency", "concurrency", parsed.Concurrency, "Workflow concurrency groups are not imported; ReleasePlane applies project and environment locks instead.", report)
	jobIDs := make([]string, 0, len(parsed.Jobs))
	for id := range parsed.Jobs {
		jobIDs = append(jobIDs, id)
	}
	sort.Strings(jobIDs)
	for _, jobID := range jobIDs {
		job := parsed.Jobs[jobID]
		jobPath := "jobs." + jobID
		if job.Name == "" {
			job.Name = humanName(jobID)
		}
		if looksLikeDeploy(jobID + " " + job.Name) {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "deployment", Message: "Deployment jobs require an explicit ReleasePlane environment and verification contract; not imported automatically."})
			continue
		}
		if job.Uses != "" {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "reusable-workflow", Message: "Reusable workflow references are not expanded automatically."})
			continue
		}
		if strings.TrimSpace(job.If) != "" {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath + ".if", Feature: "condition", Message: "Conditional jobs require an explicit local pipeline or trigger and were not imported."})
			continue
		}
		if workflowDefaultsUnsupported {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "defaults", Message: "Job commands were not imported because workflow run defaults change their shell or working directory."})
			continue
		}
		if reportRunDefaults(relative, jobPath+".defaults.run", job.Defaults.Run, report) {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "defaults", Message: "Job commands were not imported because job run defaults change their shell or working directory."})
			continue
		}
		reportUnsupportedValue(relative, jobPath+".needs", "job-dependencies", job.Needs, "Hosted job dependencies are not reconstructed; imported commands are conservatively serialized.", report)
		reportUnsupportedValue(relative, jobPath+".permissions", "permissions", job.Permissions, "Job token permissions have no local equivalent and must be reviewed.", report)
		reportUnsupportedValue(relative, jobPath+".concurrency", "concurrency", job.Concurrency, "Job concurrency configuration is not imported; ReleasePlane applies project and environment locks instead.", report)
		reportUnsupportedValue(relative, jobPath+".timeout-minutes", "timeout", job.TimeoutMinutes, "Job-level timeout is not equivalent to per-step local timeouts and must be configured manually.", report)
		reportUnsupportedValue(relative, jobPath+".continue-on-error", "continue-on-error", job.ContinueOnError, "Job continue-on-error semantics are not imported; commands remain required until reviewed.", report)
		if len(job.Strategy) > 0 {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath + ".strategy", Feature: "matrix", Message: "Matrix dimensions require manual expansion or a containerized command."})
		}
		if len(job.Services) > 0 || job.Container != nil {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "services", Message: "Job containers and service containers require a Docker Compose profile."})
		}
		jobEnvironment := mergeEnvironment(workflowEnvironment, importLiteralEnvironment(relative, jobPath+".env", job.Env, report))
		previous := lastStepID(manifest.Pipeline.Checks)
		for index, step := range job.Steps {
			stepPath := fmt.Sprintf("%s.steps[%d]", jobPath, index)
			if step.Uses != "" {
				if strings.HasPrefix(step.Uses, "actions/checkout@") {
					// ReleasePlane already executes in an isolated checkout at the
					// pinned candidate revision.
					continue
				}
				message := "Action " + step.Uses + " must be replaced by an equivalent local command."
				if strings.HasPrefix(step.Uses, "actions/setup-node@") {
					if version := fmt.Sprint(step.With["node-version"]); version != "<nil>" && version != "" {
						message = "Ensure Node " + version + " is installed locally; setup-node is not executed by ReleasePlane."
					} else {
						message = "Ensure the workflow's Node version is installed locally; setup-node is not executed by ReleasePlane."
					}
				}
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath, Feature: "action", Message: message})
				continue
			}
			if strings.TrimSpace(step.If) != "" {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath + ".if", Feature: "condition", Message: "Conditional run steps require an explicit local equivalent and were not imported."})
				continue
			}
			if strings.TrimSpace(step.Shell) != "" {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath + ".shell", Feature: "shell", Message: "Step uses an explicit shell and was not imported; define an equivalent ReleasePlane command explicitly."})
				continue
			}
			if strings.TrimSpace(step.WorkingDirectory) != "" {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath + ".working-directory", Feature: "working-directory", Message: "Step uses a custom working directory and was not imported; define an equivalent ReleasePlane command explicitly."})
				continue
			}
			reportUnsupportedValue(relative, stepPath+".timeout-minutes", "timeout", step.TimeoutMinutes, "Step timeout-minutes is not imported; the generated check uses ReleasePlane's conservative default timeout.", report)
			reportUnsupportedValue(relative, stepPath+".continue-on-error", "continue-on-error", step.ContinueOnError, "Step continue-on-error semantics are not imported; the generated check remains required until reviewed.", report)
			command := strings.TrimSpace(step.Run)
			if command == "" {
				continue
			}
			stepEnvironment := mergeEnvironment(jobEnvironment, importLiteralEnvironment(relative, stepPath+".env", step.Env, report))
			if strings.Contains(command, "${{") {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath, Feature: "expression", Message: "GitHub expression commands require manual local variable mapping and were not imported."})
				continue
			}
			if existingID, exists := seen[command]; exists &&
				(previous == "" || previous == existingID) &&
				environmentsMatch(manifest.Pipeline.Checks, existingID, stepEnvironment) {
				// A later job commonly repeats a shared setup command. Reuse the
				// existing node so the next imported command still depends on setup.
				previous = existingID
				continue
			}
			id := uniqueStepID(manifest.Pipeline.Checks, sanitizeID(jobID+"-"+stepName(step, index)))
			needs := []string{}
			if previous != "" {
				needs = []string{previous}
			}
			manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
				ID: id, Name: displayStepName(job, step, index), Run: command, Needs: needs, Env: stepEnvironment,
				Runtime: config.RuntimeHost, Network: true, TimeoutSeconds: 1800, Required: true,
			})
			previous = id
			if _, exists := seen[command]; !exists {
				seen[command] = id
			}
		}
	}
	return nil
}

func reportRunDefaults(file, path string, defaults workflowRunDefaults, report *Report) bool {
	unsupported := false
	if strings.TrimSpace(defaults.Shell) != "" {
		report.Issues = append(report.Issues, Issue{
			File: file, Path: path + ".shell", Feature: "shell",
			Message: "Default run shell is not imported because local shell semantics can differ.",
		})
		unsupported = true
	}
	if strings.TrimSpace(defaults.WorkingDirectory) != "" {
		report.Issues = append(report.Issues, Issue{
			File: file, Path: path + ".working-directory", Feature: "working-directory",
			Message: "Default working directory is not imported because ReleasePlane checks start at the isolated repository root.",
		})
		unsupported = true
	}
	return unsupported
}

func reportUnsupportedValue(file, path, feature string, value any, message string, report *Report) {
	if value == nil {
		return
	}
	report.Issues = append(report.Issues, Issue{File: file, Path: path, Feature: feature, Message: message})
}

func workflowTriggerNames(node yaml.Node) []string {
	if node.Kind == 0 {
		return nil
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		return workflowTriggerNames(*node.Content[0])
	}
	result := make([]string, 0)
	switch node.Kind {
	case yaml.ScalarNode:
		if strings.TrimSpace(node.Value) != "" {
			result = append(result, strings.TrimSpace(node.Value))
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if item.Kind == yaml.ScalarNode && strings.TrimSpace(item.Value) != "" {
				result = append(result, strings.TrimSpace(item.Value))
			}
		}
	case yaml.MappingNode:
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := strings.TrimSpace(node.Content[index].Value)
			if key != "" {
				result = append(result, key)
			}
		}
	}
	sort.Strings(result)
	return result
}

func importPackageScripts(root string, manifest *config.Manifest, report *Report, seen map[string]string) {
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return
	}
	var packageFile struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(data, &packageFile) != nil {
		return
	}
	for _, name := range []string{"lint", "typecheck", "test", "build"} {
		if _, exists := packageFile.Scripts[name]; !exists {
			continue
		}
		command := "npm run " + name
		if name == "test" {
			command = "npm test"
		}
		if _, exists := seen[command]; exists {
			continue
		}
		manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
			ID: name, Name: humanName(name), Run: command, Runtime: config.RuntimeHost, TimeoutSeconds: 1800, Required: true,
		})
		seen[command] = name
	}
	report.SourceFiles = append(report.SourceFiles, "package.json")
}

var portableEnvironmentName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

func importLiteralEnvironment(file, path string, source map[string]any, report *Report) map[string]string {
	if len(source) == 0 {
		return nil
	}
	keys := make([]string, 0, len(source))
	for key := range source {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make(map[string]string, len(source))
	for _, key := range keys {
		valuePath := path + "." + key
		if !portableEnvironmentName.MatchString(key) || strings.HasPrefix(key, "RELEASEPLANE_") {
			report.Issues = append(report.Issues, Issue{File: file, Path: valuePath, Feature: "environment", Message: "Environment name is not portable or is reserved by ReleasePlane; value was not imported."})
			continue
		}
		value, literal := literalEnvironmentValue(source[key])
		if !literal {
			report.Issues = append(report.Issues, Issue{File: file, Path: valuePath, Feature: "environment", Message: "Structured or null environment values are not portable and were not imported."})
			continue
		}
		if strings.Contains(value, "${{") {
			report.Issues = append(report.Issues, Issue{File: file, Path: valuePath, Feature: "expression", Message: "GitHub expression environment values require manual local variable mapping and were not imported."})
			continue
		}
		result[key] = value
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func literalEnvironmentValue(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case bool:
		return fmt.Sprint(value), true
	case int:
		return fmt.Sprint(value), true
	case int8:
		return fmt.Sprint(value), true
	case int16:
		return fmt.Sprint(value), true
	case int32:
		return fmt.Sprint(value), true
	case int64:
		return fmt.Sprint(value), true
	case uint:
		return fmt.Sprint(value), true
	case uint8:
		return fmt.Sprint(value), true
	case uint16:
		return fmt.Sprint(value), true
	case uint32:
		return fmt.Sprint(value), true
	case uint64:
		return fmt.Sprint(value), true
	case float32:
		return fmt.Sprint(value), true
	case float64:
		return fmt.Sprint(value), true
	default:
		return "", false
	}
}

func mergeEnvironment(base, overrides map[string]string) map[string]string {
	if len(base) == 0 && len(overrides) == 0 {
		return nil
	}
	result := make(map[string]string, len(base)+len(overrides))
	for key, value := range base {
		result[key] = value
	}
	for key, value := range overrides {
		result[key] = value
	}
	return result
}

func environmentsMatch(steps []config.Step, stepID string, environment map[string]string) bool {
	for _, step := range steps {
		if step.ID != stepID {
			continue
		}
		if len(step.Env) != len(environment) {
			return false
		}
		for key, value := range environment {
			if step.Env[key] != value {
				return false
			}
		}
		return true
	}
	return false
}

func lastStepID(steps []config.Step) string {
	if len(steps) == 0 {
		return ""
	}
	return steps[len(steps)-1].ID
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, data, mode); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func gitRemote(root string) (string, error) {
	return gitOutput(root, "config", "--get", "remote.origin.url")
}

func defaultBranch(root string) (string, error) {
	value, err := gitOutput(root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err == nil {
		return strings.TrimPrefix(value, "origin/"), nil
	}
	for _, branch := range []string{"main", "master"} {
		if _, checkErr := gitOutput(root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); checkErr == nil {
			return branch, nil
		}
	}
	return "main", nil
}

func gitOutput(root string, arguments ...string) (string, error) {
	command := execCommand("git", gitguard.InDirectory(root, arguments...)...)
	output, err := command.Output()
	return strings.TrimSpace(string(output)), err
}

var execCommand = osExecCommand

func osExecCommand(name string, arguments ...string) commandOutput {
	return commandWrapper{name: name, arguments: arguments}
}

type commandOutput interface{ Output() ([]byte, error) }

type commandWrapper struct {
	name      string
	arguments []string
}

func (c commandWrapper) Output() ([]byte, error) {
	return exec.Command(c.name, c.arguments...).Output()
}

var nonID = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func sanitizeID(value string) string {
	value = strings.Trim(nonID.ReplaceAllString(strings.ToLower(value), "-"), "-_")
	if value == "" {
		return "step"
	}
	return value
}

func projectID(value string) string {
	value = strings.Trim(nonID.ReplaceAllString(strings.ToLower(value), "-"), "-_")
	value = strings.ReplaceAll(value, "_", "-")
	if len(value) < 2 {
		value += "-project"
	}
	if len(value) > 63 {
		value = value[:63]
	}
	return value
}

func humanName(value string) string {
	value = strings.ReplaceAll(strings.ReplaceAll(value, "-", " "), "_", " ")
	return strings.Title(value)
}

func looksLikeDeploy(value string) bool {
	value = strings.ToLower(value)
	return strings.Contains(value, "deploy") || strings.Contains(value, "release") || strings.Contains(value, "production")
}

func stepName(step workflowStep, index int) string {
	if step.Name != "" {
		return step.Name
	}
	return fmt.Sprintf("step-%d", index+1)
}

func displayStepName(job workflowJob, step workflowStep, index int) string {
	name := stepName(step, index)
	if job.Name != "" {
		return job.Name + " — " + name
	}
	return name
}

func uniqueStepID(steps []config.Step, candidate string) string {
	existing := map[string]bool{}
	for _, step := range steps {
		existing[step.ID] = true
	}
	if !existing[candidate] {
		return candidate
	}
	for index := 2; ; index++ {
		value := fmt.Sprintf("%s-%d", candidate, index)
		if !existing[value] {
			return value
		}
	}
}
