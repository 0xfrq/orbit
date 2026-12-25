import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Activity, ArrowDownToLine, ArrowLeft, Boxes, CircleDot, FileTerminal, Gauge, RefreshCw, RotateCcw, ScrollText, Terminal, TriangleAlert, X } from "lucide-react";
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { Area, AreaChart, CartesianGrid, ResponsiveContainer, Tooltip, XAxis, YAxis } from "recharts";
import { Dialog } from "../components/Dialog";
import { Badge, Button, Card, CardContent, CardHeader, CardTitle, EmptyState, ErrorText, Input, Label, PageHeader, Select } from "../components/ui";
import { api, streamSSE } from "../lib/api";
import type { Application, Deployment, DeploymentEvent, DeploymentStatus, Environment, ListResponse, LiveStatus, LogLine, MetricSample, MetricsResponse, ProjectDetail, RuntimeView } from "../lib/types";
import { errorMessage, fmtBytes, fmtCPU, formatDate, shortId, timeAgo } from "../lib/utils";

const ACTIVE_STATUSES: DeploymentStatus[] = ["QUEUED", "FETCHING_SOURCE", "BUILDING", "PUSHING_IMAGE", "DEPLOYING", "WAITING_FOR_READINESS", "ROLLING_BACK", "CANCELLING"];
const statusTone: Record<string, "neutral" | "cyan" | "green" | "amber" | "rose" | "violet"> = {
  QUEUED: "neutral", FETCHING_SOURCE: "cyan", BUILDING: "cyan", PUSHING_IMAGE: "cyan", DEPLOYING: "violet",
  WAITING_FOR_READINESS: "violet", RUNNING: "green", FAILED: "rose", CANCELLING: "amber", CANCELLED: "neutral",
  ROLLING_BACK: "amber", ROLLED_BACK: "neutral",
};

function newKey() {
  if (typeof crypto !== "undefined" && "randomUUID" in crypto) return crypto.randomUUID();
  return "web-" + Date.now() + "-" + Math.random().toString(16).slice(2);
}

function StatusPill({ status }: { status: DeploymentStatus | string }) {
  return <Badge tone={statusTone[status] ?? "neutral"}>{status.replaceAll("_", " ")}</Badge>;
}

