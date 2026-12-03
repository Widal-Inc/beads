#!/usr/bin/env python3
"""bench-listing-replay: compare two bd binaries on a synthetic store.

The tool builds a synthetic bd store with the shape of a small Gas City
deployment, then replays the mix of bd calls that was sampled on that
deployment. It answers three questions about a change to how bd runs its
listings:

  compare  do the same listings print the same bytes with both binaries?
  timing   what does each listing cost (wall time, bd CPU, Dolt CPU)?
  replay   how much CPU does Dolt use over a timed replay of the mix?

Every number it prints comes from a synthetic store. README.md in this
directory says which counts were measured and which are assumptions.

It needs only the Python standard library, two bd binaries and a dolt binary.
It never uses the caller's bd workspace: each bd it starts gets a scrubbed
environment, an explicit BEADS_DIR inside the work directory, and a working
directory outside every git repository.
"""

from __future__ import annotations

import argparse
import dataclasses
import datetime as dt
import hashlib
import json
import os
import random
import shutil
import signal
import socket
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import uuid

# --------------------------------------------------------------------------
# The store's shape
# --------------------------------------------------------------------------

SEED = 551

# Counts measured on the deployment the call mix was sampled on.
MEASURED = {
    "wisps": 8325,
    "closed_tracking_previous_day": 2324,
    "closed_tracking_sample_day": 4934,
    "wisp_labels": 25456,
    "tickets": 270,
    "orders": 21,
    # The size of one listing of every closed bead, used only to size the text.
    "closed_listing_bytes": 8_600_000,
}

# Everything the measurement does not give. These are assumptions: a store of
# "a few thousand beads", most of them closed, with little open work.
ASSUMED = {
    "issues": 3000,
    "open_tickets": 70,
    "ticket_steps": 2160,
    "workflow_roots": 150,
    "open_workflow_roots": 30,
    "durable_steps_per_root": 2,
    "wisp_steps_per_root": 4,
    "standalone": 120,
    "open_standalone": 40,
    "open_tracking": 21,
    "mail": 300,
    "open_mail": 60,
    "misc_wisps": 146,
    "open_misc_wisps": 9,
}

# The instant the deployment was measured (UTC). Every timestamp in the store
# is relative to it, so two builds of the store hold the same rows.
T0 = dt.datetime(2026, 11, 30, 17, 0, 0)

# One multiplier on the length of generated descriptions and notes. It is set
# so that a listing of every closed bead of the 1x store is about as large as
# the measured one (MEASURED["closed_listing_bytes"]): at 1.0 that listing was
# 10.5 MB, of which 2.9 MB was this text.
TEXT_SCALE = 0.35

PREFIX = "syn"
DATABASE = "syn"
TRACKER_URL = "https://tracker.example/issue/SYN-%d"

ORDER_NAMES = [
    "nudge-relay", "wisp-gc", "session-sweep", "mail-digest", "pool-scale",
    "health-probe", "ledger-compact", "route-audit", "convoy-check",
    "tracker-sync", "stale-claims", "dep-audit", "gate-release", "log-rotate",
    "cost-report", "queue-depth", "idle-reap", "branch-prune", "event-trim",
    "doctor-run", "backup-verify",
]
AGENTS = ["alpha/worker-%d" % i for i in range(1, 9)] + [
    "alpha/refinery", "alpha/witness", "city/mayor", "city/deacon"]
ISSUE_LABELS = ["needs-review", "backend", "frontend", "infra", "docs", "flaky"]
WORDS = (
    "queue retry timeout handler worker session parser index cache batch "
    "token route schema merge branch review check deploy config module "
    "client server ledger probe sample buffer cursor window shard replica "
    "snapshot rollback gateway adapter").split()

BEAD_COLS = [
    "id", "content_hash", "title", "description", "design",
    "acceptance_criteria", "notes", "status", "priority", "issue_type",
    "assignee", "created_at", "created_by", "owner", "updated_at",
    "closed_at", "external_ref", "ephemeral", "metadata", "close_reason",
    "no_history", "is_blocked", "row_lock",
]
DEP_COLS = [
    "id", "issue_id", "type", "created_at", "created_by", "metadata",
    "thread_id", "depends_on_issue_id", "depends_on_wisp_id",
    "depends_on_external",
]
COMMENT_COLS = ["id", "issue_id", "author", "text", "created_at"]

# The tables the listings read. The store's event tables are left empty: no
# listing reads them.
DATA_TABLES = [
    ("issues", BEAD_COLS), ("wisps", BEAD_COLS),
    ("labels", ["issue_id", "label"]), ("wisp_labels", ["issue_id", "label"]),
    ("dependencies", DEP_COLS), ("wisp_dependencies", DEP_COLS),
    ("comments", COMMENT_COLS), ("wisp_comments", COMMENT_COLS),
    ("child_counters", ["parent_id", "last_child"]),
]

ID_ALPHABET = "0123456789abcdefghijklmnopqrstuvwxyz"


class Block:
    """One generated block of rows: block 0 is the store as measured, and each
    later block is one more copy of its closed beads, older."""

    def __init__(self, index: int):
        self.index = index
        self.rows = {name: [] for name, _ in DATA_TABLES}
        # Ids the call mix refers to; only block 0 fills them.
        self.tickets: list[str] = []
        self.roots: list[str] = []
        self.show_ids: list[str] = []

    def bead(self, table: str, **fields) -> dict:
        row = {
            "content_hash": hashlib.sha256(fields["id"].encode()).hexdigest(),
            "description": "", "design": "", "acceptance_criteria": "",
            "notes": "", "priority": 2, "issue_type": "task",
            "assignee": None, "created_by": "syn-controller", "owner": "",
            "closed_at": None, "external_ref": None, "ephemeral": 0,
            "metadata": {}, "close_reason": "", "no_history": 0,
            "is_blocked": 0,
        }
        row.update(fields)
        if "updated_at" not in row:
            row["updated_at"] = row["closed_at"] or row["created_at"]
        self.rows[table].append(row)
        return row

    def count(self, table: str, status: str | None = None) -> int:
        rows = self.rows[table]
        if status is None:
            return len(rows)
        return sum(1 for r in rows if r["status"] == status)


class Gen:
    """Deterministic generator state shared by the blocks of one store."""

    def __init__(self):
        self.used: set[str] = set()

    def new_id(self, rng: random.Random, wisp: bool) -> str:
        while True:
            body = "".join(rng.choice(ID_ALPHABET) for _ in range(6 if wisp else 5))
            ident = "%s-wisp-%s" % (PREFIX, body) if wisp else "%s-%s" % (PREFIX, body)
            if ident not in self.used:
                self.used.add(ident)
                return ident


def filler(rng: random.Random, nchars: float) -> str:
    """Made-up prose of about nchars characters, in short paragraphs."""
    nchars = int(nchars * TEXT_SCALE)
    if nchars <= 0:
        return ""
    paragraphs, sentences, size = [], [], 0
    while size < nchars:
        words = [rng.choice(WORDS) for _ in range(rng.randint(6, 14))]
        sentence = " ".join(words).capitalize() + "."
        sentences.append(sentence)
        size += len(sentence) + 1
        if len(sentences) == 5:
            paragraphs.append(" ".join(sentences))
            sentences = []
    if sentences:
        paragraphs.append(" ".join(sentences))
    return "\n\n".join(paragraphs)


def stamp(when: dt.datetime) -> str:
    return when.strftime("%Y-%m-%d %H:%M:%S")


def new_uuid(rng: random.Random) -> str:
    return str(uuid.UUID(int=rng.getrandbits(128), version=4))


def row_lock(rng: random.Random) -> int:
    return rng.randint(-(2 ** 62), 2 ** 62)


def split_total(rng: random.Random, parts: int, total: int, choices: list[int]) -> list[int]:
    """parts sizes drawn from choices, then nudged until they sum to total."""
    sizes = [rng.choice(choices) for _ in range(parts)]
    low, high = min(choices), max(choices)
    while sum(sizes) != total:
        i = rng.randrange(parts)
        if sum(sizes) < total and sizes[i] < high:
            sizes[i] += 1
        elif sum(sizes) > total and sizes[i] > low:
            sizes[i] -= 1
    return sizes


def add_dep(block: Block, rng: random.Random, table: str, issue_id: str, kind: str,
            when: dt.datetime, issue_target: str | None = None, wisp_target: str | None = None):
    block.rows[table].append({
        "id": new_uuid(rng), "issue_id": issue_id, "type": kind,
        "created_at": stamp(when), "created_by": "syn-controller",
        "metadata": {}, "thread_id": "",
        "depends_on_issue_id": issue_target, "depends_on_wisp_id": wisp_target,
        "depends_on_external": None,
    })


