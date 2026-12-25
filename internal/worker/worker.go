// Package worker runs the deployment pipeline: source resolution, image build
// and push, runtime apply via the gRPC agent, and readiness observation. It
// resumes from the persisted deployment state, so redelivered JetStream
// messages after a crash continue rather than duplicate completed stages.
package worker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/applications"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/deployments"
	"github.com/orbit-platform/orbit/internal/platform/naming"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/platform/security"
)

// Agent is the subset of the agent gRPC client the worker uses.
type Agent interface {
	ApplyDeployment(ctx context.Context, req agent.ApplyRequest) (agent.ApplyResponse, error)
	GetDeploymentStatus(ctx context.Context, app agent.ApplicationRef) (agent.DeploymentStatus, error)
}

// Service processes deployment.requested messages.
type Service struct {
	cfg     *config.Config
	svc     *deployments.Service
	agent   Agent
	cipher  *security.Cipher
	worker  string
	logger  *slog.Logger
	metrics *observability.Metrics
	now     func() time.Time
}

// New builds a worker service. agent may be nil in tests or misconfigured
// deployments; pipeline runs then fail honestly with AGENT_UNAVAILABLE.
func New(cfg *config.Config, svc *deployments.Service, ag Agent, cipher *security.Cipher, workerID string, logger *slog.Logger, metrics *observability.Metrics) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{cfg: cfg, svc: svc, agent: ag, cipher: cipher, worker: workerID, logger: logger, metrics: metrics, now: time.Now}
}

var commitRe = regexp.MustCompile("^[0-9a-f]{40}$")
var digestOutRe = regexp.MustCompile("sha256:[0-9a-f]{64}")

// HandleRequested processes one deployment.requested message. Business
// failures are recorded as terminal FAILED and acknowledged (nil error).
// Infrastructure/context errors are returned for redelivery and resume.
func (s *Service) HandleRequested(ctx context.Context, depID uuid.UUID) error {
	if s.agent == nil {
		_, _ = s.svc.CompleteFailure(ctx, depID, s.worker, "AGENT_UNAVAILABLE", "runtime agent client is not configured")
		return nil
	}
	workCtx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout+s.cfg.BuildTimeout+s.cfg.ReadinessTimeout+10*time.Minute)
	defer cancel()
	return s.process(workCtx, depID)
}

