import io
import os
import re
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from datetime import datetime, timedelta, timezone

import run
from helpers import (NOTICE, copy_of, good_job, no_runner_job, no_runner_notes, real_job, recorded,
                     recorded_annotations, waiting_job)

REPO = "acme/widgets"
RUN_ID = "500"
DONE = "2026-12-02T09:00:00Z"
START = datetime(2026, 12, 2, 9, 1, tzinfo=timezone.utc)


def run_record(**changes):
    record = {"id": 500, "run_number": 20, "run_attempt": 1, "path": run.WORKFLOW_PATH, "event": "push", "status": "completed",
              "conclusion": "failure", "head_sha": "aaa", "head_branch": "main", "head_repository": {"full_name": REPO},
              "pull_requests": []}
    record.update(changes)
    return record


class Clock:
    def __init__(self, start=START):
        self.now = start

    def __call__(self):
        return self.now

    def sleep(self, seconds):
        self.now += timedelta(seconds=seconds)


class Sequence(list):
    """Answers of one path, one per call (the last one repeats)."""


class FakeApi:
    """Answers GET paths from a table; a Sequence value is used one item at a time."""

    def __init__(self, table):
        self.table = dict(table)
        self.gets, self.posts = [], []
        self.post_error = None

    def get(self, path):
        self.gets.append(path)
        for key, value in self.table.items():
            if path == key or path.startswith(key + "?"):
                if isinstance(value, Sequence):
                    return value.pop(0) if len(value) > 1 else value[0]
                return value
        raise AssertionError("unexpected GET " + path)

    def post(self, path):
        self.posts.append(path)
        if self.post_error:
            raise self.post_error


def base(attempt=1, jobs=None, notes=None, record=None, extra=None):
    jobs = jobs if jobs is not None else [no_runner_job(1, done=DONE), waiting_job(2), good_job()]
    table = {
        "repos/%s/actions/runs/%s" % (REPO, RUN_ID): record or run_record(run_attempt=attempt),
        "repos/%s/actions/runs/%s/attempts/%d/jobs" % (REPO, RUN_ID, attempt): {"jobs": jobs},
        "repos/%s/check-runs/1/annotations" % REPO: notes if notes is not None else no_runner_notes(),
        "repos/%s/branches/main" % REPO: {"commit": {"sha": "aaa"}},
        "repos/%s/actions/workflows/ci.yml/runs" % REPO: {"workflow_runs": [run_record()]},
    }
    table.update(extra or {})
    return FakeApi(table)


class Capture:
    def __init__(self):
        self.dir = tempfile.TemporaryDirectory()
        self.summary = os.path.join(self.dir.name, "summary.md")
        self.output = os.path.join(self.dir.name, "output")
        self.evidence = os.path.join(self.dir.name, "evidence.json")
        self.out = run.Out(self.summary, self.output, self.evidence)

    def read(self, name):
        path = getattr(self, name)
        if not os.path.exists(path):
            return ""
        with open(path, encoding="utf-8") as handle:
            return handle.read()

    def close(self):
        self.dir.cleanup()


class Base(unittest.TestCase):
    def setUp(self):
        self.cap = Capture()
        self.addCleanup(self.cap.close)
        self.clock = Clock()

    def decide(self, api, attempt=1):
        with redirect_stdout(io.StringIO()) as printed:
            action = run.decide_step(api, REPO, RUN_ID, attempt, self.cap.out, clock=self.clock, sleep=self.clock.sleep, poll=60)
        self.printed = printed.getvalue()
        return action

    def rerun(self, api, attempt=1):
        with redirect_stdout(io.StringIO()) as printed:
            posted = run.rerun_now(api, REPO, RUN_ID, attempt, self.cap.out)
        self.printed = printed.getvalue()
        return posted


