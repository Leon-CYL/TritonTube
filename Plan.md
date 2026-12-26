# TritonTube — Simplified Development Roadmap

## Project Goal

Build a fault-tolerant distributed video storage and streaming system with virtual-node consistent hashing, safe rebalancing, data integrity verification, simple replication, asynchronous transcoding, observability, and AWS deployment.

**Remaining scope:** 6 required subtasks. All previously completed tasks are preserved; no remaining stages are optional.

## Stage 0 — Baseline

[Benchmark results](stat.md) · Git tag `stage-0-baseline`

| ID | Task | Status |
|---|---|---|
| 0.1 | Record existing upload and migration performance | ✅ |
| 0.2 | Record read throughput, p50 and p99 latency | ✅ |
| 0.3 | Record storage distribution across physical nodes | ✅ |
| 0.4 | Create a Git tag for the baseline implementation | ✅ |

## Stage 1 — Critical Correctness Fixes

| ID | Task | Severity | Status |
|---|---|---|---|
| 1.1 | Fix duplicate upload race using etcd transactions | Critical | ✅ |
| 1.2 | Implement atomic filesystem writes using temporary files and rename | Critical | ✅ |
| 1.3 | Prevent partially uploaded videos from becoming visible | Critical | ✅ |
| 1.4 | Validate migrated file count before publishing new membership | Critical | ✅ |
| 1.5 | Handle migration cancellation and partial failures | Critical | ✅ |
| 1.6 | Add RPC deadlines and context cancellation | High | ✅ |
| 1.7 | Add temporary upload directory cleanup | High | ✅ |
| 1.8 | Limit upload size and concurrent FFmpeg processes | High | ✅ |
| 1.9 | Implement byte-based gRPC batch limits | High | ✅ |

## Stage 2 — Virtual-Node Consistent Hashing

| ID | Task | Status |
|---|---|---|
| 2.1 | Define virtual node structure and generate 32 virtual nodes per physical node | ✅ |
| 2.2 | Construct a sorted hash ring and implement binary search lookup | ✅ |
| 2.3 | Update AddNode() and RemoveNode() to support virtual-node migration | ✅ |
| 2.4 | Verify deterministic placement and storage distribution | ✅ |

**Scope:** Reuse stable storage node addresses as identifiers. Do not enable concurrent rebalancing until Stage 3 is complete.

## Stage 3 — Migration Synchronization

| ID | Task | Status |
|---|---|---|
| 3.1 | Use RWMutex to block new reads and writes during membership changes and wait for ongoing operations | ✅ |
| 3.2 | Copy and validate data, publish membership only on success, and track obsolete files for cleanup | ✅ |

**Scope:** Ordinary I/O holds the read lock. Membership changes hold the write lock while copying files and publishing the new ring. A failed migration retains the previous membership and its data. Obsolete copies are deleted only after etcd confirms the new membership.

## Stage 4 — Persist Cluster Membership in etcd

| ID | Task | Status |
|---|---|---|
| 4.1 | Separate video metadata and membership namespaces; update Create(), Read(), and List() | ✅ |
| 4.2 | Persist physical node membership as one atomic etcd value and recover it on startup | ✅ |
| 4.3 | Integrate membership persistence with AddNode() and RemoveNode(); verify restart recovery | ✅ |

**Scope:** Use a single web server as membership coordinator. Rebuild the ring from physical node membership on restart. Persist the new snapshot before publishing the in-memory ring or deleting old copies; resolve ambiguous etcd commit outcomes before cleanup.

## Stage 5 — Reuse gRPC Connections

| ID | Task | Status |
|---|---|---|
| 5.1 | Implement a thread-safe map of persistent gRPC connections | ✅ |
| 5.2 | Reuse connections for reads, writes, and migration | ✅ |
| 5.3 | Manage connection creation and cleanup during membership changes and shutdown | ✅ |

**Scope:** Maintain one shared gRPC ClientConn per physical storage node. Capture pre-change benchmark measurements or preserve a Git tag for Stage 11.

## Stage 6 — Remaining Correctness and Resource Management Fixes

| ID | Task | Status |
|---|---|---|
| 6.3 | Clean up orphaned segments from failed uploads | ✅ |
| 6.5 | Correct HTTP and gRPC error codes | ✅ |
| 6.7 | Improve Redis cache consistency | ✅ |
| 6.9 | Review graceful shutdown and resource cleanup | ✅ |

## Stage 7 — CRC32C Data Integrity Verification

| ID | Task | Status |
|---|---|---|
| 7.1 | Implement CRC32C and atomically store checksums together with segment data | ✅ |
| 7.2 | Verify checksums during reads and migration; return gRPC DataLoss on corruption | ✅ |
| 7.3 | Verify corruption detection through fault injection | ✅ |

**Scope:** Store a four-byte CRC32C checksum and payload in the same atomic file. Verify stored bytes before returning or migrating them. Convert or re-upload legacy files. This provides storage-level rather than independent end-to-end integrity verification.

## Stage 8 — Simple Data Replication and Fault Tolerance

| ID | Task | Status |
|---|---|---|
| 8.1 | Implement FindReplicas() with three distinct physical storage nodes | ✅ |
| 8.2 | Implement parallel replica writes and require all acknowledgments before publishing video metadata | ✅ |
| 8.3 | Implement primary-first reads and replica failover on RPC failures or checksum errors | ✅ |
| 8.4 | Make AddNode(), RemoveNode(), and failed-upload cleanup replication-aware | ✅ |
| 8.5 | Verify video playback during node failure and replica corruption | ✅ |

