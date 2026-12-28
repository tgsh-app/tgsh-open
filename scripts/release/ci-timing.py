#!/usr/bin/env python3
"""Record completed GitHub Actions attempts and native job timings."""

import argparse
from datetime import datetime
from html import escape
import json
from pathlib import Path
import re
import subprocess


SHA = re.compile(r"(?:[0-9a-f]{40}|[0-9a-f]{64})")
REPO = re.compile(r"[A-Za-z0-9-]+/[A-Za-z0-9_.-]+")
TIMESTAMP = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,6})?(?:Z|[+-]\d\d:\d\d)")
CONCLUSIONS = (
    "success", "failure", "cancelled", "skipped", "timed_out", "neutral",
    "action_required", "stale", "startup_failure",
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def timestamp(value):
    require(isinstance(value, str) and TIMESTAMP.fullmatch(value), "invalid timestamp")
    fraction = ".%f" if "." in value else ""
    return datetime.strptime(value, "%Y-%m-%dT%H:%M:%S" + fraction + "%z")


def seconds(start, end):
    delta = (end - start).total_seconds()
    require(delta >= 0, "timestamp order is invalid")
    return int(delta) if delta.is_integer() else delta


def positive_int(value):
    return type(value) is int and value > 0


def gh_json(endpoint, paginate=False):
    command = ["gh", "api", "--hostname", "github.com", "--method", "GET", endpoint]
    if paginate:
        command.extend(["--paginate", "--slurp"])
    result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    require(result.returncode == 0, f"gh api failed for {endpoint} (exit {result.returncode})")
    return json.loads(result.stdout)


def last_attempt(repo, run_id, offline):
    if offline is not None:
        numbers = [
            int(match[1]) for path in offline.glob(f"{run_id}-attempt*-*.json")
            if (match := re.fullmatch(rf"{run_id}-attempt([1-9][0-9]*)-(?:run|jobs)\.json", path.name))
        ]
        require(numbers, f"no cached attempts for run {run_id}")
        return max(numbers)
    run = gh_json(f"repos/{repo}/actions/runs/{run_id}")
    require(positive_int(run["id"]) and run["id"] == run_id and positive_int(run["run_attempt"]),
            "latest run identity mismatch")
    return run["run_attempt"]


def attempt_payloads(repo, run_id, number, offline):
    if offline is not None:
        prefix = f"{run_id}-attempt{number}"
        run = json.loads((offline / f"{prefix}-run.json").read_bytes())
        pages = [json.loads((offline / f"{prefix}-jobs.json").read_bytes())]
    else:
        endpoint = f"repos/{repo}/actions/runs/{run_id}/attempts/{number}"
        run = gh_json(endpoint)
        pages = gh_json(f"{endpoint}/jobs?per_page=100", paginate=True)
    require(isinstance(pages, list) and pages, "missing job pages")
    rows = []
    for page in pages:
        require(isinstance(page["jobs"], list), "invalid jobs array")
        rows.extend(page["jobs"])
    require(
        all(type(page["total_count"]) is int and page["total_count"] == len(rows) for page in pages),
        "job count mismatch",
    )
    return run, rows


def completed(payload):
    require(
        payload["status"] == "completed" and payload["conclusion"] in CONCLUSIONS,
        "expected a completed run or job with a GitHub conclusion",
    )


def check_url(payload, *urls):
    if "html_url" in payload:
        value = payload["html_url"]
        require(isinstance(value, str) and any(value.lower() == url.lower() for url in urls),
                "GitHub URL mismatch")


def collect_job(row, run_id, number, sha, attempt_start, url, successes, seen, ids):
    completed(row)
    job_id, name = row["id"], row["name"]
    require(positive_int(job_id) and job_id not in ids, "invalid or duplicate job ID")
    ids.add(job_id)
    require(isinstance(name, str) and name.isprintable() and name.strip(), "invalid job name")
    require(row.get("run_id", run_id) == run_id and row.get("head_sha", sha) == sha, "job run mismatch")
    job_attempt = row.get("run_attempt", number)
    require(positive_int(job_attempt) and job_attempt <= number, "job attempt mismatch")
    check_url(row, url)
    created = timestamp(row["created_at"])
    start = timestamp(row["started_at"]) if row.get("started_at") is not None else None
    end = timestamp(row["completed_at"])
    duration = seconds(start, end) if start is not None else None
    key = (name, start, end)
    prior = successes.get(key, [])
    conclusion = row["conclusion"]
    steps = row["steps"]
    require(steps is None or isinstance(steps, list), "invalid job steps")
    runner = row.get("runner_name")
    require(runner is None or isinstance(runner, str), "invalid runner name")
    runner_id = row.get("runner_id")
    require(runner_id is None or (type(runner_id) is int and runner_id >= 0), "invalid runner ID")
    no_runner = not runner and not runner_id and not steps
    job = dict(id=job_id, name=name, url=url, conclusion=conclusion,
               created_at=row["created_at"], started_at=row.get("started_at"),
               completed_at=row["completed_at"], duration_seconds=duration)
    if number > 1 and end <= attempt_start and conclusion == "success" and prior:
        matches = [original for original in prior if original["id"] == job_id] or prior
        require(len(matches) == 1, "ambiguous inherited job")
        original = matches[0]
        require(job_id not in seen or seen[job_id] == original["id"], "inherited job ID mismatch")
        job.update(execution="inherited", original_job_id=original["id"],
                   queue_wait_seconds=None, active_seconds_this_attempt=0)
    else:
        require(job_id not in seen and job_attempt == number, "prior job has no matching success")
        require(end >= attempt_start, "job completed before its attempt")
        seconds(created, end)
        if no_runner and conclusion == "cancelled":
            job.update(execution="cancelled_before_runner", queue_wait_seconds=seconds(created, end),
                       active_seconds_this_attempt=0)
        elif no_runner and conclusion == "skipped":
            job.update(execution="skipped_without_runner", queue_wait_seconds=None,
                       active_seconds_this_attempt=0)
        else:
            require(start is not None, "running job has no start time")
            job.update(execution="ran", queue_wait_seconds=seconds(created, start),
                       active_seconds_this_attempt=duration)
    return job, key


def collect_attempt(repo, run_id, number, offline, history, successes, seen):
    run, rows = attempt_payloads(repo, run_id, number, offline)
    completed(run)
    require(positive_int(run["id"]) and positive_int(run["run_attempt"])
            and run["id"] == run_id and run["run_attempt"] == number, "run ID or attempt mismatch")
    sha = run["head_sha"]
    require(isinstance(sha, str) and SHA.fullmatch(sha), "invalid run head SHA")
    if history:
        require(history[0]["head_sha"] == sha, "head SHA changed across attempts")
    branch = run.get("head_branch")
    require(branch is None or (isinstance(branch, str) and branch.isprintable()), "invalid head branch")
    if history:
        require(branch == history[0]["head_branch"], "head branch changed across attempts")
    repo_metadata = run.get("repository")
    if repo_metadata is not None:
        require(repo_metadata["full_name"].lower() == repo.lower(), "run repository mismatch")
    url = f"https://github.com/{repo}/actions/runs/{run_id}"
    check_url(run, url, f"{url}/attempts/{number}")
    created, started = timestamp(run["created_at"]), timestamp(run["run_started_at"])
    require((created - started).total_seconds() <= 1, "attempt started before creation")
    if history:
        require(started >= timestamp(history[-1]["completed_at"]), "overlapping run attempts")

    jobs = []
    ids = set()
    results = []
    inherited_ids = set()
    for row in rows:
        job_url = f"{url}/job/{row['id']}"
        job, key = collect_job(row, run_id, number, sha, started, job_url, successes, seen, ids)
        original_id = job.get("original_job_id", job["id"])
        if job["execution"] == "inherited":
            require(original_id not in inherited_ids, "inherited job appears twice in attempt")
            inherited_ids.add(original_id)
        elif job["conclusion"] == "success":
            results.append((key, job))
        jobs.append(job)
    for key, job in results:
        successes.setdefault(key, []).append(job)
    seen.update((job["id"], job.get("original_job_id", job["id"])) for job in jobs)

    latest = max((job["completed_at"] for job in jobs), key=timestamp, default=None)
    end = run.get("completed_at")
    source = "workflow_api" if end is not None else "last_job"
    end = end if end is not None else latest
    require(end is not None, "no workflow or job completion timestamp")
    finish = timestamp(end)
    require(latest is None or finish >= timestamp(latest), "attempt completed before a job")
    return dict(run_id=run_id, attempt=number, url=f"{url}/attempts/{number}", head_sha=sha, head_branch=branch,
                status=run["status"], conclusion=run["conclusion"], created_at=run["created_at"],
                run_started_at=run["run_started_at"], completed_at=end, completed_at_source=source,
                wall_seconds=seconds(started, finish), created_to_completion_seconds=seconds(created, finish),
                executed_job_seconds=sum(job["active_seconds_this_attempt"] for job in jobs), jobs=jobs)


def timing_record(repo, runs, offline, published_at):
    report = dict(schema_version=1, repository=repo, runs=[], run_spans=[])
    seen = set()
    for spec in runs:
        match = re.fullmatch(r"([1-9][0-9]*)(?::([1-9][0-9]*))?", spec)
        require(match, "expected --run RUN_ID or RUN_ID:LAST_ATTEMPT")
        run_id = int(match[1])
        require(run_id not in seen, "duplicate --run")
        seen.add(run_id)
        last = int(match[2]) if match[2] else last_attempt(repo, run_id, offline)
        history, successes, job_ids = [], {}, {}
        for number in range(1, last + 1):
            try:
                history.append(collect_attempt(repo, run_id, number, offline, history, successes, job_ids))
            except (ValueError, KeyError, TypeError, AttributeError) as error:
                raise ValueError(f"run {run_id} attempt {number}: {error}") from None
        report["runs"].extend(history)
        report["run_spans"].append(dict(
            run_id=run_id, last_attempt=last,
            elapsed_seconds=seconds(timestamp(history[0]["created_at"]), timestamp(history[-1]["completed_at"])),
        ))
    if published_at is not None:
        published = timestamp(published_at)
        report["publication"] = dict(published_at=published_at, attempts=[
            dict(run_id=run["run_id"], attempt=run["attempt"],
                 from_created_seconds=seconds(timestamp(run["created_at"]), published),
                 from_started_seconds=seconds(timestamp(run["run_started_at"]), published),
                 from_completed_seconds=seconds(timestamp(run["completed_at"]), published))
            for run in report["runs"]
        ])
    return report


def markdown(report):
    lines = ["# CI timing", "",
             "Wall time runs from workflow start to completion. The job intervals use GitHub's job "
             "timestamps. Executed job time sums overlapping jobs and excludes inherited results."]
    for run in report["runs"]:
        lines += [
            "", f"## [{run['run_id']} attempt {run['attempt']}]({run['url']})", "",
            f"Created {run['created_at']}, started {run['run_started_at']}, "
            f"completed {run['completed_at']} ({run['completed_at_source']}).",
            f"{run['conclusion']}. Wall {run['wall_seconds']} s, creation to completion "
            f"{run['created_to_completion_seconds']} s, executed jobs {run['executed_job_seconds']} s.",
            "", "| Job | Created | Started | Completed | API interval (s) | Queue (s) | Active (s) | Execution | Result |",
            "|---|---|---|---|---:|---:|---:|---|---|",
        ]
        for job in run["jobs"]:
            name = escape(job["name"]).replace("|", "&#124;")
            values = [f'<a href="{job["url"]}">{name}</a>'] + [
                job[field] for field in ("created_at", "started_at", "completed_at", "duration_seconds",
                                         "queue_wait_seconds", "active_seconds_this_attempt", "execution", "conclusion")
            ]
            lines.append("| " + " | ".join("—" if value is None else str(value) for value in values) + " |")
    lines.extend(["", "## Elapsed across attempts", ""])
    for span in report["run_spans"]:
        lines.append(f"- Run {span['run_id']} through attempt {span['last_attempt']}: {span['elapsed_seconds']} s")
    if "publication" in report:
        publication = report["publication"]
        lines.extend(["", "## Publication", "", f"Published at {publication['published_at']}.", ""])
        for attempt in publication["attempts"]:
            lines.append(f"- Run {attempt['run_id']} attempt {attempt['attempt']}: "
                         f"{attempt['from_created_seconds']} s from creation, "
                         f"{attempt['from_started_seconds']} s from start, "
                         f"{attempt['from_completed_seconds']} s from completion.")
    return "\n".join(lines) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repo", required=True, help="GitHub owner/name")
    parser.add_argument("--run", required=True, action="append", metavar="RUN_ID[:LAST_ATTEMPT]")
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--offline", type=Path, help="read attempt JSON from this cache")
    parser.add_argument("--published-at", help="publication timestamp with a UTC offset")
    args = parser.parse_args()
    try:
        require(REPO.fullmatch(args.repo) and args.repo.split("/")[1] not in (".", ".."),
                "expected --repo owner/name")
        report = timing_record(args.repo, args.run, args.offline, args.published_at)
        args.out.mkdir(parents=True, exist_ok=True)
        (args.out / "ci-timing.json").write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n",
                                               encoding="utf-8")
        (args.out / "ci-timing.md").write_text(markdown(report), encoding="utf-8")
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
