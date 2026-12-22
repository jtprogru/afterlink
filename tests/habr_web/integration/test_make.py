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
            "worker": "habr_web.worker",
            "db-status": "habr_web.adapters.db status",
            "migrate": "habr_web.adapters.db migrate",
            "import-preview": "habr_web.legacy preview",
            "import": "habr_web.legacy import",
            "schedule": "habr_web.scheduler",
            "verify": "habr_web.verify",
        }
        for target, module in modules.items():
            with self.subTest(target=target):
                name = f"habr-{target}"
                self.assertIn(name, help_text.split())
                plan = subprocess.check_output(["make", "-n", name], text=True)
                self.assertIn(f"uv run --locked python -m {module} ", plan.strip() + " ")

    def test_web_entrypoint(self):
        launch = subprocess.check_output(["make", "-n", "habr-run"], text=True)
        self.assertIn("uv run --locked python -m habr_web", launch)
        self.assertNotIn("worker", launch)
        help_text = subprocess.check_output(["make", "help"], text=True)
        self.assertIn("habr-run", help_text)
        self.assertIn("habr-run", subprocess.check_output(["make"], text=True))


if __name__ == "__main__":
    unittest.main()
