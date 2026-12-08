import { useCallback, useEffect, useRef, useState } from "react";
// useLoad runs a fetch when its key changes, and again every refreshMs if
// given. Older responses that arrive late are ignored.
export function useLoad(key, load, refreshMs) {
    const [data, setData] = useState();
    const [error, setError] = useState();
    const [loading, setLoading] = useState(true);
    const [tick, setTick] = useState(0);
    const loadRef = useRef(load);
    loadRef.current = load;
    useEffect(() => {
        let live = true;
        setLoading(true);
        loadRef
            .current()
            .then((d) => {
            if (!live)
                return;
            setData(d);
            setError(undefined);
        })
            .catch((e) => {
            if (live)
                setError(e instanceof Error ? e.message : String(e));
        })
            .finally(() => {
            if (live)
                setLoading(false);
        });
        return () => {
            live = false;
        };
    }, [key, tick]);
    // Reset when switching to something else, so old data never shows under
    // a new title.
    useEffect(() => {
        setData(undefined);
    }, [key]);
    useEffect(() => {
        if (!refreshMs)
            return;
        const id = window.setInterval(() => {
            // Skip refreshes while the tab is hidden.
            if (document.visibilityState === "visible")
                setTick((n) => n + 1);
        }, refreshMs);
        return () => window.clearInterval(id);
    }, [refreshMs]);
    const reload = useCallback(() => setTick((n) => n + 1), []);
    return { data, error, loading, reload };
}
// useAction wraps a call that changes something, tracking busy and error
// state for the button that starts it.
export function useAction(fn) {
    const [busy, setBusy] = useState(false);
    const [error, setError] = useState();
    const run = useCallback(async (...args) => {
        setBusy(true);
        setError(undefined);
        try {
            await fn(...args);
            return true;
        }
        catch (e) {
            setError(e instanceof Error ? e.message : String(e));
            return false;
        }
        finally {
            setBusy(false);
        }
    }, [fn]);
    return { run, busy, error, clearError: () => setError(undefined) };
}
