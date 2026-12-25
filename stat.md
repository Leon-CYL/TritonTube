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

# Multithread baseline

2026-12-22 • Git commit `2ce252b` • One local run

| ID | Benchmark | Result |
|---|---|---|
| B1 | Video upload, four clips | 208.163 s total, 200.251 s FFmpeg, 5.637 s storage |
| B2 | Segment retrieval, cache disabled | 603.87 req/s, p50 1.493 ms, p99 3.381 ms, 0 failures |
| B3 | Segment retrieval, cold Redis cache | 1,564.40 req/s, p50 0.477 ms, p99 3.009 ms, 0 failures, 93.87% hits (9,387/10,000) |
| B4 | Add storage node | 712 files, 2,902.946 ms transfer, 2,912.009 ms operation |
| B5 | Remove storage node | 712 files, 3,254.780 ms transfer, 3,259.202 ms operation |
| B6 | Consistent hashing, three nodes | 1,394 files, 326,039,540 bytes. Max/mean 2.24× by files and 2.18× by bytes |
| B7 | Resource utilization | Peak 401.3% CPU and 997.7 MiB RSS |

Compared with the single thread baseline, total upload time fell 15.0%.
FFmpeg took 41.027 s less, while the storage phase took 2.863 s more.
Uncached throughput fell 7.8% and cached throughput fell 26.6%. Both runs
had the same cache hit rate. Adding and removing a node took 2.96× and
2.42× as long, respectively.

## Upload breakdown

| Input under `data/` | Resolution | DASH files | Total (ms) | FFmpeg queue (ms) | FFmpeg (ms) | Storage (ms) |
|---|---:|---:|---:|---:|---:|---:|
| Lec01-Part1.mp4 | 720p | 475 | 36,843.956 | 0.001 | 34,471.452 | 1,769.561 |
| Lec01-Part2.mp4 | 720p | 376 | 28,363.391 | 0.002 | 26,388.089 | 1,452.075 |
| Lec01-Part3.mp4 | 1440p | 398 | 104,964.579 | 0.001 | 102,398.146 | 1,757.314 |
| Lec01-Part4.mp4 | 1440p | 145 | 37,991.428 | 0.001 | 36,993.159 | 658.136 |

FFmpeg accounted for 96.2% of total handler time. The server processed
the four clips in order with two encoder threads and up to 64 upload workers.
Storage time includes reading DASH files and writing them over gRPC.

## Storage distribution before migration

| Node on 127.0.0.1 | Files | Bytes |
|---|---:|---:|
| 18090 | 55 | 19,570,166 |
| 18091 | 300 | 69,090,583 |
| 18092 | 1,039 | 237,378,791 |

The fourth node (port 18093) joined and then left the ring. Eight migration
workers used batches capped at four files and 15 MiB of serialized data.
Transfer time measures elapsed time across workers. Operation time also includes
discovery and membership changes. SHA-256 checks matched 712 copies on the
fourth node and all 1,394 original files after removal.

## Resource samples

| Phase | Samples | Mean CPU | Peak CPU | Mean RSS (MiB) | Peak RSS (MiB) |
|---|---:|---:|---:|---:|---:|
| Upload | 771 | 324.7% | 401.3% | 478.9 | 997.7 |
| Cache off | 62 | 159.0% | 178.6% | 585.1 | 694.7 |
| Cache on | 24 | 150.6% | 165.2% | 361.5 | 439.1 |
| Add node | 12 | 50.0% | 88.5% | 550.7 | 588.0 |
| Remove node | 12 | 56.4% | 126.2% | 629.6 | 649.5 |

CPU and RSS were sampled roughly every 250 ms across the web service, four
storage processes, etcd, FFmpeg and Redis when active. The load client was
excluded. One core equals 100%. Shared pages may be counted more than once.
Short phases have fewer samples and may miss brief peaks.

## Read workload and comparison limits

The run used macOS arm64, Go 1.27.3, FFmpeg 7.1.1, one etcd 3.6.2 member
and Redis 7.4.2 over loopback. The unchanged `benchmarks/read_segments.py`
replayed the same 10,000 requests per mode with seed 42, an 80/20 access
pattern and one request in flight. The client checked HTTP status and full
body length. Percentiles use nearest rank over successful requests.

B2 disabled Redis. Services restarted with the same files before B3, with
an empty dedicated Redis instance and no warm-up. Hits and misses came
from Redis keyspace counters. The OS file cache was left intact.