func (s *Service) process(ctx context.Context, depID uuid.UUID) error {
	dep, err := s.svc.GetRecord(ctx, depID)
	if err != nil {
		return err
	}
	if dep.Status.Settled() {
		return nil
	}
	attempt, err := s.svc.StartAttempt(ctx, depID, s.worker)
	if err != nil {
		return err
	}
	attemptDone := false
	finish := func(status, code, msg string) {
		if attemptDone {
			return
		}
		attemptDone = true
		if e := s.svc.FinishAttempt(context.WithoutCancel(ctx), depID, attempt, s.worker, status, code, msg); e != nil {
			s.logger.Warn("finish attempt failed", "deployment_id", depID, "error", e.Error())
		}
	}
	defer func() {
		if !attemptDone {
			finish("ABANDONED", "INTERRUPTED", "worker stopped before the attempt completed")
		}
	}()

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		dep, err = s.svc.GetRecord(ctx, depID)
		if err != nil {
			return err
		}
		if dep.Status.Settled() {
			finish("COMPLETED", "", "")
			return nil
		}
		if dep.CancelRequestedAt != nil {
			if err := s.cancelStage(ctx, dep); err != nil {
				return err
			}
			finish("FAILED", "CANCELLED", "deployment cancelled by request")
			return nil
		}
		switch dep.Status {
		case deployments.StatusQueued:
			to := deployments.StatusFetchingSource
			if dep.Kind == "rollback" {
				to = deployments.StatusRollingBack
			}
			ok, err := s.svc.Transition(ctx, depID, deployments.StatusQueued, to, "worker started", s.worker)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
		case deployments.StatusFetchingSource:
			if err := s.resolveSource(ctx, dep); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return s.fail(ctx, depID, "SOURCE_FETCH_FAILED", err.Error(), &finish)
			}
		case deployments.StatusBuilding:
			if err := s.buildImage(ctx, dep); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return s.fail(ctx, depID, "BUILD_FAILED", err.Error(), &finish)
			}
			ok, err := s.svc.Transition(ctx, depID, deployments.StatusBuilding, deployments.StatusPushingImage, "image built; pushing to registry", s.worker)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
		case deployments.StatusPushingImage:
			if err := s.pushImage(ctx, dep); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return s.fail(ctx, depID, "PUSH_FAILED", err.Error(), &finish)
			}
			ok, err := s.svc.Transition(ctx, depID, deployments.StatusPushingImage, deployments.StatusDeploying, "image pushed; applying runtime", s.worker)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
		case deployments.StatusDeploying, deployments.StatusRollingBack:
			if err := s.applyRuntime(ctx, dep); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return s.fail(ctx, depID, "RUNTIME_APPLY_FAILED", err.Error(), &finish)
			}
			ok, err := s.svc.Transition(ctx, depID, dep.Status, deployments.StatusWaitingForReadiness, "runtime applied; waiting for readiness", s.worker)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
		case deployments.StatusWaitingForReadiness:
			outcome, err := s.waitReadiness(ctx, dep)
			if err != nil {
				return err
			}
			switch outcome {
			case waitReady:
				finish("COMPLETED", "", "")
				return nil
			case waitFailed:
				cur, gerr := s.svc.GetRecord(ctx, depID)
				if gerr == nil && !cur.Status.Settled() {
					_, _ = s.svc.CompleteFailure(ctx, depID, s.worker, "READINESS_FAILED", "workload did not become ready")
				}
				finish("FAILED", "READINESS_FAILED", "workload failed readiness")
				return nil
			case waitCancelled:
				finish("FAILED", "CANCELLED", "deployment cancelled while waiting for readiness")
				return nil
			}
		case deployments.StatusCancelling:
			if _, err := s.svc.FinalizeCancel(ctx, depID, s.worker); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			finish("FAILED", "CANCELLED", "deployment cancelled by request")
			return nil
		default:
			return fmt.Errorf("worker encountered unexpected deployment status %q", dep.Status)
		}
	}
}

func (s *Service) cancelStage(ctx context.Context, dep deployments.Deployment) error {
	if dep.Status == deployments.StatusCancelling {
		_, err := s.svc.FinalizeCancel(ctx, dep.ID, s.worker)
		return err
	}
	if deployments.CanTransition(dep.Status, deployments.StatusCancelling) {
		ok, err := s.svc.Transition(ctx, dep.ID, dep.Status, deployments.StatusCancelling, "cancellation requested", s.worker)
		if err != nil {
			return err
		}
		if ok {
			_, err = s.svc.FinalizeCancel(ctx, dep.ID, s.worker)
			return err
		}
		return nil
	}
	_, err := s.svc.CompleteFailure(ctx, dep.ID, s.worker, "CANCELLED", "deployment cancelled before workload became ready")
	return err
}

func (s *Service) fail(ctx context.Context, depID uuid.UUID, code, reason string, finish *func(string, string, string)) error {
	if len(reason) > 450 {
		reason = reason[:450]
	}
	_, _ = s.svc.CompleteFailure(ctx, depID, s.worker, code, reason)
	if s.metrics != nil {
		s.metrics.Deployments.WithLabelValues("failed").Inc()
	}
	if finish != nil {
		(*finish)("FAILED", code, reason)
	}
	return nil
}

type repoAccess struct {
	url     string
	token   string
	repoDir string
	cleanup func()
	askpass string
}