class DecideStep(Base):
    def test_waits_for_the_cooldown_then_says_rerun(self):
        api = base()
        self.assertEqual("rerun", self.decide(api))
        self.assertEqual("action=rerun\n", self.cap.read("output"))
        self.assertEqual([], api.posts)
        self.assertGreaterEqual(self.clock.now, datetime(2026, 12, 2, 9, 15, tzinfo=timezone.utc))
        self.assertLess(self.clock.now, datetime(2026, 12, 2, 9, 17, tzinfo=timezone.utc))
        self.assertIn("Rerun 1 of 6", self.cap.read("summary"))

    def test_no_wait_when_the_cooldown_is_over(self):
        self.clock.now = datetime(2026, 12, 2, 12, 0, tzinfo=timezone.utc)
        self.assertEqual("rerun", self.decide(base()))
        self.assertEqual(datetime(2026, 12, 2, 12, 0, tzinfo=timezone.utc), self.clock.now)

    def test_real_failure_says_none_and_why(self):
        api = base(jobs=[no_runner_job(1, done=DONE), real_job()])
        self.assertEqual("none", self.decide(api))
        self.assertEqual("action=none\n", self.cap.read("output"))
        self.assertIn("not rerun", self.cap.read("summary"))
        self.assertIn("Alias tests", self.cap.read("summary"))

    def test_missing_known_message_has_its_own_line(self):
        api = base(notes=[{"annotation_level": "failure", "message": "Canceling since a higher priority waiting request exists"}])
        self.assertEqual("none", self.decide(api))
        self.assertIn("looks like no runner, but the known message is missing: not rerun", self.cap.read("summary"))

    def test_attempt_seven_stops_at_the_limit(self):
        api = base(attempt=7)
        self.assertEqual("none", self.decide(api, attempt=7))
        self.assertIn("6 automatic reruns are done", self.cap.read("summary"))

    def test_a_person_reran_while_waiting(self):
        record = run_record()
        api = base(extra={"repos/%s/actions/runs/%s" % (REPO, RUN_ID): Sequence([record, record, run_record(run_attempt=2, status="in_progress", conclusion=None)])})
        self.assertEqual("none", self.decide(api))
        self.assertIn("A person reran this run (it is at attempt 2 now)", self.cap.read("summary"))

    def test_a_later_attempt_that_passed(self):
        api = base(attempt=2, record=run_record(run_attempt=2, conclusion="success"))
        self.assertEqual("none", self.decide(api, attempt=2))
        self.assertIn("The run passed after 1 automatic rerun", self.cap.read("summary"))

    def test_waits_for_the_attempt_to_finish(self):
        running = run_record(run_attempt=2, status="in_progress", conclusion=None)
        done = run_record(run_attempt=2)
        api = base(attempt=2, extra={"repos/%s/actions/runs/%s" % (REPO, RUN_ID): Sequence([running, running, done])},
                   jobs=[no_runner_job(1, done=DONE)])
        self.assertEqual("rerun", self.decide(api, attempt=2))

    def test_gives_up_when_the_attempt_never_finishes(self):
        running = run_record(status="in_progress", conclusion=None)
        api = base(record=running)
        with redirect_stdout(io.StringIO()):
            action = run.decide_step(api, REPO, RUN_ID, 1, self.cap.out, clock=self.clock, sleep=self.clock.sleep, poll=600, wait_limit=3600)
        self.assertEqual("none", action)
        self.assertIn("Attempt 1 did not finish within 60 minutes (status in_progress)", self.cap.read("summary"))

    def waiting_for_the_rerun(self, run_state, attempt=2):
        api = base(attempt=attempt, record=run_state)
        with redirect_stdout(io.StringIO()):
            action = run.decide_step(api, REPO, RUN_ID, attempt, self.cap.out, clock=self.clock, sleep=self.clock.sleep, poll=600, wait_limit=9000)
        return api, action

    def test_a_rerun_that_was_accepted_but_never_started_ends_with_a_clear_line(self):
        # The rerun call succeeded, but the run stays at the old attempt (finished) and no new attempt appears.
        api, action = self.waiting_for_the_rerun(run_record(run_attempt=1))
        self.assertEqual("none", action)
        self.assertEqual("action=none\n", self.cap.read("output"))
        self.assertIn("No new attempt started within 150 minutes of the rerun request (the run is still at attempt 1)", self.cap.read("summary"))
        self.assertEqual([], api.posts)
        self.assertGreaterEqual(self.clock.now, START + timedelta(seconds=9000))
        self.assertLess(self.clock.now, START + timedelta(seconds=9700))

    def test_a_new_attempt_that_stays_queued_ends_with_a_clear_line(self):
        api, action = self.waiting_for_the_rerun(run_record(run_attempt=2, status="queued", conclusion=None))
        self.assertEqual("none", action)
        self.assertIn("Attempt 2 did not finish within 150 minutes (status queued)", self.cap.read("summary"))
        self.assertEqual([], api.posts)
        self.assertEqual("action=none\n", self.cap.read("output"))

    def test_the_wait_never_loops_for_ever_and_never_posts(self):
        api, action = self.waiting_for_the_rerun(run_record(run_attempt=1, status="queued", conclusion=None), attempt=3)
        self.assertEqual("none", action)
        self.assertEqual([], api.posts)
        self.assertLess(len(api.gets), 40)

    def test_run_problems_block(self):
        cases = {"other workflow": {"path": ".github/workflows/other.yml"}, "scheduled": {"event": "schedule"},
                 "fork": {"head_repository": {"full_name": "someone/widgets"}}, "no repository": {"head_repository": None},
                 "passed": {"conclusion": "success"}, "cancelled": {"conclusion": "cancelled"}}
        for label, change in cases.items():
            with self.subTest(label):
                self.setUp()
                api = base(record=run_record(**change))
                self.assertEqual("none", self.decide(api))
                self.assertEqual("action=none\n", self.cap.read("output"))

    def test_the_decide_step_cannot_rerun(self):
        api = base()
        self.decide(api)
        self.assertEqual([], api.posts)


