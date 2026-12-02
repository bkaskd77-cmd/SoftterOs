#!/usr/bin/env python3
"""Opt-in isolated synthetic intake demo. No access to the baseline database.

Uses installed PostgreSQL, Go and Python only. Build web/out separately with the
pinned frontend packages. The existing lifecycle helper is reused unchanged.
"""
import argparse
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import pwd
import re
import secrets
import shutil
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import uuid

sys.dont_write_bytecode = True
REPO = Path(__file__).resolve().parent.parent
BIN = Path("/usr/lib/postgresql/18/bin")
GO = REPO / ".tools/go1.27.3-linux-arm64/go/bin/go"
LIFECYCLE = REPO / "scripts/postgres-lifecycle.py"


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


def private_directory(path, create=False):
    if create:
        path.mkdir(mode=0o700, parents=True, exist_ok=True)
    st = path.lstat()
    check(path.resolve() == path and stat.S_ISDIR(st.st_mode) and st.st_uid == os.getuid()
          and stat.S_IMODE(st.st_mode) == 0o700, "unsafe private directory")


def write_json(path, value):
    # Evidence contains identities, never bootstrap tokens unless explicitly in
    # the private run config. All files are private and outside the repository.
    path.write_text(json.dumps(value, indent=2) + "\n")
    path.chmod(0o600)


def tree_digest(path):
    result = {}
    for file in sorted(path.rglob("*")):
        check(not file.is_symlink(), "unexpected symlink in preservation target")
        if file.is_file():
            result[str(file.relative_to(path))] = hashlib.sha256(file.read_bytes()).hexdigest()
    return result


def validate_ownership(baseline, current, roles, database, marker, recorded):
    old_roles = {r["name"]: r for r in baseline["roles"]}
    old_dbs = {d["name"]: d for d in baseline["databases"]}
    check(not set(roles.values()) & old_roles.keys() and database not in old_dbs,
          "creation intent conflicts with pre-existing objects")
    role_rows = {r["name"]: r for r in current["roles"] if r["name"] in roles.values()}
    for row in current["roles"]:
        if row["name"] in old_roles:
            check(row == old_roles[row["name"]], "pre-existing role changed")
        else:
            check(row["name"] in roles.values() and recorded["roles_attempted"]
                  and row["marker"] == marker and row["oid"] not in {r["oid"] for r in old_roles.values()}
                  and recorded["role_oids"].get(row["name"], row["oid"]) == row["oid"],
                  "ambiguous role ownership; refusing cleanup")
    check(set(old_roles) <= {r["name"] for r in current["roles"]}, "pre-existing role missing")
    for row in current["databases"]:
        if row["name"] in old_dbs:
            check(row == old_dbs[row["name"]], "pre-existing database changed")
        else:
            owner = role_rows.get(roles["owner"])
            check(row["name"] == database and recorded["database_attempted"] and owner is not None
                  and row["owner"] == owner["oid"] and row["marker"] in (None, marker)
                  and row["oid"] not in {d["oid"] for d in old_dbs.values()}
                  and recorded["database_oid"] in (None, row["oid"]),
                  "ambiguous database ownership; refusing cleanup")
    check(set(old_dbs) <= {d["name"] for d in current["databases"]}, "pre-existing database missing")


