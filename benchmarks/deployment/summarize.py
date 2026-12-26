"""Summarize the five measured rounds, with equal weight per round."""

import json
import math
import statistics
import sys
from pathlib import Path

folder = Path(sys.argv[1])
records = [
    json.loads(line) for line in (folder / "reads.jsonl").read_text().splitlines()
]
assert len(records) == 12
assert len({tuple(c["sizes"]) for r in records for c in r["cases"]}) == 1
print("| Clients | Redis | Requests/s ± SD | p50 ms | p99 ms | Failures |")
print("|---:|---|---:|---:|---:|---:|")
for n in [1, 8, 32, 64]:
    for cache in [False, True]:
        rates = []
        p50 = []
        p99 = []
        failed = 0
        for i in range(1, 6):
            (r,) = [r for r in records if r["round"] == i and r["cache"] == cache]
            if cache:
                assert "tritontube_cache_hits_total 4108" in r["counters"]
                assert "tritontube_cache_errors_total 0" in r["counters"]
            else:
                assert not r["counters"]
            (c,) = [c for c in r["cases"] if c["clients"] == n]
            assert len(c["us"]) == 1024
            times = sorted(x / 1000 for x in c["us"] if x >= 0)
            failed += 1024 - len(times)
            rates.append(len(times) / c["seconds"])
            p50.append(times[math.ceil(len(times) * 0.50) - 1])
            p99.append(times[math.ceil(len(times) * 0.99) - 1])
        mean = statistics.mean
        print(
            f"| {n} | {'On' if cache else 'Off'} | {mean(rates):,.1f} ± {statistics.stdev(rates):.1f} | {mean(p50):.2f} | {mean(p99):.2f} | {failed}/5,120 |"
        )
