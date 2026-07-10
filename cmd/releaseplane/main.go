package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jose-velez/releaseplane/internal/agent"
	"github.com/jose-velez/releaseplane/internal/api"
	"github.com/jose-velez/releaseplane/internal/control"
	"github.com/jose-velez/releaseplane/internal/engine"
	"github.com/jose-velez/releaseplane/internal/importer"
	"github.com/jose-velez/releaseplane/internal/local"
	"github.com/jose-velez/releaseplane/internal/mcp"
	"github.com/jose-velez/releaseplane/internal/store"
	"github.com/jose-velez/releaseplane/internal/worktree"
)

var version = "0.1.0-beta.2"

const defaultSchedulerCapacity = 8

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releaseplane:", err)
		os.Exit(1)
	}
}

func run(arguments []string) error {
	if len(arguments) == 0 {
		printUsage()
		return nil
	}
	switch arguments[0] {
	case "daemon":
		return runDaemon(arguments[1:])
	case "project":
		return runProject(arguments[1:])
	case "init":
		return runInit(arguments[1:])
	case "run":
		return runRelease(arguments[1:])
	case "watch":
		return runWatch(arguments[1:])
	case "approvals":
		return runApprovals(arguments[1:])
	case "mcp":
		return runMCP(arguments[1:])
	case "approve", "reject":
		return runApproval(arguments[0], arguments[1:])
	case "doctor":
		return runDoctor(arguments[1:])
	case "version", "--version", "-v":
		fmt.Println("releaseplane", version)
		return nil
	case "help", "--help", "-h":
		printUsage()
		return nil
	default:
		return fmt.Errorf("unknown command %q", arguments[0])
	}
}

