#!/usr/bin/env python3
"""Renders the result charts of the thesis from the experiment results.

    charts.py [--results ../experiments/results] [--out figures/generated/charts]

Each chart is written as <out>/<lang>/<name>.pdf (for LaTeX) and .png (for
the .docx export), in English and Serbian. The data comes from the newest
run of each experiment on EC2 (results/aws, and results/k8s for the
Kubernetes series) whose settings match the chart; a chart without data is
skipped with a message. Run from the thesis directory (make thesis-charts).
"""
import argparse
import csv
import glob
import os
import sys

import matplotlib

matplotlib.use("Agg")
import matplotlib.pyplot as plt  # noqa: E402
from matplotlib import font_manager  # noqa: E402
from matplotlib.ticker import FuncFormatter, NullFormatter, ScalarFormatter  # noqa: E402

PLAIN = FuncFormatter(lambda v, _: f"{v:g}")


def plain_log(axis, ticks):
    axis.set_ticks(ticks)
    axis.set_major_formatter(PLAIN)
    axis.set_minor_formatter(NullFormatter())


def number(v, lang):
    """A tick value in the number format of the text: 1,500 and 0.5 in
    English, 1.500 and 0,5 in Serbian."""
    s = f"{v:,g}"
    return s.translate(str.maketrans(",.", ".,")) if lang == "sr" else s


def localise(fig, lang):
    tick = FuncFormatter(lambda v, _: number(v, lang))
    for ax in fig.axes:
        for axis in (ax.xaxis, ax.yaxis):
            f = axis.get_major_formatter()
            if f is PLAIN or type(f) is ScalarFormatter:
                axis.set_major_formatter(tick)

LABELS = {
    "en": {
        "workers": "Number of workers",
        "deliveries_s": "Deliveries per second",
        "ideal": "Ideal ($80N$)",
        "offered": "Offered",
        "offered_s": "Offered deliveries per second",
        "latency_p95": "Delivery latency p95 (ms)",
        "n_workers": {1: "1 worker", 2: "2 workers", 4: "4 workers", 8: "8 workers", 16: "16 workers"},
        "pg8": "8 workers, PostgreSQL on 8 vCPUs",
        "compose_long": "one machine",
        "k8s_long": "Kubernetes, three nodes",
        "series_a": "Compose A, short backlog",
        "series_b": "Compose B, short backlog, $\\leq$64 connections",
        "k8s_a": "Kubernetes A, short backlog",
        "latency_s": "Latency from event to success (s)",
        "completed_pct": "Deliveries completed (%)",
        "healthy": "healthy",
        "noisy": "noisy",
        "seconds": "Time from the start of the load (s)",
        "attempts_s": "Delivery attempts per second",
        "outage": "outage",
        "limited": "with recovery limit",
        "api_p95": "API latency p95 (ms)",
        "profile": "Endpoint profile",
        "stage": "Stage",
        "poll": "Relay polling interval (ms)",
        "publish_ms": "Publication delay (ms)",
        "notify": "500 ms + LISTEN/NOTIFY",
        "direct": "Stage 2 (no outbox)",
        "scenario": {"slow": "slow neighbour", "volume": "high-volume neighbour", "hang": "hanging neighbour",
                     "outage": "unavailable neighbour"},
        "strategy": {"fixed": "fixed", "exponential": "exponential", "exponential-jitter": "exponential with full jitter"},
        "stages": {"stage1-sync": "1", "stage2-async-direct": "2", "stage3-outbox": "3",
                   "stage4-outbox-inbox": "4", "stage5-durable-jobs": "5", "stage6-scaling": "6"},
        "profiles": {"healthy": "healthy", "slow": "slow", "unstable": "unstable", "down": "down",
                     "timeout": "timeout", "rate-limited": "rate-limited", "mixed": "mixed"},
    },
    "sr": {
        "workers": "Broj radnika",
        "deliveries_s": "Isporuka u sekundi",
        "ideal": "Idealno ($80N$)",
        "offered": "Ponuđeno",
        "offered_s": "Ponuđeno isporuka u sekundi",
        "latency_p95": "Latencija isporuke p95 (ms)",
        "n_workers": {1: "1 radnik", 2: "2 radnika", 4: "4 radnika", 8: "8 radnika", 16: "16 radnika"},
        "pg8": "8 radnika, PostgreSQL na 8 vCPU",
        "compose_long": "jedan računar",
        "k8s_long": "Kubernetes, tri čvora",
        "series_a": "Compose A, kratki zaostatak",
        "series_b": "Compose B, kratki zaostatak, $\\leq$64 veze",
        "k8s_a": "Kubernetes A, kratki zaostatak",
        "latency_s": "Latencija od događaja do uspeha (s)",
        "completed_pct": "Završene isporuke (%)",
        "healthy": "zdravi",
        "noisy": "bučni",
        "seconds": "Vreme od početka opterećenja (s)",
        "attempts_s": "Pokušaja isporuke u sekundi",
        "outage": "otkaz",
        "limited": "sa ograničenjem pri oporavku",
        "api_p95": "Latencija API-ja p95 (ms)",
        "profile": "Profil krajnje tačke",
        "stage": "Faza",
        "poll": "Interval proveravanja prenosioca (ms)",
        "publish_ms": "Kašnjenje objavljivanja (ms)",
        "notify": "500 ms + LISTEN/NOTIFY",
        "direct": "Faza 2 (bez outboxa)",
        "scenario": {"slow": "spor sused", "volume": "sused velikog obima", "hang": "sused koji ne odgovara",
                     "outage": "nedostupan sused"},
        "strategy": {"fixed": "fiksna", "exponential": "eksponencijalna", "exponential-jitter": "puno nasumično odstupanje"},
        "stages": {"stage1-sync": "1", "stage2-async-direct": "2", "stage3-outbox": "3",
                   "stage4-outbox-inbox": "4", "stage5-durable-jobs": "5", "stage6-scaling": "6"},
        "profiles": {"healthy": "healthy", "slow": "slow", "unstable": "unstable", "down": "down",
                     "timeout": "timeout", "rate-limited": "rate-limited", "mixed": "mixed"},
    },
}