This baseline measures parallel writes and migration under the original
client workload. It does not measure peak concurrent playback capacity.
The current version checks video readiness in etcd on each segment request
and uses synced, atomic file writes. The two runs also differed in background
machine load. Timing differences cannot be attributed solely to threading.

# Stage 2.4 — Virtual-node placement

2026-12-23 • 100,000 simulated segment keys • Three physical nodes

| Physical node | Single position | Share | 32 virtual nodes | Share |
|---|---:|---:|---:|---:|
| node-a:9001 | 43,103 | 43.10% | 29,901 | 29.90% |
| node-b:9002 | 11,423 | 11.42% | 34,803 | 34.80% |
| node-c:9003 | 45,474 | 45.47% | 35,296 | 35.30% |
| Total | 100,000 | 100% | 100,000 | 100% |

With equal shares, each node would own about 33.33% of keys. The gap between
the largest and smallest shares fell from 34.05 to 5.40 percentage points.
The busiest node went from 1.36× to 1.06× the mean key count.

Both rings used the same keys generated by `testKey(0)` through `testKey(99999)`.
The single-position ring hashes each address once. The virtual ring hashes
each address with suffixes `#0` through `#31`. These results measure key counts
for this address set. Stage 11 should measure actual bytes because segment
sizes vary. Shares are rounded independently.

Rebuilds and changes in input order produced identical placements for 10,000
keys. In separate 10,000-key tests, adding `node-d:9004` moved 3,326 keys to it.
Removing `node-b:9002` from the original three moved only its 3,483 keys.

```sh
go test ./internal/web -run '^TestHashRingDistributionAcrossNodes$' -v -count=1
```

## Uncached Docker Compose playback

The integration run used a one-minute excerpt of `Lec01-Part1.mp4` uploaded
as `stage2.mp4`. The upload returned HTTP 303 and placed 10, 8 and 14 DASH
files on storage1, storage2 and storage3 respectively. Each operation finished
before the next playback or membership change began.

| Membership | Virtual nodes | Files migrated | Full DASH decode |
|---|---:|---:|---|
| Initial three | 96 | — | Success |
| Added storage4 | 128 | 9 | Matching video and audio |
| Removed storage4 | 96 | 9 | Matching video and audio |

FFmpeg decoded the HTTP manifest and streams on each pass. Both decoded
streams had identical SHA-256 hashes across all three passes. Redis was
disabled and recorded zero hits and zero misses. The nine copies on storage4
remained after removal because obsolete file cleanup is deferred to Stage 3.

# Stages 4 and 5 — Persistent membership and gRPC connection reuse

2026-12-24 • One local run • Working tree at `0809298` including uncommitted
connection cleanup and shutdown changes.

| ID | Benchmark | Result |
|---|---|---|
| B1 | Four sequential uploads | 209.009 s total, 201.279 s FFmpeg, 5.562 s storage |
| B2 | Segment retrieval, cache disabled | 1,028.73 req/s, p50 0.919 ms, p99 2.029 ms, 0 failures |
| B3 | Segment retrieval, cold Docker Redis | 208.55 req/s, p50 3.858 ms, p99 14.594 ms, 0 failures, 93.87% hits (9,387/10,000) |
| B4 | Add storage node | 301 files, 1,445.506 ms operation |
| B5 | Remove storage node | 301 files, 1,316.246 ms operation |
| B6 | Consistent hashing, three nodes | 1,394 files, 326,039,540 bytes. Max/mean 1.31× by files and 1.31× by bytes |
| B7 | Host process utilization | Peak 394.2% CPU and 801.2 MiB RSS, excluding Docker Redis |

## Comparison with the multithread baseline

| Metric | Multithread baseline | Through Stage 5 | Change |
|---|---:|---:|---:|
| Uncached throughput | 603.87 req/s | 1,028.73 req/s | 70.4% higher |
| Uncached p50 latency | 1.493 ms | 0.919 ms | 38.4% lower |
| Uncached p99 latency | 3.381 ms | 2.029 ms | 40.0% lower |
| Storage write time | 5.637 s | 5.562 s | 1.3% lower |
| Add node latency | 2,912.009 ms | 1,445.506 ms | 50.4% lower |
| Remove node latency | 3,259.202 ms | 1,316.246 ms | 59.6% lower |

