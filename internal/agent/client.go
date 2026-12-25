package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	agentv1 "github.com/orbit-platform/orbit/gen/agent/v1"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// Client is the control plane's authenticated gRPC client for orbit-agent.
type Client struct {
	conn *grpc.ClientConn
	rpc  agentv1.DeploymentAgentClient
}

// DialClient connects to the configured agent. In production TLS and a token
// are mandatory; tokens are sent in per-call authorization metadata and never
// placed in URLs or logs.
func DialClient(cfg *config.Config, logger *slog.Logger, metrics *observability.Metrics) (*Client, error) {
	if strings.TrimSpace(cfg.AgentAddr) == "" {
		return nil, errors.New("ORBIT_AGENT_ADDR is required")
	}
	if cfg.AgentToken == "" {
		return nil, errors.New("ORBIT_AGENT_TOKEN is required")
	}
	prod := cfg.IsProduction()
	var creds credentials.TransportCredentials
	useTLS := cfg.AgentTLSCA != "" || cfg.AgentTLSCert != "" || cfg.AgentTLSKey != ""
	if prod {
		if cfg.AgentTLSCA == "" {
			return nil, errors.New("ORBIT_AGENT_TLS_CA is required in production")
		}
		if cfg.AgentTLSCert == "" || cfg.AgentTLSKey == "" {
			return nil, errors.New("ORBIT_AGENT_TLS_CERT and ORBIT_AGENT_TLS_KEY are required in production")
		}
		useTLS = true
	}
	if useTLS {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if host, _, err := net.SplitHostPort(cfg.AgentAddr); err == nil {
			tlsCfg.ServerName = host
		} else {
			tlsCfg.ServerName = cfg.AgentAddr
		}
		if cfg.AgentTLSCA != "" {
			pem, err := os.ReadFile(cfg.AgentTLSCA)
			if err != nil {
				return nil, fmt.Errorf("read agent CA: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("agent CA file contains no certificates")
			}
			tlsCfg.RootCAs = pool
		}
		if cfg.AgentTLSCert != "" || cfg.AgentTLSKey != "" {
			if cfg.AgentTLSCert == "" || cfg.AgentTLSKey == "" {
				return nil, errors.New("both agent client certificate and key are required for mTLS")
			}
			cert, err := tls.LoadX509KeyPair(cfg.AgentTLSCert, cfg.AgentTLSKey)
			if err != nil {
				return nil, fmt.Errorf("load agent client certificate: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		creds = credentials.NewTLS(tlsCfg)
	} else {
		if logger != nil {
			logger.Warn("connecting to orbit-agent without TLS (development only)", "addr", cfg.AgentAddr)
		}
		creds = insecure.NewCredentials()
	}

	unary := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.AgentToken)
		start := time.Now()
		err := invoker(ctx, method, req, reply, cc, opts...)
		if metrics != nil {
			metrics.GRPCRequests.WithLabelValues(method, status.Code(err).String()).Inc()
			metrics.GRPCDuration.WithLabelValues(method).Observe(time.Since(start).Seconds())
		}
		return err
	}
	stream := func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+cfg.AgentToken)
		cs, err := streamer(ctx, desc, cc, method, opts...)
		if metrics != nil {
			metrics.GRPCRequests.WithLabelValues(method, status.Code(err).String()).Inc()
		}
		return cs, err
	}
	conn, err := grpc.NewClient(cfg.AgentAddr,
		grpc.WithTransportCredentials(creds),
		grpc.WithChainUnaryInterceptor(unary),
		grpc.WithChainStreamInterceptor(stream),
	)
	if err != nil {
		return nil, fmt.Errorf("create agent client: %w", err)
	}
	return &Client{conn: conn, rpc: agentv1.NewDeploymentAgentClient(conn)}, nil
}

// Close closes the underlying gRPC connection.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func toProtoApp(a ApplicationRef) *agentv1.ApplicationRef {
	return &agentv1.ApplicationRef{
		OrganizationId: a.OrganizationID.String(), ProjectId: a.ProjectID.String(), EnvironmentId: a.EnvironmentID.String(),
		ApplicationId: a.ApplicationID.String(), ApplicationSlug: a.ApplicationSlug, EnvironmentSlug: a.EnvironmentSlug,
	}
}

