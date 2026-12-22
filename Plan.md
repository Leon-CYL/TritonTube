# TritonTube — Development Roadmap

## Project Goal

Transform TritonTube into a fault-tolerant distributed video storage and streaming system with data integrity verification, replication, asynchronous transcoding, observability, and AWS deployment.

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
| 1.1 | Fix duplicate upload race using etcd transactions | Critical | ⬜ |
| 1.2 | Implement atomic filesystem writes using temporary files and rename | Critical | ⬜ |
| 1.3 | Prevent partially uploaded videos from becoming visible | Critical | ⬜ |
| 1.4 | Validate migrated file count before publishing new membership | Critical | ⬜ |
| 1.5 | Handle migration cancellation and partial failures | Critical | ⬜ |
| 1.6 | Add RPC deadlines and context cancellation | High | ✅ |
| 1.7 | Add temporary upload directory cleanup | High | ⬜ |
| 1.8 | Limit upload size and concurrent FFmpeg processes | High | ✅ |
| 1.9 | Implement byte-based gRPC batch limits | High | ✅ |

## Stage 2 — Virtual-Node Consistent Hashing

| ID | Task | Status |
|---|---|---|
| 2.1 | Introduce stable physical storage node IDs | ⬜ |
| 2.2 | Define virtual node data structures | ⬜ |
| 2.3 | Generate 32 virtual nodes per physical node | ⬜ |
| 2.4 | Construct and maintain a sorted hash ring | ⬜ |
| 2.5 | Replace linear hash ring lookup with binary search | ⬜ |
| 2.6 | Update AddNode() to support multiple migration sources | ⬜ |
| 2.7 | Update RemoveNode() to support multiple migration destinations | ⬜ |
| 2.8 | Verify deterministic placement and improved load distribution | ⬜ |

## Stage 3 — Migration Synchronization

| ID | Task | Status |
|---|---|---|
| 3.1 | Introduce a migration read-write mutex | ⬜ |
| 3.2 | Temporarily block new writes during membership changes | ⬜ |
| 3.3 | Wait for ongoing writes before starting migration | ⬜ |
| 3.4 | Allow reads to continue using the existing hash ring | ⬜ |
| 3.5 | Publish the new hash ring only after successful migration | ⬜ |
| 3.6 | Resume writes after membership changes | ⬜ |
| 3.7 | Safely clean up obsolete files after in-flight reads finish | ⬜ |
| 3.8 | Verify concurrent uploads and migrations | ⬜ |

## Stage 4 — Persist Cluster Membership in etcd

| ID | Task | Status |
|---|---|---|
| 4.1 | Define etcd namespaces for video metadata and cluster membership | ⬜ |
| 4.2 | Update metadata Create(), Read() and List() functions | ⬜ |
| 4.3 | Persist physical storage node IDs and addresses | ⬜ |
| 4.4 | Introduce hash ring versioning | ⬜ |
| 4.5 | Bootstrap membership on first startup | ⬜ |
| 4.6 | Recover membership from etcd after restart | ⬜ |
| 4.7 | Implement transactional membership updates | ⬜ |
| 4.8 | Integrate persistent membership with AddNode() and RemoveNode() | ⬜ |
| 4.9 | Verify membership and data accessibility after web server restart | ⬜ |

## Stage 5 — Reuse gRPC Connections

| ID | Task | Status |
|---|---|---|
| 5.1 | Record pre-optimization performance | ⬜ |
| 5.2 | Implement a persistent gRPC connection manager | ⬜ |
| 5.3 | Maintain one shared gRPC connection per physical node | ⬜ |
| 5.4 | Reuse connections for read and write operations | ⬜ |
| 5.5 | Reuse connections for migration operations | ⬜ |
| 5.6 | Manage connections during membership changes | ⬜ |
| 5.7 | Implement graceful connection cleanup | ⬜ |
| 5.8 | **Performance Checkpoint 1:** Compare new and reused connections | ⬜ |

## Stage 6 — Remaining Correctness and Resource Management Fixes

| ID | Task | Status |
|---|---|---|
| 6.1 | Strengthen filename and storage path validation | ⬜ |
| 6.2 | Enforce immutable and idempotent segment writes | ⬜ |
| 6.3 | Clean up orphaned segments from failed uploads | ⬜ |
| 6.4 | Limit upload worker pool memory consumption | ⬜ |
| 6.5 | Correct HTTP and gRPC error codes | ⬜ |
| 6.6 | Implement HTTP Range support or remove its advertised support | ⬜ |
| 6.7 | Improve Redis cache consistency | ⬜ |
| 6.8 | Prevent cache stampedes using singleflight | ⬜ |
| 6.9 | Review graceful shutdown and resource cleanup | ⬜ |

