// Package applications owns applications, their repository connections and
// build/runtime configuration. Configuration is validated here before it is
// persisted or snapshotted into deployments.
package applications

import (
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

// BuildConfig selects how an image is built. Only Dockerfile builds are
// supported today; unknown strategies are rejected rather than ignored.
type BuildConfig struct {
	Strategy   string `json:"strategy"`
	Dockerfile string `json:"dockerfile"`
	Context    string `json:"context"`
}

func DefaultBuildConfig() BuildConfig {
	return BuildConfig{Strategy: "dockerfile", Dockerfile: "Dockerfile", Context: "."}
}

func (b *BuildConfig) Normalize() {
	if b.Strategy == "" {
		b.Strategy = "dockerfile"
	}
	if b.Dockerfile == "" {
		b.Dockerfile = "Dockerfile"
	}
	if b.Context == "" {
		b.Context = "."
	}
	b.Strategy = strings.ToLower(strings.TrimSpace(b.Strategy))
	b.Dockerfile = strings.TrimSpace(b.Dockerfile)
	b.Context = strings.TrimSpace(b.Context)
}

var relPathRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

func safeRelPath(p string) bool {
	if p == "" || len(p) > 200 || !relPathRe.MatchString(p) {
		return false
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "//") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return false
		}
	}
	return true
}

// Validate checks the build configuration.
func (b BuildConfig) Validate() error {
	if b.Strategy != "dockerfile" {
		return apperr.Invalid("build_configuration.strategy", "only the dockerfile strategy is supported")
	}
	if !safeRelPath(b.Dockerfile) {
		return apperr.Invalid("build_configuration.dockerfile", "must be a safe relative path to a Dockerfile")
	}
	if b.Context != "." && !safeRelPath(b.Context) {
		return apperr.Invalid("build_configuration.context", "must be \".\" or a safe relative subdirectory")
	}
	return nil
}

// RuntimeConfig controls the Kubernetes workload. Ports, replicas, resources
// and HTTP probe paths are validated; resource quantities use Kubernetes
// syntax (for example 100m, 256Mi) and requests may not exceed limits.
type RuntimeConfig struct {
	Port                    int    `json:"port"`
	Replicas                int    `json:"replicas"`
	CPURequest              string `json:"cpuRequest"`
	CPULimit                string `json:"cpuLimit"`
	MemoryRequest           string `json:"memoryRequest"`
	MemoryLimit             string `json:"memoryLimit"`
	ReadinessPath           string `json:"readinessPath"`
	LivenessPath            string `json:"livenessPath"`
	StartupPath             string `json:"startupPath"`
	StartupFailureThreshold int    `json:"startupFailureThreshold"`
	StartupPeriodSeconds    int    `json:"startupPeriodSeconds"`
}

func DefaultRuntimeConfig() RuntimeConfig {
	return RuntimeConfig{
		Port: 8080, Replicas: 1, CPURequest: "100m", CPULimit: "500m", MemoryRequest: "128Mi", MemoryLimit: "512Mi",
		ReadinessPath: "/", LivenessPath: "/", StartupPath: "/", StartupFailureThreshold: 30, StartupPeriodSeconds: 2,
	}
}

func (r *RuntimeConfig) Normalize() {
	d := DefaultRuntimeConfig()
	if r.Port == 0 {
		r.Port = d.Port
	}
	if r.Replicas == 0 {
		r.Replicas = d.Replicas
	}
	if r.CPURequest == "" {
		r.CPURequest = d.CPURequest
	}
	if r.CPULimit == "" {
		r.CPULimit = d.CPULimit
	}
	if r.MemoryRequest == "" {
		r.MemoryRequest = d.MemoryRequest
	}
	if r.MemoryLimit == "" {
		r.MemoryLimit = d.MemoryLimit
	}
	if r.ReadinessPath == "" {
		r.ReadinessPath = d.ReadinessPath
	}
	if r.LivenessPath == "" {
		r.LivenessPath = d.LivenessPath
	}
	if r.StartupPath == "" {
		r.StartupPath = d.StartupPath
	}
	if r.StartupFailureThreshold == 0 {
		r.StartupFailureThreshold = d.StartupFailureThreshold
	}
	if r.StartupPeriodSeconds == 0 {
		r.StartupPeriodSeconds = d.StartupPeriodSeconds
	}
}