class RerunNow(Base):
    def test_posts_for_a_clean_case(self):
        api = base()
        self.assertTrue(self.rerun(api))
        self.assertEqual(["repos/%s/actions/runs/%s/rerun-failed-jobs" % (REPO, RUN_ID)], api.posts)
        self.assertEqual("posted=yes\n", self.cap.read("output"))

    def test_no_post_while_the_run_is_going(self):
        api = base(record=run_record(status="in_progress", conclusion=None))
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("has not finished", self.cap.read("summary"))

    def test_no_post_when_a_person_reran(self):
        api = base(record=run_record(run_attempt=2))
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertEqual("posted=no\n", self.cap.read("output"))
        self.assertIn("A person reran this run", self.cap.read("summary"))

    def test_newer_push_on_the_branch_tip(self):
        api = base(extra={"repos/%s/branches/main" % REPO: {"commit": {"sha": "bbb"}}})
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("A newer run exists", self.cap.read("summary"))

    def test_newer_run_of_the_same_branch(self):
        listing = {"workflow_runs": [run_record(id=501, run_number=21, status="in_progress", conclusion=None), run_record()]}
        api = base(extra={"repos/%s/actions/workflows/ci.yml/runs" % REPO: listing})
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("A newer run exists in the same group", self.cap.read("summary"))

    def test_another_run_that_is_still_going(self):
        listing = {"workflow_runs": [run_record(id=499, run_number=19, status="queued", conclusion=None)]}
        api = base(extra={"repos/%s/actions/workflows/ci.yml/runs" % REPO: listing})
        self.assertFalse(self.rerun(api))
        self.assertIn("still going", self.cap.read("summary"))

    def test_older_finished_runs_do_not_block(self):
        listing = {"workflow_runs": [run_record(), run_record(id=499, run_number=19)]}
        api = base(extra={"repos/%s/actions/workflows/ci.yml/runs" % REPO: listing})
        self.assertTrue(self.rerun(api))

    def test_unreadable_run_numbers_block(self):
        listing = {"workflow_runs": [run_record(id=501, run_number="x")]}
        api = base(extra={"repos/%s/actions/workflows/ci.yml/runs" % REPO: listing})
        self.assertFalse(self.rerun(api))

    def pull_request(self, **pull):
        record = run_record(event="pull_request", head_branch="feature/x", pull_requests=[{"number": 7}])
        table = {"repos/%s/actions/runs/%s" % (REPO, RUN_ID): record,
                 "repos/%s/pulls/7" % REPO: dict({"state": "open", "head": {"sha": "aaa"}}, **pull),
                 "repos/%s/actions/workflows/ci.yml/runs" % REPO: {"workflow_runs": [record]}}
        return base(record=record, extra=table)

    def test_pull_request_in_order(self):
        self.assertTrue(self.rerun(self.pull_request()))

    def test_pull_request_with_a_newer_commit(self):
        api = self.pull_request(head={"sha": "ccc"})
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("A newer run exists", self.cap.read("summary"))

    def test_a_newer_pr_push_still_stops_the_sixth_retry(self):
        api = self.pull_request(head={"sha": "ccc"})
        path = "repos/%s/actions/runs/%s" % (REPO, RUN_ID)
        api.table[path] = dict(api.table[path], run_attempt=6)
        self.assertFalse(self.rerun(api, attempt=6))
        self.assertEqual([], api.posts)
        self.assertEqual("posted=no\n", self.cap.read("output"))

    def test_closed_pull_request(self):
        api = self.pull_request(state="closed")
        self.assertFalse(self.rerun(api))
        self.assertIn("no longer open", self.cap.read("summary"))

    def test_pull_request_that_cannot_be_found(self):
        record = run_record(event="pull_request", head_branch="feature/x", pull_requests=[])
        api = base(record=record, extra={"repos/%s/actions/runs/%s" % (REPO, RUN_ID): record})
        self.assertFalse(self.rerun(api))
        self.assertIn("no pull request or to more than one", self.cap.read("summary"))

    def test_a_run_with_two_pull_requests_is_not_rerun(self):
        record = run_record(event="pull_request", head_branch="feature/x", pull_requests=[{"number": 7}, {"number": 8}])
        api = base(record=record, extra={"repos/%s/actions/runs/%s" % (REPO, RUN_ID): record})
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("no pull request or to more than one", self.cap.read("summary"))

    def test_branch_names_are_checked_before_use(self):
        for branch in ("a b", "x;rm", "../x", "", None, "x" * 300):
            with self.subTest(branch=branch):
                self.setUp()
                record = run_record(head_branch=branch)
                api = base(record=record)
                self.assertFalse(self.rerun(api))
                self.assertEqual([], api.posts)

    def test_a_refused_rerun_is_reported_without_api_text(self):
        api = base()
        api.post_error = subprocess.CalledProcessError(1, "gh", stderr="::error::boom\nsecret text")
        self.assertFalse(self.rerun(api))
        self.assertEqual("posted=no\n", self.cap.read("output"))
        self.assertNotIn("boom", self.cap.read("summary") + self.printed)

    def test_the_rerun_step_reads_no_job_text(self):
        api = base()
        self.rerun(api)
        self.assertFalse([path for path in api.gets if "/jobs" in path or "annotations" in path])


