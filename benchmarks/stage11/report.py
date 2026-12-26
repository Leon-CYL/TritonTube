"""Summarize all measured rounds. Round zero is warm-up."""

import csv
import json
import math
import statistics as st
import sys
from pathlib import Path

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt

src = Path(sys.argv[1])
dest = Path(sys.argv[2])
dest.mkdir(exist_ok=True)
mean = st.mean


def pct(xs, p):
    return sorted(xs)[math.ceil(len(xs) * p / 100) - 1]


def read(i):
    data = [json.loads(line) for line in (src / f"{i}.jsonl").read_text().splitlines()]
    rows = {r["label"]: r for r in data}
    assert len(rows) == len(data) == 35
    return rows


runs = [read(i) for i in range(1, 6)]
faults = ["healthy", "offline", "timeout", "corrupt", "two-down"]
assert len({run["decode-" + f]["hash"] for run in runs for f in faults}) == 1
assert all(r.keys() == runs[0].keys() for r in runs)
assert len({r["segment"]["bytes"] for r in runs}) == 1
for r in runs:
    for k in ["native", "docker"]:
        assert r["miss-" + k]["stats"]["hits"] == 1000
        assert r["miss-" + k]["stats"]["misses"] == 500
    for name, v in r.items():
        if "ms" in v:
            a = v["ms"]
            expected = (
                3
                if name == "timeout"
                else 500
                if name.startswith(("miss-", "rf"))
                else 1000
            )
            assert len(a) == expected, name
            v.update(
                avg=mean(a),
                p50=pct(a, 50),
                p95=pct(a, 95),
                p99=pct(a, 99),
                rate=len(a)
                / (sum(a) / 1000 if name.startswith("miss-") else v["seconds"]),
            )
        if "cpu" in v:
            v.update(cpu_pct=v["cpu"] * 100 / v["seconds"], mib=v["rss"] / 1024)
        if "jobs" in v:
            assert len(v["jobs"]) == int(name.split("-")[-1])
            jobs = [j for j in v["jobs"] if j["code"] != 503]
            assert jobs
            assert all(j["code"] == (200 if "-true-" in name else 202) for j in jobs)
            v.update(done=len(jobs), vpm=60 * len(jobs) / v["seconds"])
            for key in ["ack", "ready", "wait"]:
                v[key] = mean(j[key] for j in jobs)
        for key in ["dial", "rpc"]:
            if key in v:
                v[key] = mean(v[key])


def vals(k, m):
    return [r[k][m] for r in runs]


def avg(k, m="rate"):
    return mean(vals(k, m))


def sd(k, m="rate"):
    return st.stdev(vals(k, m))


def fmt(k, m, d=2):
    return f"{avg(k, m):,.{d}f} ± {sd(k, m):,.{d}f}"


with (dest / "summary.csv").open("w") as f:
    w = csv.writer(f, lineterminator="\n")
    w.writerow(["case", "metric", "mean", "sample_sd", "r1", "r2", "r3", "r4", "r5"])
    for k, v in runs[0].items():
        for m, x in v.items():
            if isinstance(x, (float, int)):
                w.writerow([k, m, avg(k, m), sd(k, m), *vals(k, m)])

pl = json.loads((src / "placement.json").read_text())
micro = {}
for line in (src / "micro.txt").read_text().splitlines():
    if line.startswith("BenchmarkStageCRC/"):
        fields = line.split()
        micro.setdefault(fields[0].split("/")[1].split("-")[0], []).append(
            float(fields[2])
        )
assert all(len(a) == 5 for a in micro.values()) and len(micro) == 3
lines = []


def write(s):
    lines.append(s)


def table(header, rows):
    write("| " + " | ".join(header.split("|")) + " |")
    write("|" + "---|" * len(header.split("|")))
    for row in rows:
        write("| " + " | ".join(map(str, row)) + " |")
    write("")


def perf(pairs):
    table(
        "Case|Ops/s ± SD|Mean ms|p50|p95|p99|CPU %|RSS MiB",
        [
            [
                name,
                fmt(k, "rate", 1),
                *[f"{avg(k, m):.3f}" for m in ["avg", "p50", "p95", "p99"]],
                f"{avg(k, 'cpu_pct'):.1f}",
                f"{avg(k, 'mib'):.1f}",
            ]
            for k, name in pairs
        ],
    )


