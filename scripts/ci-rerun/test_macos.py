"""Check real workflow gate scripts and the two combined macOS jobs."""
import collections
import json
import os
import re
import subprocess
import unittest

import decide
import run
from helpers import good_job, no_runner_job, no_runner_notes, step
from test_workflow import CI, RERUN, ROOT, jobs_of, read

JOBS = jobs_of(CI)
BAD = ("failure", "skipped", "cancelled", "", "unknown")


def steps_of(block):
    return re.split(r"^      - ", block.split("    steps:\n", 1)[1], flags=re.M)[1:]


def field(body, name):
    match = re.search(r"^(?:|        )" + re.escape(name) + r": ([^\n]+)$", body, flags=re.M)
    return match.group(1) if match else ""


def block_field(body, name):
    marker = "        " + name + ":\n"
    if marker not in body:
        return ""
    lines = []
    for line in body.split(marker, 1)[1].splitlines():
        if not line.startswith("          "):
            break
        lines.append(line[10:])
    return "\n".join(lines).rstrip()


def script_of(body):
    value = field(body, "run")
    return block_field(body.replace("        run: |\n", "        script:\n"), "script") if value == "|" else value


def by_id(job, name):
    values = [s for s in steps_of(JOBS[job]) if field(s, "id") == name]
    if len(values) != 1:
        raise AssertionError((job, name, len(values)))
    return values[0]


def env_of(body):
    return dict(line.split(": ", 1) for line in block_field(body, "env").splitlines())


def execute(body, values):
    return subprocess.run(["/bin/bash", "-e", "-c", script_of(body)],
                          env={"PATH": "/usr/bin:/bin", "LANG": "C", **values},
                          capture_output=True, text=True, timeout=5).returncode


def signature(body):
    return field(body, "uses"), script_of(body), block_field(body, "env"), block_field(body, "with")


class Coverage(unittest.TestCase):
    def test_every_previous_work_command_and_report_is_preserved(self):
        path = os.path.join(ROOT, "scripts", "ci-rerun", "fixtures", "macos-coverage.json")
        with open(path, encoding="utf-8") as handle:
            expected = json.load(handle)
        for job, phases in (("unraced-darwin", ("owning", "controls")), ("lint-darwin", ("lint", "alias"))):
            wanted = [signature(s) for phase in phases
                      for s in (expected[phase][2:] if phase == "controls" else expected[phase])]
            actual = [signature(s) for s in steps_of(JOBS[job])]
            # Shared preparation runs once; retain every suite, command and report.
            self.assertEqual(collections.Counter(wanted), collections.Counter(s for s in actual if s in wanted), job)
            cursor = 0
            for item in wanted:
                cursor = actual.index(item, cursor) + 1

    def test_required_check_names_and_three_macos_jobs(self):
        names, mac = [], []
        for job, body in JOBS.items():
            name = re.search(r"^    name: (.+)$", body, flags=re.M).group(1)
            matrix = re.search(r"^        os: \[([^]]+)\]", body, flags=re.M)
            systems = [x.strip() for x in matrix.group(1).split(",")] if matrix else []
            names.extend(name.replace("${{ matrix.os }}", system) for system in systems) if systems else names.append(name)
            if "    runs-on: macos-latest\n" in body or "macos-latest" in systems:
                mac.append(job)
        self.assertEqual({"test", "lint-darwin", "unraced-darwin"}, set(mac))
        for name in ("Test (macos-latest)", "Test (ubuntu-latest)", "Lint (macos-latest)", "Lint (ubuntu-latest)", "Workflow lint", "Packaging"):
            self.assertEqual(1, names.count(name), name)
        self.assertIn("    uses: ./.github/workflows/security.yml", JOBS["vulnerabilities"])
        security = read(".github", "workflows", "security.yml")
        self.assertIn("name: Scan macOS (${{ matrix.arch }})", security)
        self.assertIn("arch: [amd64, arm64]", security)

    def test_linux_work_is_still_separate(self):
        self.assertIn("os: [ubuntu-latest]", JOBS["test-alias"])
        self.assertIn("os: [ubuntu-latest]", JOBS["lint"])
        self.assertIn("needs: [unraced-linux]", JOBS["fault-controls-linux"])
        self.assertNotIn("fault-controls-darwin", JOBS)
        for body in steps_of(JOBS["lint"]):
            self.assertNotIn("checkpoint", script_of(body))
        self.assertNotIn("if: matrix.os", JOBS["lint"])

    def test_manual_checkpoint_and_release_caller_are_retained(self):
        for name in ("checkpoint_fixtures", "checkpoint_capture"):
            self.assertEqual("github.event_name == 'workflow_dispatch'", field(by_id("lint-darwin", name), "if"))
        release = read(".github", "workflows", "release.yml")
        self.assertIn("    uses: ./.github/workflows/ci.yml\n", jobs_of(release)["checks"])
        self.assertIn("    needs: [version, checks]\n", jobs_of(release)["build"])


