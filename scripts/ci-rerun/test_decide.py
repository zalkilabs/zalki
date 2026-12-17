import unittest

import decide
import run as runner
from helpers import (NO_RUNNER, copy_of, good_job, no_runner_job, no_runner_notes, real_job, recorded,
                     recorded_annotations, step, waiting_job, load)


def run(jobs, notes=None, attempt=1):
    return decide.decide(jobs, notes if notes is not None else {}, attempt, runner.MAX_RERUNS)


class RecordedRuns(unittest.TestCase):
    """Real job data of runs that lost jobs to a missing runner, and of one real failure."""

    def decision(self, run_id, attempt=1):
        return run(recorded(run_id), recorded_annotations(), attempt)

    def test_rerun_cases(self):
        for run_id, no_runner, waiting in (("46843501358", 2, 0), ("46864266977", 2, 2), ("46914610797", 1, 3), ("46718117353", 3, 2)):
            with self.subTest(run=run_id):
                result = self.decision(run_id)
                kinds = [job["kind"] for job in result["jobs"]]
                self.assertEqual("rerun", result["action"], result["reason"])
                self.assertEqual(no_runner, kinds.count("no_runner"))
                self.assertEqual(waiting, kinds.count("prerequisite"))
                self.assertEqual(len(kinds), no_runner + waiting)
                self.assertRegex(result["last_cancel"], r"^2026-12-0\dT\d\d:\d\d:\d\dZ$")

    def test_prerequisite_job_of_the_controls_is_recognised(self):
        result = self.decision("46914610797")
        controls = [job for job in result["jobs"] if job["name"] == "Focused mutation controls (macos-latest)"]
        self.assertEqual(["prerequisite"], [job["kind"] for job in controls])

    def test_real_failure_blocks_the_rerun(self):
        result = self.decision("46141677905")
        self.assertEqual("stop", result["action"])
        self.assertEqual("real_failure", result["code"])
        self.assertIn("Alias tests", result["reason"])

    def test_the_limit_stops_after_six_reruns(self):
        self.assertEqual("rerun", self.decision("46914610797", attempt=6)["action"])
        result = self.decision("46914610797", attempt=7)
        self.assertEqual(("stop", "limit"), (result["action"], result["code"]))

    def test_a_second_attempt_that_lost_jobs_again(self):
        jobs = recorded("46470568824", attempt=2)
        result = run(jobs, recorded_annotations(), attempt=2)
        kinds = sorted(job["kind"] for job in result["jobs"])
        self.assertEqual(["no_runner", "no_runner", "prerequisite"], kinds)
        self.assertEqual("rerun", result["action"])
        self.assertEqual("limit", run(jobs, recorded_annotations(), attempt=7)["code"])

    def test_last_cancel_is_the_latest_never_started_job(self):
        jobs = [no_runner_job(1, done="2026-12-02T09:00:00Z"), no_runner_job(2, "Packaging", done="2026-12-02T09:05:00Z")]
        notes = {"1": no_runner_notes(), "2": no_runner_notes()}
        self.assertEqual("2026-12-02T09:05:00Z", run(jobs, notes)["last_cancel"])


class CurrentLayouts(unittest.TestCase):
    def test_recent_recorded_capacity_failures_remain_eligible(self):
        notes = load("annotations-50119660233.json")
        for attempt, counts in ((1, (2, 1)), (2, (1, 2))):
            with self.subTest(attempt=attempt):
                result = run(recorded("50119660233", attempt), notes, attempt)
                kinds = [j["kind"] for j in result["jobs"]]
                self.assertEqual("rerun", result["action"], result["reason"])
                self.assertEqual(counts, (kinds.count("no_runner"), kinds.count("prerequisite")))

    def test_synthetic_combined_job_outcomes(self):
        fixture = load("combined-macos-jobs.json")
        self.assertTrue(fixture["synthetic"])
        for case in fixture["scenarios"]:
            with self.subTest(case=case["name"]):
                result = run(case["jobs"], case["annotations"])
                self.assertEqual(case["expected"], result["code"])
                self.assertEqual("rerun" if case["expected"] == "rerun" else "stop", result["action"])


