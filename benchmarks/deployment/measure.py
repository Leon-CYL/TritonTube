import json
import os
import pathlib
import subprocess as sp
import tempfile


def load(out, project, dc, web, save, ready, get):
    with tempfile.TemporaryDirectory() as tmp:
        exe = pathlib.Path(tmp) / "load"
        sp.run(
            ["go", "build", "-o", exe, "./benchmarks/deployment"],
            env=dict(os.environ, CGO_ENABLED="0", GOOS="linux"),
            check=True,
        )
        for i in range(6):
            for enabled in [False, True] if i % 2 == 0 else [True, False]:
                web["environment"]["REDIS_CACHE_ENABLED"] = str(enabled).lower()
                save()
                dc("up", "-d", "--no-deps", "--force-recreate", "web")
                ready()
                print(i, enabled, flush=True)
                results = sp.check_output(
                    [
                        "docker",
                        "run",
                        "--rm",
                        "--network",
                        project + "_default",
                        "--entrypoint",
                        "/load",
                        "-v",
                        str(exe) + ":/load:ro",
                        "tt11-check:web",
                    ],
                    text=True,
                )
                counters = [
                    s
                    for s in get("/metrics").decode().splitlines()
                    if s.startswith("tritontube_cache_")
                ]
                with (out / "reads.jsonl").open("a") as f:
                    print(
                        json.dumps(
                            {
                                "round": i,
                                "cache": enabled,
                                "counters": counters,
                                "cases": [json.loads(l) for l in results.splitlines()],
                            }
                        ),
                        file=f,
                    )
