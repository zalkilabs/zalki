"""Rerun the failed jobs of a CI run when the only problem is that no runner took a job.

Steps (each one is a separate step of a workflow job):
  run.py decide     read only: wait for the attempt to finish, decide, wait the cooldown,
                    and write one fixed word (rerun or none) as the step output "action"
  run.py rerun-now  the only step that can rerun: re-check the run, then rerun the failed jobs
                    and write the step output "posted" (yes or no)
  run.py check      read only: say what "decide" would do for one attempt

Text from the API (job names and so on) is written by whoever changed the workflow. It is cleaned
before it is printed or written, and it never leaves this program as a step output.
Environment: RUN_ID, RUN_ATTEMPT, GITHUB_REPOSITORY, GH_TOKEN; optional GITHUB_STEP_SUMMARY,
GITHUB_OUTPUT, EVIDENCE_FILE.
"""
import json
import os
import re
import secrets
import subprocess
import sys
import time
from datetime import datetime, timedelta, timezone
from urllib.parse import quote

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import decide  # noqa: E402

MAX_RERUNS = 3
COOLDOWN_SECONDS = 15 * 60
POLL_SECONDS = 60
# Longest wait for one attempt to finish.
ATTEMPT_WAIT_SECONDS = 150 * 60
WORKFLOW_PATH = ".github/workflows/ci.yml"
EVENTS = ("push", "pull_request")
ACTIONS = ("rerun", "none")
POSTED = ("yes", "no")
LABELS = {
    "no_runner": "no runner",
    "prerequisite": "waited for another job",
    "real_failure": "real failure",
    "text_missing": "no runner? (message missing)",
}


class GhApi:
    """Calls the GitHub API with the gh command. The token comes from GH_TOKEN."""

    def get(self, path):
        done = subprocess.run(["gh", "api", path], capture_output=True, text=True, check=True, timeout=120)
        return json.loads(done.stdout)

    def post(self, path):
        subprocess.run(["gh", "api", "--method", "POST", path], capture_output=True, text=True, check=True, timeout=120)


class Out:
    """Summary, step outputs and the evidence file. Every text printed here is already cleaned."""

    def __init__(self, summary_path="", output_path="", evidence_path=""):
        self.summary_path = summary_path
        self.output_path = output_path
        self.evidence_path = evidence_path

    def say(self, text):
        # Workflow commands are switched off around the text, with a token nobody can guess.
        token = secrets.token_hex(16)
        print("::stop-commands::" + token)
        print(text, flush=True)
        print("::" + token + "::", flush=True)
        if self.summary_path:
            with open(self.summary_path, "a", encoding="utf-8") as handle:
                handle.write(text + "\n")

    def output(self, name, value, allowed):
        if value not in allowed or not re.fullmatch(r"[a-z]{1,12}", name):
            raise ValueError("step output is not on the closed list")
        if self.output_path:
            with open(self.output_path, "a", encoding="utf-8") as handle:
                handle.write("%s=%s\n" % (name, value))

    def save(self, cycles):
        if self.evidence_path:
            with open(self.evidence_path, "w", encoding="utf-8") as handle:
                json.dump(cycles, handle, indent=1)


def parse_time(text):
    return datetime.strptime(text, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc)


def clock_text(moment):
    return moment.astimezone(timezone.utc).strftime("%H:%M UTC")


def shown(value, limit):
    """A value from the API, made safe to print (numbers and words only)."""
    return decide.clean(str(value), limit)


def run_path(repo, run_id):
    return "repos/%s/actions/runs/%s" % (repo, run_id)


def jobs_of(api, repo, run_id, attempt):
    jobs, page = [], 1
    while True:
        data = api.get("%s/attempts/%d/jobs?per_page=100&page=%d" % (run_path(repo, run_id), attempt, page))
        batch = data.get("jobs") or []
        jobs.extend(batch)
        if len(batch) < 100:
            return jobs
        page += 1


def annotations_of(api, repo, jobs):
    """Annotations of the jobs that might never have had a runner (cancelled, no steps)."""
    notes = {}
    for job in jobs:
        if job.get("conclusion") == "cancelled" and job.get("steps") == [] and isinstance(job.get("id"), int):
            notes[str(job["id"])] = api.get("repos/%s/check-runs/%d/annotations?per_page=100" % (repo, job["id"]))
    return notes


def describe(decision, attempt):
    lines = ["### Attempt %d" % attempt, "", "| Job | What happened | Detail |", "|---|---|---|"]
    for job in decision["jobs"]:
        lines.append("| %s | %s | %s |" % (job["name"], LABELS.get(job["kind"], "unknown"), job["note"]))
    return "\n".join(lines) + "\n"


