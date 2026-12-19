"""Operations restricted to the local mobius Colima profile."""

import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import tomllib

DOCKER = ["docker", "--context", "colima-mobius"]
COMPOSE = DOCKER + ["compose", "-p", "mobius-lab", "-f", "compose.yaml"]
SSH = ["colima", "ssh", "--profile", "mobius", "--"]
RUNNER = COMPOSE + ["exec", "-T", "runner"]
RUNNER_CONFIG = "/etc/gitlab-runner/config.toml"
IMAGES = ["mobius-lab:dev", "python:3.13-alpine"]
RESTRICTIONS = {
    "allowed_images": IMAGES,
    "services_limit": 0,
    "security_opt": ["no-new-privileges:true"],
    "disable_cache": True,
}


def output(args):
    return subprocess.check_output(args, text=True, timeout=30).strip()


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def profile():
    info = json.loads(output(["colima", "status", "--profile", "mobius", "--json"]))
    host = output(
        DOCKER
        + [
            "context",
            "inspect",
            "colima-mobius",
            "--format",
            "{{.Endpoints.docker.Host}}",
        ]
    )
    expected = "unix://" + str(Path.home() / ".colima/mobius/docker.sock")
    require(info["docker_socket"] == host == expected, "Unexpected Docker endpoint")
    require(
        info["runtime"] == "docker" and not info["kubernetes"],
        "Expected Docker without Kubernetes",
    )
    filesystems = output(SSH + ["findmnt", "-rn", "-o", "FSTYPE"]).splitlines()
    require(
        not set(filesystems).intersection({"virtiofs", "9p", "fuse.sshfs"}),
        "Host share active. Run make lab-down and make lab-up to apply isolation.",
    )
    subprocess.run(
        SSH
        + [
            "sh",
            "-ec",
            'test -z "$SSH_AUTH_SOCK" && test ! -e /proc/sys/fs/binfmt_misc/qemu-x86_64',
        ],
        check=True,
    )
    print("mobius: Docker only, no host shares, forwarded SSH agent or x86 emulation")


def runner_config():
    return output(RUNNER + ["cat", RUNNER_CONFIG])


def restricted_config(text):
    runners = tomllib.loads(text)["runners"]
    require(
        len(runners) == 1 and runners[0]["executor"] == "docker",
        "Expected one Docker runner",
    )
    require(
        runners[0].get("url", "").rstrip("/") == "http://gitlab.test:8088",
        "Unexpected runner endpoint",
    )
    config = runners[0]["docker"]
    require(
        config.get("network_mode") == "mobius-lab"
        and config.get("image") in IMAGES
        and not config.get("privileged")
        and not config.get("services_privileged")
        and not config.get("devices")
        and not config.get("cap_add")
        and not config.get("volumes_from")
        and not config.get("services")
        and not config.get("host")
        and config.get("volumes", []) in ([], ["/cache"]),
        "Unexpected runner permissions. Inspect config.toml before continuing.",
    )
    if all(config.get(k) == v for k, v in RESTRICTIONS.items()):
        return text
    # Only migrate the stock registration created by this lab.
    require(
        not any(
            k in config for k in ("allowed_images", "services_limit", "security_opt")
        ),
        "Custom runner restrictions found. Inspect config.toml.",
    )
    body = "\n".join(f"    {k} = {json.dumps(v)}" for k, v in RESTRICTIONS.items())
    updated = re.sub(r"(?m)^ +disable_cache = (true|false)$", "", text)
    updated = updated.replace("[runners.docker]", "[runners.docker]\n" + body, 1)
    config.update(RESTRICTIONS)
    require(
        tomllib.loads(updated)["runners"] == runners,
        "Unexpected runner configuration change",
    )
    return updated


