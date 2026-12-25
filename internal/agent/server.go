package agent

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	agentv1 "github.com/orbit-platform/orbit/gen/agent/v1"
	"github.com/orbit-platform/orbit/internal/platform/observability"
)

func agentError(err error) error {
	if err == nil {
		return nil
	}
	var se *statusError
	if errors.As(err, &se) {
		msg := se.Error()
		switch {
		case strings.Contains(msg, "forbidden"), strings.Contains(msg, "ownership"), strings.Contains(msg, "not managed"), strings.Contains(msg, "does not belong"):
			return status.Error(codes.PermissionDenied, msg)
		case strings.Contains(msg, "not found"):
			return status.Error(codes.NotFound, msg)
		case strings.Contains(msg, "required"), strings.Contains(msg, "must be"), strings.Contains(msg, "invalid"), strings.Contains(msg, "between"), strings.Contains(msg, "rejected"):
			return status.Error(codes.InvalidArgument, msg)
		default:
			return status.Error(codes.FailedPrecondition, msg)
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "agent operation timed out")
	}
	return status.Error(codes.Internal, "agent operation failed")
}

// Server implements orbit.agent.v1.DeploymentAgent on top of a Runtime.
type Server struct {
	agentv1.UnimplementedDeploymentAgentServer
	rt     Runtime
	logger *slog.Logger
}

func NewServer(rt Runtime, logger *slog.Logger) *Server { return &Server{rt: rt, logger: logger} }

func fromProtoApp(a *agentv1.ApplicationRef) (ApplicationRef, error) {
	if a == nil {
		return ApplicationRef{}, errors.New("application reference is required")
	}
	out := ApplicationRef{ApplicationSlug: a.ApplicationSlug, EnvironmentSlug: a.EnvironmentSlug}
	ids := []struct {
		name string
		raw  string
		dst  *uuid.UUID
	}{
		{"organization_id", a.OrganizationId, &out.OrganizationID},
		{"project_id", a.ProjectId, &out.ProjectID},
		{"environment_id", a.EnvironmentId, &out.EnvironmentID},
		{"application_id", a.ApplicationId, &out.ApplicationID},
	}
	for _, it := range ids {
		if err := it.dst.UnmarshalText([]byte(it.raw)); err != nil {
			return ApplicationRef{}, errors.New(it.name + " must be a UUID")
		}
	}
	return out, nil
}

func fromProtoSpec(s *agentv1.RuntimeSpec) (RuntimeSpec, error) {
	if s == nil {
		return RuntimeSpec{}, errors.New("spec is required")
	}
	return RuntimeSpec{ImageDigest: s.ImageDigest, ImageRef: s.ImageRef, Port: int(s.Port), Replicas: int(s.Replicas),
		CPURequest: s.CpuRequest, CPULimit: s.CpuLimit, MemoryRequest: s.MemoryRequest, MemoryLimit: s.MemoryLimit,
		ReadinessPath: s.ReadinessPath, LivenessPath: s.LivenessPath, StartupPath: s.StartupPath,
		StartupFailureThreshold: int(s.StartupFailureThreshold), StartupPeriodSeconds: int(s.StartupPeriodSeconds),
		Variables: s.Variables, Secrets: s.Secrets, ReleaseID: s.ReleaseId}, nil
}

func (s *Server) apply(ctx context.Context, opID string, app *agentv1.ApplicationRef, spec *agentv1.RuntimeSpec, host, class string) (*agentv1.ApplyDeploymentResponse, error) {
	ref, err := fromProtoApp(app)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	sp, err := fromProtoSpec(spec)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	req := ApplyRequest{OperationID: opID, App: ref, Spec: sp, IngressHost: host, IngressClass: class}
	if err := ValidateApplyRequest(req); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	resp, err := s.rt.ApplyDeployment(ctx, req)
	if err != nil {
		return nil, agentError(err)
	}
	return &agentv1.ApplyDeploymentResponse{Applied: resp.Applied, Namespace: resp.Namespace, WorkloadName: resp.WorkloadName, IngressUrl: resp.IngressURL, Message: resp.Message}, nil
}

func (s *Server) ApplyDeployment(ctx context.Context, req *agentv1.ApplyDeploymentRequest) (*agentv1.ApplyDeploymentResponse, error) {
	return s.apply(ctx, req.OperationId, req.App, req.Spec, req.IngressHost, req.IngressClass)
}

// RollbackDeployment re-applies the supplied immutable runtime spec; the
// previous release image is already resolved by the control plane.
func (s *Server) RollbackDeployment(ctx context.Context, req *agentv1.RollbackDeploymentRequest) (*agentv1.ApplyDeploymentResponse, error) {
	op := req.OperationId
	if op == "" {
		op = "rollback"
	}
	return s.apply(ctx, op, req.App, req.Spec, req.IngressHost, req.IngressClass)
}

