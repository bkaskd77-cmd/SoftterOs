#!/usr/bin/env python3
"""Pure ownership and runner-exit checks; real cleanup is exercised by verify."""
import contextlib
import copy
import importlib.util
import io
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("demo_intake", Path(__file__).with_name("demo-intake.py"))
demo = importlib.util.module_from_spec(spec)
spec.loader.exec_module(demo)


class ServeExitTests(unittest.TestCase):
    def run_serve(self, child_status, cleanup_error=None, wait_error=None):
        # Replace resource operations entirely: no child, HTTP or database starts.
        owner = mock.Mock(spec=demo.Run)
        owner.root = Path("/synthetic-run")
        owner.http = mock.Mock()
        owner.http.wait.return_value = child_status
        owner.http.wait.side_effect = wait_error
        owner.cleanup.side_effect = cleanup_error
        output, errors = io.StringIO(), io.StringIO()
        with (
            mock.patch.object(demo, "Run", return_value=owner),
            mock.patch.object(demo.os, "umask"),
            mock.patch.object(demo.os, "getuid", return_value=1000),
            mock.patch.object(demo.pwd, "getpwuid", return_value=mock.Mock(pw_name="bkask")),
            mock.patch.object(demo.Path, "is_file", return_value=True),
            mock.patch.object(demo.tempfile, "mkdtemp", return_value="/synthetic-evidence"),
            mock.patch.object(demo.signal, "getsignal", return_value=demo.signal.SIG_DFL),
            mock.patch.object(demo.signal, "signal") as handlers,
            contextlib.redirect_stdout(output),
            contextlib.redirect_stderr(errors),
        ):
            result = demo.main(["serve"])
        owner.start_http.assert_called_once_with()
        owner.http.wait.assert_called_once_with(timeout=1800)
        owner.cleanup.assert_called_once_with()
        self.assertEqual(handlers.call_args_list[-2:], [
            mock.call(demo.signal.SIGINT, demo.signal.SIG_DFL),
            mock.call(demo.signal.SIGTERM, demo.signal.SIG_DFL),
        ])
        return result, errors.getvalue()

    def test_child_success_and_cleanup_success(self):
        result, errors = self.run_serve(0)
        self.assertEqual(result, 0)
        self.assertEqual(errors, "")

    def test_child_failure_and_cleanup_success(self):
        result, errors = self.run_serve(7)
        self.assertEqual(result, 1)
        self.assertIn("DEMO FAILED: HTTP server exited unsuccessfully", errors)
        self.assertNotIn("CLEANUP BLOCKED:", errors)

    def test_child_success_and_cleanup_failure(self):
        result, errors = self.run_serve(0, RuntimeError("synthetic cleanup failure"))
        self.assertEqual(result, 1)
        self.assertIn("CLEANUP BLOCKED: synthetic cleanup failure", errors)
        self.assertIn("DEMO FAILED: synthetic cleanup failure", errors)

    def test_child_failure_and_cleanup_failure(self):
        result, errors = self.run_serve(7, RuntimeError("synthetic cleanup failure"))
        self.assertEqual(result, 1)
        self.assertIn("DEMO FAILED: HTTP server exited unsuccessfully", errors)
        self.assertIn("CLEANUP BLOCKED: synthetic cleanup failure", errors)

    def test_interrupt_status_preserved_after_cleanup(self):
        for signum in (demo.signal.SIGINT, demo.signal.SIGTERM):
            for cleanup_fails in (False, True):
                with self.subTest(signum=signum, cleanup_fails=cleanup_fails):
                    failure = RuntimeError("synthetic cleanup failure") if cleanup_fails else None
                    result, errors = self.run_serve(None, failure, demo.Interrupted(signum))
                    self.assertEqual(result, 128 + signum)
                    if cleanup_fails:
                        self.assertIn("CLEANUP BLOCKED: synthetic cleanup failure", errors)
                    else:
                        self.assertEqual(errors, "")