write("## 11.1 Placement\n")
table(
    "Positions|Files A/B/C|Bytes A/B/C|Min–max byte share|Max/mean bytes|DASH moved|100k keys moved",
    [
        [
            n,
            " / ".join(map(str, d["files"])),
            " / ".join(f"{x:,}" for x in d["bytes"]),
            f"{100 * min(d['bytes']) / sum(d['bytes']):.2f}–{100 * max(d['bytes']) / sum(d['bytes']):.2f}%",
            f"{max(d['bytes']) / mean(d['bytes']):.3f}×",
            f"{100 * d['moved'] / sum(d['files']):.2f}%",
            f"{s['moved'] / 1000:.3f}%",
        ]
        for n, d, s in zip([1, 32], pl["dash"], pl["simulation"])
    ],
)
write(
    """The synthetic run reproduced the Stage 2 counts. DASH uses all four lecture files remuxed with stream copy and four-second target segments. It models one primary per key, excluding CRC headers. Adding node-d:9004 and removing it again move the same keys in opposite directions. The one-position fourth node takes a small share here. Better balance came with more movement for these addresses.\n"""
)
write("## 11.2 Connection reuse\n")
perf(
    [
        ("dial-true", "Memory, new"),
        ("dial-false", "Memory, pooled"),
        ("http-true", "HTTP, new"),
        ("http-false", "HTTP, pooled"),
    ]
)
table(
    "Memory RPC|Dial to READY ms|ReadFile ms",
    [
        [name, fmt(k, "dial", 3), fmt(k, "rpc", 3)]
        for k, name in [("dial-true", "New"), ("dial-false", "Pooled")]
    ],
)
write("## 11.3 CRC32C\n")
perf(
    [
        (op + "-plain-" + mode, op.title() + " " + name)
        for op in ["read", "write"]
        for mode, name in [("true", "plain"), ("false", "CRC32C")]
    ]
)
table(
    "CRC32C input|Checksum µs ± SD",
    [
        [k + " KiB", f"{mean(a) / 1000:.3f} ± {st.stdev(a) / 1000:.3f}"]
        for k, a in micro.items()
    ],
)
write(
    "Each protected 256 KiB file adds 4 bytes (0.00153%). The handler experiment includes the header allocation and copy. The microbenchmark times only Go CRC32C on a reused buffer.\n"
)
write("## 11.4 Replication\n")
perf([("rf1", "RF1 logical"), ("rf3", "RF3 logical")])
table(
    "RF|Physical writes/s|Bytes on disk per key|Upload to READY ms|Upload CPU %|Upload RSS MiB",
    [
        [
            i,
            f"{avg('rf' + str(i)) * i:.1f}",
            int(avg(k, "bytes")),
            fmt(k, "ready"),
            fmt(k, "cpu_pct", 1),
            fmt(k, "mib", 1),
        ]
        for i, k in [(1, "upload-rf1"), (3, "upload-rf3")]
    ],
)
write(
    "Physical throughput counts acknowledged copies. Each logical write waits for every assigned node. The separate upload trial includes FFmpeg.\n"
)
write("## 11.5 Replica failures\n")
perf([(k, k) for k in faults])
table(
    "Primary condition|Successful reads / attempts|Mean extra ms|Decoded streams",
    [
        [
            k,
            f"{n}/{n}",
            f"{avg(k, 'avg') - avg('healthy', 'avg'):+.3f}",
            "Video and audio match",
        ]
        for k in faults
        for n in [sum(len(r[k]["ms"]) for r in runs)]
    ],
)
write("## 11.6 Redis\n")
perf(
    [("http-false", "HTTP cache off")]
    + [
        (op + "-" + loc, loc.title() + " " + name)
        for op, name in [
            ("get", "GET hit"),
            ("absent", "GET absent"),
            ("hit", "HTTP hit"),
            ("miss", "HTTP miss"),
        ]
        for loc in ["native", "docker"]
    ]
)
write("## 11.7 Upload bursts\n")
table(
    "Pipeline / offered|HTTP ms ± SD|READY ms ± SD|Wait ms|Videos/min|503s|CPU %|RSS MiB",
    [
        [
            name + " / " + str(n),
            fmt(k, "ack"),
            fmt(k, "ready"),
            fmt(k, "wait"),
            fmt(k, "vpm"),
            f"{5 * n - sum(vals(k, 'done'))}/{5 * n}",
            fmt(k, "cpu_pct", 1),
            fmt(k, "mib", 1),
        ]
        for n in [4, 9]
        for flag, name in [("true", "Sync"), ("false", "Async")]
        for k in [f"burst-{flag}-{n}"]
    ],
)
(dest / "tables.md").write_text("\n".join(lines))

# Bars show across-round means. Points show each measured round.
plt.rcParams.update(
    {
        "font.size": 10,
        "text.color": "#183042",
        "axes.labelcolor": "#183042",
        "ytick.color": "#183042",
        "xtick.color": "#526578",
        "font.family": "DejaVu Sans",
    }
)


def panel(ax, title, unit, rows):
    ax.set_title(title, loc="left", fontsize=13, fontweight="bold", pad=9)
    ax.set_xlabel(unit, loc="right")
    ax.spines[:].set_visible(False)
    ax.grid(axis="x", color="#dde6eb", lw=0.7)
    ax.set_axisbelow(True)
    ax.tick_params(length=0, pad=5)
    ax.set_yticks(range(len(rows)), [name for name, _ in rows])
    for i, (_, v) in enumerate(rows):
        x = mean(v)
        ax.barh(i, x, height=0.56, color=["#91aebf", "#43bca9"][i % 2])
        if len(v) > 1:
            ax.scatter(
                v,
                [i + 0.06 * (j - 2) for j in range(len(v))],
                color="#17364b",
                s=11,
                zorder=3,
            )
        ax.text(
            max(v) * 1.015,
            i,
            f" {x:,.0f}" if x >= 100 else f" {x:.3g}",
            va="center",
            fontsize=9,
        )
    ax.set_xlim(0, max(max(v) for _, v in rows) * 1.30)
    ax.invert_yaxis()