export default function ApplicationPage() {
  const { projectId = "", applicationId = "" } = useParams();
  const queryClient = useQueryClient();
  const [envId, setEnvId] = useState("");
  const [deployOpen, setDeployOpen] = useState(false);
  const [branch, setBranch] = useState("");
  const [commit, setCommit] = useState("");
  const [replicas, setReplicas] = useState(1);
  const [logDepId, setLogDepId] = useState<string | null>(null);
  const [runtimeLogsOpen, setRuntimeLogsOpen] = useState(false);
  const [actionError, setActionError] = useState<string | null>(null);

  const appQuery = useQuery({
    queryKey: ["application", applicationId],
    queryFn: () => api<Application>("/applications/" + applicationId),
    enabled: !!applicationId,
  });
  const projectQuery = useQuery({
    queryKey: ["project", projectId],
    queryFn: () => api<ProjectDetail>("/projects/" + projectId),
    enabled: !!projectId,
  });

  const envs: Environment[] = projectQuery.data?.environments ?? [];
  useEffect(() => {
    if (!envs.length) return;
    if (!envId || !envs.some((e) => e.id === envId)) {
      const prod = envs.find((e) => e.slug === "production") ?? envs[0];
      setEnvId(prod.id);
    }
  }, [envs, envId]);

  const app = appQuery.data;
  useEffect(() => { if (app && !branch) setBranch(app.default_branch || "main"); }, [app, branch]);

  const runtimeKey = ["runtime", applicationId, envId];
  const runtime = useQuery({
    queryKey: runtimeKey,
    queryFn: () => api<RuntimeView>("/applications/" + applicationId + "/runtime?environment_id=" + encodeURIComponent(envId)),
    enabled: !!applicationId && !!envId,
    refetchInterval: 5000,
  });

  useEffect(() => {
    if (runtime.data) setReplicas(runtime.data.desired_replicas);
  }, [runtime.data?.desired_replicas]);

  const metricsQuery = useQuery({
    queryKey: ["metrics", applicationId, envId],
    queryFn: () => api<MetricsResponse>("/applications/" + applicationId + "/runtime/metrics?environment_id=" + encodeURIComponent(envId) + "&hours=12"),
    enabled: !!applicationId && !!envId,
    refetchInterval: 15000,
  });

  const deploymentsKey = ["deployments", applicationId, envId];
  const deployments = useQuery({
    queryKey: deploymentsKey,
    queryFn: () => api<ListResponse<Deployment>>("/applications/" + applicationId + "/deployments?environment_id=" + encodeURIComponent(envId) + "&limit=50"),
    enabled: !!applicationId && !!envId,
    refetchInterval: (q) => {
      const rows = (q.state.data as ListResponse<Deployment> | undefined)?.items ?? [];
      return rows.some((d) => ACTIVE_STATUSES.includes(d.status)) ? 3000 : 12000;
    },
  });

  const invalidateAll = () => {
    queryClient.invalidateQueries({ queryKey: runtimeKey });
    queryClient.invalidateQueries({ queryKey: ["metrics", applicationId, envId] });
    queryClient.invalidateQueries({ queryKey: deploymentsKey });
  };

  const deploy = useMutation({
    mutationFn: () => api<Deployment>("/applications/" + applicationId + "/deployments", {
      method: "POST",
      headers: { "Idempotency-Key": newKey() },
      body: { environment_id: envId, branch: branch.trim() || undefined, commit_sha: commit.trim() || undefined },
    }),
    onSuccess: (d) => {
      setDeployOpen(false); setCommit(""); setActionError(null);
      invalidateAll();
      setLogDepId(d.id);
    },
    onError: (e) => setActionError(errorMessage(e)),
  });

  const rollback = useMutation({
    mutationFn: (targetId?: string) => api<Deployment>("/applications/" + applicationId + "/rollback", {
      method: "POST",
      headers: { "Idempotency-Key": newKey() },
      body: targetId ? { environment_id: envId, target_deployment_id: targetId } : { environment_id: envId },
    }),
    onSuccess: (d) => { setActionError(null); invalidateAll(); setLogDepId(d.id); },
    onError: (e) => setActionError(errorMessage(e)),
  });

  const cancel = useMutation({
    mutationFn: (depId: string) => api<Deployment>("/deployments/" + depId + "/cancel", { method: "POST", body: {} }),
    onSuccess: () => { setActionError(null); invalidateAll(); },
    onError: (e) => setActionError(errorMessage(e)),
  });

  const scale = useMutation({
    mutationFn: () => api<unknown>("/applications/" + applicationId + "/scale", {
      method: "POST",
      body: { environment_id: envId, replicas: Number(replicas) },
    }),
    onSuccess: () => { setActionError(null); invalidateAll(); },
    onError: (e) => setActionError(errorMessage(e)),
  });

  const restart = useMutation({
    mutationFn: () => api<unknown>("/applications/" + applicationId + "/restart", {
      method: "POST", body: { environment_id: envId },
    }),
    onSuccess: () => { setActionError(null); invalidateAll(); },
    onError: (e) => setActionError(errorMessage(e)),
  });

  const live: LiveStatus | undefined = runtime.data?.live_status;
  const depRows = deployments.data?.items ?? [];
  const current = runtime.data?.current_deployment ?? null;
  const samples: MetricSample[] = metricsQuery.data?.samples ?? [];
  const chartData = useMemo(() => samples.map((s) => ({
    time: new Date(s.sampled_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }),
    cpu: s.cpu_millicores,
    memory: Math.round((s.memory_bytes / (1024 * 1024)) * 10) / 10,
    ready: s.ready_replicas,
    desired: s.desired_replicas,
  })), [samples]);

  if (appQuery.isLoading || projectQuery.isLoading) return <p className="text-sm text-slate-400">Loading application…</p>;
  if (appQuery.error || !app) return <p className="text-sm text-rose-300">{errorMessage(appQuery.error)}</p>;

  const anyActive = depRows.some((d) => ACTIVE_STATUSES.includes(d.status));
  const rollbackCandidates = depRows.filter((d) => d.status === "RUNNING" && d.id !== current?.id);

  return (
    <div>
      <Link to={"/projects/" + projectId} className="mb-3 inline-flex min-h-11 items-center gap-1.5 rounded-lg px-2 -ml-2 text-xs text-slate-400 hover:text-slate-200"><ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" /> Back to {projectQuery.data?.name ?? "project"}</Link>
      <PageHeader
        title={app.name}
        description={"Application " + app.slug + " · repository " + (app.repository?.repository ?? "not connected") + " · default branch " + app.default_branch}
        actions={
          <>
            <Select aria-label="Environment" className="w-44" value={envId} onChange={(e) => setEnvId(e.target.value)}>
              {envs.map((e) => <option key={e.id} value={e.id}>{e.name}</option>)}
            </Select>
            <Button onClick={() => { setActionError(null); setDeployOpen(true); }} disabled={!envId}><ArrowDownToLine className="h-4 w-4" /> Deploy</Button>
          </>
        }
      />
      {actionError ? <div role="alert" className="mb-4 rounded-lg border border-rose-400/50 bg-rose-500/10 px-3 py-2 text-xs text-rose-200">{actionError}</div> : null}

      <div className="grid gap-4 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <CardTitle className="flex items-center gap-2"><Activity className="h-4 w-4 text-cyan-400" /> Runtime status</CardTitle>
              <span className="text-[11px] text-slate-400">refreshes every 5s{live?.observed_at ? " · observed " + formatDate(live.observed_at) : ""}</span>
            </div>
          </CardHeader>
          <CardContent>
            {runtime.isLoading ? <p className="text-xs text-slate-400">Reading runtime…</p> : null}
            {runtime.error ? <p className="text-xs text-rose-300">{errorMessage(runtime.error)}</p> : null}
            {!current && !runtime.isLoading ? (
              <EmptyState title="No running deployment" description="Deploy this application to this environment to see live runtime status." />
            ) : (
              <div className="space-y-4">
                <div className="flex flex-wrap items-center gap-2">
                  {current ? <StatusPill status={current.status} /> : null}
                  {current ? <span className="text-xs text-slate-400">release #{current.release_number} · {current.kind}</span> : null}
                  {live ? (
                    <>
                      <Badge tone={live.ready ? "green" : live.failed ? "rose" : "amber"}>{live.ready ? "ready" : live.failed ? "failed" : "progressing"}</Badge>
                      <Badge tone="neutral">{live.available_replicas ?? 0}/{live.desired_replicas ?? runtime.data?.desired_replicas ?? "?"} available</Badge>
                    </>
                  ) : null}
                </div>
                {runtime.data?.live_error ? (
                  <div className="flex items-start gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200"><TriangleAlert className="mt-0.5 h-3.5 w-3.5 shrink-0" /> {runtime.data.live_error}</div>
                ) : null}
                {live?.message ? <p className="text-xs text-slate-400">{live.message}</p> : null}
                {current?.ingress_url || live?.ingress_url ? (
                  <a href={current?.ingress_url || live?.ingress_url} target="_blank" rel="noreferrer" className="flex min-h-11 items-center truncate rounded-lg border border-slate-600 bg-slate-900 px-3 py-2 font-mono text-xs text-cyan-200 hover:border-cyan-300">{current?.ingress_url || live?.ingress_url}</a>
                ) : null}
                {live ? (
                  <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
                    <Metric label="CPU" value={live.metrics_available ? fmtCPU(live.cpu_millicores) : "unavailable"} />
                    <Metric label="Memory" value={live.metrics_available ? fmtBytes(live.memory_bytes) : "unavailable"} />
                    <Metric label="Desired replicas" value={String(runtime.data?.desired_replicas ?? "-")} />
                  </div>
                ) : null}
                {live?.pods && live.pods.length > 0 ? (
                  <div className="overflow-x-auto">
                    <table className="w-full text-left text-xs">
                      <thead className="text-slate-400">
                        <tr><th className="py-1.5 pr-3 font-medium">Pod</th><th className="py-1.5 pr-3 font-medium">Phase</th><th className="py-1.5 pr-3 font-medium">Ready</th><th className="py-1.5 font-medium">Restarts</th></tr>
                      </thead>
                      <tbody className="divide-y divide-slate-800/60 text-slate-300">
                        {live.pods.map((p) => (
                          <tr key={p.name}>
                            <td className="max-w-[260px] truncate py-1.5 pr-3 font-mono">{p.name}</td>
                            <td className="py-1.5 pr-3">{p.phase ?? "-"}</td>
                            <td className="py-1.5 pr-3">{p.ready ? "yes" : "no"}</td>
                            <td className="py-1.5">{p.restarts ?? 0}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                ) : null}
                <div className="flex flex-wrap items-end gap-2 border-t border-slate-800/60 pt-4">
                  <div>
                    <Label htmlFor="replicas">Replicas (0–50)</Label>
                    <Input id="replicas" type="number" min={0} max={50} className="w-24" value={replicas} onChange={(e) => setReplicas(Number(e.target.value))} />
                  </div>
                  <Button variant="secondary" onClick={() => scale.mutate()} disabled={scale.isPending || !current || !Number.isFinite(replicas) || replicas < 0 || replicas > 50}>
                    <Gauge className="h-4 w-4" /> {scale.isPending ? "Scaling…" : "Scale"}
                  </Button>
                  <Button variant="outline" onClick={() => { if (window.confirm("Rolling restart the running deployment?")) restart.mutate(); }} disabled={restart.isPending || !current}>
                    <RefreshCw className={"h-4 w-4 " + (restart.isPending ? "animate-spin" : "")} /> Restart
                  </Button>
                  <Button variant="ghost" onClick={() => setRuntimeLogsOpen(true)} disabled={!current}>
                    <Terminal className="h-4 w-4" /> Runtime logs
                  </Button>
                </div>
              </div>
            )}
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2"><FileTerminal className="h-4 w-4 text-cyan-400" /> Current deployment</CardTitle>
          </CardHeader>
          <CardContent className="space-y-3 text-xs">
            {current ? (
              <>
                <div className="flex items-center justify-between"><span className="text-slate-400">Release</span><span className="text-slate-200">#{current.release_number}</span></div>
                <div className="flex items-center justify-between"><span className="text-slate-400">Kind</span><span className="text-slate-200">{current.kind}</span></div>
                <div className="flex items-center justify-between gap-2"><span className="text-slate-400">Branch</span><span className="truncate font-mono text-slate-200">{current.branch || "-"}</span></div>
                <div className="flex items-center justify-between gap-2"><span className="text-slate-400">Commit</span><span className="font-mono text-slate-200">{shortId(current.commit_sha, 12)}</span></div>
                <div className="flex items-center justify-between gap-2"><span className="text-slate-400">Image</span><span className="truncate font-mono text-slate-300" title={current.image_ref}>{current.image_ref ? current.image_ref.split("/").pop() : "-"}</span></div>
                <div className="flex items-center justify-between gap-2"><span className="text-slate-400">Digest</span><span className="truncate font-mono text-slate-400" title={current.image_digest}>{current.image_digest ? shortId(current.image_digest.replace("sha256:", ""), 16) : "-"}</span></div>
                <div className="flex items-center justify-between"><span className="text-slate-400">Started</span><span className="text-slate-400">{formatDate(current.started_at ?? current.created_at)}</span></div>
                {current.status_reason ? <p className="rounded-md bg-slate-900/60 p-2 text-slate-400">{current.status_reason}</p> : null}
              </>
            ) : (
              <p className="text-slate-400">No active release in this environment.</p>
            )}
            {rollbackCandidates.length > 0 ? (
              <Button
                variant="outline" size="sm" className="w-full"
                onClick={() => { if (window.confirm("Roll back to " + (rollbackCandidates[0].release_number ? ("release #" + rollbackCandidates[0].release_number) : "the previous running release") + "?")) rollback.mutate(rollbackCandidates[0].id); }}
                disabled={rollback.isPending || anyActive}
              >
                <RotateCcw className="h-3.5 w-3.5" /> {rollback.isPending ? "Rolling back…" : "Roll back to #" + rollbackCandidates[0].release_number}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      </div>

      <Card className="mt-4">
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CardTitle className="flex items-center gap-2"><Activity className="h-4 w-4 text-cyan-400" /> Resource usage</CardTitle>
            <span className="text-[11px] text-slate-400">last 12h · sampled by the reconciler from Kubernetes metrics</span>
          </div>
        </CardHeader>
        <CardContent>
          {metricsQuery.isLoading ? (
            <p className="text-sm text-slate-400">Loading metrics samples…</p>
          ) : metricsQuery.error ? (
            <p className="text-sm text-rose-300" role="alert">{errorMessage(metricsQuery.error)}</p>
          ) : chartData.length > 0 ? (
            <div className="grid gap-6 lg:grid-cols-2">
              <div>
                <div className="mb-2 text-[11px] text-slate-400">CPU (millicores)</div>
                <div className="h-44">
                  <ResponsiveContainer width="100%" height="100%">
                    <AreaChart data={chartData} margin={{ top: 4, right: 8, left: -16, bottom: 0 }}>
                      <defs>
                        <linearGradient id="cpuFill" x1="0" y1="0" x2="0" y2="1">
                          <stop offset="0%" stopColor="#22d3ee" stopOpacity={0.35} />
                          <stop offset="100%" stopColor="#22d3ee" stopOpacity={0} />
                        </linearGradient>
                      </defs>
                      <CartesianGrid stroke="#1e293b" strokeDasharray="3 3" />
                      <XAxis dataKey="time" tick={{ fill: "#94a3b8", fontSize: 11 }} stroke="#1e293b" minTickGap={30} />
                      <YAxis tick={{ fill: "#94a3b8", fontSize: 11 }} stroke="#1e293b" />
                      <Tooltip contentStyle={{ background: "#0b1020", border: "1px solid #1e293b", borderRadius: 8, fontSize: 12 }} labelStyle={{ color: "#94a3b8" }} />
                      <Area type="monotone" dataKey="cpu" name="CPU (m)" stroke="#22d3ee" strokeWidth={2} fill="url(#cpuFill)" isAnimationActive={false} />
                    </AreaChart>
                  </ResponsiveContainer>
                </div>
              </div>
              <div>
                <div className="mb-2 text-[11px] text-slate-400">Memory (MiB)</div>
                <div className="h-44">
                  <ResponsiveContainer width="100%" height="100%">
                    <AreaChart data={chartData} margin={{ top: 4, right: 8, left: -16, bottom: 0 }}>
                      <defs>
                        <linearGradient id="memFill" x1="0" y1="0" x2="0" y2="1">
                          <stop offset="0%" stopColor="#a78bfa" stopOpacity={0.35} />
                          <stop offset="100%" stopColor="#a78bfa" stopOpacity={0} />
                        </linearGradient>
                      </defs>
                      <CartesianGrid stroke="#1e293b" strokeDasharray="3 3" />
                      <XAxis dataKey="time" tick={{ fill: "#94a3b8", fontSize: 11 }} stroke="#1e293b" minTickGap={30} />
                      <YAxis tick={{ fill: "#94a3b8", fontSize: 11 }} stroke="#1e293b" />
                      <Tooltip contentStyle={{ background: "#0b1020", border: "1px solid #1e293b", borderRadius: 8, fontSize: 12 }} labelStyle={{ color: "#94a3b8" }} />
                      <Area type="monotone" dataKey="memory" name="Memory (MiB)" stroke="#a78bfa" strokeWidth={2} fill="url(#memFill)" isAnimationActive={false} />
                    </AreaChart>
                  </ResponsiveContainer>
                </div>
              </div>
            </div>
          ) : (
            <div className="flex items-start gap-2 text-xs text-slate-400">
              <CircleDot className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span>{metricsQuery.data?.message || "No metrics samples yet. Usage is recorded only when a workload is running and the cluster exposes the metrics API."}</span>
            </div>
          )}
        </CardContent>
      </Card>

      <Card className="mt-4">
        <CardHeader>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <CardTitle className="flex items-center gap-2"><Boxes className="h-4 w-4 text-cyan-400" /> Deployments</CardTitle>
            <Button variant="secondary" size="sm" onClick={() => deployments.refetch()} disabled={deployments.isFetching}>
              <RefreshCw className={"h-3.5 w-3.5 " + (deployments.isFetching ? "animate-spin" : "")} /> Refresh
            </Button>
          </div>
        </CardHeader>
        <CardContent>
          {deployments.isLoading ? (
            <p className="text-sm text-slate-400">Loading deployments…</p>
          ) : deployments.error ? (
            <p className="text-sm text-rose-300" role="alert">{errorMessage(deployments.error)}</p>
          ) : depRows.length === 0 ? (
            <EmptyState title="No deployments yet" description="Trigger a deployment from your default branch. Queued work is picked up by the worker through JetStream." action={<Button size="sm" onClick={() => setDeployOpen(true)}><ArrowDownToLine className="h-3.5 w-3.5" /> Deploy</Button>} />
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full min-w-[760px] text-left text-xs">
                <thead className="border-b border-slate-800/70 text-slate-400">
                  <tr>
                    <th className="py-2 pr-3 font-medium">Release</th>
                    <th className="py-2 pr-3 font-medium">Status</th>
                    <th className="py-2 pr-3 font-medium">Kind</th>
                    <th className="py-2 pr-3 font-medium">Source</th>
                    <th className="py-2 pr-3 font-medium">Created</th>
                    <th className="py-2 font-medium text-right">Actions</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-slate-800/50">
                  {depRows.map((d) => {
                    const active = ACTIVE_STATUSES.includes(d.status);
                    const canRollback = d.status === "RUNNING" && d.id !== current?.id;
                    return (
                      <tr key={d.id} className="align-middle">
                        <td className="py-2.5 pr-3">
                          <span className="font-mono text-slate-200">#{d.release_number}</span>
                          <div className="font-mono text-[11px] text-slate-400">{shortId(d.id)}</div>
                        </td>
                        <td className="py-2.5 pr-3"><StatusPill status={d.status} /></td>
                        <td className="py-2.5 pr-3 text-slate-300">{d.kind}</td>
                        <td className="max-w-[220px] py-2.5 pr-3">
                          <div className="truncate text-slate-300">{d.branch || "-"}</div>
                          <div className="truncate font-mono text-[11px] text-slate-400">{d.commit_sha ? shortId(d.commit_sha, 12) : ""}</div>
                        </td>
                        <td className="py-2.5 pr-3 text-slate-400">{timeAgo(d.created_at)}</td>
                        <td className="py-2.5">
                          <div className="flex items-center justify-end gap-1.5">
                            <Button variant="ghost" size="sm" onClick={() => setLogDepId(d.id)} title="Open logs and events"><ScrollText className="h-3.5 w-3.5" /> Logs</Button>
                            {canRollback && !anyActive ? (
                              <Button variant="ghost" size="sm" onClick={() => { if (window.confirm("Roll back to release #" + d.release_number + "?")) rollback.mutate(d.id); }} disabled={rollback.isPending}>
                                <RotateCcw className="h-3.5 w-3.5" /> Rollback
                              </Button>
                            ) : null}
                            {active && d.status !== "CANCELLING" ? (
                              <Button variant="ghost" size="sm" onClick={() => cancel.mutate(d.id)} disabled={cancel.isPending} title="Request cancellation">
                                <X className="h-3.5 w-3.5" /> Cancel
                              </Button>
                            ) : null}
                          </div>
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {rollbackCandidates.length > 0 && !anyActive ? (
            <div className="mt-4 flex justify-end">
              <Button variant="outline" size="sm" onClick={() => { if (window.confirm("Roll back to release #" + rollbackCandidates[0].release_number + "?")) rollback.mutate(rollbackCandidates[0].id); }} disabled={rollback.isPending}>
                <RotateCcw className="h-3.5 w-3.5" /> {rollback.isPending ? "Rolling back…" : "Roll back to #" + rollbackCandidates[0].release_number}
              </Button>
            </div>
          ) : null}
        </CardContent>
      </Card>

      <Dialog open={deployOpen} onClose={() => setDeployOpen(false)} title={"Deploy " + app.name} description="Queue a build and rollout for the selected environment.">
          <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); setActionError(null); deploy.mutate(); }}>
            <div>
              <Label htmlFor="depEnv">Environment</Label>
              <Select id="depEnv" value={envId} onChange={(e) => setEnvId(e.target.value)}>
                {envs.map((en) => <option key={en.id} value={en.id}>{en.name}</option>)}
              </Select>
            </div>
            <div>
              <Label htmlFor="depBranch">Branch</Label>
              <Input id="depBranch" value={branch} onChange={(e) => setBranch(e.target.value)} placeholder={app.default_branch || "main"} />
              <p className="mt-1 text-[11px] text-slate-400">The worker fetches this branch, builds it and records the resolved commit SHA.</p>
            </div>
            <div>
              <Label htmlFor="depCommit">Commit SHA (optional, 40 hex)</Label>
              <Input id="depCommit" value={commit} onChange={(e) => setCommit(e.target.value)} placeholder="Pinned commit; leave blank to use branch head" />
            </div>
            {actionError ? <ErrorText>{actionError}</ErrorText> : null}
            <div className="flex justify-end gap-2">
              <Button type="button" variant="ghost" onClick={() => setDeployOpen(false)}>Cancel</Button>
              <Button type="submit" disabled={deploy.isPending || !envId}>{deploy.isPending ? "Queuing…" : "Queue deployment"}</Button>
            </div>
          </form>
        </Dialog>

      {logDepId ? <DeploymentLogsModal deploymentId={logDepId} onClose={() => { setLogDepId(null); invalidateAll(); }} /> : null}
      {runtimeLogsOpen ? <RuntimeLogsModal applicationId={applicationId} environmentId={envId} onClose={() => setRuntimeLogsOpen(false)} /> : null}
    </div>
  );
}

function Metric({ label, value }: { label: string; value: string }) {
  return (
    <div className="rounded-lg border border-slate-800/80 bg-slate-900/40 px-3 py-2">
      <div className="text-[11px] font-medium text-slate-400">{label}</div>
      <div className="mt-0.5 font-mono text-sm text-slate-100">{value}</div>
    </div>
  );
}

function DeploymentLogsModal({ deploymentId, onClose }: { deploymentId: string; onClose: () => void }) {
  const [lines, setLines] = useState<LogLine[]>([]);
  const [events, setEvents] = useState<DeploymentEvent[]>([]);
  const [status, setStatus] = useState<DeploymentStatus | null>(null);
  const [reason, setReason] = useState("");
  const [streamError, setStreamError] = useState<string | null>(null);
  const [ended, setEnded] = useState(false);
  const [round, setRound] = useState(0);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const ac = new AbortController();
    setLines([]); setEvents([]); setStatus(null); setReason(""); setStreamError(null); setEnded(false);
    streamSSE("/deployments/" + deploymentId + "/stream?tail=300", {
      signal: ac.signal,
      onEvent: (event, data) => {
        if (event === "log") setLines((prev) => [...prev.slice(-800), data as LogLine]);
        else if (event === "event") setEvents((prev) => [...prev.slice(-200), data as DeploymentEvent]);
        else if (event === "deployment") { const d = data as Deployment; setStatus(d.status); setReason(d.status_reason || ""); }
        else if (event === "done") setEnded(true);
        else if (event === "error") setStreamError((data as { message?: string }).message || "Stream error");
      },
    }).catch((e) => { if (!ac.signal.aborted) setStreamError(errorMessage(e)); });
    return () => ac.abort();
  }, [deploymentId, round]);

  useEffect(() => { bottomRef.current?.scrollIntoView({ block: "end" }); }, [lines.length]);

  return (
    <Dialog open onClose={onClose} title={"Deployment " + shortId(deploymentId) + " live logs and events"} size="wide">
      <div className="mb-3 flex flex-wrap items-center gap-2 text-xs">
        {status ? <StatusPill status={status} /> : <Badge tone="neutral">connecting…</Badge>}
        {ended ? <Badge tone="green">settled</Badge> : <Badge tone="cyan">live</Badge>}
        <span className="text-slate-400">{lines.length} log lines · {events.length} events</span>
        <Button variant="ghost" size="sm" className="ml-auto" onClick={() => setRound((r) => r + 1)}><RefreshCw className="h-3.5 w-3.5" /> Reconnect</Button>
      </div>
      {reason ? <p className="mb-2 rounded-md border border-slate-800 bg-slate-900/50 px-3 py-2 text-xs text-slate-400">{reason}</p> : null}
      {streamError ? <p className="mb-2 text-xs text-rose-300">{streamError}</p> : null}
      <div className="grid gap-3 lg:grid-cols-[1fr_260px]">
        <div className="max-h-[48vh] min-h-[220px] overflow-auto rounded-xl border border-slate-800 bg-black/50 p-3 font-mono text-[11px] leading-relaxed text-slate-300">
          {lines.length === 0 && !streamError ? <span className="text-slate-400">Waiting for log lines…</span> : null}
          {lines.map((l) => (
            <div key={l.id} className="whitespace-pre-wrap break-words">
              <span className={l.stream === "stderr" || l.stream === "error" ? "text-rose-300" : l.stream === "system" ? "text-amber-300" : "text-cyan-400"}>[{l.stream}]</span>{" "}
              {l.message}
            </div>
          ))}
          <div ref={bottomRef} />
        </div>
        <div className="max-h-[48vh] overflow-auto rounded-xl border border-slate-800 bg-slate-950/50 p-3 text-[11px]">
          <div className="mb-2 font-semibold text-slate-400">Lifecycle events</div>
          {events.length === 0 ? <span className="text-slate-400">No events yet.</span> : (
            <ol className="space-y-2">
              {events.map((ev) => (
                <li key={ev.id + "-" + ev.seq} className="border-l border-slate-800 pl-2">
                  <div className="font-mono text-cyan-300">{ev.event_type}</div>
                  <div className="text-slate-400">{ev.message}</div>
                  <div className="text-[11px] text-slate-400">{timeAgo(ev.created_at)}</div>
                </li>
              ))}
            </ol>
          )}
        </div>
      </div>
    </Dialog>
  );
}

function RuntimeLogsModal({ applicationId, environmentId, onClose }: { applicationId: string; environmentId: string; onClose: () => void }) {
  const [lines, setLines] = useState<{ pod: string; message: string; ts: number }[]>([]);
  const [streamError, setStreamError] = useState<string | null>(null);
  const [ended, setEnded] = useState(false);
  const [round, setRound] = useState(0);
  const bottomRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    const ac = new AbortController();
    setLines([]); setStreamError(null); setEnded(false);
    streamSSE("/applications/" + applicationId + "/runtime/logs?environment_id=" + encodeURIComponent(environmentId) + "&tail=300&follow=1", {
      signal: ac.signal,
      onEvent: (event, data) => {
        if (event === "log") {
          const c = data as { pod_name?: string; message?: string; timestamp_nanos?: number };
          setLines((prev) => [...prev.slice(-1000), { pod: c.pod_name || "pod", message: c.message || "", ts: c.timestamp_nanos || 0 }]);
        } else if (event === "unavailable") {
          setStreamError((data as { message?: string }).message || "Log stream ended");
          setEnded(true);
        }
      },
    }).catch((e) => { if (!ac.signal.aborted) { setStreamError(errorMessage(e)); setEnded(true); } });
    return () => ac.abort();
  }, [applicationId, environmentId, round]);

  useEffect(() => { bottomRef.current?.scrollIntoView({ block: "end" }); }, [lines.length]);

  return (
    <Dialog open onClose={onClose} title="Runtime container logs" size="wide">
      <div className="mb-3 flex flex-wrap items-center gap-2 text-xs">
        <Badge tone={ended ? "amber" : "cyan"}>{ended ? "ended" : "streaming"}</Badge>
        <span className="text-slate-400">{lines.length} lines</span>
        <Button variant="ghost" size="sm" className="ml-auto" onClick={() => setRound((r) => r + 1)}><RefreshCw className="h-3.5 w-3.5" /> Reconnect</Button>
      </div>
      {streamError ? <p className="mb-2 text-xs text-amber-300">{streamError}</p> : null}
      <div className="max-h-[55vh] min-h-[240px] overflow-auto rounded-xl border border-slate-800 bg-black/50 p-3 font-mono text-[11px] leading-relaxed text-slate-300">
        {lines.length === 0 ? <span className="text-slate-400">Waiting for container output… (requires a running deployment and an available agent)</span> : null}
        {lines.map((l, i) => (
          <div key={i} className="whitespace-pre-wrap break-words">
            <span className="text-cyan-400">[{l.pod}]</span>{" "}
            {l.ts ? <span className="text-slate-400">{new Date(l.ts / 1e6).toLocaleTimeString()} </span> : null}
            {l.message}
          </div>
        ))}
        <div ref={bottomRef} />
      </div>
    </Dialog>
  );
}