class Run:
    def __init__(self, evidence):
        self.evidence = evidence
        self.run_id = uuid.uuid4().hex
        self.parent = Path.home() / ".local/share/softteros/intake-demo"
        self.root = self.parent / self.run_id
        self.inode = None
        self.lock = None
        self.data, self.socket, self.state = (self.root / n for n in ("data", "socket", "lifecycle"))
        self.token = secrets.token_hex(24)
        self.roles = {k: "demo_" + self.run_id + "_" + k for k in ("owner", "runtime", "writer", "lock")}
        self.database = "demo_" + self.run_id + "_db"
        self.marker = "SoftterOs intake demo " + self.run_id
        self.server = self.http = None
        self.http_identity = None
        self.initial_catalog = self.system_id = self.config_hashes = None
        self.intent = {"roles_attempted": False, "database_attempted": False, "role_oids": {}, "database_oid": None}
        self.env = os.environ.copy()
        for key in list(self.env):
            if key.startswith("PG") or key.startswith("SOFTTEROS_"):
                del self.env[key]
        self.env.update({"PGAPPNAME": "demo_" + self.run_id, "PGCONNECT_TIMEOUT": "3", "PGPASSFILE": "/dev/null",
                         "PGOPTIONS": "-c statement_timeout=10000 -c lock_timeout=500 -c idle_in_transaction_session_timeout=10000 -c transaction_timeout=20000",
                         "GOENV": "off", "GOTOOLCHAIN": "local"})
        self.logs = []

    def prepare(self):
        # The caller already holds this owner object inside its cleanup guard.
        private_directory(self.parent, create=True)
        self.lock = (self.parent / "demo-lifecycle.lock").open("a")
        fcntl.flock(self.lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
        try:
            self.root.mkdir(mode=0o700)  # Exclusive, never overwrite/reuse.
            self.inode = self.root.stat().st_ino
        finally:
            signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        for path in (self.socket, self.state):
            path.mkdir(mode=0o700)
        (self.state / "startup.lock").touch(mode=0o600)
        (self.state / "startup.allowed").touch(mode=0o600)
        self.record()

    def record(self):
        write_json(self.evidence / "ownership.json", {"run_id": self.run_id, "root": str(self.root),
            "root_inode": self.inode, "system_identifier": self.system_id, "roles": self.roles,
            "database": self.database, "marker": self.marker, "intent": self.intent})

    def command(self, label, args, timeout=30, text=None, env=None):
        print("STAGE " + label, flush=True)
        with (self.evidence / (label + ".log")).open("w") as log:
            result = subprocess.run([str(a) for a in args], cwd=REPO, input=text, text=True,
                                    stdin=None if text is not None else subprocess.DEVNULL,
                                    stdout=log, stderr=subprocess.STDOUT, env=env or self.env, timeout=timeout)
        check(result.returncode == 0, label + " failed; retained stage log")

    def sql(self, query, database="postgres"):
        result = subprocess.run([str(BIN / "psql"), "-X", "--no-password", "-qAt", "-h", str(self.socket),
            "-p", "5432", "-U", "bkask", "-d", database, "-v", "ON_ERROR_STOP=1"],
            input=query, capture_output=True, text=True, env=self.env, timeout=15)
        if result.returncode:
            (self.evidence / "sql-error.log").write_text(result.stderr)
            raise RuntimeError("scoped fixture SQL failed; retained sanitized-target log")
        return result.stdout.strip()

    def catalog(self):
        return json.loads(self.sql("""SELECT json_build_object(
          'roles',(SELECT json_agg(json_build_object('name',rolname,'oid',oid,'login',rolcanlogin,'super',rolsuper,'marker',shobj_description(oid,'pg_authid')) ORDER BY rolname) FROM pg_roles),
          'databases',(SELECT json_agg(json_build_object('name',datname,'oid',oid,'owner',datdba,'marker',shobj_description(oid,'pg_database')) ORDER BY datname) FROM pg_database))"""))

    def initialize(self):
        self.command("initdb", [BIN / "initdb", "-D", self.data, "-U", "bkask", "--encoding=UTF8",
                    "--locale=C.UTF-8", "--auth-local=peer", "--auth-host=reject"])
        with (self.data / "postgresql.conf").open("a") as f:
            f.write("\nlisten_addresses=''\nport=5432\nunix_socket_directories='" + str(self.socket) + "'\n"
                    "unix_socket_permissions=0700\ntimezone='UTC'\nlog_statement='none'\n"
                    "log_parameter_max_length_on_error=0\nlog_line_prefix='%m [%p] %a '\n")
        (self.data / "pg_hba.conf").write_text("local postgres bkask peer\nlocal " + self.database + " bkask peer\n"
            "local " + self.database + " " + self.roles["runtime"] + " peer map=intake_demo\n"
            "local all all reject\nhost all all 0.0.0.0/0 reject\nhost all all ::0/0 reject\n")
        (self.data / "pg_ident.conf").write_text("intake_demo bkask " + self.roles["runtime"] + "\n")
        self.config_hashes = {n: hashlib.sha256((self.data / n).read_bytes()).hexdigest()
                              for n in ("postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf")}
        self.record()
        log = (self.evidence / "postgres.log").open("w"); self.logs.append(log)
        # Protection exists before Popen. Even interruption before Popen returns
        # is settled by the helper's pre-exec record and startup gate, not this flag.
        self.server = subprocess.Popen([sys.executable, str(LIFECYCLE), "launch", str(self.state),
            str(self.data), str(BIN / "postgres"), self.token, "-D", str(self.data)],
            stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT, env=self.env)
        deadline = time.monotonic() + 15
        while True:
            check(self.server.poll() is None, "owned PostgreSQL exited during startup")
            result = subprocess.run([str(BIN / "pg_isready"), "-h", str(self.socket), "-U", "bkask", "-d", "postgres", "-t", "1"],
                stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=self.env, timeout=2)
            if result.returncode == 0:
                break
            check(time.monotonic() < deadline, "owned PostgreSQL readiness deadline")
            time.sleep(0.05)  # Bounded readiness polling, not concurrency-test ordering.
        self.command("verify-postgres-process", [sys.executable, LIFECYCLE, "verify", self.state, self.data, BIN / "postgres", self.token])
        self.system_id = self.sql("SELECT system_identifier::text FROM pg_control_system()")
        check(self.sql("SELECT current_setting('data_directory')='" + str(self.data) + "' AND current_setting('listen_addresses')=''"
                       " AND current_setting('unix_socket_directories')='" + str(self.socket) + "' AND inet_server_addr() IS NULL"
                       " AND NOT EXISTS(SELECT 1 FROM pg_hba_file_rules WHERE error IS NOT NULL OR auth_method='trust')") == "t",
              "private cluster identity/authentication mismatch")
        self.initial_catalog = self.catalog(); write_json(self.evidence / "catalog-before.json", self.initial_catalog)
        self.record()

    def provision(self):
        variables = [x for k, v in self.roles.items() for x in ("-v", k + "_role=" + v)] + ["-v", "marker=" + self.marker]
        def file(path, database):
            self.command(path.name, [BIN / "psql", "-X", "--no-password", "-h", self.socket, "-U", "bkask",
                "-d", database, "-v", "ON_ERROR_STOP=1", *variables, "-f", path])
        self.intent["roles_attempted"] = True; self.record()
        file(REPO / "db/bootstrap.sql", "postgres")
        self.intent["role_oids"] = {r["name"]: r["oid"] for r in self.catalog()["roles"] if r["name"] in self.roles.values()}
        self.record()
        self.intent["database_attempted"] = True; self.record()
        self.sql('CREATE DATABASE "' + self.database + '" TEMPLATE template0 OWNER "' + self.roles["owner"] + '"')
        # PostgreSQL's JSON encoding represents oid values as decimal strings,
        # matching role OIDs and the catalog used for exact cleanup checks.
        self.intent["database_oid"] = self.sql("SELECT oid FROM pg_database WHERE datname='" + self.database + "'"); self.record()
        self.sql('COMMENT ON DATABASE "' + self.database + '" IS \'' + self.marker + "'")
        self.sql('REVOKE ALL ON DATABASE "' + self.database + '" FROM PUBLIC; GRANT CONNECT ON DATABASE "' + self.database + '" TO "' + self.roles["runtime"] + '";')
        self.sql('REVOKE ALL ON SCHEMA public FROM PUBLIC;', self.database)
        for path in sorted((REPO / "db/migrations").glob("*.sql")):
            file(path, self.database)
        # This run's restricted role authenticates directly through its exact peer
        # mapping. No superuser login + SET ROLE in application code.
        self.sql('ALTER ROLE "' + self.roles["runtime"] + '" LOGIN;')
        self.command("build-fixtures", [GO, "build", "-o", self.root / "fixtures", "./cmd/softteros-demo-fixtures"], timeout=120)
        seed = {"RunID": self.run_id, "Socket": str(self.socket), "Port": 5432, "Database": self.database,
                "RuntimeUser": self.roles["runtime"], "AdminUser": "bkask"}
        write_json(self.root / "seed.json", seed)
        self.command("seed-fixtures", [self.root / "fixtures", "--synthetic-demo", "--config", self.root / "seed.json"], timeout=100)
        self.command("build-server", [GO, "build", "-o", self.root / "server", "./cmd/softteros-demo"], timeout=120)

    def configure(self):
        # Provision once per isolated run, never per request or reconfiguration.
        # Private key file is destroyed with the positively identified run root.
        key_path = self.root / "creation.key"
        if not hasattr(self, "creation_key_ready"):
            with key_path.open("xb") as key_file:
                key_file.write(secrets.token_bytes(32))
            key_path.chmod(0o600)
            self.creation_key_ready = True
        key_info = key_path.lstat()
        check(stat.S_ISREG(key_info.st_mode) and key_info.st_uid == os.getuid()
              and stat.S_IMODE(key_info.st_mode) == 0o600 and key_info.st_size == 32,
              "private creation key unavailable")
        review_key = self.root / "review.key"
        if not hasattr(self, "review_key_ready"):
            with review_key.open("xb") as key_file:
                key_file.write(secrets.token_bytes(32))
            review_key.chmod(0o600)
            self.review_key_ready = True
        review_info = review_key.lstat()
        check(stat.S_ISREG(review_info.st_mode) and review_info.st_uid == os.getuid()
              and stat.S_IMODE(review_info.st_mode) == 0o600 and review_info.st_size == 32,
              "private review key unavailable")
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0)); port = probe.getsockname()[1]
        profiles = [
            {"name": "alex", "actor_id": "demo-alex", "scopes": [
                {"organization_id": org, "membership_id": member, "label": label}
                for org, member, label in [("meridian", "alex-meridian", "Meridian Travel Studio"),
                    ("northline", "alex-northline", "Northline Journeys"), ("empty", "alex-empty", "Empty demo organization"),
                    ("meridian", "alex-denied", "Meridian — no intake permission"), ("meridian", "alex-expired", "Meridian — expired membership"),
                    ("capture", "alex-create", "Capture demo — creation only"), ("capture", "alex-both", "Capture demo — creation and intake"),
                    ("capture", "alex-create-expired", "Capture demo — expired creation membership")]]},
            {"name": "blair", "actor_id": "demo-blair", "scopes": [{"organization_id": "northline", "membership_id": "blair-northline", "label": "Northline Journeys"},
                {"organization_id": "capture-other", "membership_id": "blair-create", "label": "Other capture demo — creation only"}]}]
        expiry = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() + 240))
        self.config = {"synthetic": True, "run_id": self.run_id, "origin": "http://127.0.0.1:" + str(port),
            "socket": str(self.socket), "port": 5432, "database": self.database, "runtime_user": self.roles["runtime"],
            "static_dir": str(REPO / "web/out"), "creation_key_file": str(key_path), "review_key_file": str(review_key), "profiles": profiles,
            "bootstraps": [{"profile": p["name"], "token": secrets.token_urlsafe(32), "expires_at": expiry} for p in profiles]}
        write_json(self.root / "runtime.json", self.config)
        # The credential is never printed or placed in a query string/log.
        (self.root / "launch-url.txt").write_text(self.config["origin"] + "/#bootstrap=" + self.config["bootstraps"][0]["token"] + "\n")
        (self.root / "launch-url.txt").chmod(0o600)

    def tests(self):
        env = self.env | {"SOFTTEROS_DEMO_CONFIG": str(self.root / "runtime.json")}
        self.command("go-normal", [GO, "test", "-v", "-count=1", "-timeout=90s", "./..."], timeout=180, env=env)
        self.command("go-race", [GO, "test", "-race", "-v", "-count=1", "-timeout=90s", "./..."], timeout=240, env=env)
        self.command("go-vet", [GO, "vet", "./..."], timeout=120)

    def start_http(self):
        log = (self.evidence / "http.log").open("w"); self.logs.append(log)
        old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
        try:
            self.http = subprocess.Popen([str(self.root / "server"), "--synthetic-demo", "--config", str(self.root / "runtime.json")],
                stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT, env=self.env,
                restore_signals=True, preexec_fn=lambda: signal.pthread_sigmask(signal.SIG_SETMASK, old_mask))
            # Block interruptions only while storing this exact child's identity.
            proc = Path("/proc") / str(self.http.pid)
            self.http_identity = (self.http.pid, proc.stat().st_uid, (proc / "stat").read_text().rsplit(")", 1)[1].split()[19])
        finally:
            signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)
        deadline = time.monotonic() + 10
        ready = self.root / "http-ready.json"
        while not ready.exists():
            check(self.http.poll() is None, "HTTP process exited before readiness")
            check(time.monotonic() < deadline, "HTTP readiness deadline")
            time.sleep(0.05)
        record = json.loads(ready.read_text())
        check(record == {"pid": self.http.pid, "origin": self.config["origin"]}, "HTTP readiness identity mismatch")

    def smoke(self):
        # Ordinary HTTP test client, not a browser or browser-policy workaround.
        origin = self.config["origin"]
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        def http(path, method="GET", body=None, cookie=None, csrf=None):
            headers = {"Origin": origin, "X-SoftterOs-Demo": "1"}
            if body is not None:
                headers["Content-Type"] = "application/json"
            if cookie:
                headers["Cookie"] = cookie
            if csrf:
                headers["X-SoftterOs-CSRF"] = csrf
            req = urllib.request.Request(origin + path, data=json.dumps(body).encode() if body is not None else None, method=method, headers=headers)
            try:
                response = opener.open(req, timeout=35)
            except urllib.error.HTTPError as error:
                response = error
            with response:
                return response.status, response.headers, response.read(200001)
        status, headers, body = http("/")
        check(status == 200 and b"Synthetic" in body and headers.get("Content-Security-Policy"), "export HTTP control failed")
        status, headers, body = http("/api/demo/session", "POST", {"bootstrap_token": self.config["bootstraps"][0]["token"]})
        check(status == 200, "HTTP bootstrap failed")
        cookie = headers["Set-Cookie"].split(";", 1)[0]; csrf = json.loads(body)["csrf_token"]
        status, _, body = http("/api/enquiries/intake?organization_id=meridian&membership_id=alex-meridian", cookie=cookie, csrf=csrf)
        page = json.loads(body)
        check(status == 200 and len(page["items"]) == 25 and page["next_after_enquiry_id"] == "ENQ-10025", "live intake response failed")
        status, _, body = http("/api/enquiries/intake?organization_id=meridian&membership_id=alex-denied", cookie=cookie, csrf=csrf)
        check(status == 403 and set(json.loads(body)) == {"error", "request_id"}, "live denied response failed")
        for route in ("/api/provision", "/AGENTS.md", "/.env"):
            check(http(route)[0] == 404, "unapproved HTTP surface")
        command = {"organization_id": "capture", "membership_id": "alex-create", "request_key": "smoke_" + secrets.token_hex(16),
            "input": {"contact_name": "Synthetic HTTP traveller", "contact_email": "synthetic@example.test", "destination": "Bergen",
                      "traveller_count": 2, "travel_start": "2025-01-01", "travel_end": "2025-01-08"}}
        status, headers, body = http("/api/enquiries", "POST", command, cookie, csrf)
        created = json.loads(body)
        check(status == 201 and headers.get("Cache-Control") == "no-store", "live creation failed")
        status, _, body = http("/api/enquiries/creation-outcome", "POST", command, cookie, csrf)
        recovered = json.loads(body)
        check(status == 200 and recovered["acknowledgement"] == created["acknowledgement"]
              and recovered["request_id"] != created["request_id"], "live recovery failed")
        check(http("/api/enquiries/intake?organization_id=capture&membership_id=alex-create", cookie=cookie, csrf=csrf)[0] == 403,
              "creation incorrectly implied intake")
        review = {"organization_id": "meridian", "membership_id": "alex-meridian", "enquiry_id": "ENQ-10057",
                  "expected_version": 1, "request_key": "review_smoke_" + secrets.token_hex(16)}
        status, _, body = http("/api/enquiries/start-review", "POST", review, cookie, csrf)
        reviewed = json.loads(body)
        check(status == 200 and reviewed["acknowledgement"]["enquiry_id"] == "ENQ-10057"
              and reviewed["acknowledgement"]["assignee_membership_id"] == "alex-meridian"
              and reviewed["acknowledgement"]["version"] == 2, "live review failed")
        status, _, body = http("/api/enquiries/start-review-outcome", "POST", review, cookie, csrf)
        check(status == 200 and json.loads(body)["acknowledgement"] == reviewed["acknowledgement"], "live review recovery failed")
        status, headers, body = http("/api/enquiries/assigned-summary?organization_id=meridian&membership_id=alex-meridian&enquiry_id=ENQ-10057", cookie=cookie, csrf=csrf)
        summary = json.loads(body)
        check(status == 200 and headers.get("Cache-Control") == "no-store" and set(summary) == {"summary", "request_id"}
              and summary["summary"] == {"enquiry_id": "ENQ-10057", "state": "Under review", "version": 2, "destination": "Kyoto",
                  "traveller_count": 2, "travel_start": None, "travel_end": None}, "live assigned summary failed")
        status, _, body = http("/api/enquiries/assigned-summary?organization_id=meridian&membership_id=alex-denied&enquiry_id=ENQ-10057", cookie=cookie, csrf=csrf)
        check(status == 404 and json.loads(body)["error"]["code"] == "enquiry_unavailable" and set(json.loads(body)) == {"error", "request_id"}, "live assigned denial failed")
        write_json(self.evidence / "http-smoke.json", {"static_export": "PASS", "bootstrap": "PASS", "intake": "PASS", "denial": "PASS", "forbidden_routes": "PASS",
            "creation": "PASS", "recovery": "PASS", "review": "PASS", "review_recovery": "PASS", "assigned_summary": "PASS", "assigned_denial": "PASS", "independent_permissions": "PASS", "browser": "UNVERIFIED"})
        print("PASS real loopback HTTP smoke (no browser)", flush=True)

    def stop_http(self):
        if self.http is None or self.http.poll() is not None:
            return
        proc = Path("/proc") / str(self.http.pid)
        identity = (self.http.pid, proc.stat().st_uid, (proc / "stat").read_text().rsplit(")", 1)[1].split()[19])
        check(identity == self.http_identity and (proc / "exe").resolve() == self.root / "server", "HTTP process identity uncertain; refusing stop")
        self.http.send_signal(signal.SIGTERM)
        self.http.wait(timeout=15)
        check(self.http.returncode == 0, "HTTP shutdown reported failure")

    def cleanup(self):
        if self.inode is None:
            if self.lock is not None:
                self.lock.close()
            return
        self.stop_http()
        private_directory(self.root)
        check(self.root.parent == self.parent and self.root.name == self.run_id and self.root.stat().st_ino == self.inode,
              "run directory identity changed; refusing cleanup")
        if self.system_id is not None and self.initial_catalog is not None:
            check(self.sql("SELECT system_identifier::text FROM pg_control_system()") == self.system_id, "cluster identity changed")
            deadline = time.monotonic() + 30
            while self.sql("SELECT count(*) FROM pg_stat_activity WHERE backend_type='client backend' AND pid<>pg_backend_pid()") != "0":
                check(time.monotonic() < deadline, "clients not settled; refusing database/server cleanup")
                time.sleep(0.05)
            current = self.catalog()
            validate_ownership(self.initial_catalog, current, self.roles, self.database, self.marker, self.intent)
            if any(d["name"] == self.database for d in current["databases"]):
                self.sql('DROP DATABASE "' + self.database + '"')
            for role in current["roles"]:
                if role["name"] in self.roles.values():
                    self.sql('DROP ROLE "' + role["name"] + '"')
            after = self.catalog(); check(after == self.initial_catalog, "demo initial catalog not restored")
            write_json(self.evidence / "catalog-after.json", after)
            check(self.config_hashes == {n: hashlib.sha256((self.data / n).read_bytes()).hexdigest() for n in self.config_hashes}, "demo configuration changed")
        if (self.state / "startup.lock").exists():
            self.command("stop-owned-postgres", [sys.executable, LIFECYCLE, "stop", self.state, self.data, BIN / "postgres", self.token], timeout=40)
        if self.server is not None:
            self.server.wait(timeout=3)
        for log in self.logs:
            log.close()
        # Stop proof + exclusive directory identity are prerequisites for removal.
        check(not (self.data / "postmaster.pid").exists(), "owned PostgreSQL still has a PID file")
        for name in ("startup-process.json", "startup.stopped", "startup.sealed"):
            if (self.state / name).exists():
                shutil.copyfile(self.state / name, self.evidence / name)
        shutil.rmtree(self.root)
        if self.lock is not None:
            self.lock.close()
        write_json(self.evidence / "cleanup.json", {"run_id": self.run_id, "owned_directory_removed": not self.root.exists(),
            "catalog_restored": self.initial_catalog is not None, "server_stopped": True, "http_stopped": True})
        print("CLEANUP PASS: exact demo objects/processes removed; baseline cluster untouched", flush=True)