def chart(name, title, panels):
    fig, axes = plt.subplots(
        len(panels) // 2, 2, figsize=(13, max(5, len(panels) * 1.60 + 0.85))
    )
    fig.suptitle(title, x=0.035, y=0.987, ha="left", fontsize=19, fontweight="bold")
    for ax, args in zip(axes.flat, panels):
        panel(ax, *args)
    fig.tight_layout(rect=(0.015, 0.04, 0.995, 0.94), h_pad=2.2, w_pad=3)
    fig.text(
        0.038,
        0.02,
        "TritonTube   /   Apple M1   •   Bars show means. Dots show five rounds. Placement is deterministic.",
        fontsize=10,
    )
    fig.savefig(dest / (name + ".png"), dpi=160)
    plt.close(fig)


def series(labels, keys, m="rate"):
    return [(name, vals(key, m)) for name, key in zip(labels, keys)]


chart(
    "storage",
    "Storage and transport",
    [
        (
            "Primary bytes per node",
            "MiB",
            [
                (f"{letter} · {n} pos.", [d["bytes"][i] / 2**20])
                for i, letter in enumerate("ABC")
                for n, d in zip([1, 32], pl["dash"])
            ],
        ),
        (
            "Connection reuse",
            "reads/s",
            series(
                ["Memory new", "Memory pooled", "HTTP new", "HTTP pooled"],
                ["dial-true", "dial-false", "http-true", "http-false"],
            ),
        ),
        (
            "File read",
            "operations/s",
            series(["Plain", "CRC32C"], ["read-plain-true", "read-plain-false"]),
        ),
        (
            "Atomic write",
            "operations/s",
            series(["Plain", "CRC32C"], ["write-plain-true", "write-plain-false"]),
        ),
        (
            "Synchronous replication",
            "logical writes/s",
            series(["RF1", "RF3"], ["rf1", "rf3"]),
        ),
        (
            "One video upload",
            "ms to READY",
            series(["RF1", "RF3"], ["upload-rf1", "upload-rf3"], "ready"),
        ),
    ],
)
chart(
    "playback",
    "Playback and upload behavior",
    [
        (
            "Read latency without deadline stalls",
            "mean ms",
            series(
                ["Healthy", "One down", "Bad CRC", "Two down"],
                ["healthy", "offline", "corrupt", "two-down"],
                "avg",
            ),
        ),
        ("Primary RPC deadline", "mean ms", series(["Timed out"], ["timeout"], "avg")),
        (
            "Redis GET from the host",
            "mean ms",
            series(
                ["Native absent", "Docker absent", "Native hit", "Docker hit"],
                ["absent-native", "absent-docker", "get-native", "get-docker"],
                "avg",
            ),
        ),
        (
            "HTTP playback",
            "reads/s",
            series(
                ["Cache off", "Native hit", "Docker hit", "Native miss", "Docker miss"],
                [
                    "http-false",
                    "hit-native",
                    "hit-docker",
                    "miss-native",
                    "miss-docker",
                ],
            ),
        ),
        (
            "Four concurrent uploads",
            "mean ms",
            series(
                ["Sync HTTP", "Async HTTP"], ["burst-true-4", "burst-false-4"], "ack"
            )
            + series(
                ["Sync READY", "Async READY"],
                ["burst-true-4", "burst-false-4"],
                "ready",
            ),
        ),
        (
            "Burst completion rate",
            "videos/min",
            series(
                ["Sync ×4", "Async ×4", "Sync ×9", "Async ×9"],
                ["burst-true-4", "burst-false-4", "burst-true-9", "burst-false-9"],
                "vpm",
            ),
        ),
    ],
)

probe = [json.loads(line) for line in (src / "sweep.jsonl").read_text().splitlines()]


def timings(host, size):
    group = [
        r for r in probe if r["round"] and r["host"] == host and r["bytes"] == size
    ]
    assert len(group) == 5 and all(len(r["ns"]) == 200 for r in group)
    return (
        [mean(r["ns"]) / 1000 for r in group],
        [r["server_us"] / 200 for r in group],
    )


lines.clear()
sizes = [64, 65536, 262144, 784252]
table(
    "GET bytes|Host|Client µs ± SD|Redis command µs ± SD",
    [
        [
            f"{n:,}",
            host,
            *[f"{mean(a):,.2f} ± {st.stdev(a):,.2f}" for a in timings(host, n)],
        ]
        for n in sizes
        for host in ["native", "docker"]
    ],
)
(dest / "redis.md").write_text("\n".join(lines))
chart(
    "redis",
    "Redis GET by payload size",
    [
        (
            title,
            "µs per GET",
            [
                (f"{n:,} B · {host}", timings(host, n)[i])
                for n in sizes
                for host in ["native", "docker"]
            ],
        )
        for i, title in enumerate(["Host client elapsed", "Server command processing"])
    ],
)
