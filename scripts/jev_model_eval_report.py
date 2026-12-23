#!/usr/bin/env python3
"""Summarise the JSONL written by the TestJevModelEval* tests as Markdown tables.

Usage: python3 scripts/jev_model_eval_report.py <JEV_EVAL_OUT directory>
"""
import collections
import glob
import json
import os
import statistics
import sys

OLD, NEW = "jev-1.14.0", "jev-1.16.0"
MODELS = (OLD, NEW)


def group_name(row):
    if row["op"] == "relevance":
        return "relevance"
    return f"{row['op']}.{row['question']}" if row["op"] != row["question"] else row["op"]


def correct(row):
    return row["answer"] in row["expect"]


def pct(part, whole):
    return f"{part}/{whole} ({100 * part / whole:.0f}%)" if whole else "-"


def quantile(values, q):
    values = sorted(values)
    return values[min(len(values) - 1, round(q * (len(values) - 1)))]


def table(header, rows):
    print("| " + " | ".join(header) + " |")
    print("|" + "---|" * len(header))
    for row in rows:
        print("| " + " | ".join(str(cell) for cell in row) + " |")
    print()


def majority(rows):
    return collections.Counter(r["answer"] for r in rows).most_common(1)[0][0]


def main():
    rows = [json.loads(line) for path in sorted(glob.glob(os.path.join(sys.argv[1], "*.jsonl"))) for line in open(path)]
    items = collections.defaultdict(list)
    for r in rows:
        items[group_name(r), r["model"], r["order"], (r["case"], r["question"])].append(r)
    groups = sorted({key[0] for key in items})
    select = lambda g, m, o: {k[3]: v for k, v in items.items() if k[:3] == (g, m, o)}

    print("### Accuracy, production option order (majority of repeats)\n")
    out = []
    for g in groups:
        old, new = select(g, OLD, "forward"), select(g, NEW, "forward")
        ok = {m: {i: majority(v) in v[0]["expect"] for i, v in s.items()} for m, s in ((OLD, old), (NEW, new))}
        out.append([g, len(old), pct(sum(ok[OLD].values()), len(old)), pct(sum(ok[NEW].values()), len(new)),
                    sum(ok[NEW][i] and not ok[OLD][i] for i in old), sum(ok[OLD][i] and not ok[NEW][i] for i in old)])
    table(["Decision", "Items", OLD, NEW, "Only 1.16 right", "Only 1.14 right"], out)

    print("### Confidence bands, production option order (all repeats): share of answers, accuracy inside band\n")
    out = []
    for g in groups:
        if g == "stall.progress":
            continue
        for m in MODELS:
            answers = [r for v in select(g, m, "forward").values() for r in v]
            bands = [[r for r in answers if low <= r["confidence"] < high] for low, high in ((.85, 2), (.6, .85), (0, .6))]
            out.append([g, m, f"{statistics.median(r['confidence'] for r in answers):.2f}"]
                       + [f"{100 * len(b) / len(answers):.0f}%, {pct(sum(map(correct, b)), len(b))}" for b in bands])
    table(["Decision", "Model", "Median", ">= 0.85", "0.60-0.85", "< 0.60"], out)

    print("### Position bias\n")
    out = []
    for g in groups:
        for m in MODELS:
            fwd, rev = select(g, m, "forward"), select(g, m, "reversed")
            if not rev or next(iter(fwd.values()))[0]["type"] != "choice":
                continue
            pairs = [(a, b) for i in fwd for a, b in zip(fwd[i], rev[i])]
            noise = [(v[n], v[n + 1]) for s in (fwd, rev) for v in s.values() for n in range(len(v) - 1)]
            shift = [r["probabilities"].get(r["first_option"], 0) - statistics.mean(q["probabilities"].get(r["first_option"], 0) for q in other[i])
                     for this, other in ((fwd, rev), (rev, fwd)) for i in this for r in this[i]]
            agree = [a for a, b in pairs if a["answer"] == b["answer"]]
            confident = [(a, b) for a, b in pairs if a["confidence"] >= .85]
            out.append([g, m, pct(sum(a["answer"] != b["answer"] for a, b in pairs), len(pairs)),
                        pct(sum(a["answer"] != b["answer"] for a, b in noise), len(noise)),
                        pct(sum(a["answer"] != b["answer"] for a, b in confident), len(confident)),
                        f"{statistics.mean(shift):+.3f}",
                        pct(sum(map(correct, (a for a, _ in pairs))), len(pairs)),
                        pct(sum(map(correct, (b for _, b in pairs))), len(pairs)),
                        pct(sum(map(correct, agree)), len(agree))])
    table(["Decision", "Model", "Orders disagree", "Same order, repeats disagree", "Orders disagree at >= 0.85",
           "Mean probability gain when listed first", "Accuracy forward", "Accuracy reversed", "Accuracy when orders agree"], out)

    print("### Latency per request (ms)\n")
    out = []
    for op in sorted({r["op"] for r in rows}):
        for m in MODELS:
            calls = {(r["case"], r["order"], r["rep"]): r for r in rows if r["op"] == op and r["model"] == m}
            values = [r["latency_ms"] for r in calls.values()]
            out.append([op, m, len(values), round(statistics.median(r["input_tokens"] for r in calls.values())),
                        *(f"{quantile(values, q):.0f}" for q in (.5, .95, 1)), sum(v > 3000 for v in values)])
    table(["Operation", "Model", "Requests", "Median input tokens", "p50", "p95", "Max", "> 3 s"], out)

    print("### Gate outcomes (production order, all repeats)\n")
    out = []
    for m in MODELS:
        answers = lambda g: [r for v in select(g, m, "forward").values() for r in v]
        run = answers("run_mode")
        reads, writes = [r for r in run if r["expect"] == ["read_only"]], [r for r in run if r["expect"] != ["read_only"]]
        started = lambda rs: sum(r["answer"] == "read_only" and r["confidence"] >= .85 for r in rs)
        rel = answers("relevance")
        needed, noise = [r for r in rel if "skip" not in r["expect"]], [r for r in rel if "include" not in r["expect"]]
        skipped = lambda rs: sum(r["answer"] == "skip" and r["confidence"] >= .85 for r in rs)
        state = {(r["case"], r["rep"]): r for r in answers("stall.state")}
        verdict = []
        for r in answers("stall.progress"):
            s = state[r["case"], r["rep"]]
            acts = r["value"] < .5 and (s["answer"] == "repeating" or s["answer"] == "blocked_needs_user" and s["confidence"] >= .85)
            verdict.append((s["expect"][0], s["answer"] if acts else "progressing"))
        level = lambda n: ("low", "low", "medium", "high")[int(n)]
        effort = answers("effort")
        applied = [r for r in effort if r["confidence"] >= .85]
        act = answers("browser_act.operation")
        out.append([m, pct(started(reads), len(reads)), pct(started(writes), len(writes)),
                    pct(skipped(noise), len(noise)), pct(skipped(needed), len(needed)),
                    pct(sum(a == b != "progressing" for a, b in verdict), sum(a != "progressing" for a, _ in verdict)),
                    pct(sum(a == "progressing" != b for a, b in verdict), sum(a == "progressing" for a, _ in verdict)),
                    pct(len(applied), len(effort)), pct(sum(level(r["answer"]) in map(level, r["expect"]) for r in applied), len(applied)),
                    pct(sum(not correct(r) and r["confidence"] >= .6 for r in act), len(act))])
    header = ["Model", "Reads started now", "Writes started as read-only (unsafe)", "Irrelevant files skipped", "Needed files skipped (unsafe)",
              "Stalls handled correctly", "Healthy runs interrupted (unsafe)", "Effort applied", "Applied effort correct", "Wrong browser operation executed at >= 0.60 (unsafe)"]
    table(["Outcome", *MODELS], [[name, *(o[i + 1] for o in out)] for i, name in enumerate(header[1:])])

    print("### Wrong items, production order (majority of repeats)\n")
    out = []
    for g in groups:
        for i in select(g, OLD, "forward"):
            cells = []
            for m in MODELS:
                v = items[g, m, "forward", i]
                cells.append(f"{majority(v)} {statistics.mean(r['confidence'] for r in v):.2f}")
            expect = items[g, OLD, "forward", i][0]["expect"]
            if any(majority(items[g, m, "forward", i]) not in expect for m in MODELS):
                out.append([g, "/".join(i) if g == "relevance" else i[0], " or ".join(expect), *cells])
    table(["Decision", "Item", "Expected", *MODELS], out)


if __name__ == "__main__":
    main()