func (s *Service) prepareRepo(ctx context.Context, dep deployments.Deployment) (*repoAccess, error) {
	src, err := deployments.ParseSource(dep)
	if err != nil {
		return nil, err
	}
	repo := strings.TrimSpace(src.Repository)
	if repo == "" || strings.ContainsAny(repo, " \t\r\n") || strings.Contains(repo, "..") {
		return nil, errors.New("repository identifier is missing or invalid")
	}
	if src.Provider != "" && src.Provider != "github" {
		return nil, errors.New("unsupported repository provider")
	}
	url := "https://github.com/" + repo + ".git"
	token := ""
	if src.CredentialCiphertext != "" {
		ct, derr := base64.StdEncoding.DecodeString(src.CredentialCiphertext)
		if derr != nil {
			return nil, errors.New("repository credential snapshot is malformed")
		}
		token, err = applications.DecryptCredential(s.cipher, "github", repo, ct, src.CredentialKeyVersion)
		if err != nil || token == "" {
			return nil, errors.New("repository credential could not be decrypted")
		}
	}
	base := s.cfg.WorkspaceDir
	if base == "" {
		base = os.TempDir()
	}
	root, err := os.MkdirTemp(base, "orbit-build-")
	if err != nil {
		return nil, fmt.Errorf("create build workspace: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(root) }
	ra := &repoAccess{url: url, token: token, repoDir: filepath.Join(root, "src"), cleanup: cleanup}
	if token != "" {
		askpass := filepath.Join(root, "askpass.sh")
		script := "#!/bin/sh\ncase \"$1\" in *Username*) echo x-access-token ;; *) echo \"$ORBIT_GIT_TOKEN\" ;; esac\n"
		if werr := os.WriteFile(askpass, []byte(script), 0700); werr != nil {
			cleanup()
			return nil, fmt.Errorf("create git credential helper: %w", werr)
		}
		ra.askpass = askpass
	}
	return ra, nil
}

func (s *Service) resolveSource(ctx context.Context, dep deployments.Deployment) error {
	ra, err := s.prepareRepo(ctx, dep)
	if err != nil {
		return err
	}
	defer ra.cleanup()
	branch := strings.TrimSpace(dep.Branch)
	if branch == "" {
		branch = "main"
	}
	commit := strings.ToLower(strings.TrimSpace(dep.CommitSHA))
	if commit == "" {
		commit, err = s.lsRemote(ctx, ra, branch)
		if err != nil {
			return err
		}
	}
	if !commitRe.MatchString(commit) {
		return errors.New("resolved commit is not a 40-character hex SHA")
	}
	_ = s.svc.AppendLog(ctx, dep.ID, "system", "source resolved: "+branch+"@"+commit[:12])
	msg := branch + "@" + commit[:12]
	if err := s.svc.RecordSourceResolution(ctx, dep.ID, commit, branch, msg); err != nil {
		if errors.Is(err, deployments.ErrStateChanged) {
			return nil
		}
		return err
	}
	ok, err := s.svc.Transition(ctx, dep.ID, deployments.StatusFetchingSource, deployments.StatusBuilding, "resolved commit "+commit[:12], s.worker)
	if err != nil {
		return err
	}
	_ = ok
	return nil
}

func (s *Service) resolveCommit(ctx context.Context, dep deployments.Deployment) (string, error) {
	commit := strings.ToLower(strings.TrimSpace(dep.CommitSHA))
	if commitRe.MatchString(commit) {
		return commit, nil
	}
	ra, err := s.prepareRepo(ctx, dep)
	if err != nil {
		return "", err
	}
	defer ra.cleanup()
	branch := dep.Branch
	if branch == "" {
		branch = "main"
	}
	return s.lsRemote(ctx, ra, branch)
}

func (s *Service) gitEnv(ra *repoAccess) []string {
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if ra != nil && ra.askpass != "" {
		env = append(env, "GIT_ASKPASS="+ra.askpass, "ORBIT_GIT_TOKEN="+ra.token)
	}
	return env
}

func (s *Service) lsRemote(ctx context.Context, ra *repoAccess, branch string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, s.cfg.GitBinary, "ls-remote", ra.url, "refs/heads/"+branch)
	cmd.Env = s.gitEnv(ra)
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git ls-remote failed: %s", cleanToolError(err, errBuf.String()))
	}
	fields := strings.Fields(out.String())
	if len(fields) == 0 || !commitRe.MatchString(strings.ToLower(fields[0])) {
		return "", errors.New("branch was not found in the repository")
	}
	return strings.ToLower(fields[0]), nil
}

