## 11.1 Placement

| Positions | Files A/B/C | Bytes A/B/C | Min–max byte share | Max/mean bytes | DASH moved | 100k keys moved |
|---|---|---|---|---|---|---|
| 1 | 483 / 109 / 481 | 39,963,789 / 8,905,414 / 40,628,507 | 9.95–45.40% | 1.362× | 11.00% | 10.858% |
| 32 | 362 / 349 / 362 | 30,161,322 / 29,754,934 / 29,581,454 | 33.05–33.70% | 1.011× | 32.81% | 33.478% |

The synthetic run reproduced the Stage 2 counts. DASH uses all four lecture files remuxed with stream copy and four-second target segments. It models one primary per key, excluding CRC headers. Adding node-d:9004 and removing it again move the same keys in opposite directions. The one-position fourth node takes a small share here. Better balance came with more movement for these addresses.

## 11.2 Connection reuse

| Case | Ops/s ± SD | Mean ms | p50 | p95 | p99 | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| Memory, new | 1,813.5 ± 164.0 | 0.555 | 0.490 | 0.822 | 1.091 | 159.5 | 56.2 |
| Memory, pooled | 4,458.8 ± 556.1 | 0.227 | 0.194 | 0.373 | 0.602 | 197.6 | 55.9 |
| HTTP, new | 544.9 ± 25.0 | 1.838 | 1.770 | 2.244 | 3.370 | 183.1 | 55.6 |
| HTTP, pooled | 775.3 ± 19.1 | 1.290 | 1.264 | 1.560 | 1.871 | 201.4 | 56.3 |

| Memory RPC | Dial to READY ms | ReadFile ms |
|---|---|---|
| New | 0.162 ± 0.006 | 0.356 ± 0.050 |
| Pooled | 0.002 ± 0.001 | 0.224 ± 0.030 |

## 11.3 CRC32C

| Case | Ops/s ± SD | Mean ms | p50 | p95 | p99 | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| Read plain | 16,638.6 ± 2,869.9 | 0.061 | 0.040 | 0.184 | 0.341 | 210.3 | 44.5 |
| Read CRC32C | 10,101.8 ± 638.0 | 0.099 | 0.077 | 0.263 | 0.437 | 178.8 | 47.3 |
| Write plain | 177.0 ± 7.8 | 5.656 | 5.598 | 7.355 | 9.423 | 25.4 | 41.8 |
| Write CRC32C | 174.1 ± 18.0 | 5.794 | 5.606 | 8.232 | 10.563 | 25.6 | 46.8 |

| CRC32C input | Checksum µs ± SD |
|---|---|
| 64 KiB | 7.849 ± 0.226 |
| 256 KiB | 31.024 ± 0.054 |
| 1024 KiB | 126.631 ± 3.786 |

Each protected 256 KiB file adds 4 bytes (0.00153%). The handler experiment includes the header allocation and copy. The microbenchmark times only Go CRC32C on a reused buffer.

## 11.4 Replication

| Case | Ops/s ± SD | Mean ms | p50 | p95 | p99 | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| RF1 logical | 130.9 ± 19.0 | 7.769 | 6.555 | 12.632 | 24.928 | 37.4 | 50.7 |
| RF3 logical | 78.7 ± 4.3 | 12.739 | 12.365 | 17.355 | 20.359 | 53.3 | 53.8 |

| RF | Physical writes/s | Bytes on disk per key | Upload to READY ms | Upload CPU % | Upload RSS MiB |
|---|---|---|---|---|---|
| 1 | 130.9 | 262148 | 673.32 ± 80.21 | 208.2 ± 24.9 | 49.9 ± 8.2 |
| 3 | 236.0 | 786444 | 734.45 ± 99.03 | 195.5 ± 17.2 | 54.7 ± 2.6 |

Physical throughput counts acknowledged copies. Each logical write waits for every assigned node. The separate upload trial includes FFmpeg.

## 11.5 Replica failures

