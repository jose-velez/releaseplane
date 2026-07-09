// Package config loads and validates ReleasePlane project manifests.
package config

const ProjectManifestRelativePath = ".releaseplane/project.yaml"

// Manifest is the normalized representation of a ReleasePlane project
// manifest. Optional values with schema defaults are populated by Parse and
// LoadFile before the manifest is returned.
type Manifest struct {
	Version     int                   `json:"version" yaml:"version"`
	Project     Project               `json:"project" yaml:"project"`
	Pipeline    Pipeline              `json:"pipeline" yaml:"pipeline"`
	Deployments map[string]Deployment `json:"deployments,omitempty" yaml:"deployments,omitempty"`
	Policy      Policy                `json:"policy" yaml:"policy"`
}

type Project struct {
	ID            string `json:"id" yaml:"id"`
	Name          string `json:"name" yaml:"name"`
	DefaultBranch string `json:"defaultBranch" yaml:"defaultBranch"`
	Forge         Forge  `json:"forge,omitempty" yaml:"forge,omitempty"`
}

type Forge string

const (
	ForgeLocal  Forge = "local"
	ForgeGitHub Forge = "github"
)

type Pipeline struct {
	Review *Review `json:"review,omitempty" yaml:"review,omitempty"`
	Checks []Step  `json:"checks" yaml:"checks"`
}

type Review struct {
	Provider            ReviewProvider `json:"provider,omitempty" yaml:"provider,omitempty"`
	MaxRepairIterations int            `json:"maxRepairIterations" yaml:"maxRepairIterations"`
}

type ReviewProvider string

const (
	ReviewProviderNone  ReviewProvider = "none"
	ReviewProviderCodex ReviewProvider = "codex"
)

type Step struct {
	ID             string   `json:"id" yaml:"id"`
	Name           string   `json:"name,omitempty" yaml:"name,omitempty"`
	Run            string   `json:"run" yaml:"run"`
	Needs          []string `json:"needs,omitempty" yaml:"needs,omitempty"`
	Runtime        Runtime  `json:"runtime" yaml:"runtime"`
	Image          string   `json:"image,omitempty" yaml:"image,omitempty"`
	ComposeService string   `json:"composeService,omitempty" yaml:"composeService,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds" yaml:"timeoutSeconds"`
	Required       bool     `json:"required" yaml:"required"`
}

type Runtime string

const (
	RuntimeHost    Runtime = "host"
	RuntimeDocker  Runtime = "docker"
	RuntimeCompose Runtime = "compose"
)

type Deployment struct {
	Adapter  DeploymentAdapter `json:"adapter" yaml:"adapter"`
	Run      string            `json:"run,omitempty" yaml:"run,omitempty"`
	URL      string            `json:"url,omitempty" yaml:"url,omitempty"`
	Verify   []Step            `json:"verify,omitempty" yaml:"verify,omitempty"`
	Approval Approval          `json:"approval" yaml:"approval"`
}

type DeploymentAdapter string

const (
	DeploymentAdapterCommand            DeploymentAdapter = "command"
	DeploymentAdapterSSHSystemd         DeploymentAdapter = "ssh-systemd"
	DeploymentAdapterCloudflareWrangler DeploymentAdapter = "cloudflare-wrangler"
	DeploymentAdapterWebhook            DeploymentAdapter = "webhook"
)

type Approval string

const (
	ApprovalNever  Approval = "never"
	ApprovalAlways Approval = "always"
	ApprovalPolicy Approval = "policy"
)

type Policy struct {
	Autonomy         Autonomy `json:"autonomy" yaml:"autonomy"`
	ResourceWeight   int      `json:"resourceWeight" yaml:"resourceWeight"`
	RequireCleanTree bool     `json:"requireCleanTree" yaml:"requireCleanTree"`
}

type Autonomy string

const (
	AutonomyObserve   Autonomy = "observe"
	AutonomyValidate  Autonomy = "validate"
	AutonomyPrepare   Autonomy = "prepare"
	AutonomyShip      Autonomy = "ship"
	AutonomyAutopilot Autonomy = "autopilot"
)
