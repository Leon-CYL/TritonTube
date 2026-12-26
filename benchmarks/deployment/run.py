"""Run from the repository root after building tt11-check:web and tt11-check:storage."""

import json
import pathlib
import subprocess as sp
import sys
import time
import urllib.request as http
import uuid

from measure import load

P = pathlib.Path
out = P(sys.argv[1]).resolve()
out.mkdir()
project = "ttcheck" + uuid.uuid4().hex[:10]
config = json.loads(
    sp.check_output(["docker", "compose", "-p", project, "config", "--format", "json"])
)
services = config["services"]
for name, s in services.items():
    s.pop("ports", None)
    s.pop("build", None)
    if name.startswith("storage") or name == "web":
        s["image"] = "tt11-check:" + ("web" if name == "web" else "storage")
        s["environment"]["QUIET_CONTENT_READ_LOGS"] = "true"
    for volume in s.get("volumes", []):
        assert volume["type"] == "volume"
for v in config["volumes"].values():
    assert v["name"].startswith(project + "_") and not v.get("external")
web = services["web"]
web.update(
    ports=["127.0.0.1:18827:8080"],
    cpus=2,
    mem_limit="768m",
    memswap_limit="768m",
    restart="no",
)
web["environment"].update(
    TRANSCODE_WORKERS="1",
    UPLOAD_WORKERS="8",
    MIGRATION_WORKERS="4",
    FFMPEG_THREADS="2",
    TRANSCODE_QUEUE_CAPACITY="2",
    REDIS_CACHE_ENABLED="false",
)
file = out / "stack.json"


def dc(*args):
    return sp.check_output(
        ["docker", "compose", "-p", project, "-f", file, *args], text=True
    ).strip()


def save():
    file.write_text(json.dumps(config, indent=2) + "\n")


base = "http://127.0.0.1:18827"


def get(path):
    return http.urlopen(base + path, timeout=10).read()


def ready():
    for _ in range(60):
        try:
            get("/metrics")
            return
        except OSError:
            time.sleep(1)
    raise RuntimeError("web startup")


def run():
    dc("up", "-d", "web")
    ready()
    print("upload", flush=True)

    def usage():
        return dc(
            "exec",
            "-T",
            "web",
            "sh",
            "-c",
            "cat /sys/fs/cgroup/memory.peak /sys/fs/cgroup/cpu.stat /sys/fs/cgroup/memory.events",
        )

    before = usage()
    start = time.monotonic()
    code = sp.check_output(
        [
            "curl",
            "-sS",
            "-w",
            "%{http_code}",
            "-o",
            "/dev/null",
            "-F",
            "file=@data/Lec01-Part1.mp4;filename=resource.mp4",
            base + "/upload",
        ],
        text=True,
    )
    ack = time.monotonic() - start
    assert code == "202", code
    for _ in range(1800):
        status = json.loads(get("/jobs/resource?format=json"))["status"]
        if status == "READY":
            break
        assert status != "FAILED"
        time.sleep(0.5)
    assert status == "READY"
    data = {
        "ack": ack,
        "ready": time.monotonic() - start,
        "before": before,
        "after": usage(),
    }
    print(data, flush=True)
    (out / "upload.json").write_text(json.dumps(data, indent=2) + "\n")
    load(out, project, dc, web, save, ready, get)


save()
try:
    run()
finally:
    dc("down", "-v")
