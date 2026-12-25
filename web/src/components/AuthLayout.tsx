import { Link } from "react-router-dom";
import type { ReactNode } from "react";
import { Brand } from "./Brand";

export function AuthLayout({ children }: { children: ReactNode }) {
  return (
    <div className="flex min-h-screen flex-col">
      <header className="flex items-center justify-between gap-4 px-4 py-4 sm:px-8">
        <Link to="/login" className="inline-flex min-h-11 items-center rounded-lg" aria-label="Orbit sign in">
          <Brand />
        </Link>
        <nav aria-label="Account" className="flex items-center gap-1 text-sm">
          <Link to="/login" className="inline-flex min-h-11 items-center rounded-lg px-3 text-slate-300 hover:bg-slate-800 hover:text-white">Sign in</Link>
          <Link to="/register" className="inline-flex min-h-11 items-center rounded-lg px-3 text-slate-300 hover:bg-slate-800 hover:text-white">Create account</Link>
        </nav>
      </header>
      <main className="flex flex-1 items-center justify-center px-4 py-8 sm:py-12">
        {children}
      </main>
      <footer className="px-4 py-4 text-center text-xs text-slate-400">
        Orbit control plane · Ship code. Stay in orbit.
      </footer>
    </div>
  );
}
