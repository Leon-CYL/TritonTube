"""Replay Stage 2 keys and a fresh DASH inventory on a deterministic ring."""

import bisect
import hashlib
import json
import subprocess
import sys
import tempfile
from pathlib import Path


def h(key):
    return int.from_bytes(hashlib.sha256(key.encode()).digest()[:8], "big")


def ring(nodes, positions):
    points = sorted(
        (h(f"node-{chr(97 + i)}:900{i + 1}" + (f"#{j}" if positions > 1 else "")), i)
        for i in range(nodes)
        for j in range(positions)
    )
    return lambda key: points[bisect.bisect_left(points, (key,)) % len(points)][1]


def replay(items, positions):
    before, after = [ring(n, positions) for n in (3, 4)]
    counts = [0] * 3
    sizes = [0] * 3
    moved = 0
    for key, size in items:
        hashed = h(key)
        i = before(hashed)
        counts[i] += 1
        sizes[i] += size
        moved += i != after(hashed)
    return {"files": counts, "bytes": sizes, "moved": moved}


out = Path(sys.argv[1])
with tempfile.TemporaryDirectory() as tmp:
    items = []
    for part in range(1, 5):
        name = f"Lec01-Part{part}"
        folder = Path(tmp) / name
        folder.mkdir()
        subprocess.run(
            [
                "ffmpeg",
                "-v",
                "error",
                "-i",
                f"../../data/{name}.mp4",
                "-c",
                "copy",
                "-f",
                "dash",
                "-media_seg_name",
                "chunk-$RepresentationID$-$Number%05d$.m4s",
                "-init_seg_name",
                "init-$RepresentationID$.m4s",
                "-seg_duration",
                "4",
                folder / "manifest.mpd",
            ],
            check=True,
        )
        items.extend(
            (f"{name}/{p.name}", p.stat().st_size) for p in sorted(folder.iterdir())
        )
with (out / "placement.json").open("x") as f:
    keys = [(f"video-{i // 10:05d}/chunk-{i:05d}.m4s", 0) for i in range(100000)]
    json.dump(
        {
            "inventory": items,
            "simulation": [replay(keys, n) for n in (1, 32)],
            "dash": [replay(items, n) for n in (1, 32)],
        },
        f,
        indent=1,
    )
