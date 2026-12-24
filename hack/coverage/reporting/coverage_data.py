# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""Read the coverage generator's CSVs without duplicating its matching rules."""

import csv
import io
import re

COLUMNS = (
    "resources_total",
    "resources_official",
    "resources_ours_beyond",
    "attributes_distinct_total",
    "attributes_distinct_official",
    "attributes_distinct_ours_beyond",
)
# What comments and history publish. Each revision's CSVs come from its own
# generator, so only these have to be there: a column added to COLUMNS later
# reads as zero from an older one. Renaming one of these needs a mapping here.
REQUIRED = frozenset((
    "resources_total",
    "resources_official",
    "resources_ours_beyond",
    "attributes_distinct_total",
    "attributes_distinct_official",
    "attributes_distinct_ours_beyond",
))
ZERO = (0,) * len(COLUMNS)
SHA = re.compile(r"[0-9a-f]{40}")
SERVICE = re.compile(r"[A-Za-z0-9_. -]{1,100}")
KIND = re.compile(r"[A-Za-z0-9_. /():+-]{1,180}")


def read_rows(content):
    for row in csv.DictReader(io.StringIO(content)):
        # DictReader pads a short row with None and puts extra cells under None.
        if None in row or None in row.values():
            raise ValueError("coverage row does not match its header")
        yield row


def counts(rows, key):
    result = {}
    for row in read_rows(rows):
        name = row[key]
        if not SERVICE.fullmatch(name) or name in result:
            raise ValueError(f"invalid or duplicate {key}")
        values = tuple(int(row[column]) if column in REQUIRED or column in row else 0 for column in COLUMNS)
        if any(not 0 <= value <= 100_000_000 for value in values):
            raise ValueError("coverage count out of range")
        if values[1] + values[2] > values[0] or values[4] + values[5] > values[3]:
            raise ValueError("coverage exceeds denominator")
        result[name] = values
    if not result:
        raise ValueError(f"empty {key} rollup")
    return result


def kinds(rows, column="ours_kinds"):
    result = {}
    for row in read_rows(rows):
        service = row["service"]
        names = set(filter(None, row[column].split(";")))
        if not SERVICE.fullmatch(service) or any(not KIND.fullmatch(name) for name in names):
            raise ValueError("invalid kind inventory")
        result.setdefault(service, set()).update(names)
    if not result:
        raise ValueError("empty kind inventory")
    return result


def total(rollup):
    return tuple(map(sum, zip(*rollup.values(), strict=True)))


def change(before, after):
    return f"{before:,} → {after:,} ({after - before:+,})"


def report(before, after, old_kinds, new_kinds, base_sha, head_sha, run_url):
    lines = [
        "### Coverage delta",
        "",
        f"Merge base `{base_sha[:12]}` → head `{head_sha[:12]}`. [Generator run]({run_url})",
        "",
        "Attributes count each distinct writable field once. “Extension” counts coverage beyond official ACK. Only changed services are listed.",
        "",
        "| Service | Resources in API | Resources official | Resources extension | Writable fields in API | Fields official | Fields extension | Extension kinds added | Extension kinds removed |",
        "| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |",
    ]

    def row(label, old, new, added, removed):
        values = [change(a, b) for a, b in zip(old, new, strict=True)]
        names = [", ".join(f"`{name}`" for name in sorted(group)) or "—" for group in (added, removed)]
        return "| " + " | ".join([label, *values, *names]) + " |"

    lines.append(row("**Total**", total(before), total(after), (), ()))
    used = sum(len(line.encode()) + 1 for line in lines)
    omitted = 0
    for service in sorted(before.keys() | after.keys() | old_kinds.keys() | new_kinds.keys()):
        old, new = before.get(service, ZERO), after.get(service, ZERO)
        old_names, new_names = old_kinds.get(service, set()), new_kinds.get(service, set())
        if old != new or old_names != new_names:
            # A code span keeps GitHub from linking a name from the artifact.
            line = row(f"`{service}`", old, new, new_names - old_names, old_names - new_names)
            size = len(line.encode()) + 1
            if used + size > 60_000:
                omitted += 1
                continue
            lines.append(line)
            used += size
    if omitted:
        lines += ["", f"{omitted} service rows exceeded the comment limit. Download coverage-data from the generator run for all rows."]
    return "\n".join(lines) + "\n"
