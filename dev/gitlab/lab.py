"""Disposable GitLab CE integration experiment. Only talks to the local Compose lab."""

import datetime
import json
import os
import re
from pathlib import Path
import secrets
import subprocess
import argparse
import time
import urllib.error
import urllib.request

if __package__:
    from . import maintenance
else:
    import maintenance

HERE = Path(__file__).resolve().parent
os.chdir(HERE)
COMPOSE = maintenance.COMPOSE
BASE = "http://127.0.0.1:8088"
IDENTITIES = ("author", "reviewer", "robot", "publisher", "adminowner", "reader")
STATE = Path(".state.json")
os.umask(0o077)
if STATE.is_symlink() or (
    STATE.exists() and (not STATE.is_file() or STATE.stat().st_mode & 0o077)
):
    raise SystemExit("Require a private regular .state.json file (chmod 600)")
s = json.loads(STATE.read_text()) if STATE.exists() else {}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Keep local API headers on the configured loopback endpoint."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


http = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def save():
    STATE.write_text(json.dumps(s))


def wait(label, check, seconds=180):
    print("Waiting for", label, flush=True)
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(2)
    raise RuntimeError("timeout waiting for " + label)


def ready():
    try:
        return http.open(BASE + "/users/sign_in", timeout=4).status == 200
    except OSError:
        return False


def api(path, method="GET", who="root", /, **body):
    req = urllib.request.Request(
        BASE + "/api/v4/" + path,
        headers={"PRIVATE-TOKEN": s[who], "Content-Type": "application/json"},
        data=json.dumps(body).encode() if body else None,
        method=method,
    )
    with http.open(req, timeout=30) as resp:
        if path.endswith("/trace"):
            return resp.read().decode(errors="replace")
        return json.loads(resp.read() or "null")


def init():
    wait("local CE readiness", ready, 600)
    if "root" in s:
        try:
            api("version")
        except urllib.error.HTTPError as error:
            if error.code != 401:
                raise
            for key in ("root", *IDENTITIES):
                s.pop(key, None)
    if "root" not in s:
        ruby = """u=User.find_by_username!('root')
t=u.personal_access_tokens.create!(name:'local-lab', scopes:[:api], expires_at:7.days.from_now.to_date)
puts t.token"""
        s["root"] = (
            subprocess.check_output(
                COMPOSE + ["exec", "-T", "gitlab", "gitlab-rails", "runner", ruby],
                text=True,
            )
            .strip()
            .splitlines()[-1]
        )
        save()
    print("GitLab", api("version")["version"], flush=True)
    api(
        "application/settings",
        "PUT",
        signup_enabled=False,
        outbound_local_requests_whitelist=["gitlab.test:8088"],
    )
    if "registered" not in s:
        runner = api(
            "user/runners",
            "POST",
            runner_type="instance_type",
            description="mobius-lab",
            run_untagged=True,
        )
        register = """read -r CI_SERVER_TOKEN
export CI_SERVER_TOKEN
gitlab-runner register --non-interactive --url http://gitlab.test:8088 --executor docker \\
  --docker-image python:3.13-alpine --docker-network-mode mobius-lab --docker-pull-policy if-not-present"""
        result = subprocess.run(
            COMPOSE + ["exec", "-T", "runner", "sh", "-ec", register],
            input=runner["token"] + "\n",
            text=True,
            capture_output=True,
        )
        if result.returncode:
            raise SystemExit(
                result.stderr.replace(runner["token"], "[redacted]")[-700:]
            )
        s["registered"] = runner["id"]
        save()
    maintenance.restrict_runner()
    for name in IDENTITIES:
        if name in s:
            continue
        username = "lab-" + name
        users = api("users?username=" + username)
        user = (
            users[0]
            if users
            else api(
                "users",
                "POST",
                username=username,
                name=username,
                email=username + "@example.org",
                password=secrets.token_urlsafe(24),
                skip_confirmation=True,
            )
        )
        uid = user["id"]
        s[name + "_id"] = uid
        s[name] = token(uid, "api")
        save()
    print("Runner and test identities ready", flush=True)


def token(uid, scope):
    expiry = datetime.date.today() + datetime.timedelta(days=7)
    return api(
        f"users/{uid}/personal_access_tokens",
        "POST",
        name="lab-" + scope,
        scopes=[scope],
        expires_at=str(expiry),
    )["token"]


