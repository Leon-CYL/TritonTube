# Stage 11 replay

The scripts benchmark the Stage 10 tree at `d0f2b71`. Run from this directory on macOS with Python 3, Matplotlib, Docker, Go, FFmpeg, etcd and a native Redis 8.12.2 binary. The raw recordings and plots can be used without starting any services.

```sh
python3 report.py raw /tmp/tt11-report
```

For a new recording, keep the four original lecture MP4s under the repository's `data/` directory. The input checksums are recorded here. If Redis is not on PATH, set `REDIS_SERVER` to its absolute executable path. The measured native server was built with `make -j4 redis-server` from the [Redis 8.12.2 source release](https://download.redis.io/releases/redis-8.12.2.tar.gz).

```sh
shasum -a 256 -c inputs.sha256
python3 run.py replay
python3 placement.py replay
python3 run.py replay --sweep-only
python3 report.py replay replay-report
```

Use a new directory name each time. The main runner requires unused loopback ports 16381–16382, 18141–18143 and 18379–18380. It starts private Redis instances and single-member etcd, compiles the test in a temporary Git archive and starts three storage listeners on separate temporary directories. The existing Compose cluster and volumes are never used. The Docker image digest is pinned. The scripts leave the original MP4s untouched. Allow several minutes and at least 1 GiB of free temporary space.

## Reading the recordings

- `raw/0.jsonl` is the excluded warm-up. Files 1 through 5 contain complete application runs. Each JSON line is one case. `ms` contains individual latencies, `seconds` is wall time, `cpu` is CPU seconds and `rss` is final process KiB. For paired measurements, odd rounds reverse the order. The segment ID changes per round.
- `dial-true` and `http-true` mean a fresh connection for every request. The false variants reuse connections. Dial and RPC arrays split the in-memory path. Closing a new channel is included in total latency.
- `plain-true` means headerless storage. Each format uses a different directory. `rf1` and `rf3` repeatedly replace a single file with one or three acknowledged copies. Upload rows include the verified physical bytes for that write fixture.
- `burst-true` runs the current job processor inline with two slots. `burst-false` uses the production worker queue. Each job has HTTP status and response time. Successful jobs include READY and wait times. Counts include rejected clients. The caller waits for the completion marker immediately after etcd publication.
- `get` and `absent` test go-redis directly. `hit` and `miss` use HTTP. The final cache counters cover both phases. The separate `sweep.jsonl` contains per-GET client nanoseconds and total server GET microseconds for each group. Command timing excludes some I/O and must not be interpreted as total service time.
- Fault cases operate on the first video chunk. `decode-*` stores FFmpeg stream hashes for the complete clip. Only isolated storage files are modified. The stalled server interceptor waits for RPC cancellation. Offline means a stopped gRPC server, which can fail fast on loopback.
- `micro.txt` records five Go benchmark samples per size. `placement.json` includes the actual remuxed inventory and counts for both rings. The four-node to three-node transition reverses the same deterministic comparison.

The Go templates use a .txt suffix because the benchmark-only switches exist exclusively in the temporary tree. The runner also renames duplicate storage metric descriptors in the temporary web package so web and storage can share a process. All client and server traffic still traverses TCP. Results characterize this host and workload. See [stat.md](../../stat.md) for scope and interpretation.