These results cover Stages 2–5. Each membership change moved 301 files in
the Stage 5 run versus 712 in the baseline. To isolate gRPC connection reuse,
Stage 11.2 should compare the Stage 5 build against `stage-4-membership`
with identical workloads and Redis disabled.

Cached requests were slower than uncached requests
despite 9,387 hits. Redis version and deployment changed from the previous
baseline, and this run did not isolate the cause of the slowdown.

## Upload breakdown

| Input under `data/` | DASH files | Total (ms) | FFmpeg (ms) | Storage (ms) |
|---|---:|---:|---:|---:|
| Lec01-Part1.mp4 | 475 | 38,439.235 | 35,914.022 | 1,865.286 |
| Lec01-Part2.mp4 | 376 | 28,254.535 | 26,465.321 | 1,352.359 |
| Lec01-Part3.mp4 | 398 | 104,122.347 | 101,598.415 | 1,799.343 |
| Lec01-Part4.mp4 | 145 | 38,192.928 | 37,300.955 | 544.823 |

All four uploads returned HTTP 303. Total time covers the HTTP handler.
FFmpeg queue wait totaled 0.017 ms and is excluded from transcoding time.

## Storage distribution and migration

| Loopback port | Initial files | Initial bytes | Files after add | Bytes after add |
|---|---:|---:|---:|---:|
| 18090 | 608 | 141,929,652 | 466 | 109,602,296 |
| 18091 | 442 | 107,388,123 | 316 | 75,603,401 |
| 18092 | 344 | 76,721,765 | 311 | 70,339,522 |
| 18093 | — | — | 301 | 70,494,321 |

The server timed each operation through membership persistence and cleanup.
Summed worker read/write times were 337.280/8,812.998 ms for addition and
201.944/9,102.605 ms for removal. Workers overlap, so these sums cannot be
compared with elapsed transfer time in earlier runs.

etcd recorded four addresses after addition and three after removal.
SHA-256 checks matched all 1,394 files after each operation, with no duplicate
paths. Removal restored every file to its original node and left port 18093 empty.

## Resource samples

| Phase | Samples | Mean CPU | Peak CPU | Mean RSS (MiB) | Peak RSS (MiB) |
|---|---:|---:|---:|---:|---:|
| Upload | 772 | 319.3% | 394.2% | 458.9 | 801.2 |
| Cache off | 40 | 159.8% | 186.8% | 470.0 | 496.5 |
| Cache on | 178 | 39.2% | 47.3% | 103.9 | 154.1 |
| Add node | 6 | 35.1% | 49.3% | 214.7 | 279.0 |
| Remove node | 5 | 35.2% | 51.0% | 310.0 | 333.3 |

Host samples roughly every 270 ms covered web, FFmpeg, four storage processes
and etcd. One core equals 100%. The load client and Docker Redis were excluded.
Short migration phases may miss peaks.

## Workload and environment

macOS arm64, Go 1.27.3, FFmpeg 7.1.1, etcd 3.6.2 and Redis 8.12.2 in Docker.
The web and storage processes restarted between modes with the same files.
Redis began empty with zero hits and misses. The OS file cache remained intact.
`benchmarks/read_segments.py` replayed 10,000 requests per mode with seed 42,
the same 80/20 access pattern and one request in flight. It checked status and
body length and used nearest-rank percentiles. This measures sequential playback
requests rather than peak concurrent capacity.

# Stage 7 — CRC32C Data Integrity

2026-12-24 • Isolated Docker Compose cluster • Redis disabled

A one-minute generated video with audio was uploaded to three nodes (HTTP 303).
Adding storage4 moved 10 files to it, including `stage7/chunk-0-00002.m4s`.
Each fault was applied independently to that segment using a backup outside storage.

| Experiment | Expected Result | Actual Result |
|---|---|---|
| Valid segment | Successful read | HTTP 200, exact payload match |
| Single-bit payload corruption | DataLoss | Flipping bit 0 of byte 4 produced gRPC DataLoss and HTTP 500 |
| Checksum header corruption | DataLoss | Flipping bit 0 of byte 0 produced gRPC DataLoss and HTTP 500 |
| Truncated file header | DataLoss | Three-byte file produced gRPC DataLoss and HTTP 500 |
| Corrupted batch read | DataLoss | Requested and full-directory reads returned DataLoss with no partial entries |
| Migration with corrupted segment | Migration rejected | RemoveNode returned DataLoss. All 10 source files remained byte-for-byte intact |
| Membership after failed migration | Unchanged | ListNodes still reported four nodes. The etcd value and modification revision were unchanged |
| Restored segment | Successful read | HTTP 200, exact payload match |
| Migration after restoration | Successful | All 10 files migrated. Storage4 was empty and both etcd and ListNodes reported three nodes |