class Interrupted(Exception):
    def __init__(self, signum):
        self.signum = signum


def interrupted(signum, _frame):
    raise Interrupted(signum)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("verify", "serve"))
    args = parser.parse_args(argv)
    os.umask(0o077)
    check(os.getuid() != 0 and pwd.getpwuid(os.getuid()).pw_name == "bkask", "existing non-root bkask user required")
    check((REPO / "web/out/index.html").is_file(), "build the static export before the demo run")
    evidence = Path(tempfile.mkdtemp(prefix="softteros-intake-demo-", dir=Path.home() / ".cache"))
    print("EVIDENCE " + str(evidence), flush=True)
    owner = None
    error = None
    signals = {s: signal.getsignal(s) for s in (signal.SIGINT, signal.SIGTERM)}
    for s in signals:
        signal.signal(s, interrupted)
    try:
        owner = Run(evidence)
        owner.prepare()
        owner.initialize(); owner.provision(); owner.configure()
        if args.mode == "verify":
            owner.tests()
            owner.configure()  # Fresh one-use demo session after compilation/tests.
        owner.start_http()
        if args.mode == "verify":
            owner.smoke()
        else:
            print("Private one-use launch URL file: " + str(owner.root / "launch-url.txt"), flush=True)
            print("Synthetic demo lifetime: 30 minutes; interrupt to clean up", flush=True)
            check(owner.http.wait(timeout=1800) == 0, "HTTP server exited unsuccessfully")
    except BaseException as failure:
        error = failure
    finally:
        for s in signals:
            signal.signal(s, signal.SIG_IGN)
        try:
            if owner is not None:
                owner.cleanup()
        except BaseException as failure:
            print("CLEANUP BLOCKED: " + str(failure) + "; preserve " + str(evidence), file=sys.stderr)
            if error is None:
                error = failure
        for s, handler in signals.items():
            signal.signal(s, handler)
    if isinstance(error, Interrupted):
        return 128 + error.signum
    if error is not None:
        print("DEMO FAILED: " + str(error), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