class PhaseResults(unittest.TestCase):
    def check_gate(self, body):
        values = {name: "success" for name in env_of(body)}
        self.assertEqual(0, execute(body, values))
        for name in values:
            for value in BAD:
                with self.subTest(name=name, value=value):
                    self.assertNotEqual(0, execute(body, {**values, name: value}))

    def test_all_owning_control_outcomes_are_required(self):
        self.check_gate(by_id("unraced-darwin", "owning_controls_result"))

    def test_lint_and_alias_fail_independently_without_hiding_each_other(self):
        self.check_gate(by_id("lint-darwin", "lint_alias_result"))
        modules = by_id("lint-darwin", "alias_modules")
        suite = by_id("lint-darwin", "alias_suite")
        for body in (modules, suite):
            self.assertIn("!cancelled()", field(body, "if"))
        self.assertIn("steps.checkout.outcome == 'success'", field(modules, "if"))
        self.assertIn("steps.setup_go.outcome == 'success'", field(modules, "if"))
        self.assertIn("steps.alias_modules.outcome == 'success'", field(suite, "if"))
        self.assertNotIn("lint_result", field(suite, "if"))

    def test_owning_failure_skips_controls_and_never_passes_the_gate(self):
        bodies = steps_of(JOBS["unraced-darwin"])
        at = bodies.index(by_id("unraced-darwin", "owning_suite"))
        controls = by_id("unraced-darwin", "controls_suite")
        self.assertLess(at, bodies.index(controls))
        for body in bodies[at + 1:bodies.index(controls) + 1]:
            if field(body, "name").startswith("Retain "):
                self.assertEqual("always()", field(body, "if"))
            else:
                self.assertIn(field(body, "if"), ("", "success()"))
        self.assertNotIn("continue-on-error", JOBS["unraced-darwin"])
        self.assertNotIn("continue-on-error", JOBS["lint-darwin"])
        self.assertNotEqual(0, execute(by_id("unraced-darwin", "owning_controls_result"),
                                      {"OWNING_RESULT": "failure", "CONTROLS_RESULT": "skipped"}))

    def test_preparation_evidence_and_manual_checkpoint_are_required(self):
        body = by_id("lint-darwin", "lint_result")
        self.assertIn("!cancelled()", field(body, "if"))
        values = {name: "success" for name in env_of(body)}
        values.update(CHECKPOINT_REQUIRED="false", CHECKPOINT_FIXTURES_RESULT="skipped", CHECKPOINT_CAPTURE_RESULT="skipped")
        self.assertEqual(0, execute(body, values))
        mandatory = [name for name in values if not name.startswith("CHECKPOINT_")]
        for name in mandatory:
            for bad in BAD:
                with self.subTest(name=name, bad=bad):
                    self.assertNotEqual(0, execute(body, {**values, name: bad}))
        manual = {**values, "CHECKPOINT_REQUIRED": "true", "CHECKPOINT_FIXTURES_RESULT": "success", "CHECKPOINT_CAPTURE_RESULT": "success"}
        self.assertEqual(0, execute(body, manual))
        for name in ("CHECKPOINT_FIXTURES_RESULT", "CHECKPOINT_CAPTURE_RESULT"):
            for bad in BAD:
                self.assertNotEqual(0, execute(body, {**manual, name: bad}))

    def test_final_test_checks_each_part_and_its_job(self):
        body, = (s for s in steps_of(JOBS["test"]) if field(s, "name").startswith("Require completed aliases"))
        self.check_gate(body)
        refs = env_of(body)
        for value in ("${{ needs['lint-darwin'].result }}", "${{ needs['lint-darwin'].outputs.alias_result }}",
                      "${{ needs['unraced-darwin'].result }}", "${{ needs['unraced-darwin'].outputs.owning_result }}",
                      "${{ needs['unraced-darwin'].outputs.controls_result }}"):
            self.assertIn(value, refs.values())
        for job, outputs in (("lint-darwin", ("lint_result", "alias_result")), ("unraced-darwin", ("owning_result", "controls_result"))):
            for output in outputs:
                self.assertRegex(JOBS[job], r"(?m)^      " + output + r": \$\{\{ steps\.[a-z_]+\.outcome \}\}$")


