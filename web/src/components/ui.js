import { jsx as _jsx, jsxs as _jsxs } from "react/jsx-runtime";
export function PageHead({ title, sub, children }) {
    return (_jsxs("div", { className: "page-head", children: [_jsxs("div", { children: [_jsx("h1", { children: title }), sub && _jsx("div", { className: "muted", children: sub })] }), children && _jsx("div", { className: "row", children: children })] }));
}
export function ErrorBanner({ error }) {
    if (!error)
        return null;
    return (_jsx("div", { className: "banner error", role: "alert", children: error }));
}
export function Empty({ children }) {
    return _jsx("div", { className: "empty", children: children });
}
export function Loading() {
    return _jsx("div", { className: "empty", children: "Loading\u2026" });
}
export function Tile({ label, value, sub }) {
    return (_jsxs("div", { className: "card tile", children: [_jsx("div", { className: "label", children: label }), _jsx("div", { className: "value", children: value }), sub && _jsx("div", { className: "sub", children: sub })] }));
}
export function Segmented({ options, value, onChange, label, }) {
    return (_jsx("div", { className: "segmented", role: "group", "aria-label": label, children: options.map((o) => (_jsx("button", { type: "button", "aria-pressed": o.value === value, onClick: () => onChange(o.value), children: o.label }, o.value))) }));
}
export const WINDOWS = [
    { value: "15m", label: "15m" },
    { value: "1h", label: "1h" },
    { value: "6h", label: "6h" },
    { value: "24h", label: "24h" },
    { value: "168h", label: "7d" },
];