func (s *Server) GetDeploymentStatus(ctx context.Context, req *agentv1.GetDeploymentStatusRequest) (*agentv1.GetDeploymentStatusResponse, error) {
	app, err := fromProtoApp(req.App)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	st, err := s.rt.GetDeploymentStatus(ctx, app)
	if err != nil {
		return nil, agentError(err)
	}
	resp := &agentv1.GetDeploymentStatusResponse{Exists: st.Exists, Ready: st.Ready, Failed: st.Failed,
		DesiredReplicas: int32(st.DesiredReplicas), SpecReplicas: int32(st.SpecReplicas), ObservedReplicas: int32(st.ObservedReplicas),
		ReadyReplicas: int32(st.ReadyReplicas), AvailableReplicas: int32(st.AvailableReplicas), UpdatedReplicas: int32(st.UpdatedReplicas),
		Message: st.Message, Conditions: st.Conditions, IngressUrl: st.IngressURL, Namespace: st.Namespace, WorkloadName: st.WorkloadName,
		MetricsAvailable: st.MetricsAvailable, MetricsMessage: st.MetricsMessage, CpuMillicores: st.CPUMillicores, MemoryBytes: st.MemoryBytes,
		ObservedAtUnix: st.ObservedAt.Unix(), ObservedState: st.ObservedState}
	for _, p := range st.Pods {
		resp.Pods = append(resp.Pods, &agentv1.PodStatus{Name: p.Name, Phase: p.Phase, Ready: p.Ready, Restarts: int32(p.Restarts),
			MetricsAvailable: p.MetricsAvailable, CpuMillicores: p.CPUMillicores, MemoryBytes: p.MemoryBytes})
	}
	return resp, nil
}

func (s *Server) ScaleDeployment(ctx context.Context, req *agentv1.ScaleDeploymentRequest) (*agentv1.ScaleDeploymentResponse, error) {
	app, err := fromProtoApp(req.App)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if req.Replicas < 0 || req.Replicas > 50 {
		return nil, status.Error(codes.InvalidArgument, "replicas must be between 0 and 50")
	}
	if req.OperationId == "" {
		return nil, status.Error(codes.InvalidArgument, "operation_id is required")
	}
	if err := s.rt.ScaleDeployment(ctx, app, int(req.Replicas)); err != nil {
		return nil, agentError(err)
	}
	return &agentv1.ScaleDeploymentResponse{Scaled: true, Replicas: req.Replicas, Message: "replicas updated"}, nil
}

func (s *Server) DeleteApplication(ctx context.Context, req *agentv1.DeleteApplicationRequest) (*agentv1.DeleteApplicationResponse, error) {
	app, err := fromProtoApp(req.App)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := s.rt.DeleteApplication(ctx, app); err != nil {
		return nil, agentError(err)
	}
	return &agentv1.DeleteApplicationResponse{Deleted: true, Message: "application resources removed"}, nil
}

// StreamDeploymentEvents polls the observed runtime state and streams a
// snapshot followed by changes; every event reflects real Kubernetes status.
func (s *Server) StreamDeploymentEvents(req *agentv1.StreamDeploymentEventsRequest, ss grpc.ServerStreamingServer[agentv1.DeploymentEvent]) error {
	app, err := fromProtoApp(req.App)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	interval := int(req.IntervalSeconds)
	if interval <= 0 {
		interval = 2
	}
	if interval > 30 {
		interval = 30
	}
	ctx := ss.Context()
	st, err := s.rt.GetDeploymentStatus(ctx, app)
	if err != nil {
		return agentError(err)
	}
	last := ""
	send := func(typ string, st DeploymentStatus) error {
		return ss.Send(&agentv1.DeploymentEvent{Type: typ, Ready: st.Ready, Failed: st.Failed, SpecReplicas: int32(st.SpecReplicas),
			AvailableReplicas: int32(st.AvailableReplicas), ReadyReplicas: int32(st.ReadyReplicas), Message: st.Message,
			OccurredAtUnix: st.ObservedAt.Unix(), ObservedState: st.ObservedState})
	}
	if err := send("snapshot", st); err != nil {
		return err
	}
	last = string(st.ObservedState)
	t := time.NewTicker(time.Duration(interval) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			cur, err := s.rt.GetDeploymentStatus(ctx, app)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				continue
			}
			if string(cur.ObservedState) != last {
				last = string(cur.ObservedState)
				if err := send("changed", cur); err != nil {
					return err
				}
			}
		}
	}
}