**Scope:** Fixed RF=3; select distinct physical nodes, not merely distinct virtual nodes. Successful uploads require all replica acknowledgments. Reads fall back to healthy replicas. Planned membership changes copy and verify new replica placements before publishing membership and deleting obsolete copies. Reject removal if fewer than three nodes would remain. Clean up failed writes across all attempted replica destinations. No automatic read repair or background re-replication; permanent loss requires manual intervention. No separate Raft cluster for video data.

## Stage 9 — Asynchronous Video Transcoding

| ID | Task | Status |
|---|---|---|
| 9.1 | Implement a bounded Go channel as a job queue | ✅ |
| 9.2 | Process transcoding jobs using background worker goroutines | ✅ |
| 9.3 | Store job status and display progress on the frontend | ✅ |

**Scope:** Use an in-process bounded queue and worker goroutines in the web service. Stage input files until the worker completes, reject requests when the queue is full, clean up failed jobs, and integrate worker shutdown. The queue is not crash-durable; no Redis Streams, distributed workers, or automatic retries.

## Stage 10 — Prometheus and Grafana

| ID | Task | Status |
|---|---|---|
| 10.1 | Integrate Prometheus and expose essential metrics | ✅ |
| 10.2 | Add Prometheus and Grafana to Docker Compose and create one dashboard | ✅ |

**Scope:** Monitor request count and latency, storage bytes per node, cache hits and misses, checksum failures, and replica read failovers.

## Stage 11 — Performance Evaluation

[Measurements and graphs](stat.md#stage-11--performance-evaluation) · [Replay scripts](benchmarks/stage11) · Git tag `stage-11-performance`

| ID | Task | Status |
|---|---|---|
| 11.1 | Single node position vs. 32 virtual nodes — storage distribution and load imbalance | ✅ |
| 11.2 | New vs. persistent gRPC connections — throughput and p50/p99 latency | ✅ |
| 11.3 | CRC32C disabled vs. enabled — read/write throughput and latency | ✅ |
| 11.4 | Single copy vs. three replicas — write latency and storage overhead | ✅ |
| 11.5 | Normal operation vs. node failure and corruption — read availability and failover latency | ✅ |
| 11.6 | Compare native Redis, Docker Redis and cache-off reads | ✅ |
| 11.7 | Compare synchronous and asynchronous upload bursts | ✅ |
| 11.8 | Consolidate benchmark results and generate graphs | ✅ |

**Scope:** Preserve pre-change Git tags or measurements as features are introduced. Use reproducible workloads and distinguish uncached storage reads from cache hits. Measure the single-copy implementation using the pre-replication revision.

## Stage 12 — AWS Deployment

| ID | Task | Status |
|---|---|---|
| 12.1 | Configure billing alerts, EC2, security groups, and persistent storage | ⬜ |
| 12.2 | Deploy the Docker Compose stack on one EC2 instance and verify functionality | ⬜ |
| 12.3 | Document deployment and teardown procedures; record demonstration | ⬜ |
| 12.4 | Deploy storage nodes across three EC2 instances and demonstrate machine-level failure | ⬜ |

**Scope:** Develop locally first. Keep data services private, avoid public exposure of admin RPCs, and use persistent EBS volumes. Use three EC2 hosts for the machine-failure demo, with one storage node per host; keep the web/metadata services reachable for the test. Shut down and remove unneeded cloud resources immediately after testing.

## Stage 13 — Documentation and Portfolio Preparation

| ID | Task | Status |
|---|---|---|
| 13.1 | Document architecture, design decisions, limitations, and consistency guarantees in README | ⬜ |
| 13.2 | Publish benchmark results, Grafana screenshots, and update resume | ⬜ |

## Overall Progress

| Stage | Description | Status |
|---|---|---|
| 0 | Baseline | ✅ |
| 1 | Critical Correctness Fixes | ✅ |
| 2 | Virtual-Node Consistent Hashing | ✅ |
| 3 | Migration Synchronization | ✅ |
| 4 | Persist Cluster Membership in etcd | ✅ |
| 5 | Reuse gRPC Connections | ✅ |
| 6 | Remaining Correctness and Resource Management Fixes | ✅ |
| 7 | CRC32C Data Integrity Verification | ✅ |
| 8 | Simple Data Replication and Fault Tolerance | ✅ |
| 9 | Asynchronous Video Transcoding | ✅ |
| 10 | Prometheus and Grafana | ✅ |
| 11 | Performance Evaluation | ✅ |
| 12 | AWS Deployment | ⬜ |
| 13 | Documentation and Portfolio Preparation | ⬜ |

## Finalized Design Decisions

| Component | Decision |
|---|---|
| Language | Go |
| Storage | Filesystem-backed gRPC storage nodes |
| Partitioning | Consistent hashing, 32 virtual nodes per physical node |
| Hash ring lookup | Binary search |
| Migration | Temporarily block reads and writes |
| Metadata and membership | etcd; single membership coordinator |
| Data integrity | CRC32C stored atomically with segment data |
| Video segments | Immutable |
| Replication | Fixed RF=3; parallel synchronous writes; all acknowledgments required |
| Replica placement | Three distinct physical storage nodes |
| Failure handling | Primary-first reads with failover; manual recovery of lost redundancy |
| Consensus | Existing etcd only; no additional Raft cluster for video data |
| RPC | One persistent gRPC connection per physical node |
| Cache | Redis |
| Job queue | Bounded in-process Go channel |
| Transcoding | Background FFmpeg worker goroutines |
| Observability | Prometheus and one Grafana dashboard |
| Containerization | Docker Compose |
| Deployment | AWS EC2 with persistent EBS; single-host and three-host demonstrations |

## Status Legend

- ⬜ Not Started
- 🟨 In Progress
- ✅ Completed
- 🟥 Blocked