MODE_STYLE = {"none": "#e45756", "concurrency": "#4c78a8", "concurrency-poll": "#9ecae9", "fair": "#54a24b"}
STRATEGY_STYLE = {"fixed": "#e45756", "exponential": "#4c78a8", "exponential-jitter": "#54a24b"}


def style():
    names = {f.name for f in font_manager.fontManager.ttflist}
    family = next((n for n in ("Carlito", "Calibri") if n in names), "DejaVu Sans")
    plt.rcParams.update({
        "font.family": family, "font.size": 11, "axes.titlesize": 11, "axes.labelsize": 11,
        "legend.fontsize": 9.5, "xtick.labelsize": 10, "ytick.labelsize": 10,
        "axes.grid": True, "grid.color": "#dddddd", "grid.linewidth": 0.6,
        "axes.spines.top": False, "axes.spines.right": False, "axes.axisbelow": True,
        "savefig.bbox": "tight", "savefig.dpi": 200, "pdf.fonttype": 42,
    })


# --- Results -------------------------------------------------------------------

def read_csv(path):
    with open(path, newline="") as f:
        return list(csv.DictReader(f))


def run_env(run):
    env = {}
    path = os.path.join(run, "manifest", "run.env")
    if os.path.exists(path):
        for line in open(path):
            k, _, v = line.rstrip("\n").partition("=")
            env[k] = v
    return env


def runs(results, target, experiment, match=None, need="summary.csv"):
    """Run directories of an experiment, newest first, that have `need` and
    whose settings (setting.<NAME>) match `match` (None: absent or default)."""
    out = []
    for run in sorted(glob.glob(os.path.join(results, target, experiment, "*")), reverse=True):
        if not os.path.exists(os.path.join(run, need)):
            continue
        env = run_env(run)
        if all(env.get("setting." + k) in v for k, v in (match or {}).items()):
            out.append(run)
    return out


def per_stage(results, experiment, file="summary.csv"):
    """The newest summary rows of each stage across the experiment's runs,
    leaving out runs seeded with several endpoints per merchant (fan-out)."""
    rows = {}
    for run in runs(results, "aws", experiment, need=file):
        if run_env(run).get("dataset.endpoints_per_merchant", "1") not in ("0", "1"):
            continue
        fresh = {}
        for r in read_csv(os.path.join(run, file)):
            if r["stage"] not in rows:
                fresh.setdefault(r["stage"], []).append(r)
        rows.update(fresh)
    return rows


def num(v):
    try:
        return float(v)
    except (TypeError, ValueError):
        return None


