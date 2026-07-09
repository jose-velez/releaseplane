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
	seenCommands := map[string]bool{}
	for _, path := range workflowFiles {
		relative, _ := filepath.Rel(absolute, path)
		result.Report.SourceFiles = append(result.Report.SourceFiles, relative)
		if err := importWorkflow(path, relative, manifest, &result.Report, seenCommands); err != nil {
			return Result{}, err
		}
	}
	if len(manifest.Pipeline.Checks) == 0 {
		importPackageScripts(absolute, manifest, &result.Report, seenCommands)
	}
	if len(manifest.Pipeline.Checks) == 0 {
		manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
			ID: "git-diff-check", Name: "Git whitespace check", Run: "git diff --check", Runtime: config.RuntimeHost, TimeoutSeconds: 300, Required: true,
		})
		result.Report.Issues = append(result.Report.Issues, Issue{Feature: "fallback", Message: "No portable workflow commands were found; added git diff --check as a safe starting gate."})
	}
	result.Report.ImportedChecks = len(manifest.Pipeline.Checks)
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
	Jobs map[string]workflowJob `yaml:"jobs"`
}

type workflowJob struct {
	Name      string         `yaml:"name"`
	Uses      string         `yaml:"uses"`
	Strategy  map[string]any `yaml:"strategy"`
	Services  map[string]any `yaml:"services"`
	Container any            `yaml:"container"`
	Steps     []workflowStep `yaml:"steps"`
}

type workflowStep struct {
	Name string         `yaml:"name"`
	Run  string         `yaml:"run"`
	Uses string         `yaml:"uses"`
	With map[string]any `yaml:"with"`
	Env  map[string]any `yaml:"env"`
}

func importWorkflow(path, relative string, manifest *config.Manifest, report *Report, seen map[string]bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var parsed workflow
	if err := yaml.Unmarshal(data, &parsed); err != nil {
		return fmt.Errorf("parse %s: %w", relative, err)
	}
	jobIDs := make([]string, 0, len(parsed.Jobs))
	for id := range parsed.Jobs {
		jobIDs = append(jobIDs, id)
	}
	sort.Strings(jobIDs)
	for _, jobID := range jobIDs {
		job := parsed.Jobs[jobID]
		jobPath := "jobs." + jobID
		if looksLikeDeploy(jobID + " " + job.Name) {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "deployment", Message: "Deployment jobs require an explicit ReleasePlane environment and verification contract; not imported automatically."})
			continue
		}
		if job.Uses != "" {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "reusable-workflow", Message: "Reusable workflow references are not expanded automatically."})
			continue
		}
		if len(job.Strategy) > 0 {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath + ".strategy", Feature: "matrix", Message: "Matrix dimensions require manual expansion or a containerized command."})
		}
		if len(job.Services) > 0 || job.Container != nil {
			report.Issues = append(report.Issues, Issue{File: relative, Path: jobPath, Feature: "services", Message: "Job containers and service containers require a Docker Compose profile."})
		}
		previous := ""
		for index, step := range job.Steps {
			stepPath := fmt.Sprintf("%s.steps[%d]", jobPath, index)
			if step.Uses != "" {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath, Feature: "action", Message: "Action " + step.Uses + " must be replaced by an equivalent local command."})
				continue
			}
			command := strings.TrimSpace(step.Run)
			if command == "" || seen[command] {
				continue
			}
			if strings.Contains(command, "${{") {
				report.Issues = append(report.Issues, Issue{File: relative, Path: stepPath, Feature: "expression", Message: "GitHub expression commands require manual local variable mapping and were not imported."})
				continue
			}
			id := uniqueStepID(manifest.Pipeline.Checks, sanitizeID(jobID+"-"+stepName(step, index)))
			needs := []string{}
			if previous != "" {
				needs = []string{previous}
			}
			manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
				ID: id, Name: displayStepName(job, step, index), Run: command, Needs: needs,
				Runtime: config.RuntimeHost, TimeoutSeconds: 1800, Required: true,
			})
			previous = id
			seen[command] = true
		}
	}
	return nil
}

func importPackageScripts(root string, manifest *config.Manifest, report *Report, seen map[string]bool) {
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
		if seen[command] {
			continue
		}
		manifest.Pipeline.Checks = append(manifest.Pipeline.Checks, config.Step{
			ID: name, Name: humanName(name), Run: command, Runtime: config.RuntimeHost, TimeoutSeconds: 1800, Required: true,
		})
		seen[command] = true
	}
	report.SourceFiles = append(report.SourceFiles, "package.json")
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
	command := execCommand("git", append([]string{"-C", root}, arguments...)...)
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
