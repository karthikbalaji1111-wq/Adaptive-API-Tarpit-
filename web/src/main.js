import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { BrowserRouter, Navigate, Route, Routes, useLocation } from "react-router";
import { Layout } from "./components/Layout";
import { Loading } from "./components/ui";
import { useSession, SessionProvider } from "./lib/session";
import { Keys, Members } from "./pages/Access";
import { Alerts } from "./pages/Alerts";
import { Account, AdminTenants, AdminUsers, Home, Settings } from "./pages/Admin";
import { AuditLog, CanaryLookup } from "./pages/Audit";
import { Clients, ClientView } from "./pages/Clients";
import { Login } from "./pages/Login";
import { Overview } from "./pages/Overview";
import { Policy } from "./pages/Policy";
import "./styles.css";
// RequireSession sends signed out visitors to the sign in page and brings
// them back afterwards.
function RequireSession({ children }) {
    const { me, ready } = useSession();
    const loc = useLocation();
    if (!ready)
        return _jsx(Loading, {});
    if (!me)
        return _jsx(Navigate, { to: `/login?next=${encodeURIComponent(loc.pathname + loc.search)}`, replace: true });
    return children;
}
function App() {
    return (_jsxs(Routes, { children: [_jsx(Route, { path: "/login", element: _jsx(Login, {}) }), _jsxs(Route, { element: _jsx(RequireSession, { children: _jsx(Layout, {}) }), children: [_jsx(Route, { index: true, element: _jsx(Home, {}) }), _jsx(Route, { path: "account", element: _jsx(Account, {}) }), _jsx(Route, { path: "admin/tenants", element: _jsx(AdminTenants, {}) }), _jsx(Route, { path: "admin/users", element: _jsx(AdminUsers, {}) }), _jsxs(Route, { path: "t/:tenant", children: [_jsx(Route, { index: true, element: _jsx(Overview, {}) }), _jsx(Route, { path: "clients", element: _jsx(Clients, {}) }), _jsx(Route, { path: "clients/:client", element: _jsx(ClientView, {}) }), _jsx(Route, { path: "policy", element: _jsx(Policy, {}) }), _jsx(Route, { path: "canaries", element: _jsx(CanaryLookup, {}) }), _jsx(Route, { path: "audit", element: _jsx(AuditLog, {}) }), _jsx(Route, { path: "alerts", element: _jsx(Alerts, {}) }), _jsx(Route, { path: "keys", element: _jsx(Keys, {}) }), _jsx(Route, { path: "members", element: _jsx(Members, {}) }), _jsx(Route, { path: "settings", element: _jsx(Settings, {}) })] }), _jsx(Route, { path: "*", element: _jsx(Navigate, { to: "/", replace: true }) })] })] }));
}
createRoot(document.getElementById("root")).render(_jsx(StrictMode, { children: _jsx(BrowserRouter, { children: _jsx(SessionProvider, { children: _jsx(App, {}) }) }) }));