def save(fig, out, lang, name):
    localise(fig, lang)
    d = os.path.join(out, lang)
    os.makedirs(d, exist_ok=True)
    for ext in ("pdf", "png"):
        fig.savefig(os.path.join(d, f"{name}.{ext}"))
    plt.close(fig)
    print(f"chart {lang}/{name}")


# --- Charts --------------------------------------------------------------------

def scaling_series(results, target, series, long):
    """Median throughput by number of workers of one series in the newest
    scaling run with the short (BACKLOG_DURATION 1m) or a longer backlog."""
    for run in runs(results, target, "scaling"):
        if (run_env(run).get("setting.BACKLOG_DURATION") not in ("1m", None)) != long:
            continue
        pts = sorted((num(r["workers"]), num(r["deliveries_per_s_median"]))
                     for r in read_csv(os.path.join(run, "summary.csv")) if r["series"] == series)
        if pts:
            return pts
    return []


def scaling_throughput(results, out, lang, L):
    lines = [("aws", "A", True, "compose_long", "#4c78a8", "o", True),
             ("k8s", "A", True, "k8s_long", "#f58518", "^", True)]
    found = [(scaling_series(results, t, s, long), key, color, marker, main)
             for t, s, long, key, color, marker, main in lines]
    if not any(pts for pts, *_ in found):
        return print("skip scaling-throughput: no scaling run", file=sys.stderr)
    fig, ax = plt.subplots(figsize=(6.4, 3.8))
    top = max(p[0] for pts, *_ in found for p in pts)
    long, short = [], []
    for pts, key, color, marker, main in found:
        if not pts:
            continue
        style = ({"linewidth": 2.0, "markersize": 6} if main else
                 {"linewidth": 0.9, "linestyle": ":", "markersize": 4, "markerfacecolor": "white"})
        (long if main else short).extend(ax.plot(*zip(*pts), color=color, marker=marker, label=L[key], **style))
    ideal = ax.plot([0, top], [0, 80 * top], color="#888888", linestyle="--", linewidth=1.0, label=L["ideal"])
    # Two legend columns, filled column by column: long series and ideal, then the short ones.
    handles = long + ideal + short
    ax.set_xlim(0, top + 1)
    ax.set_ylim(0, 80 * top * 1.02)
    ax.set_xlabel(L["workers"])
    ax.set_ylabel(L["deliveries_s"])
    ax.legend(handles=handles, loc="upper center", bbox_to_anchor=(0.5, -0.16), ncol=2, frameon=False, fontsize=9)
    save(fig, out, lang, "scaling-throughput")


def isolation_cdf(results, out, lang, L):
    found = runs(results, "aws", "tenant-isolation", {"WORKERS": ("1", None)}, need="cdf-summary.csv")
    if not found:
        return print("skip isolation-cdf: no tenant-isolation run", file=sys.stderr)
    rows = read_csv(os.path.join(found[0], "cdf-summary.csv"))
    bounds = sorted({float(c[3:-8]) for c in rows[0] if c.startswith("le_") and c.endswith("s_median")})
    scenarios = [s for s in ("slow", "volume", "hang") if any(r["scenario"] == s for r in rows)]
    fig, axes = plt.subplots(1, len(scenarios), figsize=(2.4 * len(scenarios) + 0.6, 3.0), sharey=True, squeeze=False)
    for ax, scenario in zip(axes[0], scenarios):
        for r in rows:
            if r["scenario"] != scenario or r["group"] != "healthy" or r["mode"] == "concurrency-poll":
                continue
            ys = [num(r.get(f"le_{b:g}s_median")) for b in bounds]
            ax.plot(bounds, ys, color=MODE_STYLE.get(r["mode"], "#333333"),
                    linestyle="-" if r["group"] == "healthy" else ":", marker="." if r["group"] == "healthy" else None,
                    label=r["mode"])
        ax.set_xscale("log")
        plain_log(ax.xaxis, [b for b in (0.1, 1, 10, 60) if bounds[0] <= b <= bounds[-1]])
        ax.set_title(L["scenario"].get(scenario, scenario))
        ax.set_ylim(0, 102)
    axes[0][0].set_ylabel(L["completed_pct"])
    fig.supxlabel(L["latency_s"], y=-0.01, va="top", fontsize=plt.rcParams["axes.labelsize"])
    handles, labels = axes[0][0].get_legend_handles_labels()
    fig.legend(handles, labels, loc="upper center", ncol=4, frameon=False, bbox_to_anchor=(0.5, -0.08))
    save(fig, out, lang, "isolation-cdf")