class SameGroup(Base):
    """Only runs of this repository that share the concurrency group of ci.yml can hold up a rerun."""
    FORK = {"full_name": "someone/widgets"}

    def push_listing(self, *others):
        return base(extra={"repos/%s/actions/workflows/ci.yml/runs" % REPO: {"workflow_runs": [run_record()] + list(others)}})

    def pull_listing(self, *others):
        record = run_record(event="pull_request", head_branch="feature/x", pull_requests=[{"number": 7}])
        table = {"repos/%s/actions/runs/%s" % (REPO, RUN_ID): record,
                 "repos/%s/pulls/7" % REPO: {"state": "open", "head": {"sha": "aaa"}},
                 "repos/%s/actions/workflows/ci.yml/runs" % REPO: {"workflow_runs": [record] + list(others)}}
        return base(record=record, extra=table)

    def newer(self, **changes):
        values = {"id": 501, "run_number": 21, "status": "in_progress", "conclusion": None}
        values.update(changes)
        return run_record(**values)

    def test_a_newer_fork_run_on_a_branch_with_the_same_name_does_not_hold_up_a_push_rerun(self):
        api = self.push_listing(self.newer(head_repository=self.FORK))
        self.assertTrue(self.rerun(api))
        self.assertEqual(1, len(api.posts))

    def test_a_newer_run_of_this_repository_holds_up_a_push_rerun(self):
        api = self.push_listing(self.newer())
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)

    def test_a_manual_run_of_the_branch_holds_up_a_push_rerun(self):
        api = self.push_listing(self.newer(event="workflow_dispatch"))
        self.assertFalse(self.rerun(api))

    def test_a_pull_request_run_of_the_same_name_is_another_group_for_a_push_rerun(self):
        api = self.push_listing(self.newer(event="pull_request", pull_requests=[{"number": 7}]))
        self.assertTrue(self.rerun(api))

    def test_a_run_without_repository_data_is_ignored(self):
        api = self.push_listing(self.newer(head_repository=None))
        self.assertTrue(self.rerun(api))

    def test_a_newer_fork_run_does_not_hold_up_a_pull_request_rerun(self):
        api = self.pull_listing(self.newer(event="pull_request", head_branch="feature/x", head_repository=self.FORK, pull_requests=[{"number": 7}]))
        self.assertTrue(self.rerun(api))

    def test_a_newer_run_of_the_same_pull_request_holds_up_its_rerun(self):
        api = self.pull_listing(self.newer(event="pull_request", head_branch="feature/x", pull_requests=[{"number": 7}]))
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)

    def test_a_run_of_another_pull_request_does_not_hold_up_the_rerun(self):
        api = self.pull_listing(self.newer(event="pull_request", head_branch="feature/x", pull_requests=[{"number": 8}]))
        self.assertTrue(self.rerun(api))

    def test_a_push_run_is_another_group_for_a_pull_request_rerun(self):
        api = self.pull_listing(self.newer(head_branch="feature/x"))
        self.assertTrue(self.rerun(api))

    def test_a_push_run_that_lists_the_pull_request_is_still_another_group(self):
        api = self.pull_listing(self.newer(head_branch="feature/x", pull_requests=[{"number": 7}]))
        self.assertTrue(self.rerun(api))

    def test_a_newer_run_of_this_repository_without_a_pull_request_link_holds_up_the_rerun(self):
        api = self.pull_listing(self.newer(event="pull_request", head_branch="feature/x", pull_requests=[]))
        self.assertFalse(self.rerun(api))
        self.assertEqual([], api.posts)
        self.assertIn("no pull request link, so it may be in the same group", self.cap.read("summary"))

    def test_an_older_finished_run_without_a_pull_request_link_does_not(self):
        api = self.pull_listing(self.newer(id=499, run_number=19, status="completed", conclusion="failure", event="pull_request", head_branch="feature/x", pull_requests=[]))
        self.assertTrue(self.rerun(api))

    def test_an_older_run_without_a_pull_request_link_that_is_still_going_holds_it_up(self):
        api = self.pull_listing(self.newer(id=499, run_number=19, event="pull_request", head_branch="feature/x", pull_requests=[]))
        self.assertFalse(self.rerun(api))
        self.assertIn("still going and may be in the same group", self.cap.read("summary"))

    def test_a_fork_run_without_a_pull_request_link_is_ignored(self):
        api = self.pull_listing(self.newer(event="pull_request", head_branch="feature/x", head_repository=self.FORK, pull_requests=[]))
        self.assertTrue(self.rerun(api))

    def test_a_pull_request_run_without_a_link_is_another_group_for_a_push_rerun(self):
        api = self.push_listing(self.newer(event="pull_request", pull_requests=[]))
        self.assertTrue(self.rerun(api))

    def test_an_older_run_that_is_still_going_of_the_same_group_holds_it_up(self):
        api = self.push_listing(self.newer(id=499, run_number=19))
        self.assertFalse(self.rerun(api))

    def test_a_long_chain_of_another_pr_does_not_hold_up_the_sixth_retry(self):
        other = self.newer(event="pull_request", pull_requests=[{"number": 8}])
        api = self.pull_listing(other)
        path = "repos/%s/actions/runs/%s" % (REPO, RUN_ID)
        api.table[path] = dict(api.table[path], run_attempt=6)
        self.assertTrue(self.rerun(api, attempt=6))
        self.assertEqual(1, len(api.posts))


