"""Offline checks for the local GitLab maintenance commands."""

import json
import os
from pathlib import Path
import subprocess
import tomllib
import unittest
from unittest.mock import patch, call, Mock
import maintenance as lab

RUNNER = """concurrent = 1
[[runners]]
  executor = "docker"
  token = "fixture"
  url = "http://gitlab.test:8088"
  [runners.docker]
    privileged = false
    network_mode = "mobius-lab"
    image = "python:3.13-alpine"
    volumes = ["/cache"]
    disable_cache = false
"""


class LabTests(unittest.TestCase):
    def test_runner_is_restricted_once_without_changing_identity(self):
        restricted = lab.restricted_config(RUNNER)
        self.assertEqual(lab.restricted_config(restricted), restricted)
        runner = tomllib.loads(restricted)["runners"][0]
        self.assertEqual(runner["token"], "fixture")
        config = runner["docker"]
        self.assertEqual(
            config["allowed_images"], ["mobius-lab:dev", "python:3.13-alpine"]
        )
        self.assertEqual(config["services_limit"], 0)
        self.assertTrue(config["disable_cache"])
        self.assertIn("no-new-privileges:true", config["security_opt"])

    def test_refuse_unexpected_runner_access(self):
        for text in (
            RUNNER.replace("false", "true"),
            RUNNER.replace("/cache", "/var/run/docker.sock:/var/run/docker.sock"),
            RUNNER + '    allowed_images = ["**"]',
            RUNNER.replace("mobius-lab", "host"),
        ):
            with self.assertRaises(RuntimeError):
                lab.restricted_config(text)

    def test_reject_shared_home_and_wrong_daemon(self):
        endpoint = "unix://" + str(Path.home() / ".colima/mobius/docker.sock")
        info = json.dumps(
            {"runtime": "docker", "kubernetes": False, "docker_socket": endpoint}
        )
        for result in ([info, "unix:///other"], [info, endpoint, "ext4\nvirtiofs"]):
            with (
                patch.object(lab, "output", side_effect=result),
                self.assertRaises(RuntimeError),
            ):
                lab.profile()

    def test_refuse_maintenance_with_jobs_or_other_workloads(self):
        names = "mobius-lab-gitlab-1\nmobius-lab-runner-1"
        with patch.object(lab, "output", return_value=names):
            lab.idle()
        for running in ("", names + "\nrunner-job", "other-service"):
            with (
                patch.object(lab, "output", return_value=running),
                self.assertRaises(RuntimeError),
            ):
                lab.idle()

    @patch.object(lab, "profile")
    @patch.object(lab, "idle")
    def test_restore_containers_on_update_failure(self, idle, profile):
        with patch.object(
            subprocess,
            "run",
            side_effect=[None, subprocess.CalledProcessError(1, "colima"), None],
        ) as run:
            with self.assertRaises(subprocess.CalledProcessError):
                lab.update()
            self.assertEqual(
                run.call_args_list,
                [
                    call(lab.COMPOSE + ["stop", "-t", "120"], check=True),
                    call(["colima", "update", "--profile", "mobius"], check=True),
                    call(lab.COMPOSE + ["start"], check=True),
                ],
            )


@patch.object(lab, "profile")
@patch.object(lab, "idle")
class CleanupTests(unittest.TestCase):
    def setUp(self):
        self.state = {
            "policy": "projects/3",
            "gitops": "projects/4",
            "completed": {
                "abc123": {"policy": "projects/1", "gitops": "projects/2"},
                "fed123": {"policy": "projects/3", "gitops": "projects/4"},
            },
        }

    def test_preview_and_current_pair_never_delete(self, idle, profile):
        api = Mock()
        with patch.dict(os.environ, LAB_CLEAN=""), patch("builtins.print"):
            lab.clean(self.state, api)
        for key in ["fed123", "not-a-pair", "fefefe"]:
            with patch.dict(os.environ, LAB_CLEAN=key), self.assertRaises(RuntimeError):
                lab.clean(self.state, api)
        api.assert_not_called()

    def test_prune_only_aged_build_cache_in_lab(self, idle, profile):
        with (
            patch.dict(os.environ, LAB_CLEAN="cache"),
            patch.object(subprocess, "run") as run,
        ):
            lab.clean(self.state, Mock())
        run.assert_called_once_with(
            lab.DOCKER
            + [
                "buildx",
                "prune",
                "--builder",
                "colima-mobius",
                "--filter",
                "until=168h",
                "--force",
            ],
            check=True,
        )

    def test_delete_only_validated_old_pair(self, idle, profile):
        def fake(path, method="GET"):
            if method == "DELETE" or "?" in path:
                return []
            role = "policy" if path == "projects/1" else "gitops"
            return {
                "id": int(path.split("/")[-1]),
                "path_with_namespace": f"root/lab-{role}-abc123",
                "visibility": "private",
            }

        with patch.dict(os.environ, LAB_CLEAN="abc123"):
            for bad in ["renamed", "active", "none"]:

                def respond(path, method="GET"):
                    if bad == "renamed" and path == "projects/2":
                        return {**fake(path), "path_with_namespace": "root/production"}
                    if bad == "active" and path.startswith("projects/2/jobs?"):
                        return [{"id": 1}]
                    return fake(path, method)

                api = Mock(side_effect=respond)
                if bad == "none":
                    lab.clean(self.state, api)
                else:
                    with self.assertRaises(RuntimeError):
                        lab.clean(self.state, api)
                deletes = [c for c in api.call_args_list if "DELETE" in c.args]
                self.assertEqual(
                    deletes,
                    [call("projects/1", "DELETE"), call("projects/2", "DELETE")]
                    if bad == "none"
                    else [],
                )
        self.assertEqual(list(self.state["completed"]), ["fed123"])