func (s *Server) GetApplicationLogs(req *agentv1.GetApplicationLogsRequest, ss grpc.ServerStreamingServer[agentv1.LogChunk]) error {
	app, err := fromProtoApp(req.App)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	tail := int(req.TailLines)
	if tail <= 0 || tail > 2000 {
		tail = 100
	}
	if req.SinceUnixSeconds < 0 {
		return status.Error(codes.InvalidArgument, "since_unix_seconds must not be negative")
	}
	lr := LogRequest{App: app, TailLines: tail, SinceSeconds: req.SinceUnixSeconds, PodName: req.PodName, Follow: req.Follow && req.PodName != ""}
	if err := s.rt.StreamLogs(ss.Context(), lr, func(c LogChunk) error {
		return ss.Send(&agentv1.LogChunk{PodName: c.PodName, Message: c.Message, TimestampUnixNanos: c.TimestampNanos})
	}); err != nil {
		return agentError(err)
	}
	return nil
}

// ServerOptions configures the gRPC listener and authentication.
type ServerOptions struct {
	ListenAddr string
	Token      string
	TLSCert    string
	TLSKey     string
	TLSCA      string
	AllowNoTLS bool
	Logger     *slog.Logger
	Metrics    *observability.Metrics
}

// Start runs the authenticated gRPC server until ctx is cancelled, then
// gracefully stops. Production requires TLS and a bearer token.
func Start(ctx context.Context, rt Runtime, opts ServerOptions) error {
	if rt == nil {
		return errors.New("agent runtime is required")
	}
	if opts.Token == "" {
		return errors.New("agent token is required")
	}
	if opts.ListenAddr == "" {
		return errors.New("agent listen address is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var serverOpts []grpc.ServerOption
	if opts.TLSCert != "" || opts.TLSKey != "" {
		if opts.TLSCert == "" || opts.TLSKey == "" {
			return errors.New("both agent TLS certificate and key are required")
		}
		cert, err := tls.LoadX509KeyPair(opts.TLSCert, opts.TLSKey)
		if err != nil {
			return errors.New("load agent TLS key pair: " + err.Error())
		}
		creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}})
		serverOpts = append(serverOpts, grpc.Creds(creds))
	} else if !opts.AllowNoTLS {
		return errors.New("agent TLS certificate and key are required (plaintext is a development-only option)")
	} else {
		logger.Warn("orbit-agent gRPC listening without TLS (development only)")
	}
	tokenHash := sha256.Sum256([]byte(opts.Token))
	auth := func(ctx context.Context) error {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return status.Error(codes.Unauthenticated, "missing metadata")
		}
		vals := md.Get("authorization")
		if len(vals) == 0 || !strings.HasPrefix(vals[0], "Bearer ") {
			return status.Error(codes.Unauthenticated, "bearer token required")
		}
		got := sha256.Sum256([]byte(strings.TrimPrefix(vals[0], "Bearer ")))
		if subtle.ConstantTimeCompare(got[:], tokenHash[:]) != 1 {
			return status.Error(codes.Unauthenticated, "invalid credentials")
		}
		return nil
	}
	unary := grpc.ChainUnaryInterceptor(
		func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
			if err := auth(ctx); err != nil {
				return nil, err
			}
			start := time.Now()
			resp, err := handler(ctx, req)
			code := status.Code(err).String()
			if opts.Metrics != nil {
				opts.Metrics.GRPCRequests.WithLabelValues(info.FullMethod, code).Inc()
				opts.Metrics.GRPCDuration.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
			}
			logger.Info("agent rpc", "method", info.FullMethod, "code", code, "duration_ms", time.Since(start).Milliseconds())
			return resp, err
		})
	stream := grpc.ChainStreamInterceptor(
		func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
			if err := auth(ss.Context()); err != nil {
				return err
			}
			start := time.Now()
			err := handler(srv, ss)
			code := status.Code(err).String()
			if opts.Metrics != nil {
				opts.Metrics.GRPCRequests.WithLabelValues(info.FullMethod, code).Inc()
				opts.Metrics.GRPCDuration.WithLabelValues(info.FullMethod).Observe(time.Since(start).Seconds())
			}
			logger.Info("agent stream rpc", "method", info.FullMethod, "code", code, "duration_ms", time.Since(start).Milliseconds())
			return err
		})
	serverOpts = append(serverOpts, unary, stream)
	gs := grpc.NewServer(serverOpts...)
	agentv1.RegisterDeploymentAgentServer(gs, NewServer(rt, logger))
	lis, err := net.Listen("tcp", opts.ListenAddr)
	if err != nil {
		return errors.New("listen for agent gRPC: " + err.Error())
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- gs.Serve(lis) }()
	select {
	case err := <-serveErr:
		if err != nil {
			return errors.New("agent gRPC server stopped: " + err.Error())
		}
		return nil
	case <-ctx.Done():
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			gs.Stop()
		}
		return nil
	}
}
