# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Per-kind agreement of two mutation-matrix tables (docs/fake-cloud-agreement.md).

    agree.py MOTO.md EMULATOR.md

Reads two tables written by tests/immutable/matrix.sh (one run on moto, one
on AWS Emulator) and prints one row per case: the admission answer and the
outcome on each fake, and whether they agree. Outcomes compare without the
fake's name ("object never Ready on moto").
"""

import re
import sys


def rows(path):
    out = {}
    for line in open(path):
        if not line.startswith("| ") or line.startswith("| Kind") or line.startswith("| ---"):
            continue
        cells = [c.strip() for c in re.split(r"(?<!\\)\|", line.strip().strip("|"))]
        if len(cells) < 8:
            continue
        kind, cls, change, adm, _says, cloud, outcome, _rev = cells[:8]
        out[(kind, cls, change)] = {"adm": adm.split(":")[0], "outcome": outcome, "cloud": cloud}
    return out


def norm(outcome):
    return re.sub(r" on (moto|aws-emulator|auto)\b", "", outcome).replace("untrusted: moto loses the subnet group on modify", "untrusted")


def main():
    moto, emu = rows(sys.argv[1]), rows(sys.argv[2])
    keys = list(moto) + [k for k in emu if k not in moto]
    print("| Kind | Class | Change | moto: admission, outcome | AWS Emulator: admission, outcome | Agree |")
    print("| --- | --- | --- | --- | --- | --- |")
    agree = 0
    for k in keys:
        m, e = moto.get(k), emu.get(k)
        ms = f"{m['adm']}, {m['outcome']}" if m else "not run"
        es = f"{e['adm']}, {e['outcome']}" if e else "not run"
        same = bool(m and e and m["adm"] == e["adm"] and norm(m["outcome"]) == norm(e["outcome"]))
        agree += same
        print(f"| {k[0]} | {k[1]} | {k[2]} | {ms} | {es} | {'yes' if same else '**no**'} |")
    print(f"\n{agree} of {len(keys)} cases agree.")


main()
