"""Replay the Stage 0 video read workload against a local TritonTube server."""

import argparse
import http.client
import math
import random
import time
from pathlib import Path


def workload(nodes):
    groups = []
    for part in range(1, 5):
        video = f"Lec01-Part{part}"
        chunks = {}
        for node in nodes:
            for path in (node / video).glob("chunk-0-*.m4s"):
                if path.name in chunks:
                    raise ValueError(f"duplicate chunk {path}, use pre-migration nodes")
                chunks[path.name] = path.stat().st_size
        if len(chunks) < 2:
            raise ValueError(f"missing video chunks for {video}")
        groups.append([(f"/content/{video}/{k}", chunks[k]) for k in sorted(chunks)])

    rng = random.Random(42)
    for _ in range(10_000):
        group = rng.choice(groups)
        cut = math.ceil(0.2 * len(group))
        yield rng.choice(group[:cut] if rng.random() < 0.8 else group[cut:])


def benchmark(server, requests):
    client = http.client.HTTPConnection(server, timeout=10)
    times = []
    failed = 0
    begin = time.perf_counter()
    for path, size in requests:
        start = time.perf_counter()
        try:
            client.request("GET", path)
            response = client.getresponse()
            body = response.read()
            if response.status != 200 or len(body) != size:
                raise ValueError(f"unexpected response for {path}")
            times.append(1000 * (time.perf_counter() - start))
        except (OSError, http.client.HTTPException, ValueError):
            failed += 1
            client.close()
    duration = time.perf_counter() - begin
    client.close()
    times.sort()
    print(f"{len(times)} successful, {failed} failed, {len(times)/duration:.2f} req/s")
    if times:
        for percentile in (50, 99):
            index = math.ceil(len(times) * (percentile / 100)) - 1
            print(f"p{percentile} {times[index]:.3f} ms")
    return int(failed > 0)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("nodes", nargs="+", type=Path, help="storage root directories")
    parser.add_argument("--server", default="127.0.0.1:18080")
    args = parser.parse_args()
    raise SystemExit(benchmark(args.server, list(workload(args.nodes))))
