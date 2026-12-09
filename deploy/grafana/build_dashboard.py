"""Builds deploy/grafana/dashboards/tarpit.json.

The dashboard is generated so that panel layout and colors stay
consistent. Run it after changing a panel: python3 build_dashboard.py
"""

import json
import pathlib

# Each action keeps the same color it has in the web dashboard.
ACTION_COLORS = {
    "allow": "#257de0",
    "throttle": "#f47230",
    "block": "#00b894",
    "tarpit": "#f2a600",
    "deceive": "#ee7fac",
}

TENANT = 'tenant=~"$tenant"'


def target(expr, legend, ref="A"):
    return {"datasource": {"type": "prometheus", "uid": "prometheus"}, "expr": expr, "legendFormat": legend, "refId": ref}


def timeseries(title, targets, x, y, w=12, h=8, unit="short", stacked=False, overrides=None, description=""):
    return {
        "type": "timeseries",
        "title": title,
        "description": description,
        "datasource": {"type": "prometheus", "uid": "prometheus"},
        "gridPos": {"x": x, "y": y, "w": w, "h": h},
        "targets": targets,
        "fieldConfig": {
            "defaults": {
                "unit": unit,
                "custom": {
                    "lineWidth": 2,
                    "fillOpacity": 70 if stacked else 0,
                    "stacking": {"mode": "normal" if stacked else "none"},
                    "drawStyle": "bars" if stacked else "line",
                    "barAlignment": 0,
                    "showPoints": "never",
                },
            },
            "overrides": overrides or [],
        },
        "options": {"legend": {"displayMode": "list", "placement": "bottom"}, "tooltip": {"mode": "multi", "sort": "desc"}},
    }


def stat(title, expr, x, y, w=6, h=4, unit="short", decimals=None, description=""):
    defaults = {"unit": unit, "color": {"mode": "fixed", "fixedColor": "text"}}
    if decimals is not None:
        defaults["decimals"] = decimals
    return {
        "type": "stat",
        "title": title,
        "description": description,
        "datasource": {"type": "prometheus", "uid": "prometheus"},
        "gridPos": {"x": x, "y": y, "w": w, "h": h},
        "targets": [target(expr, title)],
        "fieldConfig": {"defaults": defaults, "overrides": []},
        "options": {"reduceOptions": {"calcs": ["lastNotNull"]}, "colorMode": "none", "graphMode": "area", "textMode": "value"},
    }