| Case | Ops/s ± SD | Mean ms | p50 | p95 | p99 | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| healthy | 724.6 ± 44.1 | 1.384 | 1.322 | 1.898 | 2.638 | 196.8 | 64.9 |
| offline | 716.2 ± 15.1 | 1.396 | 1.345 | 1.857 | 2.221 | 198.9 | 52.0 |
| timeout | 0.3 ± 0.0 | 3006.565 | 3006.267 | 3008.316 | 3008.316 | 0.3 | 48.9 |
| corrupt | 585.0 ± 5.4 | 1.709 | 1.663 | 2.180 | 2.737 | 192.9 | 60.3 |
| two-down | 695.6 ± 43.1 | 1.442 | 1.374 | 1.980 | 2.737 | 194.8 | 51.4 |

| Primary condition | Successful reads / attempts | Mean extra ms | Decoded streams |
|---|---|---|---|
| healthy | 5000/5000 | +0.000 | Video and audio match |
| offline | 5000/5000 | +0.013 | Video and audio match |
| timeout | 15/15 | +3005.181 | Video and audio match |
| corrupt | 5000/5000 | +0.325 | Video and audio match |
| two-down | 5000/5000 | +0.058 | Video and audio match |

## 11.6 Redis

| Case | Ops/s ± SD | Mean ms | p50 | p95 | p99 | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| HTTP cache off | 775.3 ± 19.1 | 1.290 | 1.264 | 1.560 | 1.871 | 201.4 | 56.3 |
| Native GET hit | 4,929.9 ± 242.2 | 0.203 | 0.162 | 0.388 | 0.547 | 167.9 | 78.4 |
| Docker GET hit | 214.3 ± 12.5 | 4.678 | 3.657 | 8.324 | 10.660 | 34.1 | 85.8 |
| Native GET absent | 30,888.7 ± 670.3 | 0.032 | 0.031 | 0.040 | 0.050 | 56.6 | 78.4 |
| Docker GET absent | 3,325.3 ± 52.1 | 0.300 | 0.295 | 0.350 | 0.425 | 14.1 | 82.6 |
| Native HTTP hit | 1,405.1 ± 46.9 | 0.712 | 0.693 | 0.947 | 1.155 | 191.6 | 78.6 |
| Docker HTTP hit | 171.7 ± 19.7 | 5.894 | 4.760 | 10.188 | 14.047 | 47.7 | 63.7 |
| Native HTTP miss | 610.5 ± 29.6 | 1.641 | 1.593 | 2.106 | 2.704 | 177.5 | 79.3 |
| Docker HTTP miss | 147.3 ± 3.4 | 6.791 | 6.649 | 9.114 | 12.493 | 70.2 | 60.6 |

## 11.7 Upload bursts

| Pipeline / offered | HTTP ms ± SD | READY ms ± SD | Wait ms | Videos/min | 503s | CPU % | RSS MiB |
|---|---|---|---|---|---|---|---|
| Sync / 4 | 1,290.86 ± 72.87 | 1,279.65 ± 66.42 | 432.75 ± 35.09 | 140.77 ± 7.34 | 0/20 | 391.3 ± 25.7 | 83.6 ± 10.3 |
| Async / 4 | 13.12 ± 1.20 | 1,347.79 ± 181.34 | 442.81 ± 47.89 | 132.94 ± 17.42 | 0/20 | 374.3 ± 45.5 | 82.8 ± 19.6 |
| Sync / 9 | 1,293.39 ± 38.93 | 1,283.71 ± 38.77 | 433.25 ± 19.08 | 139.63 ± 2.88 | 25/45 | 390.9 ± 13.4 | 91.6 ± 6.4 |
| Async / 9 | 20.06 ± 6.88 | 1,274.76 ± 62.00 | 423.36 ± 28.60 | 140.08 ± 5.77 | 25/45 | 393.9 ± 16.0 | 87.2 ± 13.1 |