def throughput(results, out, lang, L):
    """End-to-end throughput and p95 delivery latency by offered rate, one line
    per number of workers, from every stage 6 capacity run with latency.csv."""
    delivered, latency = {}, {}
    for run in reversed(runs(results, "aws", "capacity", need="latency-summary.csv")):
        env = run_env(run)
        if env.get("stage") != "stage6-scaling" or env.get("setting.STEP_DURATION") != "2m" or not standard(run):
            continue
        n = int(env["setting.WORKERS"])
        delivered[n] = sorted((2 * num(r["rate"]), num(r["delivered_per_s_median"]))
                              for r in read_csv(os.path.join(run, "summary.csv")))
        latency[n] = sorted((2 * num(r["rate"]), num(r["p95_ms_median"]))
                            for r in read_csv(os.path.join(run, "latency-summary.csv")))
    if not delivered:
        return print("skip throughput: no capacity run with latency", file=sys.stderr)
    one = [r for r in runs(results, "aws", "capacity")
           if run_env(r).get("stage") == "stage6-scaling" and run_env(r).get("setting.WORKERS") == "1"]
    if one:
        delivered[1] = sorted((2 * num(r["rate"]), num(r["delivered_per_s_median"]))
                              for r in read_csv(os.path.join(one[0], "summary.csv")))
    # The same settings with PostgreSQL on eight processors.
    big = [r for r in runs(results, "aws", "capacity", need="latency-summary.csv")
           if overrides(r).get("series") == "pg8-default"]
    if big:
        delivered["pg8"] = sorted((2 * num(r["rate"]), num(r["delivered_per_s_median"]))
                                  for r in read_csv(os.path.join(big[0], "summary.csv")))
        latency["pg8"] = sorted((2 * num(r["rate"]), num(r["p95_ms_median"]))
                                for r in read_csv(os.path.join(big[0], "latency-summary.csv")))
    colors = {"pg8": "#7a5195", 1: "#888888", 2: "#e45756", 4: "#f58518", 8: "#4c78a8", 16: "#54a24b"}
    marks = {"pg8": "v", 1: "x", 2: "o", 4: "^", 8: "s", 16: "D"}
    fig, (left, right) = plt.subplots(1, 2, figsize=(7.6, 3.6))
    top = max(x for pts in delivered.values() for x, _ in pts)
    ideal = left.plot([0, top], [0, top], color="#bbbbbb", linestyle="--", linewidth=1.0, label=L["offered"])
    for n in sorted(delivered, key=lambda n: (n == "pg8", n if n != "pg8" else 0)):
        left.plot(*zip(*delivered[n]), color=colors[n], marker=marks[n], markersize=5, linewidth=1.4,
                  label=L["pg8"] if n == "pg8" else L["n_workers"][n])
        if n in latency:
            right.plot(*zip(*latency[n]), color=colors[n], marker=marks[n], markersize=5, linewidth=1.4)
    left.set_xlim(0, top * 1.03)
    left.set_ylim(0, top * 1.03)
    left.set_xlabel(L["offered_s"])
    left.set_ylabel(L["deliveries_s"])
    right.set_yscale("log")
    right.yaxis.set_major_formatter(PLAIN)
    right.set_xlabel(L["offered_s"])
    right.set_ylabel(L["latency_p95"])
    handles, labels = left.get_legend_handles_labels()
    fig.tight_layout()
    fig.legend(handles, labels, loc="upper center", ncol=3, frameon=False, bbox_to_anchor=(0.5, 0.0))
    save(fig, out, lang, "throughput")


def overrides(run):
    """The settings listed in manifest/overrides.txt, as a dict."""
    path = os.path.join(run, "manifest", "overrides.txt")
    if not os.path.exists(path):
        return {}
    with open(path) as f:
        return dict(line.rstrip("\n").partition("=")[::2] for line in f)


def standard(run):
    """True for a run with the default relay and dispatcher settings; a run
    with other settings lists them in manifest/overrides.txt."""
    return not os.path.exists(os.path.join(run, "manifest", "overrides.txt"))


CHARTS = [throughput, scaling_throughput, isolation_cdf]


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--results", default="../experiments/results")
    p.add_argument("--out", default="figures/generated/charts")
    a = p.parse_args()
    style()
    for lang, L in LABELS.items():
        for chart in CHARTS:
            chart(a.results, a.out, lang, L)


if __name__ == "__main__":
    main()
