package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

const (
	defaultBranch                    = "main"
	defaultRepairIterations          = 3
	defaultRuntime                   = RuntimeHost
	defaultTimeoutSeconds            = 1800
	defaultStepTrusted               = false
	defaultStepRequired              = true
	defaultDeploymentTimeoutSeconds  = 1800
	defaultDeploymentApproval        = ApprovalPolicy
	defaultAutonomy                  = AutonomyShip
	defaultResourceWeight            = 1
	defaultRequireCleanTree          = true
	defaultAllowPrivilegedContainers = false
)

// ManifestPath returns the conventional project manifest path for root.
func ManifestPath(root string) string {
	return filepath.Join(root, filepath.FromSlash(ProjectManifestRelativePath))
}

// Load reads the conventional .releaseplane/project.yaml beneath root.
func Load(root string) (*Manifest, error) {
	return LoadFile(ManifestPath(root))
}

// LoadFile reads, parses, defaults, and validates a manifest at path.
func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read ReleasePlane manifest %q: %w", path, err)
	}

	manifest, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("load ReleasePlane manifest %q: %w", path, err)
	}
	return manifest, nil
}

// Parse decodes exactly one YAML document, applies schema defaults, and
// validates the resulting manifest. Unknown fields are rejected.
func Parse(data []byte) (*Manifest, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var raw rawManifest
	if err := decoder.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("decode manifest: document is empty")
		}
		return nil, fmt.Errorf("decode manifest: %w", err)
	}

	var extra yaml.Node
	if err := decoder.Decode(&extra); err == nil {
		return nil, errors.New("decode manifest: multiple YAML documents are not allowed")
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}

	manifest := normalize(raw)
	if err := Validate(manifest); err != nil {
		return nil, err
	}
	return manifest, nil
}

type rawManifest struct {
	Version     int                      `yaml:"version"`
	Project     *rawProject              `yaml:"project"`
	Pipeline    *rawPipeline             `yaml:"pipeline"`
	Deployments map[string]rawDeployment `yaml:"deployments"`
	Policy      *rawPolicy               `yaml:"policy"`
}

type rawProject struct {
	ID            string   `yaml:"id"`
	Name          string   `yaml:"name"`
	DefaultBranch *string  `yaml:"defaultBranch"`
	Forge         *Forge   `yaml:"forge"`
	ToolPaths     []string `yaml:"toolPaths"`
}

type rawPipeline struct {
	Review *rawReview `yaml:"review"`
	Checks *[]rawStep `yaml:"checks"`
}

type rawReview struct {
	Provider            *ReviewProvider `yaml:"provider"`
	MaxRepairIterations *int            `yaml:"maxRepairIterations"`
}

type rawStep struct {
	ID             string            `yaml:"id"`
	Name           string            `yaml:"name"`
	Run            string            `yaml:"run"`
	Needs          []string          `yaml:"needs"`
	Runtime        *Runtime          `yaml:"runtime"`
	Image          string            `yaml:"image"`
	ComposeService string            `yaml:"composeService"`
	Env            map[string]string `yaml:"env"`
	Secrets        map[string]string `yaml:"secrets"`
	Network        *bool             `yaml:"network"`
	Trusted        *bool             `yaml:"trusted"`
	Proof          *Proof            `yaml:"proof"`
	TimeoutSeconds *int              `yaml:"timeoutSeconds"`
	Required       *bool             `yaml:"required"`
}

type rawDeployment struct {
	Adapter        DeploymentAdapter `yaml:"adapter"`
	Run            string            `yaml:"run"`
	URL            string            `yaml:"url"`
	Verify         []rawStep         `yaml:"verify"`
	Approval       *Approval         `yaml:"approval"`
	Secrets        map[string]string `yaml:"secrets"`
	AppID          string            `yaml:"appId"`
	ForceRebuild   bool              `yaml:"forceRebuild"`
	TimeoutSeconds *int              `yaml:"timeoutSeconds"`
}

type rawPolicy struct {
	Autonomy                  *Autonomy `yaml:"autonomy"`
	ResourceWeight            *int      `yaml:"resourceWeight"`
	RequireCleanTree          *bool     `yaml:"requireCleanTree"`
	AllowPrivilegedContainers *bool     `yaml:"allowPrivilegedContainers"`
}