def add_ticket(gen: Gen, block: Block, rng: random.Random, number: int, steps: int,
               is_open: bool, newest: dt.datetime, span_days: int) -> None:
    """One ticket epic and its step beads. A closed ticket's steps are all
    closed; an open ticket's are mostly closed, with the rest open, in
    progress or waiting on the step before them."""
    created = newest - dt.timedelta(seconds=rng.randint(3600, span_days * 86400))
    ticket_id = gen.new_id(rng, wisp=False)
    closed_at = None if is_open else created + dt.timedelta(seconds=rng.randint(7200, 20 * 86400))
    block.bead(
        "issues", id=ticket_id, title="SYN-%d: example outcome %d" % (number, number),
        description=filler(rng, rng.randint(500, 900)), issue_type="epic",
        priority=rng.choice([1, 1, 2, 2, 3]), status="open" if is_open else "closed",
        created_at=stamp(created), closed_at=stamp(closed_at) if closed_at else None,
        close_reason="" if is_open else "Completed",
        external_ref=TRACKER_URL % number, row_lock=row_lock(rng))
    block.tickets.append(ticket_id)
    block.rows["child_counters"].append({"parent_id": ticket_id, "last_child": steps})
    previous = None
    for k in range(1, steps + 1):
        step_id = "%s.%d" % (ticket_id, k)
        gen.used.add(step_id)
        step_created = created + dt.timedelta(seconds=60 * k + rng.randint(0, 50))
        if is_open:
            status = rng.choices(["closed", "open", "in_progress"], [70, 24, 6])[0]
        else:
            status = "closed"
        step_closed = None
        if status == "closed":
            step_closed = step_created + dt.timedelta(seconds=rng.randint(1800, 5 * 86400))
            if closed_at and step_closed > closed_at:
                step_closed = closed_at
        metadata = {}
        if rng.random() < 0.6:
            metadata = {
                "gc.routed_to": "alpha/worker-pool",
                "work_ref": "work/%s" % step_id,
                "target": "main",
            }
        block.bead(
            "issues", id=step_id, title="step %d of SYN-%d" % (k, number),
            description=filler(rng, rng.randint(400, 1400)),
            notes=filler(rng, rng.randint(0, 400)) if status == "closed" else "",
            issue_type=rng.choice(["task", "task", "task", "bug"]),
            priority=rng.choice([1, 2, 2, 2, 3]), status=status,
            assignee=rng.choice(AGENTS) if status != "open" else None,
            created_at=stamp(step_created),
            closed_at=stamp(step_closed) if step_closed else None,
            close_reason=rng.choice(["Completed", "merged", "done"]) if step_closed else "",
            metadata=metadata, row_lock=row_lock(rng))
        add_dep(block, rng, "dependencies", step_id, "parent-child", step_created,
                issue_target=ticket_id)
        if previous and rng.random() < 0.3:
            add_dep(block, rng, "dependencies", step_id, "blocks", step_created,
                    issue_target=previous)
        for label in rng.sample(ISSUE_LABELS, rng.choice([0, 0, 1, 1, 2])):
            block.rows["labels"].append({"issue_id": step_id, "label": label})
        if rng.random() < 0.35:
            for c in range(rng.choice([1, 1, 2])):
                block.rows["comments"].append({
                    "id": new_uuid(rng), "issue_id": step_id, "author": rng.choice(AGENTS),
                    "text": filler(rng, rng.randint(80, 300)),
                    "created_at": stamp(step_created + dt.timedelta(seconds=600 * (c + 1))),
                })
        previous = step_id


def add_workflow(gen: Gen, block: Block, rng: random.Random, is_open: bool,
                 newest: dt.datetime, span_days: int) -> list[dict]:
    """One workflow root with its durable steps (issues) and its ephemeral
    steps (wisps). Every step names the root in metadata.gc.root_bead_id and
    is its child. Returns the wisp steps."""
    created = newest - dt.timedelta(seconds=rng.randint(600, span_days * 86400))
    root_id = gen.new_id(rng, wisp=False)
    root_closed = None if is_open else created + dt.timedelta(seconds=rng.randint(900, 86400))
    block.bead(
        "issues", id=root_id, title="workflow: example-work",
        description=filler(rng, 200), status="in_progress" if is_open else "closed",
        assignee=rng.choice(AGENTS), created_at=stamp(created),
        closed_at=stamp(root_closed) if root_closed else None,
        close_reason="" if is_open else "Completed",
        metadata={"gc.formula": "example-work", "gc.kind": "workflow"},
        row_lock=row_lock(rng))
    block.roots.append(root_id)

    def step_metadata(n: int) -> dict:
        return {"gc.kind": "step", "gc.root_bead_id": root_id,
                "gc.step_ref": "example-work.step-%d" % n}

    previous = None
    for n in range(1, ASSUMED["durable_steps_per_root"] + 1):
        step_id = gen.new_id(rng, wisp=False)
        step_created = created + dt.timedelta(seconds=n)
        status = "closed" if (not is_open or n == 1) else "open"
        step_closed = None
        if status == "closed":
            step_closed = root_closed or step_created + dt.timedelta(seconds=300)
        block.bead(
            "issues", id=step_id, title="example-work step %d" % n,
            description=filler(rng, 300), status=status,
            assignee=rng.choice(AGENTS), created_at=stamp(step_created),
            closed_at=stamp(step_closed) if step_closed else None,
            close_reason="Completed" if step_closed else "",
            metadata=step_metadata(n), row_lock=row_lock(rng))
        add_dep(block, rng, "dependencies", step_id, "parent-child", step_created,
                issue_target=root_id)
        if previous:
            add_dep(block, rng, "dependencies", step_id, "blocks", step_created,
                    issue_target=previous)
        previous = step_id

    wisp_steps = []
    previous = None
    for n in range(1, ASSUMED["wisp_steps_per_root"] + 1):
        step_id = gen.new_id(rng, wisp=True)
        step_created = created + dt.timedelta(seconds=10 + n)
        if is_open:
            status = ["closed", "in_progress", "open", "open"][n - 1]
        else:
            status = "closed"
        step_closed = None
        if status == "closed":
            step_closed = root_closed or step_created + dt.timedelta(seconds=120)
        row = block.bead(
            "wisps", id=step_id, title="example-work wisp step %d" % n,
            description=filler(rng, 150), status=status, ephemeral=1,
            assignee=rng.choice(AGENTS) if status != "open" else None,
            created_at=stamp(step_created),
            closed_at=stamp(step_closed) if step_closed else None,
            close_reason="Closed" if step_closed else "",
            metadata=step_metadata(10 + n), row_lock=row_lock(rng))
        add_dep(block, rng, "wisp_dependencies", step_id, "parent-child", step_created,
                issue_target=root_id)
        if previous:
            add_dep(block, rng, "wisp_dependencies", step_id, "blocks", step_created,
                    wisp_target=previous)
        previous = step_id
        wisp_steps.append(row)
    return wisp_steps


def add_standalone(gen: Gen, block: Block, rng: random.Random, is_open: bool,
                   newest: dt.datetime, span_days: int) -> None:
    created = newest - dt.timedelta(seconds=rng.randint(600, span_days * 86400))
    closed_at = None if is_open else created + dt.timedelta(seconds=rng.randint(1800, 86400))
    block.bead(
        "issues", id=gen.new_id(rng, wisp=False), title="standalone work item",
        description=filler(rng, rng.randint(300, 900)),
        issue_type=rng.choice(["task", "bug", "chore"]),
        status="open" if is_open else "closed", created_at=stamp(created),
        closed_at=stamp(closed_at) if closed_at else None,
        close_reason="" if is_open else "done",
        metadata={"gc.routed_to": "alpha/worker-pool"} if is_open else {},
        row_lock=row_lock(rng))


def add_tracking(gen: Gen, block: Block, rng: random.Random, name: str,
                 closed_at: dt.datetime | None, created: dt.datetime) -> dict:
    """One record an order keeps of a run: a no-history wisp-table row with
    the labels Gas City gives it. An open one marks a run in flight."""
    wisp_id = gen.new_id(rng, wisp=True)
    row = block.bead(
        "wisps", id=wisp_id, title="order:%s" % name,
        status="closed" if closed_at else "open", no_history=1,
        created_at=stamp(created),
        closed_at=stamp(closed_at) if closed_at else None,
        close_reason="Closed" if closed_at else "",
        metadata={"close_reason": "done"} if closed_at else {},
        row_lock=row_lock(rng))
    labels = ["order-run:%s" % name, "order-tracking"]
    if closed_at:
        labels.append(rng.choices(["exec", "wisp", "exec-failed"], [70, 25, 5])[0])
    for label in labels:
        block.rows["wisp_labels"].append({"issue_id": wisp_id, "label": label})
    return row


def add_mail(gen: Gen, block: Block, rng: random.Random, is_open: bool,
             newest: dt.datetime, span_days: int) -> dict:
    created = newest - dt.timedelta(seconds=rng.randint(60, span_days * 86400))
    closed_at = None if is_open else created + dt.timedelta(seconds=rng.randint(30, 7200))
    to = rng.choice(AGENTS)
    return block.bead(
        "wisps", id=gen.new_id(rng, wisp=True), title="message for %s" % to,
        description=filler(rng, rng.randint(200, 600)),
        status="open" if is_open else "closed", ephemeral=1, assignee=to,
        created_at=stamp(created),
        closed_at=stamp(closed_at) if closed_at else None,
        close_reason="" if is_open else "Closed",
        metadata={"from": rng.choice(AGENTS), "gc.kind": "mail"},
        row_lock=row_lock(rng))


def add_misc(gen: Gen, block: Block, rng: random.Random, is_open: bool,
             newest: dt.datetime, span_days: int) -> dict:
    created = newest - dt.timedelta(seconds=rng.randint(60, span_days * 86400))
    closed_at = None if is_open else created + dt.timedelta(seconds=rng.randint(30, 3600))
    return block.bead(
        "wisps", id=gen.new_id(rng, wisp=True), title="runtime note",
        description=filler(rng, rng.randint(50, 250)),
        status="open" if is_open else "closed", ephemeral=1,
        created_at=stamp(created),
        closed_at=stamp(closed_at) if closed_at else None,
        close_reason="" if is_open else "Closed",
        metadata={"gc.kind": "note"}, row_lock=row_lock(rng))


def label_other_wisps(block: Block, rng: random.Random, rows: list[dict], extra: int) -> None:
    """Three labels on each wisp that is not an order's record, and one more
    on the first `extra` of them."""
    for i, row in enumerate(rows):
        kind = row["metadata"].get("gc.kind", "note")
        labels = ["gc:%s" % kind, "rig:alpha", "lane:%d" % rng.randint(1, 6)]
        if i < extra:
            labels.append("seen")
        for label in labels:
            block.rows["wisp_labels"].append({"issue_id": row["id"], "label": label})


def order_weights() -> list[int]:
    # A few orders run far more often than the rest.
    return [40, 12, 8, 6, 5, 4, 3, 3, 3, 2, 2, 2, 2, 2, 1, 1, 1, 1, 1, 1, 1]


