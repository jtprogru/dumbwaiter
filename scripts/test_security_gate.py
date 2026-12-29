import unittest

from security_gate import check


class SecurityGateTests(unittest.TestCase):
    def test_requires_an_explicit_pass(self):
        required = {('example/proxy', 'TestServe')}
        passed = dict(Package='example/proxy', Test='TestServe', Action='pass')
        self.assertFalse(check([passed], required))
        for events in (
            [],
            [dict(passed, Package='example/other')],
            [dict(passed, Action='run')],
            [dict(passed, Action='skip')],
            [dict(passed, Action='fail')],
            [dict(passed, Test='TestServe/host', Action='skip'), passed],
            [dict(passed, Action='fail'), passed],
        ):
            with self.subTest(events=events):
                self.assertTrue(check(events, required))


if __name__ == '__main__':
    unittest.main()