func toProtoSpec(s RuntimeSpec) *agentv1.RuntimeSpec {
	return &agentv1.RuntimeSpec{
		ImageDigest: s.ImageDigest, ImageRef: s.ImageRef, Port: int32(s.Port), Replicas: int32(s.Replicas),
		CpuRequest: s.CPURequest, CpuLimit: s.CPULimit, MemoryRequest: s.MemoryRequest, MemoryLimit: s.MemoryLimit,
		ReadinessPath: s.ReadinessPath, LivenessPath: s.LivenessPath, StartupPath: s.StartupPath,
		StartupFailureThreshold: int32(s.StartupFailureThreshold), StartupPeriodSeconds: int32(s.StartupPeriodSeconds),
		Variables: s.Variables, Secrets: s.Secrets, ReleaseId: s.ReleaseID,
	}
}

// ApplyDeployment sends a full runtime revision to the agent (idempotent SSA).
func (c *Client) ApplyDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := c.rpc.ApplyDeployment(callCtx, &agentv1.ApplyDeploymentRequest{
		OperationId: req.OperationID, App: toProtoApp(req.App), Spec: toProtoSpec(req.Spec),
		IngressHost: req.IngressHost, IngressClass: req.IngressClass,
	})
	if err != nil {
		return ApplyResponse{}, rpcError(err)
	}
	return ApplyResponse{Applied: resp.Applied, Namespace: resp.Namespace, WorkloadName: resp.WorkloadName, IngressURL: resp.IngressUrl, Message: resp.Message}, nil
}

// RollbackDeployment asks the agent to re-apply a previous runtime revision.
func (c *Client) RollbackDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error) {
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, err := c.rpc.RollbackDeployment(callCtx, &agentv1.RollbackDeploymentRequest{
		OperationId: req.OperationID, App: toProtoApp(req.App), TargetDeploymentId: req.Spec.ReleaseID, Spec: toProtoSpec(req.Spec),
		IngressHost: req.IngressHost, IngressClass: req.IngressClass,
	})
	if err != nil {
		return ApplyResponse{}, rpcError(err)
	}
	return ApplyResponse{Applied: resp.Applied, Namespace: resp.Namespace, WorkloadName: resp.WorkloadName, IngressURL: resp.IngressUrl, Message: resp.Message}, nil
}

// GetDeploymentStatus returns observed workload status and current pod metrics.
func (c *Client) GetDeploymentStatus(ctx context.Context, app ApplicationRef) (DeploymentStatus, error) {
	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	resp, err := c.rpc.GetDeploymentStatus(callCtx, &agentv1.GetDeploymentStatusRequest{App: toProtoApp(app)})
	if err != nil {
		return DeploymentStatus{}, rpcError(err)
	}
	out := DeploymentStatus{
		Exists: resp.Exists, Ready: resp.Ready, Failed: resp.Failed, DesiredReplicas: int(resp.DesiredReplicas),
		SpecReplicas: int(resp.SpecReplicas), ObservedReplicas: int(resp.ObservedReplicas), ReadyReplicas: int(resp.ReadyReplicas),
		AvailableReplicas: int(resp.AvailableReplicas), UpdatedReplicas: int(resp.UpdatedReplicas), Message: resp.Message,
		Conditions: resp.Conditions, IngressURL: resp.IngressUrl, Namespace: resp.Namespace, WorkloadName: resp.WorkloadName,
		MetricsAvailable: resp.MetricsAvailable, MetricsMessage: resp.MetricsMessage, CPUMillicores: resp.CpuMillicores,
		MemoryBytes: resp.MemoryBytes, ObservedAt: time.Unix(resp.ObservedAtUnix, 0).UTC(), ObservedState: resp.ObservedState,
	}
	for _, p := range resp.Pods {
		out.Pods = append(out.Pods, PodStatus{Name: p.Name, Phase: p.Phase, Ready: p.Ready, Restarts: int(p.Restarts),
			MetricsAvailable: p.MetricsAvailable, CPUMillicores: p.CpuMillicores, MemoryBytes: p.MemoryBytes})
	}
	return out, nil
}

// ScaleDeployment changes the deployment's desired replica count.
func (c *Client) ScaleDeployment(ctx context.Context, app ApplicationRef, replicas int) error {
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := c.rpc.ScaleDeployment(callCtx, &agentv1.ScaleDeploymentRequest{OperationId: "scale-" + app.ApplicationID.String(), App: toProtoApp(app), Replicas: int32(replicas)})
	return rpcError(err)
}

