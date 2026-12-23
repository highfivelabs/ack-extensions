# Coverage reporting

![Coverage over time on main](https://raw.githubusercontent.com/highfivelabs/ack-extensions/refs/heads/coverage-history/docs/coverage/history.svg)

[Current history CSV](https://github.com/highfivelabs/ack-extensions/blob/coverage-history/docs/coverage/history.csv) · [December 22 backfill CSV](history.csv) · [Backfill chart](history.svg) · [Current coverage bars](README.md)

## Pull request deltas

Measure coverage runs `hack/coverage/run.sh` at the pull request event's base SHA and head SHA, each in a detached worktree. Each revision uses its own generator, pinned inputs and CRDs. The report shows before and after counts and signed deltas for CloudFormation resources and distinct writable attributes, with separate columns for official ACK and the extra coverage from extensions. The totals row includes all services. Service rows appear when counts or the coverage generator's inventory of extension kinds change.

Publish coverage checks for successful measurements every ten minutes on `main` and creates or updates one comment per pull request. It also runs when `main` advances and can be dispatched manually. Each check looks up successful measurements for open pull request heads, including fresh attempts of older runs. The comment names both measured SHAs. A late result for a superseded head or target branch is ignored, and so is a measurement whose artifact has expired. Very large diffs link to the complete generator CSVs in the run artifact. Re-running a measurement replaces the comment once the new result is available.

## Main history

The history publisher runs on pushes to `main` and once per hour. It can also be rerun with **Publish coverage** on `main`. It reads the last recorded commit, then regenerates coverage for each newer first-parent commit in chronological merge order. Each revision is published as soon as it is measured, with the CSV and chart in one commit. If a run is interrupted, the next one continues from the last published revision. Each row holds UTC time, commit, PR number when available, and six counts for all services and for each category. The chart plots covered shares of the API at each commit, so a change in the denominator can move the line with no change in covered counts.

The protected main branch carries the backfill seed. The workflow commits the live CSV and SVG to the dedicated `coverage-history` branch. This keeps generated history public and versioned while preserving the main branch's PR requirement. The first row is the baseline immediately before the first merge of December 22 in US Central time. The live chart link starts working after the first successful publish on main.

```bash
python3 -B -m unittest discover -s hack/coverage/reporting
python3 -B hack/coverage/reporting/history.py chart
```

## Workflow data flow

```mermaid
flowchart LR
    PR[Pull request base and head] --> Measure[Read-only generator]
    Measure --> Artifact[Coverage CSV artifact]
    Artifact --> Comment[Main workflow validates source and updates PR comment]
    Main[Main first-parent commits] --> History[Main workflow regenerates coverage]
    History --> Branch[Coverage history branch]
```

The measurement job has read-only repository permissions and no persistent credentials or shared Actions cache. The main-branch publisher reads the PR artifact as bounded data in memory. It checks the source repository, branch and head against GitHub before posting, and never executes PR code. The history job regenerates already merged revisions and uses the built-in Actions token to write the reporting branch.
