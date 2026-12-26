# Local deployment checks

From the repository root, with Docker Compose on Linux containers, cgroup v2, Go, Python 3, curl and the original lecture file, run the following commands. Use a fresh output directory.

```sh
docker build -t tt11-check:web -f Dockerfile.web .
docker build -t tt11-check:storage -f Dockerfile.storage .
python3 -B benchmarks/deployment/run.py /tmp/tt-replay
python3 benchmarks/deployment/summarize.py /tmp/tt-replay
go test -count=1 -v ./internal/web -run '^TestRepeatedReadsAfterRPCStall$'
```

The runner creates a unique project with temporary named volumes. It uses loopback port 18827 for upload and metrics. The benchmark client runs inside the same Docker network as the web server. The web service is recreated between cases. Only the temporary project is torn down. The captured stack JSON reflects the last case and includes the trial project name. Use the runner to create a new project.

To verify the recorded results without starting Docker, run
`python3 benchmarks/deployment/summarize.py benchmarks/deployment/tt11local`.
Each JSON line contains one round and cache mode. Negative request durations indicate a failed HTTP request or payload mismatch. The upload recording includes cgroup counters before submission and after READY. See [the report](../../stat.md) for interpretation.