def generate_today(gen: Gen) -> Block:
    """Block 0: the store as it was measured."""
    rng = random.Random("%d/0" % SEED)
    block = Block(0)
    a = ASSUMED

    # Issues: ticket epics and their steps.
    sizes = split_total(rng, MEASURED["tickets"], a["ticket_steps"],
                        [2, 3, 4, 5, 6, 8, 8, 10, 12, 16, 20])
    open_tickets = set(rng.sample(range(MEASURED["tickets"]), a["open_tickets"]))
    for i in range(MEASURED["tickets"]):
        add_ticket(gen, block, rng, i + 1, sizes[i], i in open_tickets, T0, 60)

    # Issues and wisps: workflows.
    other_wisps: list[dict] = []
    for i in range(a["workflow_roots"]):
        other_wisps += add_workflow(gen, block, rng, i < a["open_workflow_roots"], T0, 14)

    # Issues: standalone work.
    for i in range(a["standalone"]):
        add_standalone(gen, block, rng, i < a["open_standalone"], T0, 60)

    # Wisps: the records orders keep of their runs, closed over two days.
    day = dt.datetime(T0.year, T0.month, T0.day)
    weights = order_weights()
    for _ in range(MEASURED["closed_tracking_previous_day"]):
        closed = day - dt.timedelta(seconds=rng.randint(1, 86400))
        add_tracking(gen, block, rng, rng.choices(ORDER_NAMES, weights)[0], closed,
                     closed - dt.timedelta(seconds=rng.randint(1, 40)))
    sample_day_seconds = int((T0 - day).total_seconds())
    for _ in range(MEASURED["closed_tracking_sample_day"]):
        closed = day + dt.timedelta(seconds=rng.randint(0, sample_day_seconds))
        add_tracking(gen, block, rng, rng.choices(ORDER_NAMES, weights)[0], closed,
                     closed - dt.timedelta(seconds=rng.randint(1, 40)))
    for i in range(a["open_tracking"]):
        add_tracking(gen, block, rng, ORDER_NAMES[i % len(ORDER_NAMES)], None,
                     T0 - dt.timedelta(seconds=rng.randint(1, 30)))

    # Wisps: mail and other runtime rows.
    for i in range(a["mail"]):
        other_wisps.append(add_mail(gen, block, rng, i < a["open_mail"], T0, 3))
    for i in range(a["misc_wisps"]):
        other_wisps.append(add_misc(gen, block, rng, i < a["open_misc_wisps"], T0, 3))

    tracking_labels = len(block.rows["wisp_labels"])
    extra = MEASURED["wisp_labels"] - tracking_labels - 3 * len(other_wisps)
    label_other_wisps(block, rng, other_wisps, extra)

    # The beads `bd show` is replayed on: work that is not closed first.
    by_state = sorted(block.rows["issues"], key=lambda r: (r["status"] == "closed", r["id"]))
    block.show_ids = [r["id"] for r in by_state[:323]]
    return block


