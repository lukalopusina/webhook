#!/usr/bin/env python3
"""Summarise repeated runs: median, min and max of every numeric column.

    summarize.py results.csv workers,concurrency [--brief] > summary.csv

Rows are grouped by the key columns (in first-seen order); a column is
numeric when every non-empty value in it parses as a number. The rep column,
if present, is dropped. --brief keeps only the medians, under the original
column names, for reading on a terminal.
"""
import csv
import statistics
import sys


def number(v):
    try:
        return float(v)
    except ValueError:
        return None


def main():
    path, keys = sys.argv[1], [k for k in sys.argv[2].split(",") if k]
    stats = ("median",) if "--brief" in sys.argv[3:] else ("median", "min", "max")
    with open(path, newline="") as f:
        rows = list(csv.DictReader(f))
    if not rows:
        return
    cols = [c for c in rows[0] if c not in keys and c != "rep"]
    numeric = [c for c in cols if all(r[c] == "" or number(r[c]) is not None for r in rows)
               and any(r[c] != "" for r in rows)]

    groups = {}
    for r in rows:
        groups.setdefault(tuple(r[k] for k in keys), []).append(r)

    out = csv.writer(sys.stdout)
    names = [c for c in numeric] if len(stats) == 1 else [f"{c}_{s}" for c in numeric for s in stats]
    out.writerow(keys + ["n"] + names)
    fns = {"median": statistics.median, "min": min, "max": max}
    for key, rs in groups.items():
        row = list(key) + [len(rs)]
        for c in numeric:
            vals = [number(r[c]) for r in rs if r[c] != ""]
            row += [round(fns[s](vals), 3) if vals else "" for s in stats]
        out.writerow(row)


if __name__ == "__main__":
    main()
