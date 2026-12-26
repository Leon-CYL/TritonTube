"""Run from benchmarks/stage11. Uses a disposable copy of Stage 10."""

import contextlib
import os
import pathlib
import shutil
import subprocess as sp
import sys
import tempfile
import time

P = pathlib.Path
os.environ["LC_ALL"] = "C"
here = P.cwd()
out = P(sys.argv[1]).resolve()
sweep_only = sys.argv[2:] == ["--sweep-only"]
if not sweep_only:
    out.mkdir()  # never replace previous results


def run(*a, **k):
    sp.run(a, check=True, **k)


def patch(file, old, new):
    p = P("internal/" + file + ".go")
    s = p.read_text()
    assert s.count(old) == 1, old
    p.write_text(s.replace(old, new))


@contextlib.contextmanager
def service(*args):
    p = sp.Popen(args, stdout=sp.DEVNULL, stderr=sp.DEVNULL)
    try:
        time.sleep(1)
        assert p.poll() is None, args
        yield p
    finally:
        p.terminate()
        p.wait()


def redis_pair(stack):
    native = stack.enter_context(
        service(
            os.getenv("REDIS_SERVER", "redis-server"),
            "--port",
            "16381",
            "--bind",
            "127.0.0.1",
            "--save",
            "",
            "--appendonly",
            "no",
        )
    )
    name = "tt11-" + str(os.getpid())
    run(
        "docker",
        "run",
        "--rm",
        "-d",
        "--name",
        name,
        "-p",
        "127.0.0.1:16382:6379",
        "redis@sha256:7c001f908c1ff6b7cb87fabf75dce17abea4de0f4a4a1e26d94a43a7c2a4ddb2",
        "redis-server",
        "--save",
        "",
        "--appendonly",
        "no",
    )
    stack.callback(run, "docker", "stop", name)
    time.sleep(2)
    return native


with tempfile.TemporaryDirectory() as tmp, contextlib.ExitStack() as stack:
    os.chdir(tmp)
    data = sp.check_output(
        [
            "git",
            "-C",
            here.parents[1],
            "archive",
            "d0f2b718f8dfeef50a2779ce957b6653f70824c6",
            "internal",
            "go.mod",
            "go.sum",
        ]
    )
    run("tar", "xf", "-", input=data)
    if sweep_only:
        shutil.copy(here / "sweep.go.txt", "sweep.go")
        run("go", "build", "-o", "sweep", "sweep.go")
        redis_pair(stack)
        with (out / "sweep.jsonl").open("x") as f:
            run("./sweep", stdout=f)
        sys.exit(0)
    metrics = P("internal/web/metrics.go")
    metrics.write_text(
        metrics.read_text().replace("tritontube_storage_", "bench_web_storage_")
    )
    patch("web/ring", "const replicationFactor = 3", "var replicationFactor = 3")
    patch(
        "web/connection",
        "ns.connections[addr] = conn",
        "if !fresh {ns.connections[addr] = conn}",
    )
    patch(
        "web/connection",
        "if conn, exists := ns.connections[addr]; exists {",
        "if conn, exists := ns.connections[addr]; exists && !fresh {",
    )
    patch(
        "web/nw",
        "return client, func() error { return nil }, nil",
        "if fresh {return client,conn.Close,nil};return client, func() error { return nil }, nil",
    )
    patch(
        "storage/checksum",
        "return atomicWriteFile(filePath, encodeStoredFile(data))",
        "if Plain{return atomicWriteFile(filePath,data)};return atomicWriteFile(filePath, encodeStoredFile(data))",
    )
    patch(
        "storage/checksum",
        "func readChecksummedFile",
        "var Plain bool\nfunc readChecksummedFile",
    )
    patch(
        "storage/checksum",
        "return decodeStoredFile(encoded)",
        "if Plain{return encoded,nil};return decodeStoredFile(encoded)",
    )
    patch(
        "web/jobs",
        "transcodeQueueWait.Observe",
        "waits.Store(job.videoID,wait); transcodeQueueWait.Observe",
    )
    patch(
        "web/jobs",
        "completed = true",
        "finished.Store(job.videoID,time.Now()); completed = true",
    )
    patch(
        "web/server",
        "if !s.jobQueue.submit(job) {",
        """if syncMode {
        submitted=true
        s.jobQueue.release()
        slots<-struct{}{}
        waits.Store(job.videoID,time.Since(job.queuedAt))
        err:=s.processTranscodeJob(r.Context(),job)
        <-slots
        if err!=nil {http.Error(w,err.Error(),500)}
        return
    }
    if !s.jobQueue.submit(job) {""",
    )
    shutil.copy(here / "suite.go.txt", "internal/web/stage11_test.go")
    run("go", "test", "-c", "-o", "suite", "./internal/web")
    run(
        "ffmpeg",
        "-loglevel",
        "error",
        "-ss",
        "60",
        "-i",
        here / "../../data/Lec01-Part1.mp4",
        "-t",
        "8",
        "-c",
        "copy",
        "clip.mp4",
    )
    run(
        "sh",
        "-c",
        './suite -test.run "^$" -test.bench BenchmarkStageCRC -test.count 5 -test.benchtime 200ms > "$1"',
        "sh",
        out / "micro.txt",
    )
    loop = "http://127.0.0.1:"
    etcd = stack.enter_context(
        service(
            "etcd",
            "--listen-client-urls",
            loop + "18379",
            "--advertise-client-urls",
            loop + "18379",
            "--listen-peer-urls",
            loop + "18380",
            "--initial-advertise-peer-urls",
            loop + "18380",
            "--initial-cluster",
            "default=" + loop + "18380",
        )
    )
    native = redis_pair(stack)
    for i in range(6):
        print("round", i, flush=True)
        assert etcd.poll() is None and native.poll() is None
        run(
            "./suite",
            "-test.run",
            "^TestStage11$",
            "-test.timeout",
            "8m",
            env=dict(
                os.environ,
                ROUND=str(i),
                RESULT=str(out / f"{i}.jsonl"),
                CLIP=tmp + "/clip.mp4",
            ),
        )