class Output(Base):
    def test_only_fixed_words_can_be_written(self):
        for name, value, allowed in (("action", "rerun\naction=none", run.ACTIONS), ("action", "x", run.ACTIONS), ("Bad", "none", run.ACTIONS),
                                     ("posted", "maybe", ("yes", "no"))):
            with self.subTest(value=value):
                with self.assertRaises(ValueError):
                    self.cap.out.output(name, value, allowed)
        self.assertEqual("", self.cap.read("output"))

    def test_hostile_job_names_reach_neither_stdout_commands_nor_files(self):
        name = "x::set-output name=action::rerun\naction=rerun%0Aaction=rerun `x` <b>"
        jobs = [no_runner_job(1, name=name, done=DONE), waiting_job(2, name=name), real_job(3, name=name)]
        api = base(jobs=jobs)
        self.assertEqual("none", self.decide(api))
        self.assertEqual("action=none\n", self.cap.read("output"))
        commands = [line for line in self.printed.splitlines() if line.startswith("::")]
        self.assertEqual(0, len(commands) % 2)
        self.assertTrue(commands)
        for stop, resume in zip(commands[0::2], commands[1::2]):
            self.assertRegex(stop, r"^::stop-commands::[0-9a-f]{32}$")
            self.assertEqual("::" + stop.split("::")[2] + "::", resume)
        for line in self.cap.read("summary").splitlines():
            self.assertFalse(line.startswith("::"))
        self.assertNotRegex(self.cap.read("summary"), r"[`<>%]|::")

    def test_hostile_annotation_text_is_never_printed(self):
        notes = [{"annotation_level": "failure", "message": run.decide.NO_RUNNER_TEXT + " ::add-mask::secret\nmore"}]
        api = base(notes=notes)
        self.assertEqual("rerun", self.decide(api))
        self.assertNotIn("add-mask", self.printed + self.cap.read("summary") + self.cap.read("evidence"))

    def test_evidence_is_saved(self):
        self.decide(base())
        self.assertIn('"no_runner"', self.cap.read("evidence"))