func validPath(p string) bool {
	if p == "" || len(p) > 200 || !strings.HasPrefix(p, "/") {
		return false
	}
	for _, c := range p {
		if c <= 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// Validate checks runtime configuration ranges and resource quantities.
func (r RuntimeConfig) Validate() error {
	if r.Port < 1 || r.Port > 65535 {
		return apperr.Invalid("runtime_configuration.port", "must be between 1 and 65535")
	}
	if r.Replicas < 1 || r.Replicas > 50 {
		return apperr.Invalid("runtime_configuration.replicas", "must be between 1 and 50")
	}
	for field, raw := range map[string]string{"cpuRequest": r.CPURequest, "cpuLimit": r.CPULimit, "memoryRequest": r.MemoryRequest, "memoryLimit": r.MemoryLimit} {
		if _, err := resource.ParseQuantity(raw); err != nil {
			return apperr.Invalid("runtime_configuration."+field, "is not a valid Kubernetes resource quantity")
		}
	}
	cpuReq, _ := resource.ParseQuantity(r.CPURequest)
	cpuLim, _ := resource.ParseQuantity(r.CPULimit)
	memReq, _ := resource.ParseQuantity(r.MemoryRequest)
	memLim, _ := resource.ParseQuantity(r.MemoryLimit)
	if cpuReq.Sign() <= 0 || cpuLim.Sign() <= 0 || memReq.Sign() <= 0 || memLim.Sign() <= 0 {
		return apperr.Invalid("runtime_configuration", "resource quantities must be positive")
	}
	if cpuReq.Cmp(cpuLim) > 0 {
		return apperr.Invalid("runtime_configuration.cpuRequest", "must not exceed cpuLimit")
	}
	if memReq.Cmp(memLim) > 0 {
		return apperr.Invalid("runtime_configuration.memoryRequest", "must not exceed memoryLimit")
	}
	for field, p := range map[string]string{"readinessPath": r.ReadinessPath, "livenessPath": r.LivenessPath, "startupPath": r.StartupPath} {
		if !validPath(p) {
			return apperr.Invalid("runtime_configuration."+field, "must start with / and contain no whitespace")
		}
	}
	if r.StartupFailureThreshold < 1 || r.StartupFailureThreshold > 300 {
		return apperr.Invalid("runtime_configuration.startupFailureThreshold", "must be between 1 and 300")
	}
	if r.StartupPeriodSeconds < 1 || r.StartupPeriodSeconds > 60 {
		return apperr.Invalid("runtime_configuration.startupPeriodSeconds", "must be between 1 and 60")
	}
	return nil
}

// NormalizeAndValidate normalizes configs from stored JSON (filling defaults
// for fields added later) and validates them.
func NormalizeAndValidate(b *BuildConfig, r *RuntimeConfig) error {
	b.Normalize()
	r.Normalize()
	if err := b.Validate(); err != nil {
		return err
	}
	return r.Validate()
}

// Application is the API representation of an application.
type Application struct {
	ID                   uuid.UUID      `json:"id"`
	ProjectID            uuid.UUID      `json:"project_id"`
	Name                 string         `json:"name"`
	Slug                 string         `json:"slug"`
	RepositoryID         *uuid.UUID     `json:"repository_id"`
	Repository           *RepositoryRef `json:"repository,omitempty"`
	DefaultBranch        string         `json:"default_branch"`
	BuildConfiguration   BuildConfig    `json:"build_configuration"`
	RuntimeConfiguration RuntimeConfig  `json:"runtime_configuration"`
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
}

// RepositoryRef is the embedded summary of an application's repository.
type RepositoryRef struct {
	ID            uuid.UUID `json:"id"`
	Provider      string    `json:"provider"`
	Repository    string    `json:"repository"`
	DefaultBranch string    `json:"default_branch"`
	HasCredential bool      `json:"credential_configured"`
}

// Repository is an organization-level GitHub repository connection.
type Repository struct {
	ID             uuid.UUID `json:"id"`
	OrganizationID uuid.UUID `json:"organization_id"`
	Provider       string    `json:"provider"`
	Repository     string    `json:"repository"`
	InstallationID string    `json:"installation_id"`
	DefaultBranch  string    `json:"default_branch"`
	HasCredential  bool      `json:"credential_configured"`
	CredentialHint string    `json:"credential_hint"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

var branchRe = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
var repoIdentRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// ValidBranch rejects git ref names that are unsafe as arguments or
// ambiguous: option-like names, traversal, control characters and refspecs.
func ValidBranch(branch string) bool {
	if !branchRe.MatchString(branch) || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") || strings.Contains(branch, "..") || strings.Contains(branch, "//") || strings.Contains(branch, "@{") {
		return false
	}
	for _, seg := range strings.Split(branch, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".") {
			return false
		}
	}
	return true
}

func validRepository(repo string) bool {
	if !repoIdentRe.MatchString(repo) || len(repo) > 200 {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	return owner != "." && owner != ".." && name != "." && name != ".." && name != ".git"
}

// CredentialAAD binds a stored repository token ciphertext to its provider and
// repository identifier so it cannot be transplanted between connections.
func CredentialAAD(provider, identifier string) []byte {
	return []byte("orbit:repo-credential:" + provider + ":" + identifier)
}

var errNotConfigured = errors.New("not configured")
