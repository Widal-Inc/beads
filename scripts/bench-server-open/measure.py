#!/usr/bin/env python3
"""Measure bd's direct-server open on a disposable Dolt fixture (Linux).

Uses the existing replay harness for workspace/environment/server isolation.
The transparent, loopback-only relay counts client MySQL packets; it never
connects to an existing server. No cache or server configuration is changed.
"""

import argparse
import collections
import json
from pathlib import Path
import select
import socket
import socketserver
import subprocess
import sys
import threading
import time

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "bench-listing-replay"))
import replay


class Relay(socketserver.ThreadingTCPServer):
    daemon_threads = True

    def __init__(self, backend):
        self.backend = backend
        self.condition = threading.Condition()
        self.active = 0
        self.counts = collections.Counter()
        self.queries = []
        self.errors = []
        super().__init__(("127.0.0.1", 0), Handler)

    def snapshot(self, reset=False):
        with self.condition:
            if not self.condition.wait_for(lambda: self.active == 0, timeout=10):
                raise RuntimeError("relay still has live clients")
            if self.errors:
                raise RuntimeError(self.errors)
            result = dict(self.counts), list(self.queries)
            if reset:
                self.counts.clear()
                self.queries.clear()
            return result


class Handler(socketserver.BaseRequestHandler):
    def handle(self):
        relay = self.server
        with relay.condition:
            relay.active += 1
            relay.counts["tcp_connections"] += 1
        try:
            with socket.create_connection(("127.0.0.1", relay.backend), timeout=10) as backend:
                backend.settimeout(None)
                pending = b""
                while True:
                    ready, _, _ = select.select([self.request, backend], [], [], 30)
                    if not ready:
                        raise TimeoutError("idle relay connection")
                    for source in ready:
                        chunk = source.recv(65536)
                        if not chunk:
                            return
                        if source is self.request:
                            pending += chunk
                            while len(pending) >= 4:
                                size = int.from_bytes(pending[:3], "little")
                                if len(pending) < size + 4:
                                    break
                                sequence, payload = pending[3], pending[4:4 + size]
                                pending = pending[4 + size:]
                                with relay.condition:
                                    if sequence == 1:
                                        relay.counts["mysql_logins"] += 1
                                    elif sequence == 0 and payload:
                                        if payload[0] in (3, 22):  # QUERY / STMT_PREPARE
                                            relay.counts["sql_requests"] += 1
                                            relay.queries.append(payload[1:].decode())
                                        elif payload[0] == 14:
                                            relay.counts["pings"] += 1
                        target = backend if source is self.request else self.request
                        target.sendall(chunk)
        except Exception as error:
            with relay.condition:
                relay.errors.append(repr(error))
        finally:
            with relay.condition:
                relay.active -= 1
                relay.condition.notify_all()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--baseline", required=True, type=Path)
    parser.add_argument("--patched", required=True, type=Path)
    parser.add_argument("--dolt", required=True, type=Path)
    parser.add_argument("--work", required=True, type=Path,
                        help="new directory; refuses to reuse a previous fixture")
    parser.add_argument("--rounds", type=int, default=5)
    args = parser.parse_args()
    if args.rounds < 1:
        parser.error("--rounds must be positive")
    args.work.mkdir(parents=True, exist_ok=False)
    work = replay.Work(str(args.work), str(args.dolt), None)
    Path(work.beads_dir("fixture")).parent.mkdir(parents=True)
    server = replay.Server(work, "fixture", replay.free_port(18000)).start()
    relay = Relay(server.port)
    thread = threading.Thread(target=relay.serve_forever, daemon=True)
    thread.start()
    env = replay.bd_env(work.home, work.beads_dir("fixture"), relay.server_address[1])

    def run(binary, argv, success=True):
        result = subprocess.run([str(binary.resolve()), *argv], env=env,
                                cwd=work.neutral, capture_output=True, timeout=120)
        if (result.returncode == 0) != success:
            raise RuntimeError((argv, result.returncode, result.stderr.decode()))
        return result

    try:
        init = ["init", "--server", "--external", "--server-host", "127.0.0.1",
                "--server-port", str(relay.server_address[1]), "--database", "syn",
                "--prefix", "syn", "--skip-hooks", "--skip-agents", "--quiet"]
        run(args.baseline, init)
        issue = json.loads(run(args.baseline, ["create", "Synthetic open fixture", "--json"]).stdout)
        ident = issue["id"]
        before = server.table_hashes()
        results = []
        for argv in (["show", ident, "--json"], ["list", "--json"]):
            expected = None
            for iteration in range(args.rounds):
                for label, binary in (("baseline", args.baseline), ("patched", args.patched)):
                    relay.snapshot(reset=True)
                    started = time.monotonic()
                    result = run(binary, argv)
                    counts, queries = relay.snapshot()
                    if expected is None:
                        expected = result.stdout
                    assert result.stdout == expected, "JSON output changed"
                    results.append({"command": argv[0], "binary": label, "round": iteration,
                                    **counts, "seconds": round(time.monotonic() - started, 3),
                                    "show_databases": queries.count("SHOW DATABASES"),
                                    "queries": queries})
        assert server.table_hashes() == before, "read commands changed fixture tables"
        for baseline, patched in zip(results[::2], results[1::2]):
            assert patched["mysql_logins"] == baseline["mysql_logins"] - 1, (baseline, patched)
            assert patched["show_databases"] == 0 and baseline["show_databases"] == 1
            # DSN session parameters can add statements to the eliminated
            # admin session. Require a reduction without assuming their count.
            assert patched["sql_requests"] < baseline["sql_requests"], (baseline, patched)
        (args.work / "wire-samples.json").write_text(json.dumps(results, indent=2))

        # Repoint just this disposable workspace to a missing database. A read
        # must refuse it and must never issue CREATE DATABASE.
        metadata = Path(work.beads_dir("fixture")) / "metadata.json"
        original = metadata.read_text()
        meta = json.loads(original)
        meta["dolt_database"] = "syn_missing"
        metadata.write_text(json.dumps(meta))
        for binary in (args.baseline, args.patched):
            relay.snapshot(reset=True)
            result = run(binary, ["list", "--json"], success=False)
            _, queries = relay.snapshot()
            assert "not found" in result.stderr.decode().lower(), result.stderr.decode()
            assert not any(q.upper().startswith("CREATE DATABASE") for q in queries)
        metadata.write_text(original)

        # Existing database identity must still be checked before a read.
        meta = json.loads(original)
        meta["project_id"] = "synthetic-foreign-project"
        metadata.write_text(json.dumps(meta))
        for binary in (args.baseline, args.patched):
            result = run(binary, ["list", "--json"], success=False)
            assert "IDENTITY MISMATCH" in result.stderr.decode(), result.stderr.decode()
        metadata.write_text(original)

        # A stale binary must still refuse a newer schema before issuing the
        # command's reads. Restore the disposable cursor afterwards.
        version = server.sql("SELECT MAX(version) FROM schema_migrations").strip().splitlines()[-1]
        server.sql("INSERT INTO schema_migrations (version) VALUES (99999)")
        for binary in (args.baseline, args.patched):
            result = run(binary, ["list", "--json"], success=False)
            assert "schema" in result.stderr.decode().lower(), result.stderr.decode()
        server.sql("DELETE FROM schema_migrations WHERE version = 99999")

        # The open must still surface a migration refusal before the command
        # writes. Rewind only this throwaway cursor across migrations that
        # touch issues, then leave an uncommitted user edit in that table.
        server.sql("DELETE FROM schema_migrations WHERE version >= 46")
        server.sql("UPDATE issues SET title = 'Synthetic dirty fixture'")
        dirty = server.table_hashes()
        for binary in (args.baseline, args.patched):
            result = run(binary, ["create", "Must not be inserted", "--json"], success=False)
            assert "shared-no-remote" in result.stderr.decode(), result.stderr.decode()
            assert server.table_hashes() == dirty, "refused open changed user tables"
            result = run(binary, ["migrate", "schema", "--json"], success=False)
            assert "dirty" in result.stderr.decode().lower(), result.stderr.decode()
            assert server.table_hashes() == dirty, "failed migration changed user tables"

        # Exercise the fallback with the patched binary too: only explicit
        # init may create a missing database. Never reuse the fixture workspace.
        env["BEADS_DIR"] = str(args.work.resolve() / "new-workspace" / ".beads")
        Path(env["BEADS_DIR"]).parent.mkdir()
        init[init.index("--database") + 1] = "syn_new"
        run(args.patched, init)
        run(args.patched, ["create", "Synthetic first-use issue", "--json"])
        print(json.dumps({"dolt": subprocess.check_output([str(args.dolt), "version"],
                                                         env=replay.base_env(work.home)).decode().strip(),
                          "output_identical": True, "tables_unchanged": True,
                          "missing_database_refused": True, "identity_mismatch_refused": True,
                          "forward_schema_refused": True, "first_use_created": True,
                          "dirty_migration_refused": True,
                          "shared_migration_without_consent_refused": True,
                          "fixture_main_cursor": version, "samples": results}, indent=2))
    finally:
        relay.shutdown()
        relay.server_close()
        thread.join()
        server.stop()
        Path(work.neutral).rmdir()


if __name__ == "__main__":
    main()
