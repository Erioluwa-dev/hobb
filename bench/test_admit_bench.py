"""Unit tests of the pure parts of bench/admit.py."""
import os, sys, unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import admit


def runs(a, b, **extra):
    """Pairs of runs measuring all_done_s."""
    return [{"pair": i, "arm": arm, "all_done_s": v, "unfinished": 0, **extra}
            for i, (x, y) in enumerate(zip(a, b)) for arm, v in (("A", x), ("B", y))]


def done(rows):
    return next(r for r in rows if r["metric"] == "all_done_s")


class Order(unittest.TestCase):
    def test_alternates(self):
        self.assertEqual(admit.pair_order(3), [("A", "B"), ("B", "A"), ("A", "B")])


class Paired(unittest.TestCase):
    def test_difference_is_b_minus_a(self):
        r = done(admit.summarize(runs([10, 20, 30], [11, 18, 30])))
        self.assertEqual((r["diff"], r["b_lower"], r["b_higher"], r["same"]), (0, 1, 1, 1))

    def test_median_of_differences_not_difference_of_medians(self):
        r = done(admit.summarize(runs([1, 10, 100], [2, 50, 101])))
        self.assertEqual((r["diff"], r["b"] - r["a"]), (1, 40))

    def test_half_a_pair_is_not_compared(self):
        r = done(admit.summarize(runs([1], [2]) + [{"pair": 1, "arm": "A", "all_done_s": 9}]))
        self.assertEqual((r["compared"], r["a"]), (1, 1))

    def test_unfinished_side_is_worse_even_when_quicker(self):
        a = [{"all_done_s": 10, "unfinished": 0}]
        b = [{"all_done_s": 1, "unfinished": 2}]
        self.assertEqual(admit.paired(a, b, "all_done_s", True), [(None, 1)])
        self.assertEqual(admit.paired(b, a, "all_done_s", True), [(None, -1)])
        self.assertEqual(admit.paired(b, b, "all_done_s", True), [(None, 0)])

    def test_missing_value_favours_nobody(self):
        self.assertEqual(admit.paired([{"k": None}], [{"k": 1}], "k", False), [(None, 0)])


class Verdict(unittest.TestCase):
    def test_better(self):
        self.assertEqual(admit.verdict([-1] * 6), "B better")
        self.assertEqual(admit.verdict([-1] * 8 + [1]), "B better")
        self.assertEqual(admit.verdict([-1] * 5 + [1]), "no clear difference")  # chance does this one time in five

    def test_worse_is_said_as_plainly(self):
        self.assertEqual(admit.verdict([1] * 6), "B worse")
        self.assertEqual(admit.verdict([1] * 8 + [-1]), "B worse")
        self.assertEqual(admit.verdict([1] * 5 + [-1]), "no clear difference")

    def test_unclear(self):
        self.assertEqual(admit.verdict([-1] * 4 + [1] * 2), "no clear difference")
        self.assertEqual(admit.verdict([-1] * 4 + [0] * 2), "no clear difference")

    def test_too_few_pairs_however_they_agree(self):
        self.assertEqual(admit.verdict([-1] * 5), "no clear difference (too few pairs)")
        self.assertEqual(admit.verdict([]), "no clear difference (too few pairs)")

    def test_table_shows_worse_and_no_percentage(self):
        text = admit.table(admit.summarize(runs([1] * 6, [2] * 6)))
        self.assertIn("B worse", text)
        self.assertNotIn("%", text)


class Safety(unittest.TestCase):
    def test_default_memory_fits_the_share(self):
        mb = admit.memory_budget(3000, 8)
        self.assertLessEqual(8 * (mb + admit.INTERPRETER_MB), 3000 * admit.MEMORY_SHARE)

    def test_too_much_memory_is_refused(self):
        with self.assertRaises(ValueError):
            admit.memory_budget(3000, 8, 500)
        with self.assertRaises(ValueError):
            admit.memory_budget(200, 8)

    def test_busy_machine(self):
        quiet = {"cpu_some_avg10": 1, "cpu_some_avg60": 1, "mem_full_avg10": 0,
                 "load1": 0.5, "cpus": 4, "available_mb": 8000}
        self.assertEqual(admit.busy_reasons(quiet, 2048, True), [])
        self.assertEqual(len(admit.busy_reasons(dict(quiet, load1=3.5, available_mb=100), 2048, True)), 2)
        self.assertEqual(admit.busy_reasons(dict(quiet, load1=3.5), 2048, False), [])


if __name__ == "__main__":
    unittest.main()
