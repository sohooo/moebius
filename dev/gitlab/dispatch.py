"""Fixture executed only in the trusted dispatcher pipeline."""

import json
import os
import urllib.request

with open(os.environ["TRIGGER_PAYLOAD"]) as f:
    event = json.load(f)
attrs = event.get("object_attributes", {})
action = attrs.get("action")
if event.get("object_kind") != "merge_request" or action not in (
    "approval",
    "approved",
    "unapproval",
    "unapproved",
):
    raise SystemExit(0)

project = int(os.environ["SOURCE_ID"])
if event["project"]["id"] != project:
    raise SystemExit("unexpected project")


def api(path, method="GET"):
    req = urllib.request.Request(
        f"http://gitlab.test:8088/api/v4/projects/{project}/{path}",
        headers={"PRIVATE-TOKEN": os.environ["RETRY_TOKEN"]},
        method=method,
    )
    with urllib.request.urlopen(req, timeout=15) as result:
        return json.load(result)


mr = api(f"merge_requests/{int(attrs['iid'])}")
pipeline = mr["head_pipeline"]
if mr["state"] != "opened" or pipeline["sha"] != mr["sha"]:
    raise SystemExit("stale pipeline")
jobs = api(f"pipelines/{pipeline['id']}/jobs")
(gate,) = [j for j in jobs if j["name"] == "ownership"]
if gate["status"] not in ("failed", "success"):
    raise SystemExit("unexpected gate state")
retry = api(f"jobs/{gate['id']}/retry", "POST")
print(f"{action} pipeline={pipeline['id']} retry={gate['id']}->{retry['id']}")
