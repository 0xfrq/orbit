import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowLeft, KeyRound, Lock, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import { Link, useLocation, useParams } from "react-router-dom";
import { Badge, Button, Card, CardContent, CardHeader, CardTitle, EmptyState, ErrorText, Input, Label, PageHeader, Select } from "../components/ui";
import { api } from "../lib/api";
import type { ListResponse, VariableEntry } from "../lib/types";
import { errorMessage, formatDate } from "../lib/utils";

interface EnvLocationState { projectId?: string; projectName?: string; envName?: string }

export default function EnvironmentPage() {
  const { environmentId = "" } = useParams();
  const location = useLocation();
  const state = (location.state ?? {}) as EnvLocationState;
  const params = new URLSearchParams(location.search);
  const projectId = state.projectId || params.get("project") || "";
  const envName = state.envName || params.get("name") || "";
  const queryClient = useQueryClient();
  const [key, setKey] = useState("");
  const [value, setValue] = useState("");
  const [kind, setKind] = useState<"variable" | "secret">("variable");
  const [formError, setFormError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const vars = useQuery({
    queryKey: ["environment", environmentId, "variables"],
    queryFn: () => api<ListResponse<VariableEntry>>("/environments/" + environmentId + "/variables"),
    enabled: !!environmentId,
  });

  const save = useMutation({
    mutationFn: () => {
      if (!/^[A-Z][A-Z0-9_]{0,127}$/.test(key)) {
        return Promise.reject(new Error("Key must start with an uppercase letter and contain only A-Z, 0-9 and _"));
      }
      if (!value) return Promise.reject(new Error("Value is required"));
      const body = kind === "secret" ? { secrets: { [key]: value } } : { variables: { [key]: value } };
      return api<{ items: VariableEntry[] }>("/environments/" + environmentId + "/variables", { method: "PUT", body });
    },
    onSuccess: () => {
      setKey(""); setValue(""); setFormError(null);
      setNotice(kind === "secret" ? "Secret stored (encrypted; write-only)" : "Variable saved");
      queryClient.invalidateQueries({ queryKey: ["environment", environmentId, "variables"] });
    },
    onError: (e) => { setFormError(errorMessage(e)); setNotice(null); },
  });

  const remove = useMutation({
    mutationFn: (name: string) => api<void>("/environments/" + environmentId + "/variables/" + encodeURIComponent(name), { method: "DELETE" }),
    onSuccess: () => {
      setNotice("Removed");
      queryClient.invalidateQueries({ queryKey: ["environment", environmentId, "variables"] });
    },
    onError: (e) => setFormError(errorMessage(e)),
  });

  return (
    <div>
      <Link
        to={projectId ? "/projects/" + projectId : "/"}
        className="mb-4 inline-flex min-h-11 items-center gap-1.5 text-xs text-slate-300 hover:text-white"
      >
        <ArrowLeft className="h-3.5 w-3.5" aria-hidden="true" /> {state.projectName || (projectId ? "Back to project" : "Back to projects")}
      </Link>
      <PageHeader
        title={(envName ? envName + " environment" : "Environment") + " configuration"}
        description="Variables and secrets are snapshotted into each deployment. Secret values are encrypted at rest with AES-256-GCM and are never returned by the API."
      />

      <div className="grid gap-6 lg:grid-cols-[360px_1fr]">
        <Card className="h-fit">
          <CardHeader><CardTitle className="flex items-center gap-2"><Plus className="h-4 w-4 text-cyan-400" /> Add variable or secret</CardTitle></CardHeader>
          <CardContent>
            <form
              className="space-y-4"
              onSubmit={(e) => { e.preventDefault(); setFormError(null); setNotice(null); save.mutate(); }}
            >
              <div>
                <Label htmlFor="varKey">Key</Label>
                <Input id="varKey" value={key} onChange={(e) => setKey(e.target.value.toUpperCase())} placeholder="DATABASE_URL" className="font-mono" />
              </div>
              <div>
                <Label htmlFor="varValue">Value</Label>
                <Input id="varValue" type={kind === "secret" ? "password" : "text"} value={value} onChange={(e) => setValue(e.target.value)} placeholder={kind === "secret" ? "Write-only secret value" : "Value injected into deployments"} autoComplete="off" />
              </div>
              <div>
                <Label htmlFor="varKind">Type</Label>
                <Select id="varKind" value={kind} onChange={(e) => setKind(e.target.value as "variable" | "secret")}>
                  <option value="variable">Variable (plain)</option>
                  <option value="secret">Secret (encrypted, write-only)</option>
                </Select>
              </div>
              {formError ? <ErrorText>{formError}</ErrorText> : null}
              {notice ? <p className="text-xs text-emerald-300">{notice}</p> : null}
              <Button type="submit" className="w-full" disabled={save.isPending}>
                {save.isPending ? "Saving…" : kind === "secret" ? "Store secret" : "Save variable"}
              </Button>
            </form>
          </CardContent>
        </Card>

        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2"><KeyRound className="h-4 w-4 text-cyan-400" /> Stored entries</CardTitle>
            <p className="text-xs text-slate-400">Only names and types are listed. Plain variable values and secrets are never returned by the API.</p>
          </CardHeader>
          <CardContent>
            {vars.isLoading ? <p className="text-sm text-slate-400">Loading variables…</p> : null}
            {vars.error ? <p className="text-sm text-rose-300" role="alert">{errorMessage(vars.error)}</p> : null}
            {vars.data && vars.data.items.length === 0 ? (
              <EmptyState title="Nothing configured" description="Add variables or secrets that your deployments should receive. Values are not displayed again after saving." />
            ) : null}
            <div className="divide-y divide-slate-800/70">
              {(vars.data?.items ?? []).map((entry) => (
                <div key={entry.kind + ":" + entry.name} className="flex flex-wrap items-center justify-between gap-3 py-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      {entry.kind === "secret" ? <Lock className="h-3.5 w-3.5 text-amber-300" /> : <KeyRound className="h-3.5 w-3.5 text-cyan-400" />}
                      <span className="font-mono text-sm text-slate-100">{entry.name}</span>
                      <Badge tone={entry.kind === "secret" ? "amber" : "cyan"}>{entry.kind}</Badge>
                    </div>
                    <div className="mt-1 text-[11px] text-slate-400">Updated {formatDate(entry.updated_at)}</div>
                  </div>
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => { if (window.confirm("Remove " + entry.name + " from this environment?")) remove.mutate(entry.name); }}
                    disabled={remove.isPending}
                  >
                    <Trash2 className="h-3.5 w-3.5" /> Remove
                  </Button>
                </div>
              ))}
            </div>
          </CardContent>
        </Card>
      </div>
    </div>
  );
}