def run_problem(run, repo, attempt):
    """Return a sentence when this run must not be rerun, else an empty string."""
    if run.get("run_attempt") != attempt:
        return "A person reran this run (it is at attempt %s now): the automatic rerun stops." % shown(run.get("run_attempt"), 5)
    if run.get("path") != WORKFLOW_PATH:
        return "This run is not a run of the main test workflow: not rerun."
    if run.get("event") not in EVENTS:
        return "This run was not started by a push or a pull request: not rerun."
    if (run.get("head_repository") or {}).get("full_name") != repo:
        return "This run comes from another repository: not rerun."
    if run.get("status") != "completed":
        return "The run has not finished: not rerun."
    if run.get("conclusion") != "failure":
        return "The run did not fail: not rerun."
    return ""


def same_group(other, repo, event, pull_number):
    """True when `other` is in the same concurrency group of ci.yml as the run.

    Runs from other repositories never are. A pull request run shares the group with runs of the same
    pull request, and a pull request run of this repository that lists no pull request may be one of
    them (unclear counts as the same group); any other run shares it with pushes and manual runs of the
    same branch.
    """
    if (other.get("head_repository") or {}).get("full_name") != repo:
        return False
    if event == "pull_request":
        pulls = other.get("pull_requests") or []
        return other.get("event") == "pull_request" and (not pulls or any(isinstance(pull, dict) and pull.get("number") == pull_number for pull in pulls))
    return other.get("event") in ("push", "workflow_dispatch")


def newer_work_problem(api, repo, run):
    """A rerun of an old run must not replace newer work (the workflow cancels older runs of a branch).

    Return a sentence when the run is not the newest one of its group, else an empty string.
    """
    sha, branch = run.get("head_sha"), run.get("head_branch")
    if not isinstance(sha, str) or not isinstance(branch, str) or not re.fullmatch(r"[A-Za-z0-9._/-]{1,200}", branch) or ".." in branch:
        return "The branch of this run cannot be read: not rerun."
    pull_number = None
    if run.get("event") == "pull_request":
        pulls = run.get("pull_requests") or []
        if len(pulls) != 1 or not isinstance(pulls[0].get("number"), int):
            return "This run is linked to no pull request or to more than one: not rerun."
        pull_number = pulls[0]["number"]
        pull = api.get("repos/%s/pulls/%d" % (repo, pull_number))
        if pull.get("state") != "open":
            return "The pull request is no longer open: not rerun."
        if (pull.get("head") or {}).get("sha") != sha:
            return "A newer run exists (the pull request has a newer commit): not rerun."
    else:
        tip = ((api.get("repos/%s/branches/%s" % (repo, quote(branch, safe=""))) or {}).get("commit") or {}).get("sha")
        if tip != sha:
            return "A newer run exists (the branch has a newer commit): not rerun."
    listing = api.get("repos/%s/actions/workflows/ci.yml/runs?branch=%s&per_page=100" % (repo, quote(branch, safe="")))
    number = run.get("run_number")
    for other in listing.get("workflow_runs") or []:
        if other.get("id") == run.get("id") or not same_group(other, repo, run.get("event"), pull_number):
            continue
        if not isinstance(number, int) or not isinstance(other.get("run_number"), int):
            return "The run numbers cannot be read: not rerun."
        unclear = other.get("event") == "pull_request" and not other.get("pull_requests")
        if other["run_number"] > number:
            if unclear:
                return "A newer run of this repository has no pull request link, so it may be in the same group: not rerun."
            return "A newer run exists in the same group: not rerun."
        if other.get("status") != "completed":
            if unclear:
                return "A run of this repository with no pull request link is still going and may be in the same group: not rerun."
            return "Another run of the same group is still going: not rerun."
    return ""


def wait_until(api, repo, run_id, attempt, ready, clock, sleep, poll):
    """Wait until `ready`. Return a sentence when a person reran the run meanwhile, else an empty string."""
    while True:
        remaining = (ready - clock()).total_seconds()
        if remaining <= 0:
            return ""
        sleep(min(poll, remaining))
        run = api.get(run_path(repo, run_id))
        if run.get("run_attempt") != attempt:
            return run_problem(run, repo, attempt)


