"""Check bilingual Markdown navigation offline, or report one-sided PR edits."""

import argparse
import html
import json
from pathlib import Path
import subprocess
import sys
from urllib.parse import unquote, urlsplit


def russian(page):
    return page.name.endswith('.ru.md')


def partner(page):
    if russian(page):
        return page.with_name(page.name.removesuffix('.ru.md') + '.md')
    return page.with_suffix('.ru.md')


def git_pages(*args):
    output = subprocess.check_output(['git', *args, '-z', '--', '*.md', ':(exclude)plans/**'])
    return {Path(name.decode()) for name in output.split(b'\0') if name}


def pr_summary(base, head):
    changed = git_pages('diff', '--name-only', '--no-renames', f'{base}...{head}')
    single = sorted(page for page in changed if partner(page) not in changed)
    if single:
        print('### ⚠️ One-sided documentation changes\n')
        print('Update the translation or confirm during review that the edit is language-specific.\n')
        for page in single:
            print(f'<pre>Changed: {html.escape(str(page))} — check {html.escape(str(partner(page)))}</pre>')


def parse(text):
    # Let the GFM reader resolve references, skip code and assign unique heading IDs.
    headings = {}
    links = []

    def collect(node):
        kind = node.get('t')
        if kind in ('Header', 'Link'):
            content = node['c']
            anchor, _, attrs = content[1 if kind == 'Header' else 0]
            line = int(dict(attrs)['data-pos'].split(':')[0])
            if kind == 'Header':
                headings[anchor] = line
            else:
                links.append((line, content[2][0]))
        return node

    data = subprocess.check_output(['pandoc', '-f', 'gfm+sourcepos', '-t', 'json'],
                                   input=text.encode())
    json.loads(data, object_hook=collect)
    return headings, links


def check(root, pages):
    root = root.resolve()
    anchors = {}
    destinations = []
    for page in sorted(pages):
        text = (root / page).read_text(encoding='utf-8')
        headings, links = parse(text)
        anchors[page] = headings
        other = partner(page)
        if other not in pages:
            yield f'{page}:1: missing translation: {other}'
        switch = (f'[English]({other.name}) · Русский' if russian(page)
                  else f'English · [Русский]({other.name})')
        title = next(iter(headings.values()), 0)
        lines = text.splitlines()
        after_title = enumerate(lines[title:], start=title + 1)
        line, label = next(((n, s.strip()) for n, s in after_title if s.strip()), (len(lines) + 1, ''))
        switch_link = (line, other.name)
        if not title or label != switch or switch_link not in links:
            yield f'{page}:{line}: expected language switch after first heading: {switch}'
        else:
            links.remove(switch_link)
        destinations.extend((page, n, url) for n, url in links)

    for page, line, url in destinations:
        where = f'{page}:{line}: {url}'
        try:
            link = urlsplit(url)
            if link.scheme or link.netloc:
                continue
            path = unquote(link.path)
            source = root / page
            target = (source.parent / path if path else source).resolve().relative_to(root)
        except (ValueError, RuntimeError):
            yield f'{where}: invalid path or outside documentation tree'
            continue
        if not (root / target).exists():
            yield f'{where}: missing file'
        elif target.suffix == '.md':
            if target not in anchors:
                yield f'{where}: not a public page'
            elif russian(page) != russian(target):
                yield f'{where}: cross-language link outside switch'
            elif link.fragment and unquote(link.fragment) not in anchors[target]:
                yield f'{where}: missing heading'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument('--archive', type=Path, help='root of an unpacked release (no Git needed)')
    mode.add_argument('--pr', nargs=2, metavar=('BASE', 'HEAD'), help='write a review summary only')
    args = parser.parse_args()
    if args.pr:
        pr_summary(*args.pr)
        return 0
    root = args.archive or Path('.')
    if args.archive:
        pages = {p.relative_to(root) for p in root.rglob('*.md') if p.is_file()}
    else:
        pages = {p for p in git_pages('ls-files', '-co', '--exclude-standard') if p.is_file()}
    if not pages:
        sys.exit(f'{root}: no Markdown pages found')
    errors = list(check(root, pages))
    for error in errors:
        print(error, file=sys.stderr)
    if not errors:
        print(f'Checked links and translations in {len(pages)} Markdown pages.')
    return int(bool(errors))


if __name__ == '__main__':
    sys.exit(main())
