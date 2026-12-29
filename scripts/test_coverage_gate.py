import subprocess
import tempfile
import unittest
from pathlib import Path


class CoverageGateTests(unittest.TestCase):
    def gate(self, contents):
        with tempfile.TemporaryDirectory() as tmp:
            profile = Path(tmp) / 'cover.out'
            if contents is not None:
                profile.write_text(contents, encoding='utf-8')
            result = subprocess.run(
                ['make', '-s', 'check-coverage', f'COVERPROFILE={profile}'],
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
            )
            self.assertIn(str(profile), result.stdout)
            return result

    def test_exact_threshold_across_test_packages(self):
        result = self.gate('mode: atomic\n'
                           'a.go:1.1,2.1 17 0\nb.go:1.1,2.1 3 0\n'
                           'a.go:1.1,2.1 17 2\nb.go:1.1,2.1 3 0\n')
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn('17/20', result.stdout)

    def test_below_threshold_even_when_display_rounds_up(self):
        for hit, missed in [(84, 16), (8499, 1501), (0, 1)]:
            with self.subTest(hit=hit):
                result = self.gate(f'mode: atomic\na.go:1.1,2.1 {hit} 1\nb.go:1.1,2.1 {missed} 0\n')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f'{hit}/{hit + missed}', result.stdout)
                self.assertIn('85%', result.stdout)

    def test_invalid_profiles_fail_closed(self):
        good = 'mode: atomic\na.go:1.1,2.1 1 1\n'
        for contents in (
            None, '', 'mode: atomic\n', 'mode: atomic\na.go:1.1,2.1 0 0\n',
            good.replace('atomic', 'invalid'), good + 'truncated\n',
            good + 'a.go:1.1,2.1 2 0\n', good + 'b.go:3.1,1.1 1 1\n',
            good + 'broken 1 1\n', good + 'b.go:1.1,2.1 2 -1\n',
        ):
            with self.subTest(contents=contents):
                result = self.gate(contents)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('invalid coverage profile', result.stdout)
                self.assertNotIn('Traceback', result.stdout)


if __name__ == '__main__':
    unittest.main()