func normalize(raw rawManifest) *Manifest {
	manifest := &Manifest{
		Version: raw.Version,
		Policy: Policy{
			Autonomy:                  defaultAutonomy,
			ResourceWeight:            defaultResourceWeight,
			RequireCleanTree:          defaultRequireCleanTree,
			AllowPrivilegedContainers: defaultAllowPrivilegedContainers,
		},
	}

	if raw.Project != nil {
		manifest.Project = Project{
			ID:            raw.Project.ID,
			Name:          raw.Project.Name,
			DefaultBranch: defaultBranch,
			Forge:         ForgeLocal,
			ToolPaths:     append([]string{}, raw.Project.ToolPaths...),
		}
		if raw.Project.DefaultBranch != nil {
			manifest.Project.DefaultBranch = *raw.Project.DefaultBranch
		}
		if raw.Project.Forge != nil {
			manifest.Project.Forge = *raw.Project.Forge
		}
	}

	if raw.Pipeline != nil {
		if raw.Pipeline.Review != nil {
			review := &Review{
				Provider:            ReviewProviderNone,
				MaxRepairIterations: defaultRepairIterations,
			}
			if raw.Pipeline.Review.Provider != nil {
				review.Provider = *raw.Pipeline.Review.Provider
			}
			if raw.Pipeline.Review.MaxRepairIterations != nil {
				review.MaxRepairIterations = *raw.Pipeline.Review.MaxRepairIterations
			}
			manifest.Pipeline.Review = review
		}
		if raw.Pipeline.Checks != nil {
			checks := *raw.Pipeline.Checks
			manifest.Pipeline.Checks = make([]Step, len(checks))
			for i := range checks {
				manifest.Pipeline.Checks[i] = normalizeStep(checks[i])
			}
		}
	}

	if raw.Deployments != nil {
		manifest.Deployments = make(map[string]Deployment, len(raw.Deployments))
		for name, source := range raw.Deployments {
			deployment := Deployment{
				Adapter:        source.Adapter,
				Run:            source.Run,
				URL:            source.URL,
				Approval:       defaultDeploymentApproval,
				Secrets:        cloneStringMap(source.Secrets),
				AppID:          source.AppID,
				ForceRebuild:   source.ForceRebuild,
				TimeoutSeconds: defaultDeploymentTimeoutSeconds,
			}
			if source.Approval != nil {
				deployment.Approval = *source.Approval
			}
			if source.TimeoutSeconds != nil {
				deployment.TimeoutSeconds = *source.TimeoutSeconds
			}
			if source.Verify != nil {
				deployment.Verify = make([]Step, len(source.Verify))
				for i := range source.Verify {
					deployment.Verify[i] = normalizeStep(source.Verify[i])
				}
			}
			manifest.Deployments[name] = deployment
		}
	}

	if raw.Policy != nil {
		if raw.Policy.Autonomy != nil {
			manifest.Policy.Autonomy = *raw.Policy.Autonomy
		}
		if raw.Policy.ResourceWeight != nil {
			manifest.Policy.ResourceWeight = *raw.Policy.ResourceWeight
		}
		if raw.Policy.RequireCleanTree != nil {
			manifest.Policy.RequireCleanTree = *raw.Policy.RequireCleanTree
		}
		if raw.Policy.AllowPrivilegedContainers != nil {
			manifest.Policy.AllowPrivilegedContainers = *raw.Policy.AllowPrivilegedContainers
		}
	}

	return manifest
}

func normalizeStep(raw rawStep) Step {
	step := Step{
		ID:             raw.ID,
		Name:           raw.Name,
		Run:            raw.Run,
		Needs:          append([]string(nil), raw.Needs...),
		Runtime:        defaultRuntime,
		Image:          raw.Image,
		ComposeService: raw.ComposeService,
		Env:            cloneStringMap(raw.Env),
		Secrets:        cloneStringMap(raw.Secrets),
		Trusted:        defaultStepTrusted,
		Proof:          ProofNone,
		TimeoutSeconds: defaultTimeoutSeconds,
		Required:       defaultStepRequired,
	}
	if raw.Runtime != nil {
		step.Runtime = *raw.Runtime
	}
	if raw.Network != nil {
		step.Network = *raw.Network
	}
	if raw.Trusted != nil {
		step.Trusted = *raw.Trusted
	}
	if raw.Proof != nil {
		step.Proof = *raw.Proof
	}
	if raw.TimeoutSeconds != nil {
		step.TimeoutSeconds = *raw.TimeoutSeconds
	}
	if raw.Required != nil {
		step.Required = *raw.Required
	}
	return step
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
