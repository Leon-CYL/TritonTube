# Single thread baseline

Stage 0 • 2026-12-20 • Local Git tag `stage-0-baseline`

| ID | Benchmark | Result |
|---|---|---|
| B1 | Video upload, four clips | 245.010 s total, 241.278 s FFmpeg, 2.774 s storage |
| B2 | Segment retrieval, cache disabled | 655.10 req/s, p50 1.312 ms, p99 4.545 ms, 0 failures |
| B3 | Segment retrieval, cold Redis cache | 2,129.87 req/s, p50 0.325 ms, p99 2.976 ms, 0 failures, 93.87% hits (9,387/10,000) |
| B4 | Add storage node | 712 files, 977.970 ms transfer, 983.693 ms operation |
| B5 | Remove storage node | 712 files, 1,347.633 ms transfer, 1,349.530 ms operation |
| B6 | Consistent hashing, three nodes | 1,394 files, 326,039,540 bytes. Max/mean 2.24× by files and 2.18× by bytes |
| B7 | Resource utilization | Peak 402.1% CPU and 689.7 MiB RSS |

## Upload breakdown

| Input under `data/` | Resolution | DASH files | Total (ms) | FFmpeg (ms) | Storage (ms) |
|---|---:|---:|---:|---:|---:|
| Lec01-Part1.mp4 | 720p | 475 | 44,328.686 | 43,086.173 | 877.668 |
| Lec01-Part2.mp4 | 720p | 376 | 31,354.765 | 30,536.803 | 556.347 |
| Lec01-Part3.mp4 | 1440p | 398 | 127,065.990 | 125,941.015 | 979.847 |
| Lec01-Part4.mp4 | 1440p | 145 | 42,260.242 | 41,713.529 | 360.369 |

Each clip was uploaded once in part order. Total time covers the HTTP handler,
including multipart parsing, copying and metadata operations. Storage time
covers reading generated files and writing them through gRPC. The server
processed one DASH file at a time for uploads and migrations, following
`5229033` with timing instrumentation from `d21228e`. FFmpeg kept its
two encoder threads. Go and the other services used their normal schedulers.

## Storage distribution before migration

| Node on 127.0.0.1 | Files | Bytes |
|---|---:|---:|
| 18090 | 55 | 19,570,166 |
| 18091 | 300 | 69,090,583 |
| 18092 | 1,039 | 237,378,791 |

Imbalance is the busiest node's load divided by the three-node mean, computed
separately for files and bytes. Equal placement would score 1.00×. Counts include
audio, video, initialization segments and manifests. Node addresses determine the
hash ring. Changing ports can change the distribution.

The admin client added port 18093 and then removed it. Transfer time covers
sequential reads and writes. Operation time also includes listing, selection and
membership updates. Migration copies files and leaves the old copies on disk.
SHA-256 checks matched all 712 copied files and all 1,394 originals after removal.

## Resource samples

| Phase | Mean CPU | Peak CPU | Mean RSS (MiB) | Peak RSS (MiB) |
|---|---:|---:|---:|---:|
| Upload | 304.1% | 402.1% | 437.7 | 689.7 |
| Cache off | 150.2% | 165.3% | 127.3 | 145.4 |
| Cache on | 136.8% | 149.8% | 381.1 | 470.4 |
| Add node | 95.5% | 134.4% | 419.2 | 489.9 |
| Remove node | 85.9% | 103.6% | 298.9 | 322.2 |

Samples approximately every 250 ms sum CPU and resident memory across the web
server, four storage processes, etcd, FFmpeg during uploads and Redis when
running. One fully utilized core equals 100%. RSS may count shared pages
more than once. The HTTP client is excluded. Short migrations have few samples.

## Read workload and environment

- macOS arm64, Go 1.27.3, FFmpeg 7.1.1, etcd 3.6.2 (one member) and Redis 7.4.2.
  Services ran on one machine over loopback. This was a single development run.
  Build and test work overlapped some uploads.
- One persistent HTTP client replayed the same 10,000 requests per mode, with
  one request in flight. Python seed 42 selected clips uniformly and directed
  80% of requests to the first 20% of each clip's video chunks, rounded up.
  Video chunk counts in part order were 215, 170, 180, 65.
- B2 used `REDIS_CACHE_ENABLED=false`. Services restarted with the same storage directories before B3. B3 started with an empty dedicated Redis
  instance and no warm-up. Hit rate uses Redis keyspace hits divided by hits
  plus misses. The OS file cache was left intact throughout.
- Latency includes the full response body. Percentiles use nearest rank over
  successful reads. Failures include transport errors, non-200 status and
  wrong body length. Throughput counts successful reads per elapsed second.
- To replay either read pass after uploading the four clips and before adding
  the fourth node, run the following from the project root with the storage
  paths adjusted to your local directories.

```sh
python3 benchmarks/read_segments.py --server 127.0.0.1:18080 storage/18090 storage/18091 storage/18092
```
