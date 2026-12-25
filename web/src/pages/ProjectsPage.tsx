import { zodResolver } from "@hookform/resolvers/zod";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { useState } from "react";
import { useForm } from "react-hook-form";
import { Link, useNavigate } from "react-router-dom";
import { z } from "zod";
import { Dialog } from "../components/Dialog";
import { Badge, Button, Card, CardContent, EmptyState, ErrorText, Input, Label, PageHeader, Select, Textarea } from "../components/ui";
import { api } from "../lib/api";
import { useAuth } from "../lib/auth";
import type { ListResponse, Project, ProjectDetail } from "../lib/types";
import { errorMessage, timeAgo } from "../lib/utils";

const schema = z.object({
  organizationId: z.string().min(1, "Choose an organization"),
  name: z.string().min(1, "Name is required").max(80, "At most 80 characters"),
  description: z.string().max(500, "At most 500 characters").optional(),
});
type FormValues = z.infer<typeof schema>;

export default function ProjectsPage() {
  const { user } = useAuth();
  const orgs = user?.organizations ?? [];
  const [open, setOpen] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const queryClient = useQueryClient();
  const navigate = useNavigate();

  const projects = useQuery({
    queryKey: ["projects"],
    queryFn: () => api<ListResponse<Project>>("/projects?limit=100"),
  });

  const { register, handleSubmit, reset, formState: { errors } } = useForm<FormValues>({
    resolver: zodResolver(schema),
    defaultValues: { organizationId: orgs[0]?.id ?? "", name: "", description: "" },
  });

  const create = useMutation({
    mutationFn: (v: FormValues) => api<ProjectDetail>("/projects", {
      method: "POST",
      body: { organization_id: v.organizationId, name: v.name, description: v.description ?? "" },
    }),
    onSuccess: (project) => {
      queryClient.invalidateQueries({ queryKey: ["projects"] });
      setOpen(false);
      reset();
      navigate("/projects/" + project.id);
    },
    onError: (e) => setServerError(errorMessage(e)),
  });

  const onSubmit = handleSubmit((v) => { setServerError(null); create.mutate(v); });

  return (
    <div>
      <PageHeader
        title="Projects"
        description="Every project bundles environments, repositories and deployable applications inside your organization."
        actions={<Button onClick={() => { setServerError(null); setOpen(true); }}><Plus className="h-4 w-4" /> New project</Button>}
      />

      {orgs.length === 0 && (
        <Card className="mb-4"><CardContent><p className="text-sm text-amber-300">Your account has no organization yet. Re-register or ask an owner to add you to one.</p></CardContent></Card>
      )}

      <Dialog open={open} onClose={() => setOpen(false)} title="New project" description="A project groups environments, repositories, and applications.">
        <form onSubmit={onSubmit} className="space-y-4" noValidate>
          <div>
            <Label htmlFor="org">Organization</Label>
            <Select id="org" {...register("organizationId")}>
              {orgs.map((o) => <option key={o.id} value={o.id}>{o.name} ({o.role})</option>)}
            </Select>
            <ErrorText>{errors.organizationId?.message}</ErrorText>
          </div>
          <div>
            <Label htmlFor="name">Project name</Label>
            <Input id="name" placeholder="Checkout service" {...register("name")} />
            <ErrorText>{errors.name?.message}</ErrorText>
          </div>
          <div>
            <Label htmlFor="description">Description</Label>
            <Textarea id="description" placeholder="What lives in this project?" {...register("description")} />
            <ErrorText>{errors.description?.message}</ErrorText>
          </div>
          {serverError ? <ErrorText>{serverError}</ErrorText> : null}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" disabled={create.isPending}>{create.isPending ? "Creating…" : "Create project"}</Button>
          </div>
        </form>
      </Dialog>

      {projects.isLoading && <p className="text-sm text-slate-400">Loading projects…</p>}
      {projects.error ? <p className="text-sm text-rose-300" role="alert">{errorMessage(projects.error)}</p> : null}
      {projects.data && projects.data.items.length === 0 && !open && (
        <EmptyState
          title="No projects yet"
          description="Create your first project to get staging, production and development environments."
          action={<Button onClick={() => { setServerError(null); setOpen(true); }}>Create project</Button>}
        />
      )}

      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
        {(projects.data?.items ?? []).map((p) => {
          const org = orgs.find((o) => o.id === p.organization_id);
          return (
            <Link key={p.id} to={"/projects/" + p.id} className="group">
              <Card className="h-full transition-colors group-hover:border-cyan-500/40">
                <CardContent>
                  <div className="mb-3 flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <h3 className="font-display truncate text-base font-semibold text-white">{p.name}</h3>
                      <p className="mt-0.5 font-mono text-[11px] text-slate-400">{p.slug}</p>
                    </div>
                  </div>
                  <p className="line-clamp-2 min-h-[2rem] text-xs text-slate-400">{p.description || "No description"}</p>
                  <div className="mt-4 flex items-center justify-between gap-2">
                    <Badge tone="cyan">{org ? org.name : "Organization"}</Badge>
                    <span className="text-[11px] text-slate-400">{timeAgo(p.updated_at)}</span>
                  </div>
                </CardContent>
              </Card>
            </Link>
          );
        })}
      </div>
    </div>
  );
}
