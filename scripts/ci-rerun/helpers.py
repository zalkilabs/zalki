"""Shared test helpers: recorded runs and small job builders."""
import copy
import json
import os

HERE = os.path.dirname(os.path.abspath(__file__))
NOTICE = "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times."
NO_RUNNER = "The job was not acquired by Runner of type hosted even after multiple attempts"


def load(name):
    with open(os.path.join(HERE, "fixtures", name), encoding="utf-8") as handle:
        return json.load(handle)


def recorded(run_id, attempt=1):
    return load("run-%s-attempt-%d.json" % (run_id, attempt))["jobs"]


def recorded_annotations():
    return load("annotations.json")


def step(name, conclusion, number=1):
    return {"name": name, "status": "completed", "conclusion": conclusion, "number": number}


def no_runner_job(job_id=1, name="Lint (macos-latest)", done="2026-12-02T09:00:00Z"):
    return {"id": job_id, "name": name, "conclusion": "cancelled", "runner_name": "", "runner_group_name": "",
            "steps": [], "completed_at": done}


def no_runner_notes():
    return [{"annotation_level": "failure", "message": NO_RUNNER}, {"annotation_level": "notice", "message": NOTICE}]


def waiting_job(job_id=2, name="Test (macos-latest)", **changes):
    """A job that stopped at its "Require completed ..." step (the shape of a job that waited for others)."""
    job = {"id": job_id, "name": name, "conclusion": "failure", "runner_name": "GitHub Actions 1", "runner_group_name": "GitHub Actions",
           "completed_at": "2026-12-02T09:20:00Z",
           "steps": [step("Set up job", "success"),
                     step("Run actions/checkout@abc", "success"),
                     step("Require completed aliases, reporter, both owning tests and both focused controls", "failure"),
                     step("Run make fmt-check test-required vet", "skipped"),
                     step("Post Run actions/checkout@abc", "success"),
                     step("Complete job", "success")]}
    job.update(changes)
    return job


def real_job(job_id=3, name="Alias tests (macos-latest)"):
    return {"id": job_id, "name": name, "conclusion": "failure", "runner_name": "GitHub Actions 2", "runner_group_name": "GitHub Actions",
            "completed_at": "2026-12-02T09:10:00Z",
            "steps": [step("Set up job", "success"), step("Run the required suite", "failure"), step("Complete job", "success")]}


def good_job(job_id=9, name="Workflow lint"):
    return {"id": job_id, "name": name, "conclusion": "success", "runner_name": "GitHub Actions 3", "runner_group_name": "GitHub Actions",
            "steps": [step("Set up job", "success"), step("Complete job", "success")]}


def copy_of(value):
    return copy.deepcopy(value)