def generate_history(gen: Gen, today: Block, index: int) -> Block:
    """Block `index` (1 or more): as many closed beads again as block 0 holds,
    older, under tickets and workflows of their own. Nothing in it is a child
    of a bead of block 0, so the listings the mix asks for return the same
    rows however many of these blocks the store holds."""
    rng = random.Random("%d/%d" % (SEED, index))
    block = Block(index)
    a = ASSUMED
    closed_tickets = MEASURED["tickets"] - a["open_tickets"]
    closed_roots = a["workflow_roots"] - a["open_workflow_roots"]
    closed_standalone = a["standalone"] - a["open_standalone"]
    durable = closed_roots * a["durable_steps_per_root"]
    closed_steps = today.count("issues", "closed") - closed_tickets - closed_roots \
        - durable - closed_standalone
    newest = T0 - dt.timedelta(days=60 * index)

    sizes = split_total(rng, closed_tickets, closed_steps, list(range(2, 31)))
    for i in range(closed_tickets):
        add_ticket(gen, block, rng, 100000 * index + i + 1, sizes[i], False, newest, 60)
    other_wisps: list[dict] = []
    for _ in range(closed_roots):
        other_wisps += add_workflow(gen, block, rng, False, newest, 14)
    for _ in range(closed_standalone):
        add_standalone(gen, block, rng, False, newest, 60)

    day = dt.datetime(T0.year, T0.month, T0.day) - dt.timedelta(days=2 * index)
    weights = order_weights()
    tracking = MEASURED["closed_tracking_previous_day"] + MEASURED["closed_tracking_sample_day"]
    for _ in range(tracking):
        closed = day - dt.timedelta(seconds=rng.randint(1, 2 * 86400))
        add_tracking(gen, block, rng, rng.choices(ORDER_NAMES, weights)[0], closed,
                     closed - dt.timedelta(seconds=rng.randint(1, 40)))

    closed_other = today.count("wisps", "closed") - tracking
    wisp_day = T0 - dt.timedelta(days=3 * index)
    mail = closed_other - len(other_wisps) - (a["misc_wisps"] - a["open_misc_wisps"])
    for _ in range(mail):
        other_wisps.append(add_mail(gen, block, rng, False, wisp_day, 3))
    for _ in range(a["misc_wisps"] - a["open_misc_wisps"]):
        other_wisps.append(add_misc(gen, block, rng, False, wisp_day, 3))
    label_other_wisps(block, rng, other_wisps, len(other_wisps) * 2 // 5)
    return block


def generate(closed_scale: int) -> list[Block]:
    """The blocks of a store whose closed beads are closed_scale times those
    of the measured store. Block 0 is the same for every scale."""
    if closed_scale < 1:
        raise ValueError("closed scale must be 1 or more")
    gen = Gen()
    blocks = [generate_today(gen)]
    for index in range(1, closed_scale):
        blocks.append(generate_history(gen, blocks[0], index))
    return blocks


def shape(blocks: list[Block]) -> dict:
    """Row counts of a generated store, for the README and the reports."""
    out: dict = {}
    for name, _ in DATA_TABLES:
        out[name] = sum(len(b.rows[name]) for b in blocks)
    for table in ("issues", "wisps"):
        for status in ("open", "in_progress", "closed"):
            out["%s_%s" % (table, status)] = sum(b.count(table, status) for b in blocks)
    out["closed_order_tracking"] = sum(
        1 for b in blocks for r in b.rows["wisps"]
        if r["no_history"] == 1 and r["status"] == "closed")
    out["tickets"] = sum(1 for b in blocks for r in b.rows["issues"] if r["issue_type"] == "epic")
    return out


# --------------------------------------------------------------------------
# SQL
# --------------------------------------------------------------------------

def sql_value(value) -> str:
    if value is None:
        return "NULL"
    if isinstance(value, bool):
        return "1" if value else "0"
    if isinstance(value, int):
        return str(value)
    if isinstance(value, dict):
        value = json.dumps(value, sort_keys=True, separators=(",", ":"))
    return "'" + str(value).replace("\\", "\\\\").replace("'", "''").replace("\n", "\\n") + "'"


def write_sql(blocks: list[Block], out_dir: str, rows_per_statement: int = 250) -> list[str]:
    """One .sql file per table, in an order foreign keys allow."""
    os.makedirs(out_dir, exist_ok=True)
    paths = []
    for n, (table, cols) in enumerate(DATA_TABLES, start=1):
        rows = [r for b in blocks for r in b.rows[table]]
        if not rows:
            continue
        path = os.path.join(out_dir, "%02d-%s.sql" % (n, table))
        with open(path, "w", encoding="utf-8") as f:
            f.write("SET FOREIGN_KEY_CHECKS=0;\n")
            head = "INSERT INTO %s (%s) VALUES\n" % (table, ", ".join(cols))
            for start in range(0, len(rows), rows_per_statement):
                chunk = rows[start:start + rows_per_statement]
                f.write(head)
                f.write(",\n".join(
                    "(" + ", ".join(sql_value(r[c]) for c in cols) + ")" for r in chunk))
                f.write(";\n")
        paths.append(path)
    return paths


# --------------------------------------------------------------------------
# The call mix
# --------------------------------------------------------------------------

BLOCK_SECONDS = 300

LIST_TAIL = ["--include-infra", "--include-gates", "--include-templates", "--limit", "0"]

# Calls in one 5-minute block, by the caller that was seen making them. The
# per-caller totals are the measured ones; the split inside a caller is an
# assumption wherever the measurement names the commands but not their counts.
MIX = [
    # (class, caller, calls per block, parameter, argv)
    ("tracker.children", "tracker sync", 390, "ticket",
     ["--actor", "tracker-sync", "list", "--parent={id}", "--all", "--include-ephemeral",
      "--include-gates", "--include-infra", "--include-templates", "--limit", "0", "--json"]),
    ("supervisor.show", "supervisor", 323, "show", ["show", "--json", "{id}"]),
    ("supervisor.root.list", "supervisor", 108, "root",
     ["list", "--json", "--all"] + LIST_TAIL + ["--metadata-field", "gc.root_bead_id={id}"]),
    ("supervisor.root.query", "supervisor", 108, "root",
     ["query", "--json", 'ephemeral=true AND metadata.gc.root_bead_id="{id}"', "--all",
      "--limit", "0"]),
    ("supervisor.parent.list", "supervisor", 107, "root",
     ["list", "--json", "--all"] + LIST_TAIL + ["--parent", "{id}"]),
    ("supervisor.parent.query", "supervisor", 107, "root",
     ["query", "--json", "ephemeral=true AND parent={id}", "--all", "--limit", "0"]),
    ("supervisor.open.list", "supervisor", 92, None,
     ["list", "--json", "--status=open"] + LIST_TAIL),
    ("supervisor.open.query", "supervisor", 92, None,
     ["query", "--json", "ephemeral=true AND status=open", "--limit", "0"]),
    ("supervisor.in_progress.list", "supervisor", 92, None,
     ["list", "--json", "--status=in_progress"] + LIST_TAIL),
    ("supervisor.in_progress.query", "supervisor", 92, None,
     ["query", "--json", "ephemeral=true AND status=in_progress", "--limit", "0"]),
    ("supervisor.closed_tracking.list", "supervisor", 92, None,
     ["list", "--json", "--label=order-tracking", "--status=closed", "--all"] + LIST_TAIL),
    ("supervisor.closed_tracking.query", "supervisor", 91, None,
     ["query", "--json", "ephemeral=true AND label=order-tracking AND status=closed",
      "--all", "--limit", "0"]),
    ("dispatcher.ready", "control dispatchers", 262, None,
     ["ready", "--json", "--include-ephemeral", "--limit", "0"]),
    ("dispatcher.closed", "control dispatchers", 50, None,
     ["list", "--json", "--status=closed", "--all"] + LIST_TAIL),
    ("short.root.list", "short gc commands", 45, "root",
     ["list", "--json", "--all"] + LIST_TAIL + ["--metadata-field", "gc.root_bead_id={id}"]),
    ("short.root.query", "short gc commands", 45, "root",
     ["query", "--json", 'ephemeral=true AND metadata.gc.root_bead_id="{id}"', "--all",
      "--limit", "0"]),
    ("short.parent.list", "short gc commands", 45, "root",
     ["list", "--json", "--all"] + LIST_TAIL + ["--parent", "{id}"]),
    ("short.parent.query", "short gc commands", 45, "root",
     ["query", "--json", "ephemeral=true AND parent={id}", "--all", "--limit", "0"]),
]

# Commands outside the mix that `timing --probes` also times: bounded pages
# of two listings the mix runs unbounded. A bounded `bd ready` hydrates its
# page by ids. A `bd list` page is read ids first only while the page plus
# its has-more row fits in one batch of 200 ids, so `--limit 200` (201 ids)
# keeps the predicate form and `--limit 50` reads ids first.
PROBES = [
    ("probe.ready.limit200", ["ready", "--json", "--include-ephemeral", "--limit", "200"]),
    ("probe.closed.limit200",
     ["list", "--json", "--status=closed", "--all", "--include-infra", "--include-gates",
      "--include-templates", "--limit", "200"]),
    ("probe.closed.limit50",
     ["list", "--json", "--status=closed", "--all", "--include-infra", "--include-gates",
      "--include-templates", "--limit", "50"]),
]

# The measured calls per 5-minute block, by caller.
MEASURED_CALLERS = {
    "supervisor": 1304,
    "tracker sync": 390,
    "control dispatchers": 312,
    "short gc commands": 180,
}


@dataclasses.dataclass(frozen=True)
class Call:
    klass: str
    caller: str
    argv: tuple
    at: float = 0.0  # seconds from the start of the replay


def listing_class(klass: str) -> str:
    """The supervisor and the short gc commands make the same molecule
    lookups; reports show them as one listing."""
    for caller in ("supervisor.", "short."):
        for kind in ("root.list", "root.query", "parent.list", "parent.query"):
            if klass == caller + kind:
                return "molecule." + kind
    return klass


def pools(today: Block) -> dict:
    return {"ticket": today.tickets, "root": today.roots, "show": today.show_ids}


def schedule(today: Block, blocks: int) -> list[Call]:
    """The calls of `blocks` 5-minute blocks, in the order they are due. Each
    class is spread evenly over a block, and walks its ids in a fixed order."""
    ids = pools(today)
    calls = []
    for n, (klass, caller, per_block, param, argv) in enumerate(MIX):
        gap = BLOCK_SECONDS / per_block
        phase = (n + 1) / (len(MIX) + 1)
        for k in range(per_block * blocks):
            args = argv
            if param:
                ident = ids[param][k % len(ids[param])]
                args = [a.replace("{id}", ident) for a in argv]
            calls.append(Call(klass, caller, tuple(args), (k + phase) * gap))
    calls.sort(key=lambda c: (c.at, c.klass))
    return calls


def distinct_calls(today: Block) -> list[Call]:
    """Every different command line the mix can issue, once."""
    ids = pools(today)
    seen, out = set(), []
    for klass, caller, _, param, argv in MIX:
        for ident in (ids[param] if param else [None]):
            args = tuple(a.replace("{id}", ident) for a in argv) if ident else tuple(argv)
            if args not in seen:
                seen.add(args)
                out.append(Call(listing_class(klass), caller, args))
    return out


# --------------------------------------------------------------------------
# Processes: Dolt servers and bd calls
# --------------------------------------------------------------------------

REFUSED_PORTS = {3306, 3307}
CLK_TCK = os.sysconf("SC_CLK_TCK")


def fail(message: str) -> None:
    sys.stderr.write("bench-listing-replay: %s\n" % message)
    sys.exit(2)


# bd gives a query 10 seconds between two packets from the server, and after
# five such failures its circuit breaker fails every next call fast. On a busy
# host a query's wall time is several times its CPU time, so with that default
# most listings of the grown store time out and nothing is measured. This is
# bd's own override for an overloaded server. bd 1.3.4's CLI does not apply it
# when it opens a server-mode store, so on that release it changes nothing:
# there, build the two binaries with that default lifted (see README.md).
POOL_TIMEOUT = "30m"


def base_env(home: str) -> dict:
    """The whole environment of every process this tool starts. Nothing is
    inherited, so no BEADS_* or Dolt setting of the caller can leak in. The
    temporary directory is the work directory's own: bd keeps its circuit
    breaker's state under the temporary directory, in files other bd
    processes on the host would share."""
    tmp = os.path.join(os.path.dirname(home), "tmp")
    os.makedirs(tmp, exist_ok=True)
    return {"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": home, "TMPDIR": tmp,
            "TZ": "UTC", "NO_COLOR": "1", "LANG": "C.UTF-8"}


def bd_env(home: str, beads_dir: str, port: int) -> dict:
    """bd's environment. The server's address is given here and nowhere else:
    without it bd falls back to its default port, where a live Dolt may
    listen."""
    if port in REFUSED_PORTS:
        fail("port %d is refused: it is where a live Dolt usually listens" % port)
    env = base_env(home)
    env.update({
        "BEADS_DIR": beads_dir,
        "BEADS_DOLT_SERVER_HOST": "127.0.0.1",
        "BEADS_DOLT_SERVER_PORT": str(port),
        "BEADS_DOLT_AUTO_START": "0",
        "BEADS_DOLT_POOL_READ_TIMEOUT": POOL_TIMEOUT,
        "BEADS_DOLT_POOL_WRITE_TIMEOUT": POOL_TIMEOUT,
        "BD_NON_INTERACTIVE": "1",
        # bd's usage metrics are a network call per command.
        "BD_DISABLE_METRICS": "1",
        "DO_NOT_TRACK": "1",
    })
    return env


def inside_git_repo(path: str) -> bool:
    path = os.path.realpath(path)
    while True:
        if os.path.exists(os.path.join(path, ".git")):
            return True
        parent = os.path.dirname(path)
        if parent == path:
            return False
        path = parent


class Work:
    """The work directory: stores, a private HOME, and a directory outside
    every git repository to run bd and the dolt client from."""

    def __init__(self, root: str, dolt: str, neutral: str | None):
        self.root = os.path.realpath(root)
        self.dolt = os.path.realpath(dolt)
        self.home = os.path.join(self.root, "home")
        os.makedirs(self.home, exist_ok=True)
        self.neutral = neutral or tempfile.mkdtemp(prefix="bd-listing-replay-cwd-")
        os.makedirs(self.neutral, exist_ok=True)
        if inside_git_repo(self.neutral):
            fail("%s is inside a git repository; bd would resolve that repository's "
                 "workspace. Pass --neutral-cwd with a directory outside every repository."
                 % self.neutral)
        config = os.path.join(self.home, ".dolt", "config_global.json")
        if not os.path.exists(config):
            for key, value in (("user.name", "bench-listing-replay"),
                               ("user.email", "bench-listing-replay@example.invalid"),
                               ("metrics.disabled", "true")):
                subprocess.run([self.dolt, "config", "--global", "--add", key, value],
                               cwd=self.neutral, env=base_env(self.home), check=True,
                               stdout=subprocess.DEVNULL)

    def store_dir(self, name: str) -> str:
        return os.path.join(self.root, "stores", name)

    def beads_dir(self, name: str) -> str:
        return os.path.join(self.store_dir(name), "ws", ".beads")

    def out(self, name: str) -> str:
        path = os.path.join(self.root, "results")
        os.makedirs(path, exist_ok=True)
        return os.path.join(path, name)


def free_port(start: int) -> int:
    for port in range(start, start + 200):
        if port in REFUSED_PORTS:
            continue
        with socket.socket() as s:
            try:
                s.bind(("127.0.0.1", port))
                return port
            except OSError:
                continue
    fail("no free port from %d" % start)
    return 0


def listener_inode(port: int) -> str | None:
    """The inode of the socket that listens on `port`, from /proc/net/tcp."""
    want = "%04X" % port
    for path in ("/proc/net/tcp", "/proc/net/tcp6"):
        try:
            with open(path, encoding="ascii") as f:
                next(f)
                for line in f:
                    parts = line.split()
                    if parts[3] == "0A" and parts[1].rsplit(":", 1)[1] == want:
                        return parts[9]
        except (OSError, StopIteration):
            continue
    return None


def owns_listener(pid: int, port: int) -> bool:
    """Whether process `pid` holds the socket that listens on `port`. Another
    Dolt can take a port between the moment it was found free and the moment
    our server binds it; without this check the tool would then load rows
    into, or measure, that other server."""
    inode = listener_inode(port)
    if inode is None:
        return False
    fd_dir = "/proc/%d/fd" % pid
    try:
        names = os.listdir(fd_dir)
    except OSError:
        return False
    for name in names:
        try:
            if os.readlink(os.path.join(fd_dir, name)) == "socket:[%s]" % inode:
                return True
        except OSError:
            continue
    return False


class Server:
    """A dolt sql-server over one store, on a port of its own."""

    def __init__(self, work: Work, store: str, port: int):
        if port in REFUSED_PORTS:
            fail("port %d is refused: it is where a live Dolt usually listens" % port)
        self.work, self.store, self.port = work, store, port
        self.data_dir = os.path.join(work.store_dir(store), "dolt")
        os.makedirs(self.data_dir, exist_ok=True)
        self.proc: subprocess.Popen | None = None

    def start(self) -> "Server":
        log = open(os.path.join(self.work.store_dir(self.store), "dolt-server.log"), "ab")
        self.proc = subprocess.Popen(
            [self.work.dolt, "sql-server", "--host", "127.0.0.1", "--port", str(self.port),
             "--data-dir", "."],
            cwd=self.data_dir, env=base_env(self.work.home), stdin=subprocess.DEVNULL,
            stdout=log, stderr=log, start_new_session=True)
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                fail("dolt sql-server for %s exited; see dolt-server.log" % self.store)
            if owns_listener(self.proc.pid, self.port):
                break
            time.sleep(0.5)
        else:
            self.stop()
            fail("dolt sql-server for %s did not listen on %d" % (self.store, self.port))
        # bd's circuit breaker remembers, per port, that a server looked down.
        # What an earlier phase left for this port says nothing about this
        # server, and would fail this phase's first calls.
        breakers = os.path.join(base_env(self.work.home)["TMPDIR"], "beads-circuit")
        if os.path.isdir(breakers):
            for name in os.listdir(breakers):
                if "-%d-" % self.port in name:
                    os.remove(os.path.join(breakers, name))
        return self

    def env(self) -> dict:
        """The environment of a bd that talks to this server."""
        return bd_env(self.work.home, self.work.beads_dir(self.store), self.port)

    def forget_port(self) -> None:
        """Drop the port `bd init` wrote into the workspace file. bd warns
        about a port stored there, and a copy of the store runs on another
        port anyway: each bd is told its port in its environment."""
        path = os.path.join(self.work.beads_dir(self.store), "metadata.json")
        with open(path, encoding="utf-8") as f:
            meta = json.load(f)
        meta.pop("dolt_server_port", None)
        with open(path, "w", encoding="utf-8") as f:
            json.dump(meta, f, indent=2)
            f.write("\n")

    def stop(self) -> None:
        if self.proc and self.proc.poll() is None:
            self.proc.send_signal(signal.SIGTERM)
            try:
                self.proc.wait(timeout=120)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()
        self.proc = None

    def cpu_seconds(self) -> float:
        """CPU the server has used since it started (user plus system)."""
        with open("/proc/%d/stat" % self.proc.pid, encoding="ascii") as f:
            fields = f.read().rsplit(")", 1)[1].split()
        return (int(fields[11]) + int(fields[12])) / CLK_TCK

    def sql(self, query: str, stdin_path: str | None = None, database: str = DATABASE,
            timeout: int = 7200) -> str:
        argv = [self.work.dolt, "--host", "127.0.0.1", "--port", str(self.port), "--user",
                "root", "--password", "", "--no-tls"]
        if database:
            argv += ["--use-db", database]
        argv += ["sql"]
        stdin = subprocess.DEVNULL
        if stdin_path:
            stdin = open(stdin_path, "rb")
        else:
            argv += ["-r", "csv", "-q", query]
        try:
            done = subprocess.run(argv, cwd=self.work.neutral, env=base_env(self.work.home),
                                  stdin=stdin, capture_output=True, timeout=timeout)
        finally:
            if stdin_path:
                stdin.close()
        if done.returncode != 0:
            fail("dolt sql failed on %s: %s" % (
                self.store, done.stderr.decode(errors="replace")[-2000:]))
        return done.stdout.decode()

    def table_hashes(self) -> dict:
        """One hash per data table: equal hashes mean the rows did not change."""
        select = ", ".join("dolt_hashof_table('%s') AS %s" % (t, t) for t, _ in DATA_TABLES)
        lines = self.sql("SELECT %s" % select).strip().splitlines()
        return dict(zip(lines[0].split(","), lines[1].split(",")))

    def settle(self) -> None:
        """Wait until the server has finished collecting table statistics."""
        self.sql("CALL dolt_stats_wait()")


@dataclasses.dataclass
class Result:
    rc: int
    wall: float
    cpu: float
    out_len: int
    out_sha: str
    err_sha: str
    err_tail: str
    out: bytes | None = None


def run_bd(binary: str, argv, env: dict, cwd: str, keep: bool = False,
           timeout: int = 3600) -> Result:
    """Run one bd command and return what it printed (as a hash) and what it
    cost: wall time and the CPU time of the bd process itself."""
    with tempfile.TemporaryFile() as err_file:
        started = time.monotonic()
        proc = subprocess.Popen([binary, *argv], cwd=cwd, env=env, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, stderr=err_file)
        killer = threading.Timer(timeout, proc.kill)
        killer.start()
        digest, size, kept = hashlib.sha256(), 0, []
        try:
            while True:
                chunk = proc.stdout.read(1 << 16)
                if not chunk:
                    break
                digest.update(chunk)
                size += len(chunk)
                if keep:
                    kept.append(chunk)
            proc.stdout.close()
            _, status, usage = os.wait4(proc.pid, 0)
        finally:
            killer.cancel()
        wall = time.monotonic() - started
        proc.returncode = os.waitstatus_to_exitcode(status)
        err_file.seek(0)
        err = err_file.read()
    return Result(proc.returncode, wall, usage.ru_utime + usage.ru_stime, size,
                  digest.hexdigest(), hashlib.sha256(err).hexdigest(),
                  err.decode(errors="replace")[-400:], b"".join(kept) if keep else None)


def check_store(server: "Server", binary: str, today: Block) -> None:
    """Refuse to go on unless bd, run exactly as the phases run it, answers
    from the synthetic store: its first ticket carries a reference that exists
    nowhere else."""
    work, store = server.work, server.store
    result = run_bd(binary, ["show", "--json", today.tickets[0]], server.env(),
                    work.neutral, keep=True)
    try:
        ref = json.loads(result.out)[0].get("external_ref")
    except (ValueError, IndexError, KeyError, TypeError):
        ref = None
    if result.rc != 0 or ref != TRACKER_URL % 1:
        fail("%s does not answer from the synthetic store %s (exit %d, %s)" % (
            binary, store, result.rc, result.err_tail.strip() or "no such bead"))


# --------------------------------------------------------------------------
# Phases
# --------------------------------------------------------------------------

def load_meta(work: Work, store: str) -> dict:
    with open(os.path.join(work.store_dir(store), "store.json"), encoding="utf-8") as f:
        return json.load(f)


def serve_copy(work: Work, store: str, tag: str, port: int) -> Server:
    """Serve a copy of a store made for one phase. The built store itself is
    never served while it is measured, so phases can run side by side and
    none of them can change what the next one reads."""
    name = os.path.join("run", "%s-%s" % (tag, store))
    shutil.rmtree(work.store_dir(name), ignore_errors=True)
    shutil.copytree(work.store_dir(store), work.store_dir(name))
    return Server(work, name, free_port(port)).start()


def drop_copy(server: Server) -> None:
    server.stop()
    shutil.rmtree(server.work.store_dir(server.store), ignore_errors=True)


def count_rows(out: bytes) -> int:
    """Beads in a bd --json listing: bd indents each one by two spaces."""
    return out.count(b"\n  {\n")


def sorted_dependencies(out: bytes):
    """A bd --json listing with the entries of every bead's "dependencies"
    put in one fixed order, or None if the output is not such a listing.

    bd builds that array with JSON_ARRAYAGG and no ORDER BY, so the order of
    its entries is whatever order the server reads the dependency rows in.
    The two ways of computing a listing's counts read them differently. This
    is the one part of a listing whose order bd does not define, so two
    outputs that differ only there hold the same beads."""
    try:
        beads = json.loads(out)
    except ValueError:
        return None
    if not isinstance(beads, list):
        return None
    for bead in beads:
        if isinstance(bead, dict) and isinstance(bead.get("dependencies"), list):
            bead["dependencies"].sort(key=lambda d: json.dumps(d, sort_keys=True))
    return beads


def cmd_build(args) -> None:
    """Create a store: a Dolt database with bd's own schema (from `bd init`),
    filled with the generated rows."""
    work = Work(args.work, args.dolt, args.neutral_cwd)
    store_dir = work.store_dir(args.store)
    if os.path.exists(store_dir):
        if not args.force:
            fail("%s exists; pass --force to build the store again" % store_dir)
        shutil.rmtree(store_dir)
    blocks = generate(args.closed_scale)
    first_new = 0
    if args.base:
        base = load_meta(work, args.base)
        if base["closed_scale"] >= args.closed_scale:
            fail("--from %s is not smaller than the store asked for" % args.base)
        shutil.copytree(work.store_dir(args.base), store_dir)
        first_new = base["closed_scale"]
    else:
        os.makedirs(os.path.join(store_dir, "ws"))
    server = Server(work, args.store, free_port(args.port)).start()
    try:
        env = server.env()
        if not args.base:
            init = subprocess.run(
                [args.bd, "init", "--server", "--external", "--server-host", "127.0.0.1",
                 "--server-port", str(server.port), "--server-user", "root", "--database",
                 DATABASE, "--prefix", PREFIX, "--skip-hooks", "--skip-agents",
                 "--non-interactive", "--quiet"],
                cwd=work.neutral, env=env, stdin=subprocess.DEVNULL, capture_output=True)
            if init.returncode != 0:
                fail("bd init failed: %s" % init.stderr.decode(errors="replace")[-2000:])
            server.forget_port()
        sql_dir = os.path.join(store_dir, "sql")
        shutil.rmtree(sql_dir, ignore_errors=True)
        for path in write_sql(blocks[first_new:], sql_dir):
            started = time.monotonic()
            server.sql("", stdin_path=path)
            print("loaded %s in %.0fs" % (os.path.basename(path), time.monotonic() - started),
                  flush=True)
        shutil.rmtree(sql_dir)
        server.sql("CALL DOLT_COMMIT('-A', '-m', 'synthetic store, closed scale %d')"
                   % args.closed_scale)
        # bd derives is_blocked from the dependency rows; let bd set it. It
        # wants the rows committed first, and commits what it changes.
        recompute = subprocess.run([args.bd, "recompute-blocked"], cwd=work.neutral, env=env,
                                   stdin=subprocess.DEVNULL, capture_output=True)
        if recompute.returncode != 0:
            fail("bd recompute-blocked failed: %s"
                 % recompute.stderr.decode(errors="replace")[-2000:])
        print(recompute.stdout.decode(errors="replace").strip(), flush=True)
        counted = {}
        for table, _ in DATA_TABLES:
            counted[table] = int(server.sql("SELECT COUNT(*) FROM %s" % table).split()[1])
        expected = shape(blocks)
        for table, _ in DATA_TABLES:
            if counted[table] != expected[table]:
                fail("%s holds %d rows, expected %d" % (table, counted[table], expected[table]))
        server.settle()
        meta = {"closed_scale": args.closed_scale, "shape": expected,
                "dolt": subprocess.run([work.dolt, "version"], cwd=work.neutral,
                                       env=base_env(work.home), capture_output=True
                                       ).stdout.decode().splitlines()[0],
                "bd": subprocess.run([args.bd, "version"], cwd=work.neutral, env=env,
                                     capture_output=True).stdout.decode().strip(),
                "text_scale": TEXT_SCALE}
        with open(os.path.join(store_dir, "store.json"), "w", encoding="utf-8") as f:
            json.dump(meta, f, indent=2)
            f.write("\n")
        check_store(server, args.bd, blocks[0])
        print(json.dumps(meta, indent=2))
    finally:
        server.stop()


def table_counts(server: "Server") -> dict:
    return {table: int(server.sql("SELECT COUNT(*) FROM %s" % table).split()[1])
            for table, _ in DATA_TABLES}


def cmd_upgrade(args) -> None:
    """Copy a built store and let a bd built for a newer schema apply its
    pending migrations to the copy (`bd migrate schema`, bd's own consent
    verb), the way an existing store is upgraded. The rows stay the same: a
    migration may add columns and tables, but every data table must hold as
    many rows afterwards. The copy is then that newer bd's store, and the
    original stays the older bd's: each binary reads the same rows in the
    schema it was built for."""
    work = Work(args.work, args.dolt, args.neutral_cwd)
    source = load_meta(work, args.source)
    store_dir = work.store_dir(args.store)
    if os.path.exists(store_dir):
        if not args.force:
            fail("%s exists; pass --force to upgrade again" % store_dir)
        shutil.rmtree(store_dir)
    shutil.copytree(work.store_dir(args.source), store_dir)
    log = os.path.join(store_dir, "dolt-server.log")
    if os.path.exists(log):
        os.remove(log)
    server = Server(work, args.store, free_port(args.port)).start()
    try:
        env = server.env()
        before = table_counts(server)
        migrate = subprocess.run([args.bd, "migrate", "schema"], cwd=work.neutral, env=env,
                                 stdin=subprocess.DEVNULL, capture_output=True)
        if migrate.returncode != 0:
            fail("bd migrate schema failed: %s"
                 % (migrate.stderr + migrate.stdout).decode(errors="replace")[-2000:])
        print(migrate.stdout.decode(errors="replace").strip(), flush=True)
        after = table_counts(server)
        if after != before:
            fail("the migration changed row counts: %s -> %s" % (before, after))
        # bd commits its migrations; commit whatever it may have left.
        pending = int(server.sql("SELECT COUNT(*) FROM dolt_status").split()[1])
        if pending:
            server.sql("CALL DOLT_COMMIT('-A', '-m', 'schema upgraded by %s')"
                       % os.path.basename(args.bd))
        server.settle()
        meta = dict(source)
        meta["upgraded_from"] = {"store": args.source, "bd": source.get("bd")}
        meta["bd"] = subprocess.run([args.bd, "version"], cwd=work.neutral, env=env,
                                    capture_output=True).stdout.decode().strip()
        meta["migrate_output"] = migrate.stdout.decode(errors="replace").strip()[-2000:]
        with open(os.path.join(store_dir, "store.json"), "w", encoding="utf-8") as f:
            json.dump(meta, f, indent=2)
            f.write("\n")
        check_store(server, args.bd, generate(1)[0])
        print(json.dumps({k: v for k, v in meta.items() if k != "shape"}, indent=2))
    finally:
        server.stop()


def binaries(args) -> dict:
    return {"baseline": os.path.realpath(args.baseline), "patched": os.path.realpath(args.patched)}


def cmd_compare(args) -> None:
    """Run every distinct command of the mix with both binaries on one store
    and compare what they print, byte for byte."""
    work = Work(args.work, args.dolt, args.neutral_cwd)
    today = generate(1)[0]
    bins = binaries(args)
    server = serve_copy(work, args.store, "compare", args.port)
    try:
        env = server.env()
        for binary in bins.values():
            check_store(server, binary, today)
        before = server.table_hashes()
        calls = distinct_calls(today)
        if args.ids_per_listing:
            # A store too large to run every command on: the first ids of
            # every listing.
            seen: dict = {}
            sampled = []
            for call in calls:
                seen[call.klass] = seen.get(call.klass, 0) + 1
                if seen[call.klass] <= args.ids_per_listing:
                    sampled.append(call)
            calls = sampled
        # With --retry, commands an earlier comparison settled keep its row,
        # and only the ones that failed there are run again.
        settled: dict = {}
        if args.retry:
            with open(args.retry, encoding="utf-8") as f:
                for old in json.load(f)["rows"]:
                    if old.get("verdict") in ("identical", "dependency_order"):
                        settled[tuple(old["argv"])] = old
        rows: list = [None] * len(calls)
        lock, cursor = threading.Lock(), [0]

        def worker() -> None:
            while True:
                with lock:
                    i = cursor[0]
                    cursor[0] += 1
                if i >= len(calls):
                    return
                call = calls[i]
                if call.argv in settled:
                    rows[i] = settled[call.argv]
                    continue
                order = ["baseline", "patched"] if i % 2 == 0 else ["patched", "baseline"]
                got = {name: run_bd(bins[name], call.argv, env, work.neutral) for name in order}
                a, b = got["baseline"], got["patched"]
                row = {"class": call.klass, "argv": list(call.argv), "retried": bool(args.retry),
                       "same_stdout": a.out_sha == b.out_sha and a.out_len == b.out_len,
                       "same_exit": a.rc == b.rc, "same_stderr": a.err_sha == b.err_sha,
                       "bytes": a.out_len, "sha256": a.out_sha, "exit": a.rc,
                       "patched_bytes": b.out_len, "patched_sha256": b.out_sha,
                       "patched_exit": b.rc}
                for name, result in got.items():
                    if result.rc != 0:
                        row["%s_stderr" % name] = result.err_tail
                if not row["same_stdout"] and a.rc == 0 and b.rc == 0:
                    # Run both again, keeping the output: does each binary
                    # print the same thing twice, and do the two outputs hold
                    # the same beads once the one array bd leaves unordered
                    # is sorted?
                    a2 = run_bd(bins["baseline"], call.argv, env, work.neutral, keep=True)
                    b2 = run_bd(bins["patched"], call.argv, env, work.neutral, keep=True)
                    row["baseline_repeats"] = a2.out_sha == a.out_sha
                    row["patched_repeats"] = b2.out_sha == b.out_sha
                    if a2.rc != 0 or b2.rc != 0:
                        # Nothing to compare: say so, not "different".
                        row["second_run_failed"] = True
                    else:
                        left, right = sorted_dependencies(a2.out), sorted_dependencies(b2.out)
                        row["same_but_dependency_order"] = left is not None and left == right
                rows[i] = row
                if (i + 1) % 100 == 0:
                    print("compared %d of %d" % (i + 1, len(calls)), flush=True)

        threads = [threading.Thread(target=worker) for _ in range(args.workers)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        after = server.table_hashes()
        def verdict(row: dict) -> str:
            if row["exit"] != 0 or row["patched_exit"] != 0 or row.get("second_run_failed"):
                return "failed"
            if row["same_stdout"]:
                return "identical"
            if row.get("same_but_dependency_order"):
                return "dependency_order"
            return "different"

        by_class: dict = {}
        for row in rows:
            row["verdict"] = verdict(row)
            c = by_class.setdefault(row["class"], {
                "commands": 0, "identical": 0, "dependency_order": 0, "different": 0,
                "failed": 0, "bytes": 0})
            c["commands"] += 1
            c[row["verdict"]] += 1
            c["bytes"] += row["bytes"]
        unordered = [r for r in rows if r["verdict"] == "dependency_order"]
        summary = {
            "store": args.store, "closed_scale": load_meta(work, args.store)["closed_scale"],
            "commands": len(rows),
            "identical": sum(c["identical"] for c in by_class.values()),
            "dependency_order": len(unordered),
            "different": sum(c["different"] for c in by_class.values()),
            "failed": sum(c["failed"] for c in by_class.values()),
            # Commands this run compared again because an earlier comparison
            # (--retry) had not settled them.
            "retried": sum(bool(r.get("retried")) for r in rows),
            # Of the commands that differ only in that order: how many times
            # each binary printed the same bytes on its second run.
            "baseline_repeats": sum(bool(r.get("baseline_repeats")) for r in unordered),
            "patched_repeats": sum(bool(r.get("patched_repeats")) for r in unordered),
            "identical_stderr": sum(r["same_stderr"] for r in rows),
            "bytes_compared": sum(r["bytes"] for r in rows),
            "store_unchanged": before == after,
            "by_class": by_class,
            "not_identical": [r for r in rows if r["verdict"] in ("different", "failed")][:50],
        }
        with open(work.out("compare-%s.json" % args.store), "w", encoding="utf-8") as f:
            json.dump({"summary": summary, "rows": rows}, f)
        print(json.dumps({k: v for k, v in summary.items() if k != "by_class"}, indent=2))
    finally:
        drop_copy(server)


def cmd_timing(args) -> None:
    """Cost of each listing: one call at a time, the same command on every
    store with both binaries back to back, so that whatever else the host is
    doing at that moment weighs on all of them alike."""
    work = Work(args.work, args.dolt, args.neutral_cwd)
    today = generate(1)[0]
    bins = binaries(args)
    stores = args.stores.split(",")
    # Which store each binary reads at each size. A third binary built for
    # an older or newer schema (--reference) reads stores of its own that
    # hold the same rows (see `upgrade`).
    stores_of = {name: stores for name in bins}
    if args.reference:
        if not args.reference_stores:
            fail("--reference needs --reference-stores")
        reference_stores = args.reference_stores.split(",")
        if len(reference_stores) != len(stores):
            fail("--reference-stores needs one store for each of --stores")
        bins["reference"] = os.path.realpath(args.reference)
        stores_of["reference"] = reference_stores
    elif args.reference_stores:
        fail("--reference-stores needs --reference")
    servers = {}
    port = args.port
    try:
        for names in stores_of.values():
            for store in names:
                if store not in servers:
                    servers[store] = serve_copy(work, store, "timing%s" % args.lane, port)
                    port = servers[store].port + 1
        for name, names in stores_of.items():
            for store in names:
                check_store(servers[store], bins[name], today)
        for server in servers.values():
            server.settle()
        # What each server burns with no client at all (its own background
        # work), so a reader can tell it from a call's cost.
        idle_start = {store: server.cpu_seconds() for store, server in servers.items()}
        time.sleep(args.idle_seconds)
        idle = {store: round((server.cpu_seconds() - idle_start[store]) / args.idle_seconds, 4)
                for store, server in servers.items()}
        combos = [(level, b) for level in range(len(stores)) for b in bins]
        by_class: dict = {}
        for call in distinct_calls(today):
            by_class.setdefault(call.klass, []).append(call)
        if args.probes:
            for klass, argv in PROBES:
                by_class[klass] = [Call(klass, "probe", tuple(argv))]
        if args.only:
            wanted = args.only.split(",")
            unknown = [k for k in wanted if k not in by_class]
            if unknown:
                fail("--only names no such listing: %s" % ", ".join(unknown))
            by_class = {k: v for k, v in by_class.items() if k in wanted}
        items = []
        for klass, calls in by_class.items():
            step = max(1, len(calls) // args.samples)
            # Lanes run side by side, each on servers of its own; a lane
            # takes the commands next to the previous lane's.
            picked = calls[args.lane % step::step][:args.samples]
            repeats = args.rounds if len(calls) > 1 else args.rounds * args.single_repeats
            items.append((klass, picked, repeats))
        spent = {klass: 0.0 for klass, _, _ in items}
        out_path = work.out("timing-lane%d.jsonl" % args.lane)
        with open(out_path, "w", encoding="utf-8") as out:
            out.write(json.dumps({"idle_dolt_cpu_per_second": idle}) + "\n")
            n = 0
            for round_no in range(max(r for _, _, r in items)):
                for klass, picked, repeats in items:
                    if round_no >= repeats:
                        continue
                    # A listing that takes minutes a call is not repeated
                    # past its time budget, once it has its minimum of rounds.
                    if round_no >= args.min_rounds and spent[klass] > args.class_seconds:
                        continue
                    for sample, call in enumerate(picked):
                        n += 1
                        order = combos[n % len(combos):] + combos[:n % len(combos)]
                        for level, name in order:
                            store = stores_of[name][level]
                            server = servers[store]
                            env = server.env()
                            keep = round_no == 0
                            cpu_before = server.cpu_seconds()
                            r = run_bd(bins[name], call.argv, env, work.neutral, keep=keep)
                            dolt_cpu = server.cpu_seconds() - cpu_before
                            spent[klass] += r.wall
                            row = {"class": klass, "argv": list(call.argv), "sample": sample,
                                   "round": round_no, "store": store, "size": stores[level],
                                   "binary": name,
                                   "exit": r.rc,
                                   "wall": round(r.wall, 4), "bd_cpu": round(r.cpu, 4),
                                   "dolt_cpu": round(dolt_cpu, 4), "bytes": r.out_len,
                                   "sha256": r.out_sha}
                            if keep and r.rc == 0:
                                row["rows"] = count_rows(r.out)
                            if r.rc != 0:
                                row["stderr"] = r.err_tail
                            out.write(json.dumps(row) + "\n")
                            out.flush()
                print("timing round %d done" % (round_no + 1), flush=True)
        print("wrote %s" % out_path)
    finally:
        for server in servers.values():
            drop_copy(server)


def percentile(values: list[float], pct: float) -> float:
    if not values:
        return 0.0
    ordered = sorted(values)
    return ordered[min(len(ordered) - 1, int(round(pct / 100 * (len(ordered) - 1))))]


def cmd_replay(args) -> None:
    """Replay the mix against one store with one binary, on the clock: each
    call starts when it is due, or as soon as one of the workers is free if
    that is later. No call starts after the replay's time is up. Dolt's CPU is
    the server's own CPU time from the first call to the last."""
    work = Work(args.work, args.dolt, args.neutral_cwd)
    today = generate(1)[0]
    binary = os.path.realpath(args.bd)
    run = "%s-%s" % (args.store, args.label)
    server = serve_copy(work, args.store, "replay-%s" % args.label, args.port)
    try:
        env = server.env()
        check_store(server, binary, today)
        server.settle()
        duration = args.minutes * 60.0
        calls = schedule(today, -(-args.minutes * 60 // BLOCK_SECONDS))
        calls = [c for c in calls if c.at < duration]
        results: list = [None] * len(calls)
        lock, cursor = threading.Lock(), [0]
        series = []
        stop_sampling = threading.Event()
        before = server.table_hashes()
        cpu_start = server.cpu_seconds()
        started = time.monotonic()

        def sampler() -> None:
            while not stop_sampling.wait(60):
                series.append([round(time.monotonic() - started, 1),
                               round(server.cpu_seconds() - cpu_start, 2), cursor[0]])

        def worker() -> None:
            while True:
                with lock:
                    i = cursor[0]
                    if i >= len(calls) or time.monotonic() - started >= duration:
                        return
                    cursor[0] += 1
                call = calls[i]
                wait = call.at - (time.monotonic() - started)
                if wait > 0:
                    time.sleep(wait)
                begun = time.monotonic() - started
                r = run_bd(binary, call.argv, env, work.neutral)
                results[i] = {"class": call.klass, "caller": call.caller, "due": round(call.at, 3),
                              "start": round(begun, 3), "wall": round(r.wall, 4),
                              "bd_cpu": round(r.cpu, 4), "exit": r.rc, "bytes": r.out_len}
                if r.rc != 0:
                    results[i]["stderr"] = r.err_tail

        threading.Thread(target=sampler, daemon=True).start()
        threads = [threading.Thread(target=worker) for _ in range(args.workers)]
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        elapsed = time.monotonic() - started
        dolt_cpu = server.cpu_seconds() - cpu_start
        stop_sampling.set()
        done = [r for r in results if r]
        per_class: dict = {}
        for r in done:
            c = per_class.setdefault(listing_class(r["class"]), [])
            c.append(r)
        summary = {
            "run": run, "store": args.store, "binary": args.label,
            "closed_scale": load_meta(work, args.store)["closed_scale"],
            "minutes": args.minutes, "workers": args.workers,
            "calls_due": len(calls), "calls_done": len(done),
            "calls_failed": sum(1 for r in done if r["exit"] != 0),
            "elapsed_s": round(elapsed, 1),
            "dolt_cpu_s": round(dolt_cpu, 1),
            "dolt_cpu_pct_of_one_cpu": round(100 * dolt_cpu / elapsed, 1),
            "dolt_cpu_s_per_call": round(dolt_cpu / max(1, len(done)), 4),
            "bd_cpu_s": round(sum(r["bd_cpu"] for r in done), 1),
            "late_start_p50_s": round(percentile([r["start"] - r["due"] for r in done], 50), 2),
            "late_start_max_s": round(max([r["start"] - r["due"] for r in done] or [0]), 2),
            "store_unchanged": before == server.table_hashes(),
            "by_caller": {},
            "by_class": {k: {"calls": len(v),
                             "wall_p50_s": round(percentile([r["wall"] for r in v], 50), 3),
                             "wall_p95_s": round(percentile([r["wall"] for r in v], 95), 3),
                             "bd_cpu_s": round(sum(r["bd_cpu"] for r in v), 1)}
                         for k, v in sorted(per_class.items())},
            "dolt_cpu_series": series,
        }
        for r in done:
            c = summary["by_caller"].setdefault(r["caller"], {"calls": 0, "wall_s": 0.0})
            c["calls"] += 1
            c["wall_s"] = round(c["wall_s"] + r["wall"], 2)
        with open(work.out("replay-%s.json" % run), "w", encoding="utf-8") as f:
            json.dump({"summary": summary, "calls": done}, f)
        print(json.dumps({k: v for k, v in summary.items() if k != "dolt_cpu_series"}, indent=2))
    finally:
        drop_copy(server)


# --------------------------------------------------------------------------
# Report
# --------------------------------------------------------------------------

def read_timing(paths: list[str]) -> tuple[list[dict], dict]:
    """The calls of every timing lane, and the idle CPU rate of each store's
    servers (the mean over the lanes)."""
    rows, idle = [], {}
    for path in paths:
        with open(path, encoding="utf-8") as f:
            for line in f:
                row = json.loads(line)
                if "class" in row:
                    rows.append(row)
                for store, rate in row.get("idle_dolt_cpu_per_second", {}).items():
                    idle.setdefault(store, []).append(rate)
    return rows, {store: statistics.mean(rates) for store, rates in idle.items()}


def timing_table(rows: list[dict]) -> dict:
    """{class: {(store, binary): {"wall": median, ...}}} from timing rows.
    "cpu" is the call's whole CPU cost: the bd process plus the Dolt server."""
    samples: dict = {}
    for row in rows:
        if row["exit"] != 0:
            continue
        cell = samples.setdefault(row["class"], {}).setdefault(
            (row["store"], row["binary"]),
            {"wall": [], "bd_cpu": [], "dolt_cpu": [], "cpu": [], "bytes": [], "rows": []})
        for key in ("wall", "bd_cpu", "dolt_cpu", "bytes"):
            cell[key].append(row[key])
        cell["cpu"].append(row["bd_cpu"] + row["dolt_cpu"])
        if "rows" in row:
            cell["rows"].append(row["rows"])
    table: dict = {}
    for klass, cells in samples.items():
        table[klass] = {}
        for combo, cell in cells.items():
            table[klass][combo] = {key: statistics.median(values) if values else None
                                   for key, values in cell.items()}
            table[klass][combo]["n"] = len(cell["wall"])
    return table


def calls_per_hour() -> dict:
    """{listing: calls in an hour of the mix}."""
    out: dict = {}
    for klass, _, per_block, _, _ in MIX:
        key = listing_class(klass)
        out[key] = out.get(key, 0) + per_block * (3600 // BLOCK_SECONDS)
    return out


def cmd_report(args) -> None:
    """Print the results as Markdown."""
    results = os.path.join(os.path.realpath(args.work), "results")
    names = sorted(os.listdir(results)) if os.path.isdir(results) else []
    out = []
    for name in names:
        if name.startswith("compare-"):
            with open(os.path.join(results, name), encoding="utf-8") as f:
                s = json.load(f)["summary"]
            out.append("### Same output: store %s (closed x%d)\n" % (s["store"], s["closed_scale"]))
            out.append("%d commands, %.1f MB of output. Byte for byte identical: %d. The same "
                       "beads, with the entries of a bead's `dependencies` in another order: "
                       "%d. Different otherwise: %d. Failed: %d. Store unchanged by the "
                       "reads: %s.\n" % (
                           s["commands"], s["bytes_compared"] / 1e6, s["identical"],
                           s["dependency_order"], s["different"], s["failed"],
                           "yes" if s["store_unchanged"] else "NO"))
            if s["dependency_order"]:
                out.append("Of those %d, run a second time, the release binary printed the "
                           "same bytes again for %d and the patched binary for %d.\n" % (
                               s["dependency_order"], s["baseline_repeats"],
                               s["patched_repeats"]))
            if s.get("retried"):
                out.append("%d of the commands had failed in an earlier comparison and were "
                           "compared again in this one.\n" % s["retried"])
            out.append("| listing | commands | identical | dependency order only | different "
                       "| failed | bytes |")
            out.append("|---|---:|---:|---:|---:|---:|---:|")
            for klass, c in sorted(s["by_class"].items()):
                out.append("| %s | %d | %d | %d | %d | %d | %d |" % (
                    klass, c["commands"], c["identical"], c["dependency_order"],
                    c["different"], c["failed"], c["bytes"]))
            out.append("")
    lanes = [os.path.join(results, n) for n in names
             if n.startswith("timing-lane") and n.endswith(".jsonl")]
    if lanes:
        timing_rows, idle = read_timing(lanes)
        table = timing_table(timing_rows)
        stores = sorted({combo[0] for cells in table.values() for combo in cells},
                        key=lambda s: (len(s), s))
        small, big = stores[0], stores[-1]

        def cell(klass: str, store: str, name: str, metric: str):
            return table[klass].get((store, name), {}).get(metric)

        def ratio(a, b) -> str:
            return "%.2f" % (a / b) if a is not None and b else "?"

        out.append("An idle server used %s of a CPU (its own background work).\n" % ", ".join(
            "%.1f%% on %s" % (100 * rate, store) for store, rate in sorted(idle.items())))
        for metric, title in (("dolt_cpu", "Dolt CPU per call"),
                              ("cpu", "CPU per call, bd plus Dolt"),
                              ("bd_cpu", "bd CPU per call"),
                              ("wall", "Wall time per call")):
            out.append("### %s (median, ms)\n" % title)
            head = ["listing", "rows returned", "calls"]
            for store in stores:
                head += ["%s baseline" % store, "%s patched" % store,
                         "%s patched / baseline" % store]
            if len(stores) > 1:
                head += ["baseline %s / %s" % (big, small), "patched %s / %s" % (big, small)]
            out.append("| " + " | ".join(head) + " |")
            out.append("|---|" + "---:|" * (len(head) - 1))
            for klass in sorted(table):
                rows = [cell(klass, store, "baseline", "rows") for store in stores]
                line = [klass, " / ".join("%d" % r if r is not None else "?" for r in rows),
                        "%d" % min(c["n"] for c in table[klass].values())]
                for store in stores:
                    base, new = cell(klass, store, "baseline", metric), cell(
                        klass, store, "patched", metric)
                    line += ["%.0f" % (1000 * base) if base is not None else "?",
                             "%.0f" % (1000 * new) if new is not None else "?",
                             ratio(new, base)]
                if len(stores) > 1:
                    for name in ("baseline", "patched"):
                        line.append(ratio(cell(klass, big, name, metric),
                                          cell(klass, small, name, metric)))
                out.append("| " + " | ".join(line) + " |")
            out.append("")
        out.append("### Dolt CPU an hour of the mix would need, from the costs per call\n")
        out.append("Calls an hour times the median Dolt CPU of a call, summed over the "
                   "listings. It is a sum, not a measurement: it says what serving every "
                   "call of the hour would cost.\n")
        out.append("| store | binary | Dolt CPU s for the hour's calls | % of one CPU |")
        out.append("|---|---|---:|---:|")
        hourly = calls_per_hour()
        for store in stores:
            for name in ("baseline", "patched"):
                total = sum(hourly[k] * (cell(k, store, name, "dolt_cpu") or 0) for k in table)
                out.append("| %s | %s | %.0f | %.0f |" % (store, name, total, total / 36))
        out.append("")
        missing = sorted(k for k in hourly if k not in table)
        if missing:
            out.append("Not in that sum, because no call of it was timed: %s.\n"
                       % ", ".join(missing))
    replays = [n for n in names if n.startswith("replay-")]
    if replays:
        out.append("### Timed replay\n")
        out.append("| run | closed | minutes | calls due | calls done | failed | Dolt CPU s | "
                   "Dolt CPU, % of one CPU | Dolt CPU ms per call | late start p50 s | "
                   "late start max s |")
        out.append("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
        summaries = []
        for name in replays:
            with open(os.path.join(results, name), encoding="utf-8") as f:
                summaries.append(json.load(f)["summary"])
        for s in summaries:
            out.append("| %s | x%d | %d | %d | %d | %d | %.0f | %.1f | %.0f | %.1f | %.1f |" % (
                s["run"], s["closed_scale"], s["minutes"], s["calls_due"], s["calls_done"],
                s["calls_failed"], s["dolt_cpu_s"], s["dolt_cpu_pct_of_one_cpu"],
                1000 * s["dolt_cpu_s_per_call"], s["late_start_p50_s"], s["late_start_max_s"]))
        out.append("")
        out.append("### Calls done in the replay, by caller\n")
        callers = list(MEASURED_CALLERS)
        out.append("| run | " + " | ".join(callers) + " |")
        out.append("|---|" + "---:|" * len(callers))
        out.append("| due in an hour | " + " | ".join(
            "%d" % (MEASURED_CALLERS[c] * (3600 // BLOCK_SECONDS)) for c in callers) + " |")
        for s in summaries:
            out.append("| %s | " % s["run"] + " | ".join(
                "%d" % s["by_caller"].get(c, {}).get("calls", 0) for c in callers) + " |")
        out.append("")
        out.append("### Listings in the replay (calls done, median and 95th percentile wall "
                   "time in seconds)\n")
        listings = sorted({k for s in summaries for k in s["by_class"]})
        out.append("| listing | " + " | ".join(s["run"] for s in summaries) + " |")
        out.append("|---|" + "---:|" * len(summaries))
        for klass in listings:
            cells = []
            for s in summaries:
                c = s["by_class"].get(klass)
                cells.append("%d: %.1f / %.1f" % (c["calls"], c["wall_p50_s"], c["wall_p95_s"])
                             if c else "0")
            out.append("| %s | " % klass + " | ".join(cells) + " |")
        out.append("")
    print("\n".join(out))


def cmd_shape(args) -> None:
    print(json.dumps(shape(generate(args.closed_scale)), indent=2))


def cmd_mix(args) -> None:
    today = generate(1)[0]
    callers: dict = {}
    for klass, caller, per_block, _, argv in MIX:
        callers[caller] = callers.get(caller, 0) + per_block
        print("%4d  %-34s bd %s" % (per_block, klass, " ".join(argv)))
    print()
    for caller, count in callers.items():
        print("%4d  %s (measured: %d)" % (count, caller, MEASURED_CALLERS[caller]))
    print("%4d  calls in a %d-second block; %d different command lines" % (
        sum(callers.values()), BLOCK_SECONDS, len(distinct_calls(today))))


def main(argv=None) -> None:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = parser.add_subparsers(dest="command", required=True)

    def common(p, port: int) -> None:
        p.add_argument("--work", required=True, help="work directory (stores, results)")
        p.add_argument("--dolt", required=True, help="dolt binary")
        p.add_argument("--neutral-cwd", help="directory outside every git repository to run "
                       "bd from (default: a new temporary directory)")
        p.add_argument("--port", type=int, default=port, help="first port to try")

    p = sub.add_parser("shape", help="print the store's row counts")
    p.add_argument("--closed-scale", type=int, default=1)
    p.set_defaults(func=cmd_shape)

    p = sub.add_parser("mix", help="print the call mix")
    p.set_defaults(func=cmd_mix)

    p = sub.add_parser("build", help="build a store")
    common(p, 23400)
    p.add_argument("--store", required=True)
    p.add_argument("--bd", required=True, help="bd binary that creates the schema")
    p.add_argument("--closed-scale", type=int, default=1)
    p.add_argument("--from", dest="base", help="grow a copy of this smaller store")
    p.add_argument("--force", action="store_true", help="replace a store of that name")
    p.set_defaults(func=cmd_build)

    p = sub.add_parser("upgrade", help="copy a store and migrate the copy to a newer "
                       "bd's schema")
    common(p, 23400)
    p.add_argument("--store", required=True, help="name of the upgraded copy")
    p.add_argument("--from", dest="source", required=True, help="the built store to copy")
    p.add_argument("--bd", required=True, help="bd binary whose migrations to apply")
    p.add_argument("--force", action="store_true", help="replace a store of that name")
    p.set_defaults(func=cmd_upgrade)

    p = sub.add_parser("compare", help="compare the output of two bd binaries")
    common(p, 23420)
    p.add_argument("--store", required=True)
    p.add_argument("--baseline", required=True)
    p.add_argument("--patched", required=True)
    p.add_argument("--workers", type=int, default=4)
    p.add_argument("--ids-per-listing", type=int, default=0,
                   help="compare only the first N commands of every listing (0: all)")
    p.add_argument("--retry", help="an earlier compare-<store>.json: keep the commands it "
                   "settled and run only the ones that failed there (for example with "
                   "binaries built without bd's read deadline)")
    p.set_defaults(func=cmd_compare)

    p = sub.add_parser("timing", help="cost of each listing")
    common(p, 23440)
    p.add_argument("--stores", required=True, help="comma-separated, smallest first")
    p.add_argument("--baseline", required=True)
    p.add_argument("--patched", required=True)
    p.add_argument("--samples", type=int, default=6, help="commands per listing")
    p.add_argument("--rounds", type=int, default=3)
    p.add_argument("--single-repeats", type=int, default=3,
                   help="extra repeats of a listing that has one command")
    p.add_argument("--min-rounds", type=int, default=2,
                   help="rounds every listing gets, whatever it costs")
    p.add_argument("--class-seconds", type=float, default=900,
                   help="wall time after which a listing gets no more rounds")
    p.add_argument("--idle-seconds", type=float, default=20,
                   help="how long to watch the idle servers before measuring")
    p.add_argument("--lane", type=int, default=0,
                   help="run several lanes side by side (0, 1, 2, ...), each with a "
                   "--port of its own, to sample more commands in the same time")
    p.add_argument("--reference", help="a third bd binary, timed alongside on stores of "
                   "its own (for a bd built for another schema)")
    p.add_argument("--reference-stores", help="the reference binary's stores, "
                   "comma-separated, one for each of --stores in the same order")
    p.add_argument("--probes", action="store_true",
                   help="also time the PROBES commands, which are not in the mix")
    p.add_argument("--only", help="time only these listings (comma-separated names, "
                   "as the timing rows' class)")
    p.set_defaults(func=cmd_timing)

    p = sub.add_parser("replay", help="timed replay of the mix")
    common(p, 23460)
    p.add_argument("--store", required=True)
    p.add_argument("--bd", required=True)
    p.add_argument("--label", required=True, help="baseline or patched")
    p.add_argument("--minutes", type=int, default=60)
    p.add_argument("--workers", type=int, default=9,
                   help="bd processes at once, at most (9 were seen at once)")
    p.set_defaults(func=cmd_replay)

    p = sub.add_parser("report", help="print the results as Markdown")
    p.add_argument("--work", required=True)
    p.set_defaults(func=cmd_report)

    args = parser.parse_args(argv)
    # A terminated phase still stops the servers it started and removes its
    # copies of the stores.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    args.func(args)


if __name__ == "__main__":
    main()