## Stage 7 — CRC32C Data Integrity Verification

| ID | Task | Status |
|---|---|---|
| 7.1 | Implement CRC32C checksum utility | ⬜ |
| 7.2 | Extend protobuf messages with checksum fields | ⬜ |
| 7.3 | Calculate segment checksums before upload | ⬜ |
| 7.4 | Verify checksums upon receiving storage writes | ⬜ |
| 7.5 | Persist checksums atomically alongside segment data | ⬜ |
| 7.6 | Verify checksums during storage reads | ⬜ |
| 7.7 | Verify and preserve checksums during migration | ⬜ |
| 7.8 | Handle corrupted data using gRPC DataLoss errors | ⬜ |
| 7.9 | Verify corruption detection through fault injection | ⬜ |
| 7.10 | **Performance Checkpoint 2:** Measure checksum overhead | ⬜ |

## Stage 8 — Simple Data Replication and Fault Tolerance

### Design

- Immutable video segments.
- Configurable replication factor, default RF=3.
- Each replica resides on a distinct physical storage node.
- Synchronous parallel replication.
- All replicas must acknowledge a successful write.
- Primary-first reads with replica failover.
- Checksum-based read repair.
- Background re-replication.
- Existing etcd Raft for metadata and membership consensus only.
- No additional Raft cluster for video data.

| ID | Task | Status |
|---|---|---|
| 8.1 | Introduce configurable replication factor | ⬜ |
| 8.2 | Implement FindReplicas() using the virtual-node hash ring | ⬜ |
| 8.3 | Ensure replica placement across distinct physical nodes | ⬜ |
| 8.4 | Implement concurrent replica writes | ⬜ |
| 8.5 | Require all replica acknowledgments before confirming writes | ⬜ |
| 8.6 | Implement primary-first read routing | ⬜ |
| 8.7 | Implement read failover to healthy replicas | ⬜ |
| 8.8 | Implement node registration and health detection using etcd leases | ⬜ |
| 8.9 | Implement checksum-based read repair | ⬜ |
| 8.10 | Implement background detection of missing replicas | ⬜ |
| 8.11 | Implement automatic re-replication | ⬜ |
| 8.12 | Make AddNode() and RemoveNode() replication-aware | ⬜ |
| 8.13 | Verify playback during storage node failures | ⬜ |
| 8.14 | Verify corrupted replica recovery | ⬜ |
| 8.15 | **Performance Checkpoint 3:** Measure replication overhead | ⬜ |

## Stage 9 — Asynchronous Video Transcoding

| ID | Task | Status |
|---|---|---|
| 9.1 | Define transcoding job data structure | ⬜ |
| 9.2 | Implement persistent input file staging | ⬜ |
| 9.3 | Implement job queue using Redis Streams | ⬜ |
| 9.4 | Separate FFmpeg processing from HTTP upload handler | ⬜ |
| 9.5 | Implement standalone transcoding worker service | ⬜ |
| 9.6 | Implement configurable worker concurrency and backpressure | ⬜ |
| 9.7 | Persist job status in etcd | ⬜ |
| 9.8 | Implement job acknowledgment and retries | ⬜ |
| 9.9 | Ensure idempotent job processing | ⬜ |
| 9.10 | Update frontend to display transcoding status | ⬜ |
| 9.11 | Integrate worker services into Docker Compose | ⬜ |
| 9.12 | **Performance Checkpoint 4:** Compare synchronous and asynchronous transcoding | ⬜ |

## Stage 10 — Prometheus and Grafana

| ID | Task | Status |
|---|---|---|
| 10.1 | Integrate Prometheus Go client | ⬜ |
| 10.2 | Expose metrics endpoints | ⬜ |
| 10.3 | Instrument HTTP and gRPC throughput and latency | ⬜ |
| 10.4 | Instrument storage capacity and segment distribution | ⬜ |
| 10.5 | Instrument Redis cache performance | ⬜ |
| 10.6 | Instrument migration performance | ⬜ |
| 10.7 | Instrument checksum failures and replica repairs | ⬜ |
| 10.8 | Instrument cluster health and replication status | ⬜ |
| 10.9 | Instrument transcoding queue and worker performance | ⬜ |
| 10.10 | Add Prometheus to Docker Compose | ⬜ |
| 10.11 | Add Grafana to Docker Compose | ⬜ |
| 10.12 | Create and export Grafana dashboards | ⬜ |

## Stage 11 — Performance Evaluation

