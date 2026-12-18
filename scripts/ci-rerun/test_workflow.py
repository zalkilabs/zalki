"""Text tests on the workflow files. They pin the safety rules that no unit test of the script can see."""
import ast
import os
import re
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))


def read(*parts):
    with open(os.path.join(ROOT, *parts), encoding="utf-8") as handle:
        return handle.read()


RERUN = read(".github", "workflows", "ci-rerun.yml")
CI = read(".github", "workflows", "ci.yml")


def jobs_of(text):
    """Split a workflow file into {job id: block text} (jobs are the two-space keys under "jobs:")."""
    body = text.split("\njobs:\n", 1)[1]
    parts = re.split(r"^  ([A-Za-z0-9_-]+):\n", body, flags=re.M)
    return {parts[i]: parts[i + 1] for i in range(1, len(parts), 2)}


def permissions_of(block):
    match = re.search(r"^    permissions:\n((?:      [a-z-]+: [a-z]+\n)+)", block, flags=re.M)
    return dict(line.strip().split(": ") for line in match.group(1).splitlines()) if match else None


class Trigger(unittest.TestCase):
    def test_runs_from_the_default_branch_on_the_ci_workflow_only(self):
        name = re.search(r"^name: (.+)$", CI, flags=re.M).group(1)
        self.assertIn("workflows: [%s]" % name, RERUN)
        self.assertIn("types: [completed]", RERUN)
        self.assertNotIn("pull_request_target", RERUN)
        self.assertNotRegex(RERUN, r"^  pull_request:")
        self.assertNotRegex(RERUN, r"^  push:")

    def test_no_pull_request_code_and_no_artifacts(self):
        self.assertNotIn("download-artifact", RERUN)
        for use in re.findall(r"uses: (\S+)", RERUN):
            self.assertRegex(use, r"^actions/(checkout|upload-artifact)@[0-9a-f]{40}$")
        for checkout in re.findall(r"actions/checkout@[^\n]*\n((?:        [^\n]+\n)+)", RERUN):
            self.assertNotIn("ref:", checkout)
            self.assertNotIn("repository:", checkout)
            self.assertIn("persist-credentials: false", checkout)
            self.assertIn("sparse-checkout: scripts/ci-rerun", checkout)
        self.assertEqual(RERUN.count("actions/checkout@"), RERUN.count("sparse-checkout: scripts/ci-rerun"))
        self.assertEqual(14, len(re.findall(r"actions/checkout@[^\n]*\n((?:        [^\n]+\n)+)", RERUN)))

    def test_nothing_from_the_event_is_inside_a_script(self):
        for run_block in re.findall(r"^        run: (.*)$", RERUN, flags=re.M):
            self.assertNotIn("${{", run_block)
            self.assertRegex(run_block, r"^python3 -I scripts/ci-rerun/run\.py (decide|rerun-now|check)$")
        self.assertEqual(0, len(re.findall(r"^        run: \|", RERUN, flags=re.M)))
        for expression in re.findall(r"\$\{\{([^}]*)\}\}", RERUN):
            self.assertNotRegex(expression, r"head_branch|head_commit|title|body|message|label|ref_name|\.name|\.login")

    def test_only_numbers_and_the_token_go_into_the_environment(self):
        allowed = {"github.token", "github.event.workflow_run.id", "inputs.run_id", "inputs.attempt", "runner.temp",
                   "steps.decide.outputs.action", "steps.rerun.outputs.posted", "needs.decide_1.outputs.action"}
        for env_value in re.findall(r"^          [A-Z_]+: (\$\{\{[^}]*\}\})$", RERUN, flags=re.M):
            expression = env_value[3:-2].strip()
            self.assertIn(expression, allowed)

    def test_guard_of_the_first_job(self):
        first = jobs_of(RERUN)["decide_1"]
        for needle in ("github.event.workflow_run.conclusion == 'failure'", "github.event.workflow_run.run_attempt == 1",
                       "github.event.workflow_run.head_repository.full_name == github.repository", "github.event_name == 'workflow_run'"):
            self.assertIn(needle, first)