func runMCP(arguments []string) error {
	if len(arguments) != 1 || arguments[0] != "serve" {
		return errors.New("usage: releaseplane mcp serve")
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	server := mcp.Server{
		Backend: mcp.HTTPBackend{BaseURL: client.baseURL, Token: client.token, Client: client.client},
		Input:   os.Stdin, Output: os.Stdout, Version: version,
	}
	return server.Serve(context.Background())
}

func runInit(arguments []string) error {
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	fromActions := flags.Bool("from-github-actions", true, "inspect GitHub Actions and package scripts")
	force := flags.Bool("force", false, "replace an existing generated manifest")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if !*fromActions {
		return errors.New("v0.1 currently supports --from-github-actions initialization")
	}
	root := "."
	if flags.NArg() > 1 {
		return errors.New("usage: releaseplane init [--from-github-actions] [--force] [PATH]")
	}
	if flags.NArg() == 1 {
		root = flags.Arg(0)
	}
	result, err := importer.FromRepository(root)
	if err != nil {
		return err
	}
	manifestPath, reportPath, err := importer.Write(root, result, *force)
	if err != nil {
		return err
	}
	fmt.Printf("wrote %s\nwrote %s\n", manifestPath, reportPath)
	fmt.Printf("imported %d check(s), %d item(s) need review\n", result.Report.ImportedChecks, len(result.Report.Issues))
	for _, issue := range result.Report.Issues {
		location := issue.File
		if issue.Path != "" {
			location += ":" + issue.Path
		}
		fmt.Printf("- [%s] %s: %s\n", issue.Feature, location, issue.Message)
	}
	return nil
}

func runDaemon(arguments []string) error {
	flags := flag.NewFlagSet("daemon", flag.ContinueOnError)
	dataDir := flags.String("data-dir", "", "state directory (default ~/.releaseplane)")
	listen := flags.String("listen", "127.0.0.1:7443", "loopback API address")
	capacity := flags.Int("capacity", defaultSchedulerCapacity, "weighted concurrent execution capacity")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if err := requireLoopback(*listen); err != nil {
		return err
	}
	paths, err := local.ResolvePaths(*dataDir)
	if err != nil {
		return err
	}
	installationLock, err := local.AcquireDataDirLock(paths.DataDir)
	if err != nil {
		return err
	}
	defer installationLock.Close()
	if err := paths.Ensure(); err != nil {
		return err
	}
	daemonContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	token, err := paths.EnsureToken()
	if err != nil {
		return err
	}
	database, err := store.Open(paths.Database)
	if err != nil {
		return err
	}
	defer database.Close()
	interrupted, err := database.ReconcileAfterCrash(daemonContext, "daemon restarted before the prior run reached a terminal state")
	if err != nil {
		return err
	}
	if interrupted > 0 {
		fmt.Fprintf(os.Stderr, "reconciled %d interrupted run(s)\n", interrupted)
	}
	controller := control.NewServiceContext(daemonContext, database, engine.NewScheduler(*capacity), worktree.Manager{Root: paths.Worktrees}, paths.RunArtifacts)
	// This defer is intentionally registered after database.Close: workers are
	// always cancelled and joined before SQLite is closed, including startup or
	// listener failures.
	defer func() { _ = controller.Shutdown(context.Background()) }()
	resumed, err := controller.ResumeQueuedRuns(daemonContext)
	if err != nil {
		return err
	}
	if resumed > 0 {
		fmt.Fprintf(os.Stderr, "resumed %d queued run(s)\n", resumed)
	}
	apiServer := (&api.Server{Store: database, Control: controller, Token: token, Version: version}).Handler()
	server := &http.Server{
		Addr:              *listen,
		Handler:           apiServer,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serverErrors := make(chan error, 1)
	go func() {
		fmt.Printf("ReleasePlane %s listening on http://%s\n", version, *listen)
		serverErrors <- server.ListenAndServe()
	}()
	select {
	case <-daemonContext.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		serverErr := server.Shutdown(shutdownCtx)
		workerErr := controller.Shutdown(shutdownCtx)
		cancel()
		return errors.Join(serverErr, workerErr)
	case err := <-serverErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func runProject(arguments []string) error {
	if len(arguments) == 0 || arguments[0] != "add" {
		return errors.New("usage: releaseplane project add [--no-approve] [--profile FILE] PATH")
	}
	flags := flag.NewFlagSet("project add", flag.ContinueOnError)
	noApprove := flags.Bool("no-approve", false, "register without approving execution")
	profile := flags.String("profile", "", "operator-owned project profile stored outside the repository")
	if err := flags.Parse(arguments[1:]); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("project path is required")
	}
	request, err := projectRegistrationRequest(flags.Arg(0), *profile, !*noApprove)
	if err != nil {
		return err
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	var project api.ProjectDTO
	if err := client.doJSON(context.Background(), http.MethodPost, "/v1/projects", request, &project); err != nil {
		return err
	}
	fmt.Printf("registered %s (%s)\n", project.Name, project.ID)
	return nil
}

func projectRegistrationRequest(repository, profile string, approve bool) (map[string]any, error) {
	repositoryPath, err := filepath.Abs(repository)
	if err != nil {
		return nil, fmt.Errorf("resolve project path: %w", err)
	}
	request := map[string]any{"path": repositoryPath, "approve": approve}
	if profile == "" {
		return request, nil
	}
	profilePath, err := filepath.Abs(profile)
	if err != nil {
		return nil, fmt.Errorf("resolve local profile path: %w", err)
	}
	request["profilePath"] = profilePath
	return request, nil
}

func runRelease(arguments []string) error {
	if len(arguments) == 0 {
		return errors.New("usage: releaseplane run review|validate|ship --project ID")
	}
	intent := arguments[0]
	flags := flag.NewFlagSet("run "+intent, flag.ContinueOnError)
	project := flags.String("project", "", "project ID")
	branch := flags.String("branch", "", "branch or revision")
	environment := flags.String("environment", "", "deployment environment")
	wait := flags.Bool("wait", false, "watch until the run finishes")
	if err := flags.Parse(arguments[1:]); err != nil {
		return err
	}
	if *project == "" {
		return errors.New("--project is required")
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	var created api.RunDTO
	request := control.CreateRunInput{ProjectID: *project, Intent: intent, Branch: *branch, Environment: *environment}
	if err := client.doJSON(context.Background(), http.MethodPost, "/v1/runs", request, &created); err != nil {
		return err
	}
	fmt.Printf("%s queued (%s)\n", strings.ToUpper(intent[:1])+intent[1:], created.ID)
	if *wait {
		return watch(client, created.ID)
	}
	return nil
}

func runWatch(arguments []string) error {
	if len(arguments) != 1 {
		return errors.New("usage: releaseplane watch RUN_ID")
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	return watch(client, arguments[0])
}

func watch(client *apiClient, runID string) error {
	last := ""
	seenReviews := make(map[string]struct{})
	for {
		var run api.RunDTO
		if err := client.doJSON(context.Background(), http.MethodGet, "/v1/runs/"+runID, nil, &run); err != nil {
			return err
		}
		if run.Status != last {
			fmt.Printf("%s %s\n", time.Now().Format("15:04:05"), run.Status)
			last = run.Status
		}
		printNewReviewReports(run, seenReviews)
		switch run.Status {
		case "succeeded":
			return nil
		case "failed", "cancelled", "interrupted":
			if run.Error != "" {
				return errors.New(run.Error)
			}
			return fmt.Errorf("run ended %s", run.Status)
		}
		time.Sleep(time.Second)
	}
}

func printNewReviewReports(run api.RunDTO, seen map[string]struct{}) {
	for _, step := range run.Steps {
		reports := step.Reviews
		if len(reports) == 0 && step.Review != nil {
			reports = []agent.ReviewReport{*step.Review}
		}
		if len(reports) == 0 {
			continue
		}
		fingerprintData, _ := json.Marshal(reports)
		fingerprint := step.ID + ":" + string(fingerprintData)
		if _, exists := seen[fingerprint]; exists {
			continue
		}
		seen[fingerprint] = struct{}{}
		for index, report := range reports {
			fmt.Printf("Codex review %d/%d: %s\n", index+1, len(reports), report.Summary)
			for _, finding := range report.Findings {
				location := ""
				if finding.File != "" {
					location = finding.File
					if finding.Line > 0 {
						location += ":" + strconv.Itoa(finding.Line)
					}
					location += " "
				}
				blocking := ""
				if finding.Blocking {
					blocking = " blocking"
				}
				fmt.Printf("  [%s%s] %s%s — %s\n", finding.Severity, blocking, location, finding.Title, finding.Body)
			}
		}
	}
}

func runApprovals(arguments []string) error {
	if len(arguments) != 1 {
		return errors.New("usage: releaseplane approvals RUN_ID")
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	var response struct {
		Approvals []store.Approval `json:"approvals"`
	}
	if err := client.doJSON(context.Background(), http.MethodGet, "/v1/approvals?runId="+arguments[0], nil, &response); err != nil {
		return err
	}
	for _, approval := range response.Approvals {
		fmt.Printf("%s\t%s\t%s\n", approval.ID, approval.Status, approval.Environment)
	}
	return nil
}

func runApproval(action string, arguments []string) error {
	if len(arguments) != 1 {
		return fmt.Errorf("usage: releaseplane %s APPROVAL_ID", action)
	}
	client, err := newClient("")
	if err != nil {
		return err
	}
	request := map[string]any{"approved": action == "approve", "actor": currentActor()}
	var approval store.Approval
	if err := client.doJSON(context.Background(), http.MethodPost, "/v1/approvals/"+arguments[0], request, &approval); err != nil {
		return err
	}
	fmt.Printf("%s %s\n", approval.ID, approval.Status)
	return nil
}

func runDoctor(arguments []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	dataDir := flags.String("data-dir", "", "state directory")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	paths, err := local.ResolvePaths(*dataDir)
	if err != nil {
		return err
	}
	fmt.Println("ReleasePlane", version)
	fmt.Println("Data:", paths.DataDir)
	for _, executable := range []string{"git", "docker", "gh", "codex"} {
		path, lookupErr := exec.LookPath(executable)
		if executable == "codex" && lookupErr != nil {
			appPath := "/Applications/ChatGPT.app/Contents/Resources/codex"
			if _, statErr := os.Stat(appPath); statErr == nil {
				path, lookupErr = appPath, nil
			}
		}
		if lookupErr != nil {
			fmt.Printf("%-8s missing\n", executable)
		} else {
			fmt.Printf("%-8s %s\n", executable, path)
		}
	}
	client, clientErr := newClient(*dataDir)
	if clientErr == nil {
		var health map[string]any
		clientErr = client.doJSON(context.Background(), http.MethodGet, "/v1/health", nil, &health)
	}
	if clientErr != nil {
		fmt.Println("Daemon: offline (", clientErr, ")")
	} else {
		fmt.Println("Daemon: healthy")
	}
	return nil
}

type apiClient struct {
	baseURL string
	token   string
	client  *http.Client
}

func newClient(dataDir string) (*apiClient, error) {
	paths, err := local.ResolvePaths(dataDir)
	if err != nil {
		return nil, err
	}
	tokenData, err := os.ReadFile(paths.Token)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	baseURL := os.Getenv("RELEASEPLANE_API_URL")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:7443"
	}
	return &apiClient{baseURL: strings.TrimRight(baseURL, "/"), token: strings.TrimSpace(string(tokenData)), client: &http.Client{Timeout: 30 * time.Second}}, nil
}

func (c *apiClient) doJSON(ctx context.Context, method, path string, requestBody, responseBody any) error {
	var body io.Reader
	if requestBody != nil {
		data, err := json.Marshal(requestBody)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	if requestBody != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	response, err := c.client.Do(request)
	if err != nil {
		return fmt.Errorf("daemon request failed: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var problem map[string]string
		if json.Unmarshal(data, &problem) == nil && problem["error"] != "" {
			return errors.New(problem["error"])
		}
		return fmt.Errorf("daemon returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(data)))
	}
	if responseBody != nil {
		if err := json.Unmarshal(data, responseBody); err != nil {
			return err
		}
	}
	return nil
}

func requireLoopback(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	if _, err := strconv.Atoi(port); err != nil {
		return fmt.Errorf("listen port must be numeric")
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("daemon must listen on a numeric loopback address")
	}
	return nil
}

func currentActor() string {
	if value := os.Getenv("USER"); value != "" {
		return value
	}
	return "local-operator"
}

func printUsage() {
	fmt.Print(`ReleasePlane - local agentic release control plane

Usage:
  releaseplane daemon [--listen 127.0.0.1:7443] [--capacity 8]
  releaseplane init [--from-github-actions] [--force] [PATH]
  releaseplane project add [--profile FILE] PATH
  releaseplane run review|validate|ship --project ID [--wait]
  releaseplane watch RUN_ID
  releaseplane approvals RUN_ID
  releaseplane approve|reject APPROVAL_ID
  releaseplane mcp serve
  releaseplane doctor
  releaseplane version
`)
}