// DeleteApplication removes the application's runtime objects from its
// environment namespace. The namespace itself is retained.
func (c *Client) DeleteApplication(ctx context.Context, app ApplicationRef) error {
	callCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := c.rpc.DeleteApplication(callCtx, &agentv1.DeleteApplicationRequest{OperationId: "delete-" + app.ApplicationID.String(), App: toProtoApp(app)})
	return rpcError(err)
}

// EventStream yields observed runtime change events.
type EventStream interface {
	Recv() (Event, error)
	Close() error
}

type eventStream struct {
	cancel context.CancelFunc
	stream grpc.ServerStreamingClient[agentv1.DeploymentEvent]
}

func (s *eventStream) Recv() (Event, error) {
	ev, err := s.stream.Recv()
	if err != nil {
		return Event{}, err
	}
	return Event{Type: ev.Type, Ready: ev.Ready, Failed: ev.Failed, SpecReplicas: int(ev.SpecReplicas), AvailableReplicas: int(ev.AvailableReplicas),
		ReadyReplicas: int(ev.ReadyReplicas), Message: ev.Message, OccurredAt: time.Unix(ev.OccurredAtUnix, 0).UTC(), ObservedState: ev.ObservedState}, nil
}

func (s *eventStream) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

// StreamDeploymentEvents opens a server-streaming RPC of runtime events.
func (c *Client) StreamDeploymentEvents(ctx context.Context, app ApplicationRef, intervalSeconds int) (EventStream, error) {
	if intervalSeconds <= 0 {
		intervalSeconds = 2
	}
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := c.rpc.StreamDeploymentEvents(streamCtx, &agentv1.StreamDeploymentEventsRequest{App: toProtoApp(app), IntervalSeconds: int32(intervalSeconds)})
	if err != nil {
		cancel()
		return nil, rpcError(err)
	}
	return &eventStream{cancel: cancel, stream: stream}, nil
}

// LogStream yields runtime container log chunks.
type LogStream interface {
	Recv() (LogChunk, error)
	Close() error
}

type logStream struct {
	cancel context.CancelFunc
	stream grpc.ServerStreamingClient[agentv1.LogChunk]
}

func (s *logStream) Recv() (LogChunk, error) {
	chunk, err := s.stream.Recv()
	if err != nil {
		return LogChunk{}, err
	}
	return LogChunk{PodName: chunk.PodName, Message: chunk.Message, TimestampNanos: chunk.TimestampUnixNanos}, nil
}

func (s *logStream) Close() error {
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

// GetApplicationLogs opens a stream of container logs for the application's pods.
func (c *Client) GetApplicationLogs(ctx context.Context, req LogRequest) (LogStream, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	stream, err := c.rpc.GetApplicationLogs(streamCtx, &agentv1.GetApplicationLogsRequest{
		App: toProtoApp(req.App), TailLines: int32(req.TailLines), SinceUnixSeconds: req.SinceSeconds, PodName: req.PodName, Follow: req.Follow,
	})
	if err != nil {
		cancel()
		return nil, rpcError(err)
	}
	return &logStream{cancel: cancel, stream: stream}, nil
}

// rpcError converts gRPC errors into plain errors while preserving the code in
// the message, so callers can classify with status.Code or IsPermanentRPC.
func rpcError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	return fmt.Errorf("agent rpc: %w", err)
}

// IsPermanentRPC reports whether err is a non-retryable gRPC failure.
func IsPermanentRPC(err error) bool {
	if err == nil {
		return false
	}
	type grpcStatus interface{ GRPCStatus() *status.Status }
	var gs grpcStatus
	if errors.As(err, &gs) {
		switch gs.GRPCStatus().Code() {
		case codes.InvalidArgument, codes.PermissionDenied, codes.Unauthenticated, codes.FailedPrecondition, codes.NotFound, codes.Unimplemented:
			return true
		}
	}
	// rpcError wraps with %w so errors.As finds the status above; also try
	// direct substring-free classification when wrapped via fmt.Errorf chain.
	if st, ok := status.FromError(err); ok {
		switch st.Code() {
		case codes.InvalidArgument, codes.PermissionDenied, codes.Unauthenticated, codes.FailedPrecondition, codes.NotFound, codes.Unimplemented:
			return true
		}
	}
	return false
}