def restrict_runner():
    original = runner_config()
    updated = restricted_config(original)
    if original == updated:
        return
    # The runner reloads config.toml automatically. Never print the registration token.
    subprocess.run(
        RUNNER
        + [
            "sh",
            "-ec",
            """
        umask 077
        cd /etc/gitlab-runner
        tmp=$(mktemp ./config.XXXXXX)
        cat > "$tmp"
        mv "$tmp" config.toml
    """,
        ],
        input=updated + "\n",
        text=True,
        check=True,
    )
    require(runner_config() == updated, "Runner restrictions were not saved")


def doctor(ready, state):
    profile()
    for args in (
        ["colima", "version"],
        ["limactl", "--version"],
        DOCKER + ["compose", "version"],
        DOCKER + ["buildx", "version"],
        DOCKER
        + [
            "version",
            "--format",
            "{{range .Server.Components}}{{.Name}} {{.Version}} {{end}}",
        ],
    ):
        print(output(args).splitlines()[0])
    print("Mac free space:", shutil.disk_usage(Path.home()).free // 2**30, "GiB")
    print(output(SSH + ["df", "-h", "/", "/var/lib/docker"]))
    require(
        state.is_file()
        and not state.is_symlink()
        and not stat.S_IMODE(state.stat().st_mode) & 0o077,
        "Expected private .state.json (chmod 600)",
    )
    ports = output(COMPOSE + ["port", "gitlab", "8088"])
    require(
        ports == "127.0.0.1:8088" and ready(), "GitLab must be ready on 127.0.0.1:8088"
    )
    config = runner_config()
    require(
        config == restricted_config(config),
        "Run make lab-up to apply runner restrictions",
    )
    verified = subprocess.run(
        RUNNER + ["gitlab-runner", "verify"], capture_output=True, timeout=30
    )
    require(
        verified.returncode == 0 and b"is valid" in verified.stdout + verified.stderr,
        "Runner registration failed",
    )
    print("GitLab ready on loopback. Restricted runner registration verified.")


def idle():
    running = set(output(DOCKER + ["ps", "--format", "{{.Names}}"]).splitlines())
    require(
        running == {"mobius-lab-gitlab-1", "mobius-lab-runner-1"},
        "Expected only the two idle lab containers",
    )


def update():
    profile()
    idle()
    try:
        subprocess.run(COMPOSE + ["stop", "-t", "120"], check=True)
        subprocess.run(["colima", "update", "--profile", "mobius"], check=True)
    finally:
        subprocess.run(COMPOSE + ["start"], check=True)


def clean(state, api):
    """Only retire recorded, completed fixture pairs on this specific lab."""
    profile()
    idle()
    selection = os.getenv("LAB_CLEAN", "")
    records = state.get("completed", {})
    current = {state.get("policy"), state.get("gitops")}
    eligible = {
        key: pair
        for key, pair in records.items()
        if not current.intersection(pair.values())
    }
    if not selection:
        for key, pair in eligible.items():
            print(key, pair["policy"], pair["gitops"])
        print(
            "Preview only. Set LAB_CLEAN=<listed suffix> for one retired pair or LAB_CLEAN=cache for unused build cache older than 7 days."
        )
        return
    if selection == "cache":
        subprocess.run(
            DOCKER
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
        return
    require(
        re.fullmatch("[0-9a-f]{6}", selection) and selection in eligible,
        "Unknown or current test pair",
    )
    pair = eligible[selection]
    require(set(pair) == {"policy", "gitops"}, "Invalid project record")
    for role, project in pair.items():
        require(re.fullmatch(r"projects/[1-9][0-9]*", project), "Invalid project ID")
        data = api(project)
        require(
            data["path_with_namespace"] == f"root/lab-{role}-{selection}"
            and data["visibility"] == "private"
            and "projects/" + str(data["id"]) == project,
            "Project identity changed",
        )
        require(
            not api(project + "/merge_requests?state=opened")
            and not api(project + "/pipelines?status=running")
            and not api(project + "/jobs?scope[]=pending&scope[]=running"),
            "Project still active",
        )
    for project in pair.values():
        api(project, "DELETE")
    del records[selection]
