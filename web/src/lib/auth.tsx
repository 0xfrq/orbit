import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from "react";
import { api, logout as apiLogout, refreshSession, setAccessToken } from "./api";
import type { AuthResult, Profile } from "./types";

interface AuthContextValue {
  user: Profile | null;
  ready: boolean;
  login: (email: string, password: string) => Promise<void>;
  register: (email: string, password: string, displayName: string) => Promise<void>;
  signOut: () => Promise<void>;
  reload: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [user, setUser] = useState<Profile | null>(null);
  const [ready, setReady] = useState(false);

  const loadProfile = useCallback(async () => {
    const me = await api<Profile>("/auth/me");
    setUser(me);
  }, []);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      const ok = await refreshSession();
      if (ok) {
        try {
          const me = await api<Profile>("/auth/me");
          if (!cancelled) setUser(me);
        } catch {
          if (!cancelled) setUser(null);
        }
      }
      if (!cancelled) setReady(true);
    })();
    return () => { cancelled = true; };
  }, []);

  const login = useCallback(async (email: string, password: string) => {
    const res = await api<AuthResult>("/auth/login", { method: "POST", body: { email, password }, auth: false });
    setAccessToken(res.access_token);
    await loadProfile();
  }, [loadProfile]);

  const register = useCallback(async (email: string, password: string, displayName: string) => {
    const res = await api<AuthResult>("/auth/register", {
      method: "POST",
      body: { email, password, display_name: displayName },
      auth: false,
    });
    setAccessToken(res.access_token);
    await loadProfile();
  }, [loadProfile]);

  const signOut = useCallback(async () => {
    await apiLogout();
    setUser(null);
  }, []);

  const reload = useCallback(async () => { await loadProfile(); }, [loadProfile]);

  const value = useMemo(() => ({ user, ready, login, register, signOut, reload }), [user, ready, login, register, signOut, reload]);
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth() {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside AuthProvider");
  return ctx;
}