def setup(real=False):
    suffix = secrets.token_hex(3)
    for role in ("policy", "gitops"):
        project = api(
            "projects",
            "POST",
            name=f"lab-{role}-{suffix}",
            initialize_with_readme=True,
            default_branch="main",
            visibility="private",
        )
        s[role] = "projects/" + str(project["id"])
        print(role, project["path_with_namespace"], project["id"])
        for user in IDENTITIES:
            api(
                s[role] + "/members",
                "POST",
                user_id=s[user + "_id"],
                access_level=30 if role == "gitops" else 20,
            )
    g, p = s["gitops"], s["policy"]
    save()
    for path, key, value in [
        (p, "SOURCE_ID", g.split("/")[1]),
        (p, "RETRY_TOKEN", s["robot"]),
        (g, "OWNER_ID", str(s["reviewer_id"])),
        (g, "READ_TOKEN", token(s["reader_id"], "read_api")),
    ]:
        secret = key.endswith("TOKEN")
        api(
            path + "/variables",
            "POST",
            key=key,
            value=value,
            masked=secret,
            protected=path == p,
            raw=True,
            variable_type="env_var",
        )
    ci = """dispatch:
  image: python:3.13-alpine
  rules:
    - if: '$CI_PIPELINE_SOURCE == "trigger"'
  script:
    - python dispatch.py
"""
    files = {
        ".gitlab-ci.yml": ci,
        "dispatch.py": Path("dispatch.py").read_text(),
        "gitops.yml": Path("gitops.yml").read_text(),
    }
    if real:
        api(
            g + "/variables",
            "POST",
            key="MOBIUS_PUBLISH_TOKEN",
            value=s["publisher"],
            masked=True,
            protected=False,
            raw=True,
            variable_type="env_var",
        )
        group_name = "owners-" + suffix
        group = api(
            "groups", "POST", name=group_name, path=group_name, visibility="private"
        )
        for user in ("reviewer", "reader"):
            api(
                f"groups/{group['id']}/members",
                "POST",
                user_id=s[user + "_id"],
                access_level=30,
            )
        policy = f"""version: 1
admins: [lab-adminowner]
scopes:
  - name: bravo
    paths: [bravo/**]
    owners: [lab-author]
  - name: charlie
    paths: [demo]
    owners: [{group_name}]
"""
        api(
            g + "/repository/commits",
            "POST",
            branch="main",
            commit_message="Bootstrap ownership",
            actions=[dict(action="create", file_path="owners.yaml", content=policy)],
        )
        files = {
            "gitops.yml": Path("ownership.yml")
            .read_text()
            .replace("PROJECT_NUMBER", g.split("/")[1]),
            ".gitlab-ci.yml": """dispatch:
  image: mobius-lab:dev
  resource_group: dispatch
  rules:
    - if: '$CI_PIPELINE_SOURCE == "trigger"'
  variables:
    GIT_STRATEGY: none
  script:
    - GITLAB_API_TOKEN="$RETRY_TOKEN" mobius recheck --event "$TRIGGER_PAYLOAD" --project-id "$SOURCE_ID" --base-ref main --job ownership --gitlab-base-url http://gitlab.test:8088/api/v4
""",
        }
    api(
        p + "/repository/commits",
        "POST",
        branch="main",
        commit_message="Install lab CI",
        actions=[
            dict(action="create", file_path=k, content=v) for k, v in files.items()
        ],
    )
    api(
        g,
        "PUT",
        merge_method="ff",
        only_allow_merge_if_pipeline_succeeds=True,
        allow_merge_on_skipped_pipeline=False,
        ci_config_path=f"gitops.yml@root/lab-policy-{suffix}:main",
    )
    api(g + "/protected_branches/main", "DELETE")
    api(
        g + "/protected_branches",
        "POST",
        name="main",
        push_access_level=0,
        merge_access_level=30,
    )
    trigger = api(p + "/triggers", "POST", description="lab approval events")
    url = (
        f"http://gitlab.test:8088/api/v4/{p}/ref/main/trigger/pipeline?token="
        + trigger["token"]
    )
    hook = api(
        g + "/hooks", "POST", url=url, push_events=False, merge_requests_events=True
    )
    s["hook"] = hook["id"]
    save()
    api(
        g + "/repository/commits",
        "POST",
        "author",
        branch="feature",
        start_branch="main",
        commit_message="Change fixture",
        actions=[
            dict(action="create", file_path="demo", content="change"),
            dict(action="create", file_path="bravo/app", content="mine"),
        ],
    )
    mr = api(
        g + "/merge_requests",
        "POST",
        "author",
        source_branch="feature",
        target_branch="main",
        title="Approval retry experiment",
        description="Reviewer context\n\n<!-- mobius:mr-diff:start -->\nReport body\n<!-- mobius:mr-diff:end -->",
    )
    s["mr"] = g + "/merge_requests/" + str(mr["iid"])
    save()
    print(mr["web_url"].replace("http://gitlab.test:8088", BASE))
    return suffix


