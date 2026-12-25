export class ApiError extends Error {
  status: number;
  code: string;
  fields?: Record<string, string>;
  constructor(status: number, code: string, message: string, fields?: Record<string, string>) {
    super(message);
    this.status = status;
    this.code = code;
    this.fields = fields;
  }
}

let accessToken: string | null = null;
const listeners = new Set<() => void>();
let refreshPromise: Promise<boolean> | null = null;

export function getAccessToken() { return accessToken; }
export function setAccessToken(token: string | null) {
  accessToken = token;
  listeners.forEach((fn) => fn());
}
export function onTokenChange(fn: () => void) {
  listeners.add(fn);
  return () => { listeners.delete(fn); };
}

export async function refreshSession(): Promise<boolean> {
  if (refreshPromise) return refreshPromise;
  refreshPromise = (async () => {
    try {
      const res = await fetch("/api/v1/auth/refresh", {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json", "X-Orbit-CSRF": "orbit-console" },
        body: "{}",
      });
      if (!res.ok) {
        setAccessToken(null);
        return false;
      }
      const data = await res.json() as { access_token?: string };
      if (!data.access_token) return false;
      setAccessToken(data.access_token);
      return true;
    } catch {
      return false;
    } finally {
      refreshPromise = null;
    }
  })();
  return refreshPromise;
}

interface RequestOptions {
  method?: string;
  body?: unknown;
  headers?: Record<string, string>;
  signal?: AbortSignal;
  auth?: boolean;
  retryOn401?: boolean;
}

export async function api<T>(path: string, opts: RequestOptions = {}): Promise<T> {
  const { method = "GET", body, headers = {}, signal, auth = true, retryOn401 = true } = opts;
  const h: Record<string, string> = { Accept: "application/json", ...headers };
  if (body !== undefined) h["Content-Type"] = "application/json";
  if (auth && accessToken) h["Authorization"] = "Bearer " + accessToken;
  const res = await fetch("/api/v1" + path, {
    method,
    headers: h,
    body: body === undefined ? undefined : JSON.stringify(body),
    credentials: "include",
    signal,
  });
  if (res.status === 401 && auth && retryOn401) {
    const ok = await refreshSession();
    if (ok) return api<T>(path, { ...opts, retryOn401: false });
  }
  if (res.status === 204) return undefined as T;
  let data: unknown = null;
  const text = await res.text();
  try { data = text ? JSON.parse(text) : null; } catch { data = null; }
  if (!res.ok) {
    const e = (data as { error?: { code?: string; message?: string; fields?: Record<string, string> } } | null)?.error;
    throw new ApiError(res.status, e?.code || "HTTP_" + res.status, e?.message || "Request failed with HTTP " + res.status, e?.fields);
  }
  return data as T;
}

export async function logout(): Promise<void> {
  try {
    await api("/auth/logout", {
      method: "POST",
      body: {},
      auth: false,
      headers: { "X-Orbit-CSRF": "orbit-console" },
    });
  } catch {
    // Best effort: the local session is cleared regardless.
  }
  setAccessToken(null);
}

export interface SSEHandler {
  onEvent?: (event: string, data: unknown) => void;
  signal?: AbortSignal;
}

// streamSSE consumes a text/event-stream response using fetch so the bearer
// token is sent in the Authorization header (EventSource cannot set headers).
export async function streamSSE(path: string, handler: SSEHandler): Promise<void> {
  const makeReq = () => fetch("/api/v1" + path, {
    headers: {
      Accept: "text/event-stream",
      Authorization: accessToken ? "Bearer " + accessToken : "",
    },
    credentials: "include",
    signal: handler.signal,
  });
  let res = await makeReq();
  if (res.status === 401) {
    const ok = await refreshSession();
    if (ok) res = await makeReq();
  }
  if (!res.ok || !res.body) {
    let msg = "Stream failed with HTTP " + res.status;
    try {
      const j = await res.json() as { error?: { message?: string } };
      if (j.error?.message) msg = j.error.message;
    } catch { /* ignore */ }
    throw new Error(msg);
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let event = "message";
  let dataLines: string[] = [];
  const dispatch = () => {
    if (!dataLines.length) { event = "message"; return; }
    const raw = dataLines.join("\n");
    let data: unknown = raw;
    try { data = JSON.parse(raw); } catch { /* keep raw text */ }
    handler.onEvent?.(event, data);
    event = "message";
    dataLines = [];
  };
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let idx: number;
    while ((idx = buffer.indexOf("\n")) >= 0) {
      const line = buffer.slice(0, idx).replace(/\r$/, "");
      buffer = buffer.slice(idx + 1);
      if (line === "") { dispatch(); continue; }
      if (line.startsWith(":")) continue;
      if (line.startsWith("event:")) event = line.slice(6).trim();
      else if (line.startsWith("data:")) dataLines.push(line.slice(5).trimStart());
    }
  }
  dispatch();
}