class CreationKeyTests(unittest.TestCase):
    def test_reconfiguration_retains_the_explicit_private_run_key(self):
        with tempfile.TemporaryDirectory() as directory:
            owner = demo.Run.__new__(demo.Run)
            owner.root = Path(directory)
            owner.run_id = "a" * 32
            owner.socket = owner.root / "socket"
            owner.database = "demo_" + owner.run_id + "_db"
            owner.roles = {"runtime": "demo_" + owner.run_id + "_runtime"}
            owner.configure()
            key_path = owner.root / "creation.key"
            before = key_path.read_bytes()
            review_path = owner.root / "review.key"
            review_before = review_path.read_bytes()
            self.assertEqual(len(review_before), 32)
            self.assertNotEqual(review_before, before)
            self.assertEqual(review_path.stat().st_mode & 0o777, 0o600)
            self.assertEqual(len(before), 32)
            self.assertEqual(key_path.stat().st_mode & 0o777, 0o600)
            owner.configure()
            self.assertEqual(key_path.read_bytes(), before)
            self.assertEqual(owner.config["creation_key_file"], str(key_path))
            self.assertNotIn(before.hex(), (owner.root / "runtime.json").read_text())
            self.assertEqual(review_path.read_bytes(), review_before)
            self.assertEqual(owner.config["review_key_file"], str(review_path))
            self.assertNotIn(review_before.hex(), (owner.root / "runtime.json").read_text())

    def test_review_key_missing_or_preexisting_never_gets_a_fallback(self):
        with tempfile.TemporaryDirectory() as directory:
            owner = demo.Run.__new__(demo.Run)
            owner.root = Path(directory)
            path = owner.root / "review.key"
            path.write_bytes(b"preexisting")
            with self.assertRaises(FileExistsError):
                owner.configure()
            self.assertEqual(path.read_bytes(), b"preexisting")
            owner.review_key_ready = True
            with self.assertRaises(RuntimeError):
                owner.configure()
            path.unlink()  # Exact fixture-owned file, never a run's retained key.
            with self.assertRaises(FileNotFoundError):
                owner.configure()

    def test_existing_or_missing_key_is_not_replaced_with_a_fallback(self):
        with tempfile.TemporaryDirectory() as directory:
            owner = demo.Run.__new__(demo.Run)
            owner.root = Path(directory)
            key_path = owner.root / "creation.key"
            key_path.write_bytes(b"preexisting")
            with self.assertRaises(FileExistsError):
                owner.configure()
            self.assertEqual(key_path.read_bytes(), b"preexisting")
            owner.creation_key_ready = True
            with self.assertRaises(RuntimeError):
                owner.configure()
            key_path.unlink()  # Only this fixture's exact temporary file.
            with self.assertRaises(FileNotFoundError):
                owner.configure()


class OwnershipTests(unittest.TestCase):
    def setUp(self):
        self.roles = {k: "owned_" + k for k in ("owner", "runtime", "writer", "lock")}
        self.old = {"roles": [{"name": "preexisting", "oid": 1, "marker": None}],
                    "databases": [{"name": "postgres", "oid": 2, "owner": 1, "marker": None}]}
        self.now = copy.deepcopy(self.old)
        self.now["roles"] += [{"name": name, "oid": i + 10, "marker": "marker"} for i, name in enumerate(self.roles.values())]
        self.now["databases"] += [{"name": "owned_db", "oid": 20, "owner": 10, "marker": "marker"}]
        self.intent = {"roles_attempted": True, "database_attempted": True, "role_oids": {}, "database_oid": None}

    def check(self):
        demo.validate_ownership(self.old, self.now, self.roles, "owned_db", "marker", self.intent)

    def test_verified_and_uncertain_completion(self):
        self.check()
        self.now["databases"][-1]["marker"] = None
        self.check()  # Intent + absent baseline + verified new owner, not name alone.

    def test_names_alone_never_own_resources(self):
        self.now["roles"][-1]["marker"] = None
        with self.assertRaises(RuntimeError): self.check()

    def test_oid_rebinding_rejected(self):
        self.intent["database_oid"] = 99
        with self.assertRaises(RuntimeError): self.check()

    def test_recorded_postgres_json_oid_representation(self):
        # json_build_object emits the PostgreSQL oid type as a decimal string.
        # Exercise the exact recorded-success path, not only uncertain creation.
        for catalog in (self.old, self.now):
            for row in catalog["roles"]:
                row["oid"] = str(row["oid"])
            for row in catalog["databases"]:
                row["oid"], row["owner"] = str(row["oid"]), str(row["owner"])
        self.intent["role_oids"] = {r["name"]: r["oid"] for r in self.now["roles"] if r["name"] in self.roles.values()}
        self.intent["database_oid"] = "20"
        self.check()
        self.intent["database_oid"] = "21"
        with self.assertRaises(RuntimeError): self.check()

    def test_preexisting_objects_preserved(self):
        self.now["roles"][0]["marker"] = "changed"
        with self.assertRaises(RuntimeError): self.check()

    def test_unplanned_object_rejected(self):
        self.now["databases"].append({"name": "other", "oid": 30, "owner": 10, "marker": "marker"})
        with self.assertRaises(RuntimeError): self.check()

    def test_missing_intention_rejected(self):
        self.intent["database_attempted"] = False
        with self.assertRaises(RuntimeError): self.check()


if __name__ == "__main__":
    unittest.main()
