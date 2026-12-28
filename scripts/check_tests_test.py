#!/usr/bin/env python3
"""Unit tests for scripts/check-tests.py."""
import os, subprocess, sys, tempfile, unittest

SCRIPT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "check-tests.py")

BASE_GO = """\
package p

import "testing"

func TestAlpha(t *testing.T) {
	if 1 != 1 {
		t.Fatal("math")
	}
	if 2 != 2 {
		t.Error("more math")
	}
}

func TestBeta(t *testing.T) {
	if false {
		t.Fatal("never")
	}
}
"""


class CheckTestsTest(unittest.TestCase):
    def make_repo(self, base_files, head_files, exceptions=None):
        td = tempfile.TemporaryDirectory()
        self.addCleanup(td.cleanup)
        repo = td.name
        self.git(repo, "init", "-q")
        self.git(repo, "config", "user.email", "test@example.com")
        self.git(repo, "config", "user.name", "Test")

        self.write_tree(repo, base_files)
        self.git(repo, "add", "-A")
        self.git(repo, "commit", "-q", "-m", "base")
        base = self.git(repo, "rev-parse", "HEAD").strip()

        # Clear tracked files so renames/removals take effect cleanly.
        for rel in list(base_files):
            full = os.path.join(repo, rel)
            if os.path.exists(full):
                os.remove(full)

        merged = dict(head_files)
        if exceptions is not None:
            merged["scripts/test-exceptions.txt"] = exceptions
        self.write_tree(repo, merged)
        self.git(repo, "add", "-A")
        self.git(repo, "commit", "-q", "-m", "head")
        head = self.git(repo, "rev-parse", "HEAD").strip()
        return repo, base, head

    def git(self, repo, *args):
        return subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, check=True).stdout

    def write_tree(self, repo, files):
        for rel, content in files.items():
            full = os.path.join(repo, rel)
            os.makedirs(os.path.dirname(full), exist_ok=True)
            with open(full, "w", encoding="utf-8") as fh:
                fh.write(content)

    def run_guard(self, repo, base, head):
        return subprocess.run(
            [sys.executable, SCRIPT, repo, base, head],
            capture_output=True,
            text=True,
        )

    def test_clean_change_passes_and_prints_changed(self):
        edited = BASE_GO.replace('t.Fatal("never")', 't.Fatal("still checked")')
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": edited})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("CHANGED  p_test.go TestBeta", res.stdout)

    def test_added_test_does_not_change_previous_test(self):
        added = BASE_GO + """
func TestGamma(t *testing.T) {
	if false {
		t.Fatal("new test")
	}
}
"""
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": added})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertNotIn("CHANGED  p_test.go TestBeta", res.stdout)

    def test_function_type_does_not_hide_early_return(self):
        switched_off = BASE_GO.replace(
            'func TestBeta(t *testing.T) {\n',
            'func TestBeta(t *testing.T) {\n\tvar f func()\n\tif f == nil { return }\n',
        )
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": switched_off})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("EARLY    p_test.go TestBeta: 0 -> 1 early returns", res.stdout)

    def test_check_text_in_string_does_not_count(self):
        changed = BASE_GO.replace('t.Fatal("never")', 't.Log("t.Fatal(")')
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": changed})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("FEWER    p_test.go TestBeta: 1 -> 0 checks", res.stdout)

    def test_skip_with_comment_between_tokens_counts(self):
        changed = BASE_GO.replace(
            'func TestBeta(t *testing.T) {\n',
            'func TestBeta(t *testing.T) {\n\tt.Skip /*later*/ ("later")\n',
        )
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": changed})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("SKIPPED  p_test.go TestBeta", res.stdout)

    def test_helper_below_test_is_not_part_of_test_body(self):
        changed = BASE_GO.replace('t.Fatal("never")', 't.Log("not a check")')
        changed += '\nfunc helper(t *testing.T) { t.Fatal("helper check") }\n'
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": changed})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("FEWER    p_test.go TestBeta: 1 -> 0 checks", res.stdout)

    def test_one_moved_target_cannot_satisfy_two_same_named_tests(self):
        beta = 'package p\n\nimport "testing"\n\nfunc TestBeta' + BASE_GO.split("func TestBeta", 1)[1]
        repo, base, head = self.make_repo(
            {"p_test.go": beta, "q_test.go": beta},
            {"r_test.go": beta},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertEqual(res.stdout.count("REMOVED  "), 1, res.stdout)

    def test_renaming_ignored_file_into_inventory_does_not_raise(self):
        repo, base, head = self.make_repo(
            {"_p_test.go": BASE_GO},
            {"p_test.go": BASE_GO},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)

    def test_duplicate_exception_key_is_rejected(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"p_test.go": only_alpha},
            exceptions="p_test.go TestBeta: first reason\np_test.go TestBeta: second reason\n",
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("DUPLICATE EXCEPTION", res.stdout)

    def test_url_does_not_hide_real_check_after_it(self):
        changed = BASE_GO.replace(
            '\tif 2 != 2 {\n\t\tt.Error("more math")\n\t}\n',
            '',
        ).replace('t.Fatal("math")', '_ = "http://x"; t.Fatal("still checked")')
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": changed})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("FEWER    p_test.go TestAlpha: 2 -> 1 checks", res.stdout)

    def test_same_name_in_existing_target_file_is_not_a_move(self):
        beta = 'package p\n\nimport "testing"\n\nfunc TestBeta' + BASE_GO.split("func TestBeta", 1)[1]
        alpha_only = BASE_GO.split("func TestBeta", 1)[0]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO, "q_test.go": beta},
            {"p_test.go": alpha_only, "q_test.go": beta},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestBeta", res.stdout)

    def test_early_return_is_caught_but_nested_function_return_is_ignored(self):
        switched_off = BASE_GO.replace(
            'func TestBeta(t *testing.T) {\n',
            'func TestBeta(t *testing.T) {\n\tif true { return }\n\t_ = func() { return }\n',
        )
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": switched_off})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("EARLY    p_test.go TestBeta: 0 -> 1 early returns", res.stdout)

    def test_removed_test_is_caught(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": only_alpha})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestBeta", res.stdout)

    def test_fewer_checks_is_caught(self):
        fewer = BASE_GO.replace('\tif 2 != 2 {\n\t\tt.Error("more math")\n\t}\n', "")
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": fewer})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("FEWER    p_test.go TestAlpha: 2 -> 1 checks", res.stdout)

    def test_new_skip_is_caught(self):
        skipped = BASE_GO.replace('func TestBeta(t *testing.T) {\n', 'func TestBeta(t *testing.T) {\n\tt.Skip("later")\n')
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": skipped})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("SKIPPED  p_test.go TestBeta", res.stdout)

    def test_commented_checks_and_skips_do_not_count(self):
        commented = BASE_GO.replace('t.Fatal("never")', '// t.Fatal("never")\n\t/* t.Skip("later") */\n\t_ = "http://x"')
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": commented})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("FEWER    p_test.go TestBeta: 1 -> 0 checks", res.stdout)
        self.assertNotIn("SKIPPED", res.stdout)

    def test_go_ignored_test_file_is_removed_from_inventory(self):
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"_p_test.go": BASE_GO},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestAlpha", res.stdout)

    def test_go_ignored_directory_is_removed_from_inventory(self):
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"_private/p_test.go": BASE_GO},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestAlpha", res.stdout)

    def test_exception_file_is_read_from_head_not_working_tree(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"p_test.go": only_alpha},
            exceptions="",
        )
        with open(os.path.join(repo, "scripts", "test-exceptions.txt"), "w", encoding="utf-8") as fh:
            fh.write("p_test.go TestBeta: uncommitted excuse\n")
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestBeta", res.stdout)

    def test_old_exception_does_not_excuse_removal(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO, "scripts/test-exceptions.txt": "p_test.go TestBeta: old reason\n"},
            {"p_test.go": only_alpha, "scripts/test-exceptions.txt": "p_test.go TestBeta: old reason\n"},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("REMOVED  p_test.go TestBeta", res.stdout)

    def test_new_build_tag_is_caught(self):
        tagged = "//go:build linux\n\n" + BASE_GO
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_test.go": tagged})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("TAGGED", res.stdout)
        self.assertIn("//go:build linux", res.stdout)

    def test_new_platform_suffix_is_caught(self):
        repo, base, head = self.make_repo({"p_test.go": BASE_GO}, {"p_linux_test.go": BASE_GO})
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("SUFFIX", res.stdout)
        self.assertIn("p_linux_test.go", res.stdout)

    def test_single_test_moved_to_suffixed_file_is_caught(self):
        alpha_only = BASE_GO.split("func TestBeta")[0]
        beta_only = 'package p\n\nimport "testing"\n\nfunc TestBeta' + BASE_GO.split("func TestBeta")[1]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"p_test.go": alpha_only, "p_windows_test.go": beta_only},
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("SUFFIX", res.stdout)
        self.assertIn("TestBeta", res.stdout)

    def test_exception_with_reason_passes_and_prints(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"p_test.go": only_alpha},
            exceptions="p_test.go TestBeta: feature beta was retired\n",
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 0, res.stdout + res.stderr)
        self.assertIn("EXCEPTION p_test.go TestBeta", res.stdout)
        self.assertIn("feature beta was retired", res.stdout)

    def test_exception_for_one_test_does_not_excuse_whole_file_build_tag(self):
        tagged = "//go:build linux\n\n" + BASE_GO
        repo, base, head = self.make_repo(
            {"p_test.go": BASE_GO},
            {"p_test.go": tagged},
            exceptions="p_test.go TestBeta: only beta is linux-specific\n",
        )
        res = self.run_guard(repo, base, head)
        self.assertEqual(res.returncode, 1)
        self.assertIn("TAGGED", res.stdout)

    def test_exception_without_reason_fails(self):
        only_alpha = BASE_GO.split("func TestBeta")[0]
        for bad_line in ("p_test.go TestBeta:", "p_test.go TestBeta", "p_test.go TestBeta:   "):
            with self.subTest(line=bad_line):
                repo, base, head = self.make_repo(
                    {"p_test.go": BASE_GO},
                    {"p_test.go": only_alpha},
                    exceptions=bad_line + "\n",
                )
                res = self.run_guard(repo, base, head)
                self.assertEqual(res.returncode, 1)
                self.assertIn("INVALID EXCEPTION", res.stdout)


if __name__ == "__main__":
    unittest.main()