func (s *Service) checkout(ctx context.Context, ra *repoAccess, commit, branch string) error {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.FetchTimeout)
	defer cancel()
	run := func(args ...string) error {
		cmd := exec.CommandContext(cctx, s.cfg.GitBinary, args...)
		cmd.Env = s.gitEnv(ra)
		var b bytes.Buffer
		cmd.Stdout, cmd.Stderr = &b, &b
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git %s failed: %s", args[0], cleanToolError(err, b.String()))
		}
		return nil
	}
	if err := run("init", "-q", ra.repoDir); err != nil {
		return err
	}
	if err := run("-C", ra.repoDir, "remote", "add", "origin", ra.url); err != nil {
		return err
	}
	if err := run("-C", ra.repoDir, "fetch", "--depth", "1", "origin", commit); err != nil {
		if ferr := run("-C", ra.repoDir, "fetch", "origin"); ferr != nil {
			return ferr
		}
	}
	if err := run("-C", ra.repoDir, "checkout", "-q", "--detach", commit); err != nil {
		return err
	}
	return nil
}

func (s *Service) buildConfig(dep deployments.Deployment) (applications.BuildConfig, applications.RuntimeConfig, error) {
	bc, rc := applications.BuildConfig{}, applications.RuntimeConfig{}
	if len(dep.BuildConfiguration) > 0 {
		if err := json.Unmarshal(dep.BuildConfiguration, &bc); err != nil {
			return bc, rc, errors.New("build_configuration snapshot is malformed")
		}
	}
	if len(dep.RuntimeConfiguration) > 0 {
		if err := json.Unmarshal(dep.RuntimeConfiguration, &rc); err != nil {
			return bc, rc, errors.New("runtime_configuration snapshot is malformed")
		}
	}
	bc.Normalize()
	rc.Normalize()
	if err := bc.Validate(); err != nil {
		return bc, rc, errors.New("build configuration is invalid")
	}
	if err := rc.Validate(); err != nil {
		return bc, rc, errors.New("runtime configuration is invalid")
	}
	return bc, rc, nil
}

