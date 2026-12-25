import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, Boxes, FolderGit2, KeyRound, Plus, Server } from "lucide-react";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { Link, useParams } from "react-router-dom";
import { z } from "zod";
import { Dialog } from "../components/Dialog";
import { Badge, Button, Card, CardContent, ErrorText, EmptyState, Input, Label, PageHeader, Select } from "../components/ui";
import { api } from "../lib/api";
import type { Application, Environment, ListResponse, ProjectDetail, Repository } from "../lib/types";
import { errorMessage, formatDate } from "../lib/utils";

const appSchema = z.object({
  name: z.string().min(1, "Name is required").max(100),
  repositoryId: z.string().optional(),
  defaultBranch: z.string().max(120).optional(),
});
type AppForm = z.infer<typeof appSchema>;

const repoSchema = z.object({
  repository: z.string().regex(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/, "Use owner/name format"),
  defaultBranch: z.string().max(120).optional(),
  accessToken: z.string().max(512).optional(),
});
type RepoForm = z.infer<typeof repoSchema>;

const envSchema = z.object({ name: z.string().min(1, "Name is required").max(100) });
type EnvForm = z.infer<typeof envSchema>;

export default function ProjectPage() {
  const { projectId = "" } = useParams();
  const queryClient = useQueryClient();
  const [appOpen, setAppOpen] = useState(false);
  const [repoOpen, setRepoOpen] = useState(false);
  const [envOpen, setEnvOpen] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);

  const project = useQuery({
    queryKey: ["project", projectId],
    queryFn: () => api<ProjectDetail>("/projects/" + projectId),
    enabled: !!projectId,
  });
  const apps = useQuery({
    queryKey: ["project", projectId, "applications"],
    queryFn: () => api<ListResponse<Application>>("/projects/" + projectId + "/applications"),
    enabled: !!projectId,
  });
  const orgId = project.data?.organization_id ?? "";
  const repos = useQuery({
    queryKey: ["org", orgId, "repositories"],
    queryFn: () => api<ListResponse<Repository>>("/organizations/" + orgId + "/repositories"),
    enabled: !!orgId,
  });

  const appForm = useForm<AppForm>({ resolver: zodResolver(appSchema), defaultValues: { name: "", repositoryId: "", defaultBranch: "" } });
  const repoForm = useForm<RepoForm>({ resolver: zodResolver(repoSchema), defaultValues: { repository: "", defaultBranch: "main", accessToken: "" } });
  const envForm = useForm<EnvForm>({ resolver: zodResolver(envSchema), defaultValues: { name: "" } });

  const createApp = useMutation({
    mutationFn: (v: AppForm) => api<Application>("/projects/" + projectId + "/applications", {
      method: "POST",
      body: {
        name: v.name,
        repository_id: v.repositoryId ? v.repositoryId : null,
        default_branch: v.defaultBranch || undefined,
      },
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["project", projectId] });
      setAppOpen(false); appForm.reset(); setServerError(null);
    },
    onError: (e) => setServerError(errorMessage(e)),
  });

  const createRepo = useMutation({
    mutationFn: (v: RepoForm) => api<Repository>("/organizations/" + orgId + "/repositories", {
      method: "POST",
      body: {
        repository: v.repository,
        default_branch: v.defaultBranch || undefined,
        access_token: v.accessToken || undefined,
      },
    }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["org", orgId, "repositories"] });
      setRepoOpen(false); repoForm.reset({ repository: "", defaultBranch: "main", accessToken: "" }); setServerError(null);
    },
    onError: (e) => setServerError(errorMessage(e)),
  });

  const createEnv = useMutation({
    mutationFn: (v: EnvForm) => api<Environment>("/projects/" + projectId + "/environments", { method: "POST", body: { name: v.name } }),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["project", projectId] });
      setEnvOpen(false); envForm.reset(); setServerError(null);
    },
    onError: (e) => setServerError(errorMessage(e)),
  });

  if (project.isLoading) return <p className="text-sm text-slate-400">Loading project…</p>;
  if (project.error || !project.data) return <p className="text-sm text-rose-300" role="alert">{errorMessage(project.error)}</p>;

  const envs = project.data.environments;
  const appList = apps.data?.items ?? [];
  const repoList = repos.data?.items ?? [];

  return (
    <div>
      <Link to="/" className="mb-4 inline-flex min-h-11 items-center gap-1.5 text-xs text-slate-300 hover:text-white"><ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" /> All projects</Link>
      <PageHeader
        title={project.data.name}
        description={project.data.description || "Project " + project.data.slug}
        actions={
          <>
            <Button variant="secondary" onClick={() => { setServerError(null); setRepoOpen(true); }}><FolderGit2 className="h-4 w-4" aria-hidden="true" /> Connect repository</Button>
            <Button onClick={() => { setServerError(null); setAppOpen(true); }}><Plus className="h-4 w-4" aria-hidden="true" /> New application</Button>
          </>
        }
      />

      <section className="mb-8">
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h2 className="flex items-center gap-2 text-sm font-semibold text-slate-100"><Server className="h-4 w-4 text-cyan-300" aria-hidden="true" /> Environments</h2>
          <Button variant="outline" size="sm" onClick={() => { setServerError(null); setEnvOpen(true); }}><Plus className="h-3.5 w-3.5" aria-hidden="true" /> Add environment</Button>
        </div>
        <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          {envs.map((env) => (
            <Card key={env.id}>
              <CardContent className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <div className="font-medium text-slate-100">{env.name}</div>
                  <div className="mt-0.5 font-mono text-xs text-slate-400">{env.slug}</div>
                </div>
                <Link
                  to={"/environments/" + env.id + "?name=" + encodeURIComponent(env.name) + "&project=" + projectId}
                  className="inline-flex min-h-11 items-center gap-1.5 rounded-lg border border-slate-500 px-3 py-2 text-xs text-slate-200 hover:border-cyan-300 hover:text-white"
                >
                  <KeyRound className="h-3.5 w-3.5" aria-hidden="true" /> Variables
                </Link>
              </CardContent>
            </Card>
          ))}
        </div>
        {envs.length === 0 && <p className="text-sm text-slate-400">No environments yet.</p>}
      </section>

      <section className="mb-8">
        <h2 className="mb-3 flex items-center gap-2 text-sm font-semibold text-slate-100"><Boxes className="h-4 w-4 text-cyan-300" aria-hidden="true" /> Applications</h2>
        {apps.isLoading ? <p className="text-sm text-slate-400">Loading applications…</p> : null}
        {apps.error ? <p className="mb-3 text-sm text-rose-300" role="alert">{errorMessage(apps.error)}</p> : null}
        {apps.data && appList.length === 0 ? (
          <EmptyState title="No applications" description="Connect a repository, then create an application to deploy it." action={<Button size="sm" onClick={() => { setServerError(null); setAppOpen(true); }}><Plus className="h-3.5 w-3.5" aria-hidden="true" /> New application</Button>} />
        ) : (
          <div className="grid gap-4 sm:grid-cols-2">
            {appList.map((app) => (
              <Link key={app.id} to={"/projects/" + projectId + "/applications/" + app.id} className="rounded-2xl">
                <Card className="h-full transition-colors hover:border-cyan-300/60">
                  <CardContent>
                    <div className="flex items-start justify-between gap-3">
                      <div>
                        <div className="font-display text-base font-semibold text-white">{app.name}</div>
                        <div className="mt-0.5 font-mono text-xs text-slate-400">{app.slug}</div>
                      </div>
                      <Badge tone="neutral">{app.repository?.repository || "No repository"}</Badge>
                    </div>
                    <div className="mt-4 flex flex-wrap items-center gap-2 text-xs text-slate-300">
                      <span className="rounded-md border border-slate-600 bg-slate-900 px-2 py-1">branch: {app.default_branch}</span>
                      <span className="rounded-md border border-slate-600 bg-slate-900 px-2 py-1">port: {app.runtime_configuration.port}</span>
                      <span className="rounded-md border border-slate-600 bg-slate-900 px-2 py-1">replicas: {app.runtime_configuration.replicas}</span>
                    </div>
                    <div className="mt-3 text-xs text-slate-400">Updated {formatDate(app.updated_at)}</div>
                  </CardContent>
                </Card>
              </Link>
            ))}
          </div>
        )}
      </section>

      <section>
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
          <h2 className="flex items-center gap-2 text-sm font-semibold text-slate-100"><FolderGit2 className="h-4 w-4 text-cyan-300" aria-hidden="true" /> Repositories</h2>
          <Button variant="outline" size="sm" onClick={() => { setServerError(null); setRepoOpen(true); }}><Plus className="h-3.5 w-3.5" aria-hidden="true" /> Connect repository</Button>
        </div>
        {repos.isLoading ? <p className="text-sm text-slate-400">Loading repositories…</p> : null}
        {repos.error ? <p className="text-sm text-rose-300" role="alert">{errorMessage(repos.error)}</p> : null}
        {repos.data && repoList.length === 0 ? (
          <p className="text-sm text-slate-400">No repositories connected to this organization yet.</p>
        ) : null}
        {repoList.length > 0 ? (
          <Card><CardContent className="divide-y divide-slate-700/70 p-0">
            {repoList.map((repo) => (
              <div key={repo.id} className="flex flex-wrap items-center justify-between gap-2 px-5 py-3">
                <div>
                  <div className="font-mono text-sm text-slate-100">{repo.provider}/{repo.repository}</div>
                  <div className="text-xs text-slate-400">default branch {repo.default_branch}</div>
                </div>
                <Badge tone={repo.credential_configured ? "green" : "neutral"}>{repo.credential_configured ? "credential stored" : "public / no credential"}</Badge>
              </div>
            ))}
          </CardContent></Card>
        ) : null}
      </section>

      <Dialog open={appOpen} onClose={() => setAppOpen(false)} title="New application" description="Applications deploy from a repository or an image-less default configuration.">
        <form onSubmit={appForm.handleSubmit((v) => { setServerError(null); createApp.mutate(v); })} className="space-y-4" noValidate>
          <div>
            <Label htmlFor="appName">Name</Label>
            <Input id="appName" placeholder="api" {...appForm.register("name")} />
            <ErrorText>{appForm.formState.errors.name?.message}</ErrorText>
          </div>
          <div>
            <Label htmlFor="appRepo">Repository</Label>
            <Select id="appRepo" {...appForm.register("repositoryId")}>
              <option value="">No repository (configure later)</option>
              {repoList.map((r) => <option key={r.id} value={r.id}>{r.repository}</option>)}
            </Select>
          </div>
          <div>
            <Label htmlFor="appBranch">Default branch (optional)</Label>
            <Input id="appBranch" placeholder="main" {...appForm.register("defaultBranch")} />
            <ErrorText>{appForm.formState.errors.defaultBranch?.message}</ErrorText>
          </div>
          {serverError ? <ErrorText>{serverError}</ErrorText> : null}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setAppOpen(false)}>Cancel</Button>
            <Button type="submit" disabled={createApp.isPending}>{createApp.isPending ? "Creating…" : "Create application"}</Button>
          </div>
        </form>
      </Dialog>

      <Dialog open={repoOpen} onClose={() => setRepoOpen(false)} title="Connect repository" description="Repository credentials are encrypted at rest and never returned by the API.">
        <form onSubmit={repoForm.handleSubmit((v) => { setServerError(null); createRepo.mutate(v); })} className="space-y-4" noValidate>
          <div>
            <Label htmlFor="repoIdent">Repository (owner/name)</Label>
            <Input id="repoIdent" placeholder="acme/api" {...repoForm.register("repository")} />
            <ErrorText>{repoForm.formState.errors.repository?.message}</ErrorText>
          </div>
          <div>
            <Label htmlFor="repoBranch">Default branch</Label>
            <Input id="repoBranch" placeholder="main" {...repoForm.register("defaultBranch")} />
          </div>
          <div>
            <Label htmlFor="repoToken">Access token (optional, write-only)</Label>
            <Input id="repoToken" type="password" autoComplete="off" placeholder="Token for private repositories" {...repoForm.register("accessToken")} />
          </div>
          {serverError ? <ErrorText>{serverError}</ErrorText> : null}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setRepoOpen(false)}>Cancel</Button>
            <Button type="submit" disabled={createRepo.isPending}>{createRepo.isPending ? "Connecting…" : "Connect"}</Button>
          </div>
        </form>
      </Dialog>

      <Dialog open={envOpen} onClose={() => setEnvOpen(false)} title="Add environment" description="Each environment gets its own namespace, variables, and runtime state.">
        <form onSubmit={envForm.handleSubmit((v) => { setServerError(null); createEnv.mutate(v); })} className="space-y-4" noValidate>
          <div>
            <Label htmlFor="envName">Environment name</Label>
            <Input id="envName" placeholder="QA" {...envForm.register("name")} />
            <ErrorText>{envForm.formState.errors.name?.message}</ErrorText>
          </div>
          {serverError ? <ErrorText>{serverError}</ErrorText> : null}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setEnvOpen(false)}>Cancel</Button>
            <Button type="submit" disabled={createEnv.isPending}>{createEnv.isPending ? "Adding…" : "Add environment"}</Button>
          </div>
        </form>
      </Dialog>
    </div>
  );
}
