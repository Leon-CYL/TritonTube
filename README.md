# TritonTube

[![CI](https://github.com/Leon-CYL/TritonTube/actions/workflows/ci.yml/badge.svg)](https://github.com/Leon-CYL/TritonTube/actions/workflows/ci.yml)
![Core coverage](https://img.shields.io/badge/core%20coverage-43.0%25-yellow)
[![Go](https://img.shields.io/badge/Go-1.24.1-00ADD8?logo=go&logoColor=white)](https://go.dev/)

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
    W --> F["FFmpeg"]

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

## Migration safety and limitations

Each file has three distinct physical replicas. Reads try the primary first
and can fall back to another copy on failure or CRC32C mismatch. Use a fresh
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

Failed-upload cleanup attempts deletion on every current member, even if no
logical writes were acknowledged. Cleanup is best effort. Unreachable or
removed nodes and late RPC completions can leave orphaned files. Check that
timed-out deletions have finished before reusing those paths.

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