class Permissions(unittest.TestCase):
    def test_top_level_is_empty(self):
        self.assertRegex(RERUN, re.compile(r"^permissions: \{\}$", re.M))

    def test_only_the_rerun_jobs_can_write(self):
        for job_id, block in jobs_of(RERUN).items():
            permissions = permissions_of(block)
            self.assertIsNotNone(permissions, job_id)
            writes = {key for key, value in permissions.items() if value == "write"}
            if job_id.startswith("rerun_"):
                self.assertEqual({"actions"}, writes, job_id)
                self.assertEqual({"actions", "contents", "pull-requests"}, set(permissions), job_id)
            else:
                self.assertEqual(set(), writes, job_id)

    def test_the_rerun_step_is_only_in_the_rerun_jobs(self):
        for job_id, block in jobs_of(RERUN).items():
            self.assertEqual(job_id.startswith("rerun_"), "run.py rerun-now" in block, job_id)
            if job_id.startswith("rerun_"):
                self.assertEqual(1, len(re.findall(r"^        run: ", block, flags=re.M)))

    def test_the_check_job_cannot_reach_a_rerun(self):
        check = jobs_of(RERUN)["check"]
        self.assertEqual({"actions": "read", "checks": "read", "contents": "read"}, permissions_of(check))
        self.assertIn("if: github.event_name == 'workflow_dispatch'", check)
        self.assertNotIn("rerun-now", check)
        self.assertNotIn("write", check)
        self.assertEqual(["python3 -I scripts/ci-rerun/run.py check"], re.findall(r"^        run: (.*)$", check, flags=re.M))
        for job_id, block in jobs_of(RERUN).items():
            if job_id != "check":
                self.assertIn("github.event_name == 'workflow_run'" if job_id == "decide_1" else "needs.", block)
        self.assertNotIn("needs:", check)

    def test_the_dispatch_input_is_only_used_through_the_environment(self):
        for line in RERUN.splitlines():
            if "inputs." in line:
                self.assertRegex(line, r"^          RUN_(ID|ATTEMPT): \$\{\{ inputs\.(run_id|attempt) \}\}$")


class Chain(unittest.TestCase):
    def test_six_reruns_and_seven_decisions(self):
        jobs = jobs_of(RERUN)
        self.assertEqual({"decide_%d" % n for n in range(1, 8)} | {"rerun_%d" % n for n in range(1, 7)} | {"check"}, set(jobs))

    def test_the_cycles_are_equal_except_for_their_number(self):
        jobs = jobs_of(RERUN)
        for kind in ("decide", "rerun"):
            shapes = set()
            for number in range(2, 8) if kind == "decide" else range(1, 7):
                block = jobs["%s_%d" % (kind, number)]
                shape = block.replace("_%d" % number, "_N").replace("_%d" % (number - 1), "_P")
                shape = re.sub(r"\b%d of 6\b" % number, "K of 6", shape)
                shape = shape.replace("attempt %d" % number, "attempt K").replace("-%d" % number, "-K").replace("'%d'" % number, "'K'")
                shapes.add(shape)
            self.assertEqual(1, len(shapes), kind)

    def test_each_step_depends_on_the_one_before(self):
        jobs = jobs_of(RERUN)
        for number in range(2, 8):
            self.assertIn("needs: rerun_%d" % (number - 1), jobs["decide_%d" % number])
            self.assertIn("needs.rerun_%d.outputs.posted == 'yes'" % (number - 1), jobs["decide_%d" % number])
        for number in range(1, 7):
            self.assertIn("needs: decide_%d" % number, jobs["rerun_%d" % number])
            self.assertIn("needs.decide_%d.outputs.action == 'rerun'" % number, jobs["rerun_%d" % number])
            self.assertIn("RUN_ATTEMPT: '%d'" % number, jobs["rerun_%d" % number])
        for number in range(1, 8):
            self.assertIn("RUN_ATTEMPT: '%d'" % number, jobs["decide_%d" % number])

    def test_the_maximum_in_the_workflow_and_in_the_script(self):
        import run
        self.assertEqual(6, run.MAX_RERUNS)
        self.assertNotIn("rerun_7", RERUN)

    def test_timeouts_cover_the_waits(self):
        import run
        longest = (run.ATTEMPT_WAIT_SECONDS + run.COOLDOWN_SECONDS) // 60
        for job_id, block in jobs_of(RERUN).items():
            minutes = int(re.search(r"timeout-minutes: (\d+)", block).group(1))
            if job_id.startswith("decide_") and job_id != "decide_1":
                self.assertGreater(minutes, longest, job_id)
            if job_id.startswith("rerun_") or job_id == "check":
                self.assertLessEqual(minutes, 10)

    def test_concurrency_holds_one_cycle_per_run(self):
        self.assertIn("group: ci-rerun-${{ github.event_name == 'workflow_run' && github.event.workflow_run.id || github.run_id }}", RERUN)
        self.assertIn("cancel-in-progress: false", RERUN)