def action_overrides():
    return [
        {"matcher": {"id": "byName", "options": a}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": c}}]}
        for a, c in ACTION_COLORS.items()
    ]


def row(title, y):
    return {"type": "row", "title": title, "collapsed": False, "gridPos": {"x": 0, "y": y, "w": 24, "h": 1}, "panels": []}


panels = [
    row("Traffic", 0),
    stat("Requests per second", f"sum(rate(tarpit_requests_total{{{TENANT}}}[5m]))", 0, 1, unit="reqps", decimals=1),
    stat(
        "Share not simply allowed",
        f'sum(rate(tarpit_requests_total{{{TENANT},action!="allow"}}[5m])) / clamp_min(sum(rate(tarpit_requests_total{{{TENANT}}}[5m])), 1e-9)',
        6, 1, unit="percentunit", decimals=1,
    ),
    stat(
        "Decision time, p99",
        "histogram_quantile(0.99, sum by (le) (rate(tarpit_decision_duration_seconds_bucket[5m])))",
        12, 1, unit="s", decimals=2,
        description="Time the proxy spends deciding, before forwarding. Mostly one Redis round trip.",
    ),
    stat("Tarpit pool in use", "sum(tarpit_tarpit_active) / clamp_min(sum(tarpit_tarpit_capacity), 1)", 18, 1, unit="percentunit", decimals=0),
    timeseries(
        "Requests by action",
        [target(f"sum by (action) (rate(tarpit_requests_total{{{TENANT}}}[1m]))", "{{action}}")],
        0, 5, w=16, unit="reqps", stacked=True, overrides=action_overrides(),
    ),
    {
        "type": "table",
        "title": "Rules that fired most",
        "datasource": {"type": "prometheus", "uid": "prometheus"},
        "gridPos": {"x": 16, "y": 5, "w": 8, "h": 8},
        "targets": [
            {
                **target(f'topk(10, sum by (rule, action) (rate(tarpit_requests_total{{{TENANT},rule!=""}}[5m])))', ""),
                "format": "table",
                "instant": True,
            }
        ],
        "transformations": [{"id": "organize", "options": {"excludeByName": {"Time": True}, "renameByName": {"Value": "req/s"}}}],
        "fieldConfig": {"defaults": {"decimals": 2}, "overrides": []},
    },
    timeseries(
        "Requests by tenant",
        [target(f"sum by (tenant) (rate(tarpit_requests_total{{{TENANT}}}[1m]))", "{{tenant}}")],
        0, 13, unit="reqps",
    ),
    timeseries(
        "Decision time",
        [
            target("histogram_quantile(0.5, sum by (le) (rate(tarpit_decision_duration_seconds_bucket[5m])))", "p50", "A"),
            target("histogram_quantile(0.99, sum by (le) (rate(tarpit_decision_duration_seconds_bucket[5m])))", "p99", "B"),
        ],
        12, 13, unit="s",
    ),
    row("Health", 21),
    timeseries(
        "Errors",
        [
            target("sum(rate(tarpit_state_store_errors_total[5m]))", "state store", "A"),
            target("sum(rate(tarpit_upstream_errors_total[5m]))", "upstream", "B"),
            target("sum(rate(tarpit_tarpit_overflow_total[5m]))", "tarpit pool full", "C"),
        ],
        0, 22, w=8, unit="ops",
    ),
    timeseries(
        "Events to Kafka",
        [
            target("sum(rate(tarpit_events_sent_total[5m]))", "sent", "A"),
            target("sum(rate(tarpit_events_dropped_total[5m]))", "dropped", "B"),
        ],
        8, 22, w=8, unit="ops",
    ),
    timeseries(
        "Deceived responses",
        [target("sum by (outcome) (rate(tarpit_deceive_responses_total[5m]))", "{{outcome}}")],
        16, 22, w=8, unit="ops",
    ),
    timeseries(
        "Configuration version per proxy",
        [
            target("tarpit_config_version", "{{instance}}", "A"),
            target("sum(increase(tarpit_config_rejected_total[5m]))", "refused bundles", "B"),
        ],
        0, 30, w=8, unit="none",
        description="All proxies should be on the same version within seconds of a change. Refused bundles mean a policy uses a field some proxies do not know yet.",
    ),
    timeseries(
        "Clients scored per round",
        [target("max(tarpit_scorer_clients)", "clients")],
        8, 30, w=8,
    ),
    timeseries(
        "Scoring rounds",
        [
            target("sum by (outcome) (rate(tarpit_scorer_rounds_total[5m]))", "{{outcome}}", "A"),
        ],
        16, 30, w=8, unit="ops",
    ),
    timeseries(
        "Session challenges",
        [target(f"sum by (outcome) (rate(tarpit_session_challenges_total{{{TENANT}}}[5m]))", "{{outcome}}")],
        0, 38, w=12, unit="ops",
        description="Proof-of-work challenges for session cookies. Many issued but few solved means clients that run no script.",
    ),
    timeseries(
        "Canary hits",
        [
            target(f"sum by (tenant) (rate(tarpit_canary_hits_total{{{TENANT}}}[5m]))", "{{tenant}} canary requests"),
            target(f"sum by (tenant) (rate(tarpit_canary_marked_requests_total{{{TENANT}}}[5m]))", "{{tenant}} later requests from them", ref="B"),
        ],
        0, 46, w=12, unit="ops",
        description="Requests for records that exist only in fake data, and later requests from the same clients, which stay marked for an hour.",
    ),
    timeseries(
        "Alert deliveries",
        [
            target('sum by (type, outcome) (rate(tarpit_alerts_sent_total[5m]))', "{{type}} {{outcome}}"),
            target('sum by (outcome) (rate(tarpit_alert_rounds_total{outcome!="standby"}[5m]))', "checks {{outcome}}", ref="B"),
        ],
        12, 38, w=12, unit="ops",
        description="Webhook deliveries from the control plane, and its checks for news. Failed deliveries are sent again on the next round.",
    ),
    timeseries(
        "Control plane requests",
        [target('sum by (code) (rate(tarpit_control_requests_total[5m]))', "{{code}}")],
        12, 46, w=12, unit="reqps",
        description="Dashboard and API requests by status code. Proxies keep serving on their last configuration even when this fails.",
    ),
    timeseries(
        "Control plane latency",
        [target('histogram_quantile(0.95, sum by (le) (rate(tarpit_control_request_seconds_bucket{route!~".*/bundle/watch"}[5m])))', "p95")],
        0, 54, w=12, unit="s",
        description="95th percentile answer time, leaving out the bundle long polls that wait on purpose.",
    ),
]

for i, p in enumerate(panels, start=1):
    p["id"] = i

dashboard = {
    "uid": "tarpit-overview",
    "title": "Tarpit overview",
    "tags": ["tarpit"],
    "timezone": "browser",
    "schemaVersion": 39,
    "version": 1,
    "refresh": "10s",
    "time": {"from": "now-1h", "to": "now"},
    "templating": {
        "list": [
            {
                "name": "tenant",
                "label": "Tenant",
                "type": "query",
                "datasource": {"type": "prometheus", "uid": "prometheus"},
                "query": {"query": "label_values(tarpit_requests_total, tenant)", "refId": "tenant"},
                "includeAll": True,
                "multi": True,
                "allValue": ".*",
                "current": {"text": "All", "value": "$__all"},
                "refresh": 2,
            }
        ]
    },
    "panels": panels,
}

out = pathlib.Path(__file__).parent / "dashboards" / "tarpit.json"
out.write_text(json.dumps(dashboard, indent=2) + "\n")
print(f"wrote {out}")