class NeverStarted(unittest.TestCase):
    def one(self, job, notes):
        return run([job, good_job()], {str(job["id"]): notes})

    def test_plain_case_reruns(self):
        self.assertEqual("rerun", self.one(no_runner_job(), no_runner_notes())["action"])

    def test_a_runner_name_blocks(self):
        job = no_runner_job()
        job["runner_name"] = "GitHub Actions 5"
        self.assertEqual("real_failure", self.one(job, no_runner_notes())["code"])

    def test_a_runner_group_blocks(self):
        job = no_runner_job()
        job["runner_group_name"] = "GitHub Actions"
        self.assertEqual("real_failure", self.one(job, no_runner_notes())["code"])

    def test_one_step_blocks(self):
        job = no_runner_job()
        job["steps"] = [step("Set up job", "success")]
        self.assertEqual("real_failure", self.one(job, no_runner_notes())["code"])

    def test_missing_steps_list_blocks(self):
        job = no_runner_job()
        del job["steps"]
        self.assertEqual("real_failure", self.one(job, no_runner_notes())["code"])

    def test_a_job_cancelled_by_a_newer_run_has_no_runner_message(self):
        notes = [{"annotation_level": "failure", "message": "Canceling since a higher priority waiting request for ci-1 exists"}]
        result = self.one(no_runner_job(), notes)
        self.assertEqual(("stop", "text_missing"), (result["action"], result["code"]))
        self.assertIn("known message is missing", result["reason"])

    def test_no_annotation_at_all_is_the_missing_message_case(self):
        self.assertEqual("text_missing", self.one(no_runner_job(), [])["code"])

    def test_the_message_must_start_the_text(self):
        notes = [{"annotation_level": "failure", "message": "Note: " + NO_RUNNER}]
        self.assertEqual("text_missing", self.one(no_runner_job(), notes)["code"])

    def test_malformed_annotations_block(self):
        for notes in ("text", {"message": NO_RUNNER}, [None, "x", 3], None):
            with self.subTest(notes=notes):
                self.assertEqual("text_missing", self.one(no_runner_job(), notes)["code"])

    def test_the_message_must_be_a_failure_annotation(self):
        notes = [{"annotation_level": "notice", "message": NO_RUNNER}]
        self.assertEqual("text_missing", self.one(no_runner_job(), notes)["code"])

    def test_a_job_that_started_and_prints_the_message_is_not_a_missing_runner(self):
        job = real_job()
        notes = [{"annotation_level": "failure", "message": NO_RUNNER}]
        result = run([job, no_runner_job(1)], {"1": no_runner_notes(), "3": notes})
        self.assertEqual("real_failure", result["code"])

    def test_cancelled_by_a_person_after_start_blocks(self):
        job = real_job()
        job["conclusion"] = "cancelled"
        self.assertEqual("stop", run([job, no_runner_job(1)], {"1": no_runner_notes()})["action"])


class WaitedForOthers(unittest.TestCase):
    def combined(self, waiting):
        return run([no_runner_job(1), waiting], {"1": no_runner_notes()})

    def test_plain_case_reruns(self):
        self.assertEqual("rerun", self.combined(waiting_job())["action"])

    def test_a_failed_work_step_blocks(self):
        job = waiting_job()
        job["steps"][3]["conclusion"] = "failure"
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_a_work_step_that_succeeded_blocks(self):
        job = waiting_job()
        job["steps"][3]["conclusion"] = "success"
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_a_failed_checkout_blocks(self):
        job = waiting_job()
        job["steps"][1]["conclusion"] = "failure"
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_two_gate_steps_block(self):
        job = waiting_job()
        job["steps"].insert(4, step("Require completed other things", "failure"))
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_a_second_gate_step_that_was_skipped_blocks(self):
        job = waiting_job()
        job["steps"].insert(4, step("Require completed other things", "skipped"))
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_a_gate_step_that_passed_blocks(self):
        job = waiting_job()
        job["steps"][2]["conclusion"] = "success"
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_no_gate_step_blocks(self):
        job = waiting_job()
        job["steps"][2]["name"] = "Check things"
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_a_skipped_step_before_the_gate_blocks(self):
        job = waiting_job()
        job["steps"].insert(1, step("Run something optional", "skipped"))
        self.assertEqual("real_failure", self.combined(job)["code"])

    def test_receipt_upload_may_fail(self):
        job = waiting_job()
        job["steps"].insert(4, step("Retain Darwin focused control receipts", "failure"))
        self.assertEqual("rerun", self.combined(job)["action"])

    def test_unknown_step_conclusion_after_the_gate_blocks(self):
        for name, state in (("Retain receipts", "timed_out"), ("Post Run x", "weird"), ("Complete job", "cancelled")):
            with self.subTest(step=name):
                job = waiting_job()
                job["steps"].insert(4, step(name, state))
                self.assertEqual("real_failure", self.combined(job)["code"])

    def test_without_a_never_started_job_nothing_is_rerun(self):
        result = run([waiting_job(), good_job()])
        self.assertEqual(("stop", "no_runner_job"), (result["action"], result["code"]))

    def test_a_waiting_job_that_timed_out_blocks(self):
        job = waiting_job(conclusion="timed_out")
        self.assertEqual("real_failure", self.combined(job)["code"])