func (s *Service) buildImage(ctx context.Context, dep deployments.Deployment) error {
	commit, err := s.resolveCommit(ctx, dep)
	if err != nil {
		return err
	}
	if !commitRe.MatchString(commit) {
		return errors.New("commit SHA is invalid")
	}
	bc, _, err := s.buildConfig(dep)
	if err != nil {
		return err
	}
	ra, err := s.prepareRepo(ctx, dep)
	if err != nil {
		return err
	}
	defer ra.cleanup()
	if err := s.checkout(ctx, ra, commit, dep.Branch); err != nil {
		return err
	}
	repo := naming.ImageRepository(s.cfg.ImagePrefix, dep.ApplicationID)
	tag := naming.ImageTag(dep.ApplicationID, commit)
	ref := repo + ":" + tag
	_ = s.svc.AppendLog(ctx, dep.ID, "build", "building image "+ref)
	bctx, cancel := context.WithTimeout(ctx, s.cfg.BuildTimeout)
	defer cancel()
	args := []string{"build", "-t", ref, "-f", filepath.Join(ra.repoDir, bc.Dockerfile), filepath.Join(ra.repoDir, bc.Context)}
	if err := s.runLogged(bctx, dep.ID, "build", nil, ra.repoDir, s.cfg.DockerBinary, args...); err != nil {
		if bctx.Err() == context.DeadlineExceeded {
			return errors.New("image build timed out")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if s.metrics != nil {
		s.metrics.Builds.WithLabelValues("succeeded").Inc()
	}
	return nil
}

func (s *Service) pushImage(ctx context.Context, dep deployments.Deployment) error {
	commit, err := s.resolveCommit(ctx, dep)
	if err != nil {
		return err
	}
	repo := naming.ImageRepository(s.cfg.ImagePrefix, dep.ApplicationID)
	ref := repo + ":" + naming.ImageTag(dep.ApplicationID, commit)
	pctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	if err := s.runLogged(pctx, dep.ID, "build", nil, "", s.cfg.DockerBinary, "push", ref); err != nil {
		if pctx.Err() == context.DeadlineExceeded {
			return errors.New("image push timed out")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	inspectCtx, icancel := context.WithTimeout(ctx, 30*time.Second)
	defer icancel()
	cmd := exec.CommandContext(inspectCtx, s.cfg.DockerBinary, "image", "inspect", "--format", "{{range .RepoDigests}}{{println .}}{{end}}", ref)
	var out, errBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("inspecting pushed image failed: %s", cleanToolError(err, errBuf.String()))
	}
	digest := ""
	for _, line := range strings.Split(out.String(), "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, "@"); i >= 0 {
			if d := line[i+1:]; digestOutRe.MatchString(d) {
				digest = d
				break
			}
		}
	}
	if digest == "" {
		return errors.New("registry did not report an immutable digest for the pushed image")
	}
	if err := s.svc.RecordImage(ctx, dep.ID, repo, digest); err != nil {
		if errors.Is(err, deployments.ErrStateChanged) {
			return nil
		}
		return err
	}
	_ = s.svc.AppendLog(ctx, dep.ID, "build", "pushed "+repo+"@"+digest)
	return nil
}

func (s *Service) runLogged(ctx context.Context, depID uuid.UUID, stream string, extraEnv []string, dir, binary string, args ...string) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), extraEnv...)
	cmd.Env = append(cmd.Env, "DOCKER_BUILDKIT=1")
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	var tail bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			if tail.Len() < 4000 {
				tail.WriteString(line + "\n")
			}
			if len(line) > 2000 {
				line = line[:2000]
			}
			logCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = s.svc.AppendLog(logCtx, depID, stream, line)
			cancel()
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	start := time.Now()
	err := cmd.Start()
	if err != nil {
		_ = pw.Close()
		<-done
		return fmt.Errorf("could not start %s: %w", filepath.Base(binary), err)
	}
	waitErr := cmd.Wait()
	_ = pw.Close()
	<-done
	if stream == "build" && strings.HasSuffix(binary, "docker") {
		if s.metrics != nil {
			s.metrics.BuildDuration.Observe(time.Since(start).Seconds())
		}
	}
	if waitErr != nil {
		return fmt.Errorf("%s failed: %s", filepath.Base(binary), cleanToolError(waitErr, tail.String()))
	}
	return nil
}

func (s *Service) applyRequest(ctx context.Context, dep deployments.Deployment) (agent.ApplicationRef, agent.RuntimeSpec, string, error) {
	return BuildApplyRequest(ctx, s.cfg, s.svc, dep)
}

