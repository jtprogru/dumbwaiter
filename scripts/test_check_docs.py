import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

from check_docs import check


EN = '# Title\n\nEnglish · [Русский](index.ru.md)\n\n'
RU = '# Заголовок\n\n[English](index.md) · Русский\n\n'


class NavigationTest(unittest.TestCase):
    def errors(self, en=EN, ru=RU):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'LICENSE').touch()
            (root / 'docs').mkdir()
            for name, body in [('index.md', en), ('index.ru.md', ru)]:
                if body is not None:
                    (root / 'docs' / name).write_text(body, encoding='utf-8')
            pages = {p.relative_to(root) for p in root.rglob('*.md')}
            return '\n'.join(check(root, pages))

    def test_links(self):
        errors = self.errors(EN + '[license](../LICENSE)\n\n```md\n[x](missing)\n```\n',
                             RU + '## Ёж, тест!\n\n## Ёж, тест!\n\n[1](#ёж-тест) [2][ref]\n\n'
                             '[ref]: index.ru.md#ёж-тест-1\n\n`[x](missing)`\n')
        self.assertEqual(errors, '')

    def test_missing_partner(self):
        self.assertIn('missing translation: docs/index.md', self.errors(en=None))
        self.assertIn('missing translation: docs/index.ru.md', self.errors(ru=None))

    def test_bad_switch(self):
        errors = self.errors(EN.replace('index.ru.md', 'other.ru.md'))
        self.assertIn('docs/index.md:3: expected language switch', errors)

    def test_switch_is_the_only_exception(self):
        errors = self.errors(EN + '[again](index.ru.md)\n')
        self.assertIn('docs/index.md:5: index.ru.md: cross-language', errors)

    def test_broken_links(self):
        errors = self.errors(EN + '[x][ref]\n[y](../missing)\n[z](#missing)\n\n[ref]: index.ru.md\n')
        self.assertIn('docs/index.md:5: index.ru.md: cross-language', errors)
        self.assertIn('docs/index.md:6: ../missing: missing file', errors)
        self.assertIn('docs/index.md:7: #missing: missing heading', errors)


if __name__ == '__main__':
    unittest.main()
