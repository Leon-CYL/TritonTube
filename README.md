# TritonTube

[![CI](https://github.com/Leon-CYL/TritonTube/actions/workflows/ci.yml/badge.svg)](https://github.com/Leon-CYL/TritonTube/actions/workflows/ci.yml)
![Core coverage](https://img.shields.io/badge/core%20coverage-43.0%25-yellow)
[![Go](https://img.shields.io/badge/Go-1.26.0-00ADD8?logo=go&logoColor=white)](https://go.dev/)

TritonTube is a distributed video-streaming application written in Go. It
transcodes uploaded videos into MPEG-DASH content with FFmpeg, distributes
manifests and segments across filesystem-backed gRPC storage nodes using
consistent hashing, and stores video metadata in an etcd cluster. A Redis
cache accelerates popular segment reads. Uploads and migrations use
bounded worker pools and batched gRPC calls.

## Architecture

```mermaid
flowchart LR
    U["Browser / HTTP client"] --> W["Web service"]
    W --> Q["Upload queue (4 slots)"] --> F["2 transcoding workers (FFmpeg)"]

    subgraph E["etcd metadata cluster (3 members)"]
        E1["etcd node 1"]
        E2["etcd node 2"]
        E3["etcd node 3"]
        E1 <--> E2
        E2 <--> E3
        E3 <--> E1
    end

    W --> E1
    W --> E2
    W --> E3
    W --> H["Consistent-hash ring"]
    H --> S1["Storage node A"]
    H --> S2["Storage node B"]
    H --> S3["Storage node C"]
    A["Admin CLI"] --> G["Admin gRPC service"]
    G --> H
```

## Asynchronous uploads

Submit the MP4 as the multipart field `file` to `POST /upload`. Once the
file is staged and queued, API clients receive HTTP 202. Browsers accepting
HTML receive a 303 redirect. Both responses include the job page in
`Location`, for example `/jobs/lecture1`. Clients can disconnect after acceptance.

The page refreshes every two seconds while the job is `UPLOADING`. Progress
is state-based. The queue and FFmpeg share that state, so there is no
completion percentage. Poll `GET /jobs/lecture1?format=json` for the same
status. A successful response after all three replica writes looks like this.

```json
{"video_id":"lecture1","status":"READY","video_url":"/videos/lecture1"}
```

Only `READY` jobs include a playback URL. Both `READY` and `FAILED` stop the
page refresh. Unknown jobs return 404. Duplicate uploads return 409.
By default two local workers process jobs. Four slots are shared by staging and queued
uploads. A full queue returns 503 with `Retry-After: 5`.

The in-memory queue is lost after an unexpected process crash. Stale
`UPLOADING` reservations may require manual recovery. There are no automatic
job retries or distributed transcoding workers.

## Resource settings

Set these environment variables before starting the web server or running
`docker compose up -d web`. Restart or recreate the service after changes.

| Variable | Default | Constrained trial | Accepted values |
|---|---:|---:|---|
| `TRANSCODE_WORKERS` | 2 | 1 | 1–64 |
| `FFMPEG_THREADS` per video encoder | 2 | 2 | 1–64 |
| `UPLOAD_WORKERS` per DASH upload | 64 | 8 | 1–256 |
| `TRANSCODE_QUEUE_CAPACITY` | 4 | 2 | 1–1024 |
| `MIGRATION_WORKERS` | 8 | 4 | Positive integer |

Invalid settings fall back to defaults. The trial settings are a local
starting point. A queue slot covers both staging and waiting. FFmpeg can
also create decoder and other threads.

## Migration safety and limitations

Each file has three distinct physical replicas. Reads normally try the primary first.
After a connectivity failure or read deadline, this web process puts that
node last for five seconds. The first stalled read can still wait three
seconds. All assigned nodes remain eligible as fallbacks, even if every
node is cooling down. A checksum mismatch triggers a retry for that file
without penalizing other files. Cooldowns never change etcd membership. Use a fresh
cluster or backfill legacy files before changing membership.

Membership changes block storage operations while the coordinator inventories
all current members. For each discovered file it requires all three assigned
copies to be listed. Only transferred files are read and verified with CRC32C.
The coordinator checks file identities and write counts, saves membership in
etcd, publishes the ring, then deletes obsolete copies. Migration counts
measure physical copies transferred. At least three nodes must remain.

A copy failure leaves the old membership and source files intact. Extra
destination copies may remain. If the commit outcome is uncertain, restart
the coordinator once etcd is reachable. A permanently failed member requires
manual recovery. There is no background repair or garbage collection.

If storage was attempted, workers request deletion on every current member
only after etcd confirms the failed upload. An unconfirmed failure preserves
replicas for manual review. Cleanup is best effort. Unreachable or
removed nodes and late RPC completions can leave orphaned files. Check that
timed-out deletions have finished before reusing those paths.

## Prometheus metrics

Scrape `GET /metrics` on the web server. Keep this endpoint private in
production. It exposes application, Go runtime and process metrics without
authentication. To inspect the application metrics locally, run

```sh
curl -fsS http://localhost:8080/metrics | grep '^tritontube_'
```

Queue depth counts waiting jobs. Reserved slots include waiting jobs and
uploads still being staged. Active workers count jobs currently processing,
including storage writes and cleanup. Job counters use the result labels
`success` and `failed`. The queue wait and FFmpeg duration histograms use
seconds. HTTP duration covers the request only. Cache counters appear when
Redis caching is enabled.

Each storage process serves its own `/metrics` on the configured host and
port 9091. Use `--metrics-port` to assign distinct local ports or set it to
`0` to disable the listener and scanner. Docker nodes can share the same
internal port. Keep the listener private.

- `tritontube_storage_bytes` sums regular file lengths at startup and every
  30 seconds. It includes CRC32C headers, replica copies and leftover files,
  excludes temporary atomic writes, and does not measure allocated blocks.
- `tritontube_storage_scan_success` is 1 after a successful scan. A failed
  scan sets it to 0 and retains the last successful byte count. Concurrent
  changes can affect a scan. Scraping does not trigger another scan.
- `tritontube_storage_checksum_failures_total` counts every detected CRC32C
  mismatch, including repeated reads of the same file and migration reads.

### Local monitoring

```sh
docker compose --profile monitoring up -d --build
```

Check [Prometheus targets](http://localhost:9090/targets) for the web server
and three storage nodes. Prometheus scrapes every five seconds and retains
up to three days or 1 GB of samples. Update `monitoring/prometheus.yml`
when adding permanent nodes. A successful scrape confirms reachability
only.

Open [TritonTube — System Overview](http://localhost:3000/d/tritontube-overview)
in Grafana. On a fresh volume, sign in with `admin` / `admin` and change the
password immediately. Both monitoring ports bind to loopback. Edit the
[dashboard JSON](monitoring/grafana/dashboards/tritontube.json) to persist changes.

| Playback after recovery (five-minute history) | Corrupted replica and one offline node |
|---|---|
| [![Playback dashboard](monitoring/screenshots/normal.png)](monitoring/screenshots/normal.png) | [![Replica failover dashboard](monitoring/screenshots/fault.png)](monitoring/screenshots/fault.png) |

The five-minute panels use Prometheus `increase()`, which can produce
fractional estimates. The Redis hit rate needs cache traffic.

## Performance

See the [single thread baseline](stat.md) for upload, playback, migration,
storage distribution and resource measurements using four lecture clips.

## Requirements

On macOS with Homebrew:

```bash
brew install ffmpeg etcd protobuf
```

Install the Go protobuf generators:

```bash
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
export PATH="$PATH:$(go env GOPATH)/bin"
```

## Docker commands


### Start the application

```bash
docker compose up --build --detach
```

Open [http://localhost:8080](http://localhost:8080).

View container status and follow logs:

```bash
docker compose ps
docker compose logs --follow
```

### Local tests

```bash
make test
make race
```

Run a specific package:

```bash
go test -v ./internal/storage
go test -v ./internal/web
```