// BuildApplyRequest derives the validated gRPC apply request and ingress host
// from a deployment's immutable snapshots. It never logs or returns secrets.
func BuildApplyRequest(ctx context.Context, cfg *config.Config, svc *deployments.Service, dep deployments.Deployment) (agent.ApplicationRef, agent.RuntimeSpec, string, error) {
	dc, err := svc.DeploymentContext(ctx, dep.ID)
	if err != nil {
		return agent.ApplicationRef{}, agent.RuntimeSpec{}, "", err
	}
	rc := applications.RuntimeConfig{}
	if len(dep.RuntimeConfiguration) > 0 {
		if err := json.Unmarshal(dep.RuntimeConfiguration, &rc); err != nil {
			return agent.ApplicationRef{}, agent.RuntimeSpec{}, "", errors.New("runtime_configuration snapshot is malformed")
		}
	}
	rc.Normalize()
	if err := rc.Validate(); err != nil {
		return agent.ApplicationRef{}, agent.RuntimeSpec{}, "", errors.New("runtime configuration is invalid")
	}
	snap, err := svc.ResolveSnapshot(dep)
	if err != nil {
		return agent.ApplicationRef{}, agent.RuntimeSpec{}, "", err
	}
	ref := agent.ApplicationRef{
		OrganizationID: dc.OrganizationID, ProjectID: dc.ProjectID, EnvironmentID: dc.EnvironmentID,
		ApplicationID: dc.ApplicationID, ApplicationSlug: dc.ApplicationSlug, EnvironmentSlug: dc.EnvironmentSlug,
	}
	digest := dep.ImageDigest
	if digest == "" {
		return ref, agent.RuntimeSpec{}, "", errors.New("deployment has no immutable image digest")
	}
	host := naming.IngressHost(cfg.BaseDomain, dc.ApplicationSlug, dc.EnvironmentSlug, dc.ApplicationID)
	spec := agent.RuntimeSpec{
		ImageRef: dep.ImageRef, ImageDigest: digest, Port: rc.Port, Replicas: rc.Replicas,
		CPURequest: rc.CPURequest, CPULimit: rc.CPULimit, MemoryRequest: rc.MemoryRequest, MemoryLimit: rc.MemoryLimit,
		ReadinessPath: rc.ReadinessPath, LivenessPath: rc.LivenessPath, StartupPath: rc.StartupPath,
		StartupFailureThreshold: rc.StartupFailureThreshold, StartupPeriodSeconds: rc.StartupPeriodSeconds,
		Variables: snap.Variables, Secrets: snap.Secrets, ReleaseID: dep.ID.String(),
	}
	return ref, spec, host, nil
}

func desiredStateJSON(dep deployments.Deployment, spec agent.RuntimeSpec, host string) json.RawMessage {
	m := map[string]any{
		"image_ref": spec.ImageRef, "image_digest": spec.ImageDigest, "port": spec.Port, "replicas": spec.Replicas,
		"cpu_request": spec.CPURequest, "cpu_limit": spec.CPULimit, "memory_request": spec.MemoryRequest, "memory_limit": spec.MemoryLimit,
		"readiness_path": spec.ReadinessPath, "liveness_path": spec.LivenessPath, "startup_path": spec.StartupPath,
		"startup_failure_threshold": spec.StartupFailureThreshold, "startup_period_seconds": spec.StartupPeriodSeconds,
		"ingress_host": host, "release_id": spec.ReleaseID, "environment_id": dep.EnvironmentID.String(),
	}
	raw, _ := json.Marshal(m)
	return raw
}

func (s *Service) applyRuntime(ctx context.Context, dep deployments.Deployment) error {
	ref, spec, host, err := s.applyRequest(ctx, dep)
	if err != nil {
		return err
	}
	acall, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	resp, err := s.agent.ApplyDeployment(acall, agent.ApplyRequest{OperationID: "deploy-" + dep.ID.String(), App: ref, Spec: spec, IngressHost: host, IngressClass: s.cfg.IngressClass})
	if err != nil {
		return fmt.Errorf("runtime agent rejected deployment: %w", err)
	}
	if !resp.Applied {
		return errors.New("runtime agent did not apply the deployment")
	}
	if err := s.svc.RecordDesiredState(ctx, dep.ID, desiredStateJSON(dep, spec, host), resp.IngressURL); err != nil {
		if errors.Is(err, deployments.ErrStateChanged) {
			return nil
		}
		return err
	}
	_ = s.svc.AppendLog(ctx, dep.ID, "deploy", "runtime applied in namespace "+resp.Namespace)
	return nil
}