class CombinedDecisions(unittest.TestCase):
    def combined(self, job, failed_id=None, conclusion="failure", all_work_succeeded=False):
        parts = []
        failed = False
        for body in steps_of(JOBS[job]):
            name = field(body, "name") or field(body, "uses") or field(body, "id")
            if field(body, "id") == failed_id:
                result, failed = "failure", True
            elif failed and not all_work_succeeded:
                result = "skipped"
            else:
                result = "success"
            parts.append(step(name, result, len(parts) + 1))
        return {"id": 3, "name": "Lint (macos-latest)" if job == "lint-darwin" else "Full owning tests (macos-latest)",
                "conclusion": conclusion, "runner_name": "GitHub Actions 2", "runner_group_name": "GitHub Actions", "steps": parts}

    def decision(self, value):
        return decide.decide([no_runner_job(1, "Test (macos-latest)"), value, good_job()], {"1": no_runner_notes()}, 1, run.MAX_RERUNS)

    def test_every_real_phase_failure_blocks_a_retry_even_with_a_capacity_miss(self):
        for job, ids in (("lint-darwin", ("lint_compare", "lint_result", "alias_suite", "lint_alias_result")),
                         ("unraced-darwin", ("owning_suite", "controls_suite", "owning_controls_result"))):
            for name in ids:
                with self.subTest(job=job, step=name):
                    result = self.decision(self.combined(job, name))
                    self.assertEqual(("stop", "real_failure"), (result["action"], result["code"]))

    def test_internal_final_checks_are_not_prerequisite_exemptions(self):
        for job, marker in (("lint-darwin", "lint_alias_result"), ("unraced-darwin", "owning_controls_result")):
            value = self.combined(job, marker, all_work_succeeded=True)
            self.assertEqual("real_failure", self.decision(value)["code"])
            self.assertFalse(any(field(s, "name").startswith("Require completed") for s in steps_of(JOBS[job])))

    def test_timeout_or_cancellation_after_acquiring_a_runner_never_retries(self):
        for job in ("lint-darwin", "unraced-darwin"):
            for state in ("timed_out", "cancelled"):
                result = self.decision(self.combined(job, conclusion=state))
                self.assertEqual(("stop", "real_failure"), (result["action"], result["code"]))
        empty_timeout = self.combined("lint-darwin", conclusion="timed_out")
        empty_timeout.update(steps=[], runner_name="", runner_group_name="")
        self.assertEqual("real_failure", self.decision(empty_timeout)["code"])

    def test_both_new_job_names_can_have_a_verified_capacity_miss(self):
        for name in ("Lint (macos-latest)", "Full owning tests (macos-latest)"):
            value = decide.decide([no_runner_job(1, name), good_job()], {"1": no_runner_notes()}, 6, run.MAX_RERUNS)
            self.assertEqual("rerun", value["action"])
            self.assertEqual("limit", decide.decide([no_runner_job(1, name)], {"1": no_runner_notes()}, 7, run.MAX_RERUNS)["code"])


if __name__ == "__main__":
    unittest.main()
