import { StrictMode, type ReactNode } from "react";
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
function RequireSession({ children }: { children: ReactNode }) {
  const { me, ready } = useSession();
  const loc = useLocation();
  if (!ready) return <Loading />;
  if (!me) return <Navigate to={`/login?next=${encodeURIComponent(loc.pathname + loc.search)}`} replace />;
  return children;
}

function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      <Route
        element={
          <RequireSession>
            <Layout />
          </RequireSession>
        }
      >
        <Route index element={<Home />} />
        <Route path="account" element={<Account />} />
        <Route path="admin/tenants" element={<AdminTenants />} />
        <Route path="admin/users" element={<AdminUsers />} />
        <Route path="t/:tenant">
          <Route index element={<Overview />} />
          <Route path="clients" element={<Clients />} />
          <Route path="clients/:client" element={<ClientView />} />
          <Route path="policy" element={<Policy />} />
          <Route path="canaries" element={<CanaryLookup />} />
          <Route path="audit" element={<AuditLog />} />
          <Route path="alerts" element={<Alerts />} />
          <Route path="keys" element={<Keys />} />
          <Route path="members" element={<Members />} />
          <Route path="settings" element={<Settings />} />
        </Route>
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  );
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <BrowserRouter>
      <SessionProvider>
        <App />
      </SessionProvider>
    </BrowserRouter>
  </StrictMode>,
);
