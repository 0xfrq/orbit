import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

export function errorMessage(err: unknown): string {
  if (err && typeof err === "object" && "message" in err) {
    const m = (err as { message?: unknown }).message;
    if (typeof m === "string" && m) return m;
  }
  if (typeof err === "string" && err) return err;
  return "Something went wrong";
}

export function formatDate(input?: string | null) {
  if (!input) return "-";
  const d = new Date(input);
  if (Number.isNaN(d.getTime())) return input;
  return d.toLocaleString();
}

export function timeAgo(input?: string | null) {
  if (!input) return "-";
  const t = new Date(input).getTime();
  if (Number.isNaN(t)) return input;
  const diff = Date.now() - t;
  const s = Math.max(0, Math.floor(diff / 1000));
  if (s < 45) return "just now";
  const m = Math.floor(s / 60);
  if (m < 60) return m + "m ago";
  const h = Math.floor(m / 60);
  if (h < 24) return h + "h ago";
  const d = Math.floor(h / 24);
  if (d < 30) return d + "d ago";
  return formatDate(input);
}

export function relativeTime(input?: string | null) {
  return timeAgo(input);
}

export function shortId(id?: string | null, n = 8) {
  if (!id) return "-";
  return id.length <= n ? id : id.slice(0, n);
}

export function fmtBytes(bytes?: number | null) {
  if (bytes === undefined || bytes === null || Number.isNaN(bytes)) return "-";
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let v = bytes;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return v.toFixed(i === 0 ? 0 : v >= 10 ? 1 : 2) + " " + units[i];
}

export function fmtCPU(millis?: number | null) {
  if (millis === undefined || millis === null || Number.isNaN(millis)) return "-";
  return millis >= 1000 ? (millis / 1000).toFixed(2) + " cores" : millis + "m";
}