type waitOutcome int

const (
	waitContinue waitOutcome = iota
	waitReady
	waitFailed
	waitCancelled
)

func (s *Service) waitReadiness(ctx context.Context, dep deployments.Deployment) (waitOutcome, error) {
	ref, _, host, err := s.applyRequest(ctx, dep)
	if err != nil {
		return waitFailed, nil
	}
	_ = host
	poll := s.cfg.ReadinessPoll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	deadline := time.Now().Add(s.cfg.ReadinessTimeout)
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if ctx.Err() != nil {
			return waitContinue, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return waitContinue, ctx.Err()
		case <-t.C:
		}
		if cancellable, _ := s.svc.CancelRequested(ctx, dep.ID); cancellable {
			ok, err := s.svc.Transition(ctx, dep.ID, deployments.StatusWaitingForReadiness, deployments.StatusCancelling, "cancellation requested", s.worker)
			if err != nil {
				return waitContinue, err
			}
			if ok {
				if _, err := s.svc.FinalizeCancel(ctx, dep.ID, s.worker); err != nil {
					return waitContinue, err
				}
			}
			return waitCancelled, nil
		}
		if time.Now().After(deadline) {
			_, _ = s.svc.CompleteFailure(ctx, dep.ID, s.worker, "READINESS_TIMEOUT", "workload did not become ready before the readiness deadline")
			return waitFailed, nil
		}
		_ = s.svc.Heartbeat(ctx, dep.ID, s.worker)
		qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		st, err := s.agent.GetDeploymentStatus(qctx, ref)
		cancel()
		if err != nil {
			s.logger.Warn("readiness status poll failed", "deployment_id", dep.ID, "error", err.Error())
			continue
		}
		observed := st.ObservedState
		if len(observed) == 0 {
			observed, _ = json.Marshal(map[string]any{"ready": st.Ready, "failed": st.Failed, "available_replicas": st.AvailableReplicas, "desired_replicas": st.DesiredReplicas, "message": st.Message})
		}
		if err := s.svc.RecordObserved(ctx, dep.ID, observed, st.Message); err != nil {
			if errors.Is(err, deployments.ErrStateChanged) {
				cur, gerr := s.svc.GetRecord(ctx, dep.ID)
				if gerr == nil && cur.Status.Settled() {
					return waitReady, nil
				}
				return waitContinue, nil
			}
			return waitContinue, err
		}
		if st.Exists && st.Failed {
			_, _ = s.svc.CompleteFailure(ctx, dep.ID, s.worker, "READINESS_FAILED", "workload rollout failed: "+st.Message)
			return waitFailed, nil
		}
		if st.Exists && st.Ready {
			if _, err := s.svc.CompleteSuccess(ctx, dep.ID, s.worker, observed, st.IngressURL); err != nil {
				if errors.Is(err, deployments.ErrStateChanged) {
					continue
				}
				return waitContinue, err
			}
			if s.metrics != nil {
				s.metrics.Deployments.WithLabelValues("completed").Inc()
			}
			_ = s.svc.AppendLog(ctx, dep.ID, "deploy", "workload is ready")
			return waitReady, nil
		}
	}
}

func cleanToolError(err error, output string) string {
	msg := strings.TrimSpace(output)
	if len(msg) > 400 {
		msg = msg[len(msg)-400:]
	}
	msg = strings.ReplaceAll(msg, "\r", "")
	if msg == "" {
		return err.Error()
	}
	lines := strings.Split(msg, "\n")
	if len(lines) > 6 {
		msg = strings.Join(lines[len(lines)-6:], "; ")
	}
	return msg
}