def wait_finished(api, repo, run_id, attempt, clock, sleep, poll, limit):
    """Wait until this attempt has finished. Return (run, sentence); the sentence is empty when it has."""
    deadline = clock() + timedelta(seconds=limit)
    while True:
        run = api.get(run_path(repo, run_id))
        if isinstance(run.get("run_attempt"), int) and run["run_attempt"] > attempt:
            return run, "A person reran this run again: the automatic rerun stops."
        if run.get("run_attempt") == attempt and run.get("status") == "completed":
            return run, ""
        if clock() >= deadline:
            minutes = int(limit // 60)
            if run.get("run_attempt") != attempt:
                return run, "No new attempt started within %d minutes of the rerun request (the run is still at attempt %s): the automatic rerun stops." % (minutes, shown(run.get("run_attempt"), 5))
            return run, "Attempt %d did not finish within %d minutes (status %s): the automatic rerun stops." % (attempt, minutes, shown(run.get("status"), 20) or "unknown")
        sleep(poll)


def report(decision, attempt, out):
    out.say(describe(decision, attempt))
    out.save([{"attempt": attempt, "decision": decision}])


def decide_step(api, repo, run_id, attempt, out, **options):
    """Read only. Write the step output "action" (rerun or none), once."""
    action = decide_attempt(api, repo, run_id, attempt, out, **options)
    out.output("action", action, ACTIONS)
    return action


def decide_attempt(api, repo, run_id, attempt, out, clock=None, sleep=time.sleep, poll=POLL_SECONDS,
                   max_reruns=MAX_RERUNS, cooldown=COOLDOWN_SECONDS, wait_limit=ATTEMPT_WAIT_SECONDS):
    clock = clock or (lambda: datetime.now(timezone.utc))
    run, problem = wait_finished(api, repo, run_id, attempt, clock, sleep, poll, wait_limit)
    if problem:
        out.say(problem)
        return "none"
    if attempt > 1 and run.get("conclusion") == "success":
        out.say("### Attempt %d\n\nThe run passed after %d automatic rerun(s)." % (attempt, attempt - 1))
        return "none"
    problem = run_problem(run, repo, attempt)
    if problem:
        out.say(problem)
        return "none"
    jobs = jobs_of(api, repo, run_id, attempt)
    decision = decide.decide(jobs, annotations_of(api, repo, jobs), attempt, max_reruns)
    report(decision, attempt, out)
    if decision["action"] != "rerun":
        out.say("No automatic rerun: %s." % decision["reason"].rstrip("."))
        return "none"
    ready = parse_time(decision["last_cancel"]) + timedelta(seconds=cooldown)
    out.say("Rerun %d of %d: waiting until %s (15 minutes after the last job was cancelled)." % (attempt, max_reruns, clock_text(ready)))
    problem = wait_until(api, repo, run_id, attempt, ready, clock, sleep, poll)
    if problem:
        out.say(problem)
        return "none"
    return "rerun"


def rerun_now(api, repo, run_id, attempt, out):
    """The only function that can rerun. It prints fixed sentences only. Write the step output "posted"."""
    run = api.get(run_path(repo, run_id))
    problem = run_problem(run, repo, attempt) or newer_work_problem(api, repo, run)
    if problem:
        out.say(problem)
        out.output("posted", "no", POSTED)
        return False
    try:
        api.post("%s/rerun-failed-jobs" % run_path(repo, run_id))
    except subprocess.CalledProcessError as error:
        out.say("The rerun request was refused (exit code %d): the automatic rerun stops." % int(error.returncode))
        out.output("posted", "no", POSTED)
        return False
    out.say("Started rerun %d of %d: the failed jobs of attempt %d run again." % (attempt, MAX_RERUNS, attempt))
    out.output("posted", "yes", POSTED)
    return True


def check(api, repo, run_id, attempt, out):
    """Report the decision for one attempt. This function never reruns anything."""
    jobs = jobs_of(api, repo, run_id, attempt)
    decision = decide.decide(jobs, annotations_of(api, repo, jobs), attempt, MAX_RERUNS)
    report(decision, attempt, out)
    if decision["action"] == "rerun":
        ready = parse_time(decision["last_cancel"]) + timedelta(seconds=COOLDOWN_SECONDS)
        out.say("Check only: this run would be rerun after %s (rerun %d of %d)." % (clock_text(ready), attempt, MAX_RERUNS))
    else:
        out.say("Check only: this run would not be rerun. %s" % decision["reason"])
    return decision


def main(argv, environ, api=None):
    modes = ("decide", "rerun-now", "check")
    if len(argv) != 2 or argv[1] not in modes:
        print("usage: run.py decide|rerun-now|check", file=sys.stderr)
        return 2
    run_id, attempt = environ.get("RUN_ID", ""), environ.get("RUN_ATTEMPT", "")
    repo = environ.get("GITHUB_REPOSITORY", "")
    if not re.fullmatch(r"[0-9]{1,20}", run_id) or not re.fullmatch(r"[0-9]{1,3}", attempt) or int(attempt) < 1:
        print("RUN_ID and RUN_ATTEMPT must be numbers", file=sys.stderr)
        return 2
    if not re.fullmatch(r"[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}", repo):
        print("GITHUB_REPOSITORY is not valid", file=sys.stderr)
        return 2
    out = Out(environ.get("GITHUB_STEP_SUMMARY", ""), environ.get("GITHUB_OUTPUT", ""), environ.get("EVIDENCE_FILE", ""))
    api = api or GhApi()
    if argv[1] == "decide":
        decide_step(api, repo, run_id, int(attempt), out)
    elif argv[1] == "rerun-now":
        rerun_now(api, repo, run_id, int(attempt), out)
    else:
        check(api, repo, run_id, int(attempt), out)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv, os.environ))