class ClosedLists(unittest.TestCase):
    def test_unknown_job_conclusions_block(self):
        for state in ("startup_failure", "action_required", "stale", "neutral", "timed_out", "future_value", "", "failure"):
            with self.subTest(conclusion=state):
                job = real_job()
                job["conclusion"] = state
                result = run([no_runner_job(1), job], {"1": no_runner_notes()})
                self.assertEqual("stop", result["action"])

    def test_a_job_without_result_blocks(self):
        job = real_job()
        job["conclusion"] = None
        self.assertEqual("unfinished", run([no_runner_job(1), job], {"1": no_runner_notes()})["code"])

    def test_bad_input_blocks(self):
        for bad in (None, [], {}, "x", [1], [None]):
            with self.subTest(jobs=bad):
                self.assertEqual("stop", run(bad)["action"])

    def test_no_failed_job_blocks(self):
        self.assertEqual("no_failed_job", run([good_job()])["code"])

    def test_skipped_jobs_are_not_failures(self):
        skipped = good_job(5, "Windows vet")
        skipped["conclusion"] = "skipped"
        self.assertEqual("rerun", run([no_runner_job(1), skipped], {"1": no_runner_notes()})["action"])

    def test_a_missing_end_time_blocks(self):
        job = no_runner_job()
        del job["completed_at"]
        self.assertEqual("stop", run([job], {"1": no_runner_notes()})["action"])


class HostileText(unittest.TestCase):
    NAMES = ("x::set-output name=action::rerun\naction=rerun", "a%0Ab%0D", "`tick` <b>html</b> [link](http://x) | pipe", "::stop-commands::abc",
             "line1\r\nline2", "y" * 500, "\u202eright-to-left", "$(touch /tmp/x) ${{ secrets.X }}")

    def test_names_are_cleaned_everywhere(self):
        for name in self.NAMES:
            with self.subTest(name=name[:20]):
                waiting = waiting_job(name=name)
                waiting["steps"][1]["name"] = name
                real = real_job(name=name)
                real["steps"][1]["name"] = name
                for jobs in ([no_runner_job(1, name=name), waiting], [no_runner_job(1), real]):
                    result = run(jobs, {"1": no_runner_notes()})
                    text = repr(result["jobs"]) + result["reason"]
                    for bad in ("::", "\n", "\r", "`", "<", ">", "|", "%", "[", "$", "{", "\u202e"):
                        self.assertNotIn(bad, " ".join(entry["name"] + entry["note"] for entry in result["jobs"]) + result["reason"])
                    self.assertLessEqual(max(len(entry["name"]) for entry in result["jobs"]), 80)
                    self.assertTrue(text)

    def test_a_crafted_name_cannot_change_the_decision(self):
        name = "x::set-output name=action::rerun\naction=rerun"
        result = run([real_job(name=name)])
        self.assertEqual(("stop", "real_failure"), (result["action"], result["code"]))


if __name__ == "__main__":
    unittest.main()