class CheckOnly(Base):
    def test_check_reports_and_never_posts(self):
        api = base()
        with redirect_stdout(io.StringIO()):
            decision = run.check(api, REPO, RUN_ID, 1, self.cap.out)
        self.assertEqual("rerun", decision["action"])
        self.assertEqual([], api.posts)
        self.assertIn("would be rerun after 09:15 UTC (rerun 1 of 6)", self.cap.read("summary"))

    def test_check_on_recorded_runs(self):
        for run_id, word in (("46914610797", "would be rerun"), ("46141677905", "would not be rerun")):
            with self.subTest(run=run_id):
                self.setUp()
                jobs = recorded(run_id)
                table = {"repos/%s/actions/runs/%s/attempts/1/jobs" % (REPO, run_id): {"jobs": jobs}}
                for job_id, notes in recorded_annotations().items():
                    table["repos/%s/check-runs/%s/annotations" % (REPO, job_id)] = notes
                api = FakeApi(table)
                with redirect_stdout(io.StringIO()):
                    run.check(api, REPO, run_id, 1, self.cap.out)
                self.assertIn(word, self.cap.read("summary"))
                self.assertEqual([], api.posts)


class Arguments(unittest.TestCase):
    def call(self, argv, **env):
        values = {"RUN_ID": "5", "RUN_ATTEMPT": "1", "GITHUB_REPOSITORY": REPO}
        values.update(env)
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            return run.main(["run.py"] + argv, values, api=FakeApi({}))

    def test_bad_input_is_refused_before_any_call(self):
        for env in ({"RUN_ID": "5; rm"}, {"RUN_ID": ""}, {"RUN_ID": "-1"}, {"RUN_ID": "$(x)"}, {"RUN_ATTEMPT": "0"}, {"RUN_ATTEMPT": "a"},
                    {"RUN_ATTEMPT": "1000"}, {"GITHUB_REPOSITORY": "a b/c"}, {"GITHUB_REPOSITORY": "x"}):
            with self.subTest(env=env):
                self.assertEqual(2, self.call(["check"], **env))

    def test_unknown_mode_is_refused(self):
        self.assertEqual(2, self.call(["rerun"]))
        self.assertEqual(2, self.call([]))

    def test_digits_with_a_newline_are_refused(self):
        self.assertEqual(2, self.call(["check"], RUN_ID="5\n"))


if __name__ == "__main__":
    unittest.main()
