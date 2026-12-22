import subprocess
import unittest


class MakeTests(unittest.TestCase):
    def test_python_tools_use_uv(self):
        help_text = subprocess.check_output(["make", "help"], text=True)
        modules = {
            "setup": "playwright",
            "lint": "ruff",
            "format-check": "ruff",
            "format": "ruff",
            "types": "mypy",
            "test": "pytest",
            "smoke": "pytest",
            "e2e": "pytest",
            "worker": "afterlink.worker",
            "worker-once": "afterlink.worker --once",
            "db-status": "afterlink.adapters.db status",
            "migrate": "afterlink.adapters.db migrate",
            "import-preview": "afterlink.legacy preview",
            "import": "afterlink.legacy import",
            "schedule": "afterlink.scheduler",
            "verify": "afterlink.verify",
        }
        for target, module in modules.items():
            with self.subTest(target=target):
                name = f"afterlink-{target}"
                self.assertIn(name, help_text.split())
                plan = subprocess.check_output(["make", "-n", name], text=True)
                self.assertIn(f"uv run --locked python -m {module} ", plan.strip() + " ")

    def test_web_entrypoint(self):
        launch = subprocess.check_output(["make", "-n", "afterlink-run"], text=True)
        self.assertIn("uv run --locked python -m afterlink", launch)
        self.assertNotIn("worker", launch)
        help_text = subprocess.check_output(["make", "help"], text=True)
        self.assertIn("afterlink-run", help_text)
        self.assertEqual(
            sum(line.strip().startswith("afterlink-") for line in help_text.splitlines()), 19
        )
        self.assertEqual(help_text, subprocess.check_output(["make"], text=True))


if __name__ == "__main__":
    unittest.main()