def jobs():
    mr = api(s["mr"])
    pipeline = mr["head_pipeline"]
    if not pipeline:
        return []
    return api(f"{s['gitops']}/pipelines/{pipeline['id']}/jobs?include_retried=true")


def status():
    for proj in ("gitops", "policy"):
        for pipe in api(s[proj] + "/pipelines?per_page=20"):
            data = api(f"{s[proj]}/pipelines/{pipe['id']}/jobs?include_retried=true")
            print(
                proj,
                pipe["id"],
                pipe["status"],
                [
                    (j["id"], j["name"], j["status"], j.get("failure_reason"))
                    for j in data
                ],
            )
            for job in data:
                if job["name"] == "dispatch" and job["status"] == "success":
                    trace = api(f"{s[proj]}/jobs/{job['id']}/trace")
                    for match in re.findall(
                        r"(?:un)?approv(?:al|ed) pipeline=\d+ retry=\d+->\d+", trace
                    ):
                        print(match)
    mr = api(s["mr"])
    print("MR", mr["state"], mr["detailed_merge_status"])
    for job in reversed(jobs()):
        print(
            job["name"],
            job["id"],
            job["created_at"],
            job["started_at"],
            job["finished_at"],
        )


def gate_after(previous, expected):
    def check():
        attempts = [j for j in jobs() if j["name"] == "ownership"]
        if not attempts:
            return
        job = max(attempts, key=lambda j: j["id"])
        if job["id"] > previous and job["status"] == expected:
            print("pipeline", job["pipeline"]["id"], "job", job["id"], expected)
            return job["id"]

    return wait("ownership " + expected, check)


def merge_check(phase, allowed=False):
    mr = api(s["mr"])
    print(phase, mr["detailed_merge_status"])
    try:
        result = api(s["mr"] + "/merge", "PUT", "author", sha=mr["sha"])
    except urllib.error.HTTPError as error:
        if allowed or error.code != 405:
            raise
        print("Developer merge rejected", error.code)
    else:
        if not allowed or result["state"] != "merged":
            raise RuntimeError("unexpected merge outcome: " + result["state"])
        print("Developer merge succeeded")


def check_publication(expected):
    description = api(s["mr"])["description"]
    notes = [
        n
        for n in api(s["mr"] + "/notes")
        if n["body"].startswith("<!-- mobius:ownership -->")
    ]
    assert description.startswith("<!-- mobius:ownership:start -->")
    assert description.count("<!-- mobius:ownership:start -->") == 1
    assert expected in description.splitlines()[1], description
    assert "/-/jobs/" in description.splitlines()[1]
    assert "Reviewer context" in description and "Report body" in description
    assert len(notes) == 1 and expected in notes[0]["body"]
    assert "lab-author" in notes[0]["body"] and "owners-" in notes[0]["body"]
    if expected == "Approved":
        assert "lab-reviewer via owners-" in notes[0]["body"]
    return notes[0]["id"]


def experiment(real=False):
    initial = gate_after(0, "failed")
    if real:
        note = check_publication("Approval required")
    merge_check("initial")
    for action, expected in [
        ("approve", "success"),
        ("unapprove", "failed"),
        ("approve", "success"),
    ]:
        print("Reviewer", action)
        api(s["mr"] + "/" + action, "POST", "reviewer")
        if action == "unapprove":
            start = time.monotonic()
            print(
                "Immediately after withdrawal:", api(s["mr"])["detailed_merge_status"]
            )
            gate_after(initial, "running")
            print("Observed running retry after %.1fs" % (time.monotonic() - start))
            wait(
                "MR to reflect running retry",
                lambda: api(s["mr"])["detailed_merge_status"] == "ci_still_running",
                9,
            )
            merge_check("withdrawal running")
        initial = gate_after(initial, expected)
        if real:
            assert (
                check_publication(
                    "Approved" if expected == "success" else "Approval required"
                )
                == note
            )
        if expected == "failed":
            merge_check("withdrawal complete")
        else:
            wait(
                "mergeable",
                lambda: api(s["mr"])["detailed_merge_status"] == "mergeable",
            )
    status()
    attempts = jobs()
    if len(attempts) != 5 or sum(j["name"] == "control" for j in attempts) != 1:
        raise RuntimeError("unexpected job count")
    merge_check("reapproved", allowed=True)


