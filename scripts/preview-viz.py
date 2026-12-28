#!/usr/bin/env python3
"""Loopback-only dashboard preview using synthetic fixtures, never real services.

Run python3 scripts/preview-viz.py --port 8767. Data is in memory and resets
on restart. Scenarios: full, empty, disabled, errors. This verifies
frontend behavior; real backend persistence/auth are covered by Go tests.
"""
import argparse
import copy
import json
import mimetypes
import re
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlparse, parse_qs

ROOT = Path(__file__).resolve().parents[1]
STATIC = ROOT / "internal/viz/static"
LOCK = threading.Lock()
STATE = {"writes": 0}
FACTS = []
for i, text in enumerate(["The API and web application share one repository.", "The project owns its user interface and API.", "Record the reason behind architectural decisions.", "Use explicit versioned contracts between services.", "The application previously used a separate API repository.", "Literal text: <script>window.fixtureInjected=true</script>"]):
    FACTS.append({"id": f"demo-{i+1}", "text": text, "text_missing": False, "namespace": "projects" if i < 2 or i == 4 else "tech", "tags": ["example-project" if i < 2 or i == 4 else "architecture"], "primary_tag": "example-project" if i < 2 or i == 4 else "architecture", "created_at": f"2026-10-{24-i:02d}T08:00:00Z", "permanent": i == 0, "recall_count": 0 if i == 2 else i+1, "lifecycle": {"state": "historical" if i == 4 else "current", "valid": True, "canonical": i == 0, "legacy": False, "verified_at": "2026-10-24T08:00:00Z", "provenance": {"source_present": True, "source": "README", "has_reference": True, "reference": "Architecture"}, "supersedes": [], "superseded_by": []}})
DOCS = {"stats": {"total_files": 3, "total_chunks": 9, "total_folders": 2, "last_indexed": "2026-10-24T07:30:00Z"}, "folders": [{"relative_path": "Projects/Example Project", "files": [{"relative_path": "Projects/Example Project/Architecture.md", "first_heading": "Architecture", "chunks": 4, "last_indexed": "2026-10-24T07:30:00Z"}, {"relative_path": "Projects/Example Project/Integration notes.md", "first_heading": "Integrations", "chunks": 3, "last_indexed": "2026-10-24T07:30:00Z"}]}, {"relative_path": "Areas/Reading", "files": [{"relative_path": "Areas/Reading/Notes.md", "first_heading": "Reading notes", "chunks": 2, "last_indexed": "2026-10-24T07:30:00Z"}]}], "cache_expires_at": "2099-01-01T00:00:00Z"}

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def send_json(self, value, status=200):
        data = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        parsed = urlparse(self.path)
        path, query = parsed.path, parse_qs(parsed.query)
        if path == "/__fixture/state":
            return self.send_json(STATE)
        if path.startswith("/viz/api/"):
            if ARGS.scenario == "errors":
                return self.send_json({"error": "Synthetic unavailable backend"}, 503)
            if path == "/viz/api/facts":
                return self.send_json({"nodes": [] if ARGS.scenario == "empty" or query.get("maintenance_status") == ["quarantined"] else FACTS})
            if path == "/viz/api/graph":
                return self.send_json({"nodes": [] if ARGS.scenario == "empty" else FACTS, "edges": [], "truncated": False})
            if path == "/viz/api/duplicates":
                return self.send_json([] if ARGS.scenario == "empty" else [{"a": FACTS[0], "b": FACTS[4], "similarity": 0.93}])
            if path.startswith("/viz/api/facts/"):
                point = path.split("/")[4]
                fact = next((f for f in FACTS if f["id"] == point), None)
                if not fact:
                    return self.send_json({"error": "Fact unavailable"}, 404)
                if path.endswith("/history"):
                    return self.send_json({"nodes": [fact], "links": [], "truncated": False})
                return self.send_json({**fact, "updated_at": "2026-10-24T08:00:00Z", "text_source": "stored"})
            if path == "/viz/api/documents/status":
                return self.send_json({"enabled": ARGS.scenario != "disabled", "cached": True, **DOCS["stats"]})
            if path == "/viz/api/documents":
                if ARGS.scenario == "disabled":
                    return self.send_json({"error": "Disabled"}, 404)
                return self.send_json({**DOCS, "folders": []} if ARGS.scenario == "empty" else DOCS)
            return self.send_json({"error": "Unknown fixture route"}, 404)
        if path.startswith("/viz/assets/"):
            asset = (STATIC / "assets" / path.removeprefix("/viz/assets/")).resolve()
            if not asset.is_relative_to((STATIC / "assets").resolve()) or not asset.is_file():
                return self.send_json({"error": "Not found"}, 404)
            data = asset.read_bytes()
            mime = "application/javascript" if asset.suffix in (".js", ".ts") else mimetypes.guess_type(str(asset))[0] or "application/octet-stream"
        elif path == "/" or path.startswith("/viz"):
            shell = (STATIC / "shell.html").read_text()
            names = re.search(r"var viewNames = \[\]string\{([^}]+)\}", (ROOT / "internal/viz/handler.go").read_text()).group(1)
            views = "\n".join((STATIC / "views" / (name + ".html")).read_text() for name in re.findall(r'"([^"]+)"', names))
            shell = shell.replace("<!-- VIEWS -->", views)
            shell = shell.replace("<body>", '<body><div style="position:fixed;bottom:8px;left:8px;z-index:9999;padding:4px 8px;background:#dfe8d9;color:#203426;border-radius:5px;font:11px system-ui">Synthetic preview · no real data</div>')
            data, mime = shell.encode(), "text/html; charset=utf-8"
        else:
            return self.send_json({"error": "Not found"}, 404)
        self.send_response(200)
        self.send_header("Content-Type", mime)
        self.send_header("Cache-Control", "no-store")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def mutation(self):
        if self.headers.get("Origin") != f"http://127.0.0.1:{ARGS.port}":
            return self.send_json({"error": "Synthetic preview requires same origin"}, 403)
        size = int(self.headers.get("Content-Length", 0))
        if size > 8192:
            return self.send_json({"error": "Too large"}, 413)
        try:
            body = json.loads(self.rfile.read(size))
        except (ValueError, UnicodeError):
            return self.send_json({"error": "Invalid JSON"}, 400)
        path = urlparse(self.path).path
        with LOCK:
            if path.endswith("/tags"):
                point = path.split("/")[4]
                fact = next((f for f in FACTS if f["id"] == point), None)
                if not fact:
                    return self.send_json({"error": "Not found"}, 404)
                fact.update({"tags": body.get("tags", []), "primary_tag": body.get("primary_tag", "")})
                STATE["writes"] += 1
                return self.send_json(fact)
        return self.send_json({"error": "Unknown fixture mutation"}, 404)

    do_PUT = mutation
    do_POST = mutation
    do_PATCH = mutation

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", type=int, default=8767)
    parser.add_argument("--scenario", choices=["full", "empty", "disabled", "errors"], default="full")
    ARGS = parser.parse_args()
    print(f"Synthetic dashboard: http://127.0.0.1:{ARGS.port}/viz/ ({ARGS.scenario})", flush=True)
    ThreadingHTTPServer(("127.0.0.1", ARGS.port), Handler).serve_forever()
