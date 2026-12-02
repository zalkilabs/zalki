"""Decide whether a failed CI run only lost jobs because no runner took them.

Pure functions: no network, no clock. The input is the job list of one run attempt
and the annotations of the jobs that never started. Every unclear case ends in
"stop" (no rerun).
"""

import re

NO_RUNNER_TEXT = "The job was not acquired by Runner of type hosted"
GATE_PREFIX = "Require completed"
GOOD = ("success", "skipped")
# Steps after the gate step that may end in these states (cleanup and receipt steps).
FREE_AFTER_GATE = ("Post ", "Retain ")
FREE_CONCLUSIONS = ("success", "failure", "skipped")


def _text(value):
    return value if isinstance(value, str) else ""


def clean(value, limit=80):
    """Text from the API is written by whoever changed the workflow. Keep only plain characters."""
    return re.sub(r"[^A-Za-z0-9 ._()/+,-]", "?", _text(value))[:limit]


def no_runner_state(job, annotations):
    """Return "yes", "text_missing" or "no" for a job that may never have had a runner."""
    steps = job.get("steps")
    if job.get("conclusion") != "cancelled" or steps != []:
        return "no"
    if _text(job.get("runner_name")) or _text(job.get("runner_group_name")):
        return "no"
    if not isinstance(annotations, list):
        return "text_missing"
    for note in annotations:
        if not isinstance(note, dict):
            continue
        if note.get("annotation_level") == "failure" and _text(note.get("message")).startswith(NO_RUNNER_TEXT):
            return "yes"
    return "text_missing"


def only_waited_for_prerequisites(job):
    """True when the job failed at its "Require completed ..." step and did no work."""
    if job.get("conclusion") != "failure":
        return False
    steps = job.get("steps")
    if not isinstance(steps, list):
        return False
    gates = [i for i, step in enumerate(steps) if _text(step.get("name")).startswith(GATE_PREFIX)]
    if len(gates) != 1 or steps[gates[0]].get("conclusion") != "failure":
        return False
    gate = gates[0]
    if any(step.get("conclusion") != "success" for step in steps[:gate]):
        return False
    for step in steps[gate + 1:]:
        name = _text(step.get("name"))
        if name == "Complete job" or name.startswith(FREE_AFTER_GATE):
            if step.get("conclusion") not in FREE_CONCLUSIONS:
                return False
            continue
        if step.get("conclusion") != "skipped":
            return False
    return True


def first_failed_step(job):
    for step in job.get("steps") or []:
        if step.get("conclusion") == "failure":
            return clean(step.get("name"))
    return ""


def decide(jobs, annotations, attempt, max_reruns):
    """Return {"action": "rerun"|"stop", "code": str, "reason": str, "jobs": [...], "last_cancel": str}.

    jobs: job dicts of one attempt. annotations: {job id (string): [annotation dicts]}.
    attempt: number of this attempt (1 = the original run).
    """
    result = {"action": "stop", "code": "", "reason": "", "jobs": [], "last_cancel": ""}
    if not isinstance(jobs, list) or not jobs or not all(isinstance(job, dict) for job in jobs):
        result.update(code="bad_input", reason="the job list is missing or malformed: not rerun")
        return result
    if any(job.get("conclusion") is None for job in jobs):
        result.update(code="unfinished", reason="a job has no result yet: not rerun")
        return result
    failed = [job for job in jobs if job.get("conclusion") not in GOOD]
    if not failed:
        result.update(code="no_failed_job", reason="no job failed: nothing to rerun")
        return result

    kinds = []
    for job in failed:
        name = clean(job.get("name")) or "(no name)"
        state = no_runner_state(job, (annotations or {}).get(str(job.get("id"))))
        if state == "yes":
            kind, note = "no_runner", "no steps ran, no runner, and GitHub says it found no runner"
        elif state == "text_missing":
            kind, note = "text_missing", "looks like no runner, but the known message is missing: not rerun"
        elif only_waited_for_prerequisites(job):
            kind, note = "prerequisite", "stopped at the check for finished earlier jobs; no work step ran"
        else:
            step = first_failed_step(job)
            kind = "real_failure"
            note = "ran and ended as %s" % (clean(job.get("conclusion")) or "unknown")
            if step:
                note += " at step %s" % step
        kinds.append(kind)
        result["jobs"].append({"id": job.get("id") if isinstance(job.get("id"), int) else None, "name": name, "kind": kind, "note": note})

    waiting = [job for job, kind in zip(failed, kinds) if kind == "no_runner"]
    result["last_cancel"] = max((_text(job.get("completed_at")) for job in waiting), default="")
    if "real_failure" in kinds:
        entry = result["jobs"][kinds.index("real_failure")]
        result.update(code="real_failure", reason="job %s %s: not rerun" % (entry["name"], entry["note"]))
    elif "text_missing" in kinds:
        result.update(code="text_missing", reason="looks like no runner, but the known message is missing: not rerun")
    elif not waiting:
        result.update(code="no_runner_job", reason="no job lacked a runner: not rerun")
    elif not result["last_cancel"]:
        result.update(code="bad_input", reason="a job has no end time: not rerun")
    elif attempt - 1 >= max_reruns:
        result.update(code="limit", reason="%d automatic reruns are done: the run stays red" % max_reruns)
    else:
        result.update(action="rerun", code="rerun", reason="only jobs without a runner (and jobs that waited for them) failed")
    return result