def revisions():
    g = s["gitops"]
    branch = "policy-test"

    def commit(file, text, first=False):
        api(
            g + "/repository/commits",
            "POST",
            "author",
            branch=branch,
            commit_message="Update " + file,
            actions=[dict(action="update", file_path=file, content=text)],
            **({"start_branch": "main"} if first else {}),
        )

    commit("bravo/app", "author owned", True)
    mr = api(
        g + "/merge_requests",
        "POST",
        "author",
        source_branch=branch,
        target_branch="main",
        title="Ownership and stale approval",
    )
    s["mr"] = g + "/merge_requests/" + str(mr["iid"])
    save()
    job = gate_after(0, "success")
    print("Author-owned scope passed")
    commit("owners.yaml", "version: 1\nadmins: [lab-author]\nscopes: []\n")
    job = gate_after(job, "failed")
    assert "Admin only" in api(s["mr"])["description"]
    merge_check("self-grant")
    api(s["mr"] + "/approve", "POST", "reviewer")
    job = gate_after(job, "failed")
    assert "Admin only" in api(s["mr"])["description"]
    merge_check("non-admin approval")
    api(s["mr"] + "/approve", "POST", "adminowner")
    job = gate_after(job, "success")
    assert "administrator override" in api(s["mr"])["description"]
    commit("bravo/app", "new revision")
    gate_after(job, "failed")
    assert "Approval required" in api(s["mr"])["description"]
    merge_check("stale admin approval")
    api(s["mr"], "PUT", "author", state_event="close")


def policy_push():
    g = s["gitops"]
    trigger = api(
        s["policy"] + "/triggers", "POST", description="protected policy push"
    )
    api(
        g + "/hooks",
        "POST",
        url=f"http://gitlab.test:8088/api/v4/{s['policy']}/ref/main/trigger/pipeline?token="
        + trigger["token"],
        push_events=True,
        push_events_branch_filter="main",
        merge_requests_events=False,
    )

    def open_change(who, file, content):
        branch = "change-" + secrets.token_hex(4)
        api(
            g + "/repository/commits",
            "POST",
            who,
            branch=branch,
            start_branch="main",
            commit_message="Update " + file,
            actions=[dict(action="update", file_path=file, content=content)],
        )
        mr = api(
            g + "/merge_requests",
            "POST",
            who,
            source_branch=branch,
            target_branch="main",
            title="Change " + file,
        )
        s["mr"] = g + "/merge_requests/" + str(mr["iid"])
        save()
        return s["mr"]

    original = open_change("author", "bravo/app", "author change")
    first = gate_after(0, "success")
    open_change(
        "adminowner",
        "owners.yaml",
        "version: 1\nadmins: [lab-adminowner]\nscopes: []\n",
    )
    gate_after(first, "success")
    wait(
        "policy mergeability",
        lambda: api(s["mr"])["detailed_merge_status"] == "mergeable",
    )
    merge_check("admin changes policy", allowed=True)
    s["mr"] = original
    save()
    gate_after(first, "failed")
    assert "Admin only" in api(original)["description"]
    merge_check("ownership revoked by target push")
    api(original, "PUT", "author", state_event="close")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "command",
        choices=[
            "init",
            "status",
            "test",
            "ownership",
            "doctor",
            "update",
            "profile",
            "clean",
        ],
    )
    args = parser.parse_args()
    if args.command == "profile":
        maintenance.profile()
    elif args.command == "doctor":
        maintenance.doctor(ready, STATE)
    elif args.command == "update":
        maintenance.update()
        wait("local CE readiness", ready, 600)
        maintenance.doctor(ready, STATE)
    elif args.command == "clean":
        maintenance.clean(s, api)
        if os.getenv("LAB_CLEAN") not in (None, "", "cache"):
            save()
    elif args.command == "status":
        if "mr" in s:
            status()
        else:
            print("No experiment recorded yet. Run make lab-test.")
    else:
        init()
        if args.command in ("test", "ownership"):
            real = args.command == "ownership"
            suffix = setup(real)
            experiment(real)
            if real:
                revisions()
                policy_push()
            s.setdefault("completed", {})[suffix] = {
                "policy": s["policy"],
                "gitops": s["gitops"],
            }
            save()
