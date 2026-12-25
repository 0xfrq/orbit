export type Role = "owner" | "admin" | "developer" | "viewer";

export interface User {
  id: string;
  email: string;
  display_name: string;
  created_at: string;
  updated_at: string;
}

export interface OrganizationRef {
  id: string;
  name: string;
  slug: string;
  role: Role;
}

export interface Profile extends User {
  organizations: OrganizationRef[];
}

export interface AuthResult {
  user: User;
  organization?: OrganizationRef;
  access_token: string;
  token_type: string;
  expires_in: number;
}

export interface Project {
  id: string;
  organization_id: string;
  name: string;
  slug: string;
  description: string;
  created_at: string;
  updated_at: string;
}

export interface Environment {
  id: string;
  project_id: string;
  name: string;
  slug: string;
  created_at: string;
}

export interface ProjectDetail extends Project {
  environments: Environment[];
}

export interface ListResponse<T> {
  items: T[];
  next_cursor?: string | null;
}

export interface Repository {
  id: string;
  organization_id: string;
  provider: string;
  repository: string;
  installation_id: string;
  default_branch: string;
  credential_configured: boolean;
  credential_hint: string;
  created_at: string;
  updated_at: string;
}

export interface RepositoryRef {
  id: string;
  provider: string;
  repository: string;
  default_branch: string;
  credential_configured: boolean;
}

export interface BuildConfig {
  strategy: string;
  dockerfile: string;
  context: string;
}

export interface RuntimeConfig {
  port: number;
  replicas: number;
  cpuRequest: string;
  cpuLimit: string;
  memoryRequest: string;
  memoryLimit: string;
  readinessPath: string;
  livenessPath: string;
  startupPath: string;
  startupFailureThreshold: number;
  startupPeriodSeconds: number;
}

export interface Application {
  id: string;
  project_id: string;
  name: string;
  slug: string;
  repository_id?: string | null;
  repository?: RepositoryRef;
  default_branch: string;
  build_configuration: BuildConfig;
  runtime_configuration: RuntimeConfig;
  created_at: string;
  updated_at: string;
}

export type DeploymentStatus =
  | "QUEUED" | "FETCHING_SOURCE" | "BUILDING" | "PUSHING_IMAGE" | "DEPLOYING"
  | "WAITING_FOR_READINESS" | "RUNNING" | "FAILED" | "CANCELLING" | "CANCELLED"
  | "ROLLING_BACK" | "ROLLED_BACK";

export interface Deployment {
  id: string;
  project_id: string;
  application_id: string;
  environment_id: string;
  release_number: number;
  kind: string;
  status: DeploymentStatus;
  status_reason: string;
  branch: string;
  commit_sha: string;
  commit_message: string;
  image_ref: string;
  image_digest: string;
  ingress_url: string;
  rollback_of?: string | null;
  supersedes_id?: string | null;
  started_at?: string | null;
  completed_at?: string | null;
  created_at: string;
  updated_at: string;
}

export interface DeploymentEvent {
  id: string;
  seq: number;
  event_type: string;
  message: string;
  metadata?: unknown;
  created_at: string;
}

export interface LogLine {
  id: number;
  stream: string;
  message: string;
  created_at: string;
}

export interface VariableEntry {
  name: string;
  kind: string;
  created_at: string;
  updated_at: string;
}

export interface LivePod {
  name?: string;
  phase?: string;
  ready?: boolean;
  restarts?: number;
}

export interface LiveStatus {
  exists?: boolean;
  ready?: boolean;
  failed?: boolean;
  spec_replicas?: number;
  desired_replicas?: number;
  observed_replicas?: number;
  ready_replicas?: number;
  available_replicas?: number;
  updated_replicas?: number;
  message?: string;
  conditions?: unknown;
  ingress_url?: string;
  namespace?: string;
  workload_name?: string;
  metrics_available?: boolean;
  metrics_message?: string;
  cpu_millicores?: number;
  memory_bytes?: number;
  pods?: LivePod[];
  observed_at?: string;
}

export interface RuntimeView {
  application_id: string;
  environment_id: string;
  current_deployment: Deployment | null;
  desired_replicas: number;
  runtime_status: Record<string, unknown>;
  runtime_updated_at?: string;
  live_status?: LiveStatus;
  live_error?: string;
}

export interface MetricSample {
  sampled_at: string;
  cpu_millicores: number;
  memory_bytes: number;
  ready_replicas: number;
  desired_replicas: number;
}

export interface MetricsResponse {
  application_id: string;
  environment_id: string;
  hours: number;
  metrics_available: boolean;
  message: string;
  samples: MetricSample[];
}
