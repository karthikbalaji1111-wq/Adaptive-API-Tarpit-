#!/usr/bin/env python3
"""A tiny webhook receiver for checking alerts end to end.

serve PORT FILE      records every delivery as one JSON line in FILE
check FILE SECRET T  exits 0 once FILE holds a correctly signed delivery
                     of event type T
"""
import hashlib
import hmac
import http.server
import json
import sys
import time


def serve(port, path):
    class Handler(http.server.BaseHTTPRequestHandler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
            line = {"signature": self.headers.get("Tarpit-Signature", ""), "body": body.decode()}
            with open(path, "a") as f:
                f.write(json.dumps(line) + "\n")
            self.send_response(204)
            self.end_headers()

        def log_message(self, *args):
            pass

    http.server.ThreadingHTTPServer(("0.0.0.0", int(port)), Handler).serve_forever()


def verified(line, secret):
    # While a secret is being replaced a delivery carries one v1 value per
    # secret, so any of them may match.
    pairs = [p.strip().split("=", 1) for p in line["signature"].split(",") if "=" in p]
    ts = next((v for k, v in pairs if k == "t"), "")
    sigs = [v for k, v in pairs if k == "v1"]
    want = hmac.new(secret.encode(), (ts + "." + line["body"]).encode(), hashlib.sha256).hexdigest()
    fresh = ts.isdigit() and abs(time.time() - int(ts)) < 300
    return fresh and any(hmac.compare_digest(want, s) for s in sigs)


def check(path, secret, event):
    try:
        lines = [json.loads(l) for l in open(path)]
    except FileNotFoundError:
        return 1
    for line in lines:
        if json.loads(line["body"]).get("type") == event and verified(line, secret):
            return 0
    return 1


if __name__ == "__main__":
    if sys.argv[1] == "serve":
        serve(sys.argv[2], sys.argv[3])
    else:
        sys.exit(check(sys.argv[2], sys.argv[3], sys.argv[4]))