During the failed removal, a healthy segment on storage4 returned HTTP 200 with
the expected bytes. After recovery, FFmpeg decoded the entire HTTP DASH stream.
Separate SHA-256 hashes for decoded video and audio matched the three-node
baseline. Storage tests covered both batch read paths. The full Go suite,
race detector and vet passed.

# Stage 8 — Replication and Fault Tolerance

### Configuration

2026-12-24 • Local Docker Compose • Three etcd members • Redis disabled

The test used a fresh 20-second video with audio, three physical storage nodes
and 32 virtual nodes per member. Each write requires three synchronous
acknowledgments from parallel replica writers. Reads try the primary first,
then the remaining replicas in order. Storage verifies CRC32C on reads.

### Correctness verification

| ID | Experiment | Expected | Result |
|---|---|---|---|
| T1 | Upload to three nodes | Three copies per file | HTTP 303. All 14 DASH files had three byte-identical copies with valid four-byte CRC32C headers. |
| T2 | Stop storage2, the selected segment’s primary | Playback succeeds | HTTP 200 from storage1 after failover. Both decoded hashes matched. |
| T3 | Also stop storage1 | Playback succeeds | Storage3 served the segment. Both decoded hashes matched. |
| T4 | Corrupt storage2’s copy | Fail over | One DataLoss response, then HTTP 200 from storage1. |
| T5 | Also corrupt storage1’s copy | Use the last healthy replica | Two DataLoss responses, then HTTP 200 from storage3. |
| T6 | Corrupt all three copies | Reject the read | All three storage RPCs and the network content service reported DataLoss. HTTP 500. |
| T7 | Upload with storage3 offline | Reject publication | HTTP 503. The video was hidden and etcd recorded FAILED. Storage1 and storage2 created and removed their upload directories. The web log recorded the storage3 cleanup timeout. |
| T8 | Add storage4 | Preserve three replicas per file | 13 copies moved. File counts were 10, 10, 9 and 13. All 42 copies matched the computed assignments. |
| T9 | Remove storage4 | Restore three-node placement | 13 copies moved back. Counts returned to 14, 14, 14 and 0. |
| T10 | Attempt to remove storage3 | Reject removal below three nodes | FailedPrecondition. ListNodes, etcd membership and physical placement were unchanged. |

For T4–T6, the test flipped one bit at byte offset 4 in the selected copies
of `stage8/chunk-0-00001.m4s` and restored them from an external backup after
each case. The web logs identified each CRC32C failure and successful fallback.
Placement checks independently reconstructed the hash ring and compared stored
file hashes with the original inventory after each membership change.

### Decoded content verification

FFmpeg decoded the HTTP DASH presentation. Each match below means the decoded
stream had the same SHA-256 digest as the healthy baseline.

- Video SHA-256 `18269fe66e9231f8e3fefa2a9f9b3c30f16ce2e44df3733176a374f9e6bde74e`
- Audio SHA-256 `3c13394131751776a3deaa47f0e03dfbd152012c8b005b36fb0fc96e42ec3c92`

| State | Video | Audio |
|---|---|---|
| All nodes healthy | Baseline | Baseline |
| One node offline | Match | Match |
| Two nodes offline | Match | Match |
| One replica corrupted | Match | Match |
| Two replicas corrupted | Match | Match |
| Existing video during failed upload recovery | Match | Match |
| After adding storage4 | Match | Match |
| After removing storage4 | Match | Match |

### Reconnection and limitations

During the first run, Docker exchanged the IP addresses of storage1 and
storage2 after both restarted. The web service could contact the wrong
physical replica. Storage clients now pass the hostname to the TCP dialer
on each reconnect. The full rerun repeated the IP swap without restarting
the web service. The fault logs identified the correct replicas in order.

There is no automatic read repair or background re-replication. Losing all
healthy copies makes a file unavailable. Planned migrations require reachable
members. Uploads need all three acknowledgments, and cleanup is best effort.

Performance evaluation is deferred to Stage 11.