class ScriptRules(unittest.TestCase):
    def test_only_one_function_can_post(self):
        tree = ast.parse(read("scripts", "ci-rerun", "run.py"))
        functions = set()
        for function in [node for node in ast.walk(tree) if isinstance(node, ast.FunctionDef)]:
            for call in ast.walk(function):
                if isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute) and call.func.attr == "post":
                    functions.add(function.name)
        self.assertEqual({"rerun_now"}, functions)

    def test_no_dynamic_code(self):
        for name in ("run.py", "decide.py"):
            tree = ast.parse(read("scripts", "ci-rerun", name))
            for node in ast.walk(tree):
                if isinstance(node, ast.Call) and isinstance(node.func, ast.Name):
                    self.assertNotIn(node.func.id, ("eval", "exec", "compile", "__import__"), name)
                if isinstance(node, (ast.Import, ast.ImportFrom)):
                    modules = [alias.name for alias in node.names] + [getattr(node, "module", None) or ""]
                    self.assertFalse({"yaml", "pickle", "marshal", "shelve"} & set(modules), name)
        source = read("scripts", "ci-rerun", "run.py")
        self.assertNotIn("shell=True", source)
        self.assertNotIn("os.system", source)

    def test_workflow_file_path_matches_the_workflow(self):
        import run
        self.assertTrue(os.path.exists(os.path.join(ROOT, run.WORKFLOW_PATH)))


class GateSteps(unittest.TestCase):
    """The rule "waited for another job" is only sound while every gate compares results of jobs in its own run."""

    def gates(self):
        found = []
        for job_id, block in jobs_of(CI).items():
            needs = re.search(r"^    needs: \[([^\]]*)\]", block, flags=re.M) or re.search(r"^    needs: (\S+)$", block, flags=re.M)
            needed = set(re.findall(r"[a-z0-9-]+", needs.group(1))) if needs else set()
            for step in re.split(r"^      - ", block, flags=re.M):
                if step.startswith("name: Require completed"):
                    found.append((job_id, needed, step))
        return found

    def test_gates_exist(self):
        self.assertTrue(self.gates())

    def test_gates_only_compare_results_of_needed_jobs_of_the_same_run(self):
        jobs = set(jobs_of(CI))
        for job_id, needed, step in self.gates():
            with self.subTest(job=job_id):
                self.assertTrue(needed and needed <= jobs)
                refs = re.findall(r"^          [A-Z_]+: \$\{\{ needs\['([a-z0-9-]+)'\]\.(result|outputs\.[a-z_]+) \}\}$", step, flags=re.M)
                self.assertTrue(refs and {job for job, _ in refs} <= needed)
                self.assertEqual(len(re.findall(r"^          [A-Z_]+:", step, flags=re.M)), len(refs))
                for source, prop in refs:
                    if prop.startswith("outputs."):
                        output = prop.split(".", 1)[1]
                        self.assertRegex(jobs_of(CI)[source], r"(?m)^      " + output + r": \$\{\{ steps\.[a-z_]+\.outcome \}\}$")
                script = step.split("run: |\n", 1)[1]
                self.assertNotIn("${{", script)
                for line in script.splitlines():
                    stripped = line.strip()
                    self.assertTrue(stripped.startswith(("if [[", "echo ", "exit 1", "fi")), stripped)
                    if stripped.startswith("if [["):
                        self.assertEqual(set(re.findall(r'"\$([A-Z_]+)"', stripped)), set(re.findall(r"^          ([A-Z_]+):", step, flags=re.M)))
                self.assertIn("exit 1", script)


if __name__ == "__main__":
    unittest.main()
