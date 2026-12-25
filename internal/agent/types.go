package agent

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type ApplicationRef struct {
	OrganizationID  uuid.UUID
	ProjectID       uuid.UUID
	EnvironmentID   uuid.UUID
	ApplicationID   uuid.UUID
	ApplicationSlug string
	EnvironmentSlug string
}

func (a ApplicationRef) Validate() error {
	if a.OrganizationID == uuid.Nil || a.ProjectID == uuid.Nil || a.EnvironmentID == uuid.Nil || a.ApplicationID == uuid.Nil {
		return errors.New("organization_id, project_id, environment_id and application_id are required")
	}
	return nil
}

type RuntimeSpec struct {
	ImageRef                string
	ImageDigest             string
	Port                    int
	Replicas                int
	CPURequest              string
	CPULimit                string
	MemoryRequest           string
	MemoryLimit             string
	ReadinessPath           string
	LivenessPath            string
	StartupPath             string
	StartupFailureThreshold int
	StartupPeriodSeconds    int
	Variables               map[string]string
	Secrets                 map[string]string
	ReleaseID               string
}

type ApplyRequest struct {
	OperationID  string
	App          ApplicationRef
	Spec         RuntimeSpec
	IngressHost  string
	IngressClass string
}

type ApplyResponse struct {
	Applied      bool
	Namespace    string
	WorkloadName string
	IngressURL   string
	Message      string
}

type PodStatus struct {
	Name             string
	Phase            string
	Ready            bool
	Restarts         int
	MetricsAvailable bool
	CPUMillicores    int64
	MemoryBytes      int64
}

type DeploymentStatus struct {
	Exists            bool
	Ready             bool
	Failed            bool
	DesiredReplicas   int
	SpecReplicas      int
	ObservedReplicas  int
	ReadyReplicas     int
	AvailableReplicas int
	UpdatedReplicas   int
	Message           string
	Conditions        []string
	IngressURL        string
	Namespace         string
	WorkloadName      string
	Pods              []PodStatus
	MetricsAvailable  bool
	MetricsMessage    string
	CPUMillicores     int64
	MemoryBytes       int64
	ObservedAt        time.Time
	ObservedState     []byte
}

type LogRequest struct {
	App          ApplicationRef
	TailLines    int
	SinceSeconds int64
	PodName      string
	Follow       bool
}

type LogChunk struct {
	PodName        string
	Message        string
	TimestampNanos int64
}

// Event is an observed runtime state change emitted by the gRPC stream.
type Event struct {
	Type              string
	Ready             bool
	Failed            bool
	SpecReplicas      int
	AvailableReplicas int
	ReadyReplicas     int
	Message           string
	OccurredAt        time.Time
	ObservedState     []byte
}

// Runtime is the Kubernetes adapter used by the gRPC server.
type Runtime interface {
	ApplyDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error)
	RollbackDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error)
	GetDeploymentStatus(ctx context.Context, app ApplicationRef) (DeploymentStatus, error)
	ScaleDeployment(ctx context.Context, app ApplicationRef, replicas int) error
	DeleteApplication(ctx context.Context, app ApplicationRef) error
	StreamLogs(ctx context.Context, req LogRequest, emit func(LogChunk) error) error
}

var (
	digestRe    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	envNameRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)
	hostRe      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
	classRe     = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	imageRepoRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9./:_-]{0,510}$`)
)

func validProbePath(p string) bool {
	if p == "" || len(p) > 200 || !strings.HasPrefix(p, "/") {
		return false
	}
	for _, r := range p {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidateApplyRequest validates all untrusted fields before any Kubernetes call.
func ValidateApplyRequest(req ApplyRequest) error {
	if req.OperationID == "" || len(req.OperationID) > 100 || strings.ContainsAny(req.OperationID, " \t\r\n") {
		return errors.New("operation_id is required (1-100 printable characters)")
	}
	if err := req.App.Validate(); err != nil {
		return err
	}
	s := req.Spec
	if !digestRe.MatchString(s.ImageDigest) {
		return errors.New("image_digest must be a sha256:<64 hex> digest")
	}
	if !imageRepoRe.MatchString(s.ImageRef) || strings.Contains(s.ImageRef, "@") {
		return errors.New("image_ref must be a registry repository path without tag or digest")
	}
	if s.Port < 1 || s.Port > 65535 {
		return errors.New("port must be between 1 and 65535")
	}
	if s.Replicas < 0 || s.Replicas > 50 {
		return errors.New("replicas must be between 0 and 50")
	}
	if s.StartupFailureThreshold < 1 || s.StartupFailureThreshold > 300 {
		return errors.New("startup_failure_threshold must be between 1 and 300")
	}
	if s.StartupPeriodSeconds < 1 || s.StartupPeriodSeconds > 60 {
		return errors.New("startup_period_seconds must be between 1 and 60")
	}
	if !validProbePath(s.ReadinessPath) || !validProbePath(s.LivenessPath) {
		return errors.New("readiness_path and liveness_path must be absolute HTTP paths")
	}
	if s.StartupPath != "" && !validProbePath(s.StartupPath) {
		return errors.New("startup_path must be empty or an absolute HTTP path")
	}
	if req.IngressHost == "" || len(req.IngressHost) > 253 || !hostRe.MatchString(req.IngressHost) {
		return errors.New("ingress_host must be a valid lowercase DNS hostname")
	}
	if req.IngressClass != "" && !classRe.MatchString(req.IngressClass) {
		return errors.New("ingress_class is invalid")
	}
	if rel, err := uuid.Parse(s.ReleaseID); err != nil || rel == uuid.Nil {
		return errors.New("release_id must be a deployment UUID")
	}
	if len(s.Variables)+len(s.Secrets) > 200 {
		return errors.New("at most 200 environment entries are allowed")
	}
	for k, v := range s.Variables {
		if !envNameRe.MatchString(k) {
			return fmt.Errorf("variable name %q is invalid", truncateForError(k))
		}
		if len(v) > 16384 {
			return fmt.Errorf("variable %s value is too long", k)
		}
	}
	for k, v := range s.Secrets {
		if !envNameRe.MatchString(k) {
			return fmt.Errorf("secret name %q is invalid", truncateForError(k))
		}
		if len(v) > 16384 {
			return fmt.Errorf("secret %s value is too long", k)
		}
		if _, dup := s.Variables[k]; dup {
			return fmt.Errorf("environment name %s is set as both variable and secret", k)
		}
	}
	if s.CPURequest == "" || s.CPULimit == "" || s.MemoryRequest == "" || s.MemoryLimit == "" {
		return errors.New("resource requests and limits are required")
	}
	return nil
}

func truncateForError(s string) string {
	if len(s) > 40 {
		return s[:40] + "…"
	}
	return s
}
