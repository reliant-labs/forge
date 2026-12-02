"""reliant_forge.train with torch: a two-process gloo world saving one fenced,
sharded checkpoint, and the torch state helpers. Skipped without torch."""

from __future__ import annotations

import json
import os
import socket

import pytest

torch = pytest.importorskip("torch")
dist = pytest.importorskip("torch.distributed")


def _free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def _worker(rank: int, world: int, port: int, root: str, out: str) -> None:
    os.environ.update(
        {"MASTER_ADDR": "127.0.0.1", "MASTER_PORT": str(port), "RANK": str(rank), "WORLD_SIZE": str(world),
         "FORGE_RUN": "gloo-run", "FORGE_RESTART_ATTEMPT": "0"}
    )
    from reliant_forge import train
    from reliant_forge.train import torch as rt

    from .train_helpers import Telemetry

    tel = Telemetry()
    run = tel.init(run_id=None, checkpoint_root=root)
    run.init_process_group(backend="gloo")
    model = torch.nn.Linear(2, 1)
    with run.step(1):
        t = torch.ones(1) * (rank + 1)
        dist.all_reduce(t)
    res = run.checkpoints.save(1, rt.state(model, step=1))
    model2 = torch.nn.Linear(2, 1)
    start = rt.resume(run, model2)
    assert torch.equal(model.weight, model2.weight)
    (init_span,) = tel.ended("ml.attempt.init")
    with open(os.path.join(out, f"rank-{rank}.json"), "w") as f:
        json.dump({"published": res.published, "start": start, "sum": t.item(),
                   "backend": init_span.attributes["ml.attempt.init.backend"],
                   "rank_attr": init_span.attributes["ml.rank"]}, f)
    dist.destroy_process_group()
    del train


def test_two_process_gloo_checkpoint(tmp_path):
    import torch.multiprocessing as mp

    root, out = tmp_path / "ckpt", tmp_path / "out"
    out.mkdir()
    mp.spawn(_worker, args=(2, _free_port(), str(root), str(out)), nprocs=2, join=True)
    r0 = json.loads((out / "rank-0.json").read_text())
    r1 = json.loads((out / "rank-1.json").read_text())
    assert r0["published"] is True and r1["published"] is True  # rank 0 broadcasts the outcome
    assert r0["start"] == r1["start"] == 2
    assert r0["sum"] == r1["sum"] == 3.0
    assert r0["backend"] == "gloo" and r1["rank_attr"] == 1
    manifest = json.loads((root / "attempt-1" / "step-1" / "manifest.json").read_text())
    assert [s["rank"] for s in manifest["shards"]] == [0, 1]
    assert all(s["format"] == "torch" for s in manifest["shards"])
