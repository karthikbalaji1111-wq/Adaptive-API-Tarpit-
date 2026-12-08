import { jsx as _jsx } from "react/jsx-runtime";
import { createContext, useCallback, useContext, useEffect, useState } from "react";
import { api, ApiError, setCsrfToken, setUnauthorizedHandler } from "./api";
const SessionContext = createContext(null);
export function SessionProvider({ children }) {
    const [me, setMe] = useState(null);
    const [ready, setReady] = useState(false);
    const adopt = useCallback((m) => {
        setCsrfToken(m?.csrf_token ?? "");
        setMe(m);
    }, []);
    const refresh = useCallback(async () => {
        try {
            adopt(await api.me());
        }
        catch (e) {
            if (!(e instanceof ApiError && e.status === 401))
                throw e;
            adopt(null);
        }
        finally {
            setReady(true);
        }
    }, [adopt]);
    useEffect(() => {
        setUnauthorizedHandler(() => adopt(null));
        refresh().catch(() => setReady(true));
    }, [adopt, refresh]);
    const signIn = useCallback(async (email, password) => {
        adopt(await api.login(email, password));
    }, [adopt]);
    const signOut = useCallback(async () => {
        try {
            await api.logout();
        }
        finally {
            adopt(null);
        }
    }, [adopt]);
    return _jsx(SessionContext.Provider, { value: { me, ready, signIn, signOut, refresh }, children: children });
}
export function useSession() {
    const s = useContext(SessionContext);
    if (!s)
        throw new Error("useSession outside SessionProvider");
    return s;
}