| ID | Experiment | Metrics | Status |
|---|---|---|---|
| 11.1 | Single node position vs. 32 virtual nodes | Storage distribution, load imbalance | ⬜ |
| 11.2 | New vs. persistent gRPC connections | Throughput, p50/p99 latency | ⬜ |
| 11.3 | Sequential vs. concurrent batching | Upload and migration latency | ⬜ |
| 11.4 | Cache disabled vs. cold vs. warm | Throughput, latency, hit rate | ⬜ |
| 11.5 | CRC32C disabled vs. enabled | Throughput, latency, CPU overhead | ⬜ |
| 11.6 | RF=1 vs. RF=2 vs. RF=3 | Write latency, storage overhead | ⬜ |
| 11.7 | Normal operation vs. node failure | Read availability, recovery time | ⬜ |
| 11.8 | Injected data corruption | Detection and repair success | ⬜ |
| 11.9 | Concurrent uploads during rebalancing | Write blocking time, read availability | ⬜ |
| 11.10 | Synchronous vs. asynchronous transcoding | HTTP response time, completion time, throughput | ⬜ |
| 11.11 | Different physical node counts | Scalability, aggregate throughput | ⬜ |
| 11.12 | Consolidate benchmark results and graphs | Overall performance improvement | ⬜ |

## Stage 12 — AWS Deployment

| ID | Task | Status |
|---|---|---|
| 12.1 | Configure AWS account, budget alerts and billing monitoring | ⬜ |
| 12.2 | Configure EC2, VPC and security groups | ⬜ |
| 12.3 | Prepare secure deployment configuration and resource limits | ⬜ |
| 12.4 | Deploy complete Docker Compose stack on one EC2 instance | ⬜ |
| 12.5 | Verify uploading, transcoding and playback | ⬜ |
| 12.6 | Deploy storage and etcd nodes across three EC2 instances | ⬜ |
| 12.7 | Configure private network communication | ⬜ |
| 12.8 | Configure persistent EBS volumes | ⬜ |
| 12.9 | Verify machine-level failure recovery | ⬜ |
| 12.10 | Benchmark local Docker vs. multi-machine AWS deployment | ⬜ |
| 12.11 | Document reproducible deployment and teardown procedures | ⬜ |
| 12.12 | Record a project demonstration | ⬜ |

## Stage 13 — Documentation and Portfolio Preparation

| ID | Task | Status |
|---|---|---|
| 13.1 | Update README with the final architecture | ⬜ |
| 13.2 | Document system design decisions and trade-offs | ⬜ |
| 13.3 | Document consistency and durability guarantees | ⬜ |
| 13.4 | Document failure handling and recovery mechanisms | ⬜ |
| 13.5 | Publish benchmark results and Grafana screenshots | ⬜ |
| 13.6 | Update resume project descriptions | ⬜ |

---

## Overall Progress

| Stage | Description | Status |
|---|---|---|
| 0 | Baseline | ✅ |
| 1 | Critical Correctness Fixes | ⬜ |
| 2 | Virtual-Node Consistent Hashing | ⬜ |
| 3 | Migration Synchronization | ⬜ |
| 4 | Persistent Cluster Membership | ⬜ |
| 5 | gRPC Connection Reuse | ⬜ |
| 6 | Remaining Correctness Fixes | ⬜ |
| 7 | CRC32C Data Integrity | ⬜ |
| 8 | Simple Replication and Fault Tolerance | ⬜ |
| 9 | Asynchronous Video Transcoding | ⬜ |
| 10 | Prometheus and Grafana | ⬜ |
| 11 | Performance Evaluation | ⬜ |
| 12 | AWS Deployment | ⬜ |
| 13 | Documentation and Portfolio Preparation | ⬜ |

## Finalized Design Decisions

| Component | Decision |
|---|---|
| Language | Go |
| Storage | Custom filesystem-backed gRPC storage nodes |
| Partitioning | Consistent hashing |
| Virtual Nodes | 32 per physical node |
| Hash Ring Lookup | Binary search |
| Migration Synchronization | Temporarily block writes |
| Metadata and Membership | etcd |
| Data Integrity | CRC32C |
| Video Data | Immutable |
| Replication Factor | Configurable, default 3 |
| Replication Protocol | Synchronous parallel replication |
| Replica Placement | Distinct physical storage nodes |
| Recovery | Read failover, read repair and background re-replication |
| Consensus | Existing etcd Raft only |
| RPC | Persistent gRPC connections |
| Cache | Redis |
| Job Queue | Redis Streams |
| Transcoding | Asynchronous FFmpeg workers |
| Observability | Prometheus and Grafana |
| Containerization | Docker Compose |
| Cloud Deployment | AWS EC2 |
| Persistent Cloud Storage | AWS EBS |

## Status Legend

- ⬜ Not Started
- 🟨 In Progress
- ✅ Completed
- 🟥 Blocked
- ⏭️ Deferred