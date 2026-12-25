import { useQueryClient } from "@tanstack/react-query";
import { LayoutDashboard, LogOut, Menu, X } from "lucide-react";
import { useState } from "react";
import { Link, NavLink, Outlet, useNavigate } from "react-router-dom";
import { Brand } from "./Brand";
import { Button } from "./ui";
import { useAuth } from "../lib/auth";

export function AppShell() {
  const { user, signOut } = useAuth();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);

  const handleSignOut = async () => {
    await signOut();
    queryClient.clear();
    navigate("/login", { replace: true });
  };

  const navClass = ({ isActive }: { isActive: boolean }) =>
    "flex min-h-11 items-center gap-2.5 rounded-lg px-3 text-sm transition-colors " +
    (isActive ? "bg-cyan-400/10 font-medium text-cyan-200" : "text-slate-300 hover:bg-slate-800 hover:text-white");

  return (
    <div className="min-h-screen lg:grid lg:grid-cols-[240px_1fr]">
      <aside className="hidden border-r border-slate-700/70 bg-[#080c16] lg:flex lg:flex-col">
        <div className="px-5 py-5">
          <Link to="/" aria-label="Orbit projects" className="inline-flex min-h-11 items-center rounded-lg"><Brand /></Link>
        </div>
        <nav aria-label="Primary" className="flex-1 space-y-1 px-3">
          <NavLink to="/" end className={navClass}><LayoutDashboard className="h-4 w-4" aria-hidden="true" /> Projects</NavLink>
        </nav>
        <div className="border-t border-slate-700/70 p-4">
          <div className="mb-3 min-w-0">
            <p className="truncate text-sm font-medium text-slate-200">{user?.display_name}</p>
            <p className="truncate text-xs text-slate-400">{user?.email}</p>
          </div>
          <Button variant="secondary" size="sm" className="w-full" onClick={handleSignOut}>
            <LogOut className="h-3.5 w-3.5" aria-hidden="true" /> Sign out
          </Button>
        </div>
      </aside>

      <div className="flex min-h-screen flex-col">
        <header className="flex items-center justify-between border-b border-slate-700/70 bg-[#080c16] px-4 py-2.5 lg:hidden">
          <Link to="/" className="inline-flex min-h-11 min-w-11 items-center justify-center rounded-lg" aria-label="Orbit projects"><Brand compact /></Link>
          <button
            type="button"
            onClick={() => setOpen((v) => !v)}
            aria-label={open ? "Close navigation" : "Open navigation"}
            aria-expanded={open}
            aria-controls="orbit-mobile-nav"
            className="inline-flex h-11 w-11 items-center justify-center rounded-lg text-slate-200 hover:bg-slate-800 hover:text-white"
          >
            {open ? <X className="h-5 w-5" aria-hidden="true" /> : <Menu className="h-5 w-5" aria-hidden="true" />}
          </button>
        </header>
        {open && (
          <div id="orbit-mobile-nav" className="border-b border-slate-700/70 bg-[#080c16] p-4 lg:hidden">
            <nav aria-label="Mobile navigation">
              <NavLink to="/" end className={navClass} onClick={() => setOpen(false)}><LayoutDashboard className="h-4 w-4" aria-hidden="true" /> Projects</NavLink>
            </nav>
            <div className="mt-3 flex items-center justify-between gap-3 border-t border-slate-700/70 pt-3">
              <span className="min-w-0 truncate text-xs text-slate-400">{user?.email}</span>
              <Button variant="secondary" size="sm" onClick={handleSignOut}><LogOut className="h-3.5 w-3.5" aria-hidden="true" /> Sign out</Button>
            </div>
          </div>
        )}
        <main className="mx-auto w-full max-w-6xl flex-1 px-4 py-6 sm:px-6 lg:px-10 lg:py-10">
          <Outlet />
        </main>
        <footer className="border-t border-slate-700/60 px-4 py-4 text-center text-xs text-slate-400 sm:px-6">
          Orbit control plane · self-hosted PaaS · Ship code. Stay in orbit.
        </footer>
      </div>
    </div>
  );
}
