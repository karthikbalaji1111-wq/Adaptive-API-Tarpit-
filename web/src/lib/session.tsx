import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from "react";

import { api, ApiError, setCsrfToken, setUnauthorizedHandler, type Me } from "./api";

interface SessionState {
  me: Me | null;
  ready: boolean;
  signIn: (email: string, password: string) => Promise<void>;
  signOut: () => Promise<void>;
  refresh: () => Promise<void>;
}

const SessionContext = createContext<SessionState | null>(null);

export function SessionProvider({ children }: { children: ReactNode }) {
  const [me, setMe] = useState<Me | null>(null);
  const [ready, setReady] = useState(false);

  const adopt = useCallback((m: Me | null) => {
    setCsrfToken(m?.csrf_token ?? "");
    setMe(m);
  }, []);

  const refresh = useCallback(async () => {
    try {
      adopt(await api.me());
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 401)) throw e;
      adopt(null);
    } finally {
      setReady(true);
    }
  }, [adopt]);

  useEffect(() => {
    setUnauthorizedHandler(() => adopt(null));
    refresh().catch(() => setReady(true));
  }, [adopt, refresh]);

  const signIn = useCallback(
    async (email: string, password: string) => {
      adopt(await api.login(email, password));
    },
    [adopt],
  );

  const signOut = useCallback(async () => {
    try {
      await api.logout();
    } finally {
      adopt(null);
    }
  }, [adopt]);

  return <SessionContext.Provider value={{ me, ready, signIn, signOut, refresh }}>{children}</SessionContext.Provider>;
}

export function useSession(): SessionState {
  const s = useContext(SessionContext);
  if (!s) throw new Error("useSession outside SessionProvider");
  return s;
}
