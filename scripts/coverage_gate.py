"""Check production statement coverage from a Go -coverpkg profile."""

import re
import sys
from pathlib import Path


THRESHOLD = 85
BLOCK = re.compile(r'(.+):([0-9]+)\.([0-9]+),([0-9]+)\.([0-9]+) ([0-9]+) ([0-9]+)')


def coverage(profile):
    sizes = {}
    covered = set()
    with profile.open(encoding='utf-8') as lines:
        if next(lines, '').rstrip('\n') not in ('mode: atomic', 'mode: count', 'mode: set'):
            raise ValueError('missing or invalid mode')
        for number, line in enumerate(lines, 2):
            match = BLOCK.fullmatch(line.rstrip('\n'))
            if not match:
                raise ValueError(f'malformed block at line {number}')
            filename, *fields = match.groups()
            start, col, end, stop, size, hits = map(int, fields)
            if not min(start, col, end, stop) or (start, col) > (end, stop):
                raise ValueError(f'invalid source range at line {number}')
            # Each test package can report the same source block.
            block = filename, start, col, end, stop
            if sizes.setdefault(block, size) != size:
                raise ValueError(f'inconsistent statement count at line {number}')
            if hits:
                covered.add(block)
    total = sum(sizes.values())
    if not total:
        raise ValueError('no statements')
    return sum(sizes[block] for block in covered), total


if __name__ == '__main__':
    path = Path(sys.argv[1])
    try:
        covered, total = coverage(path)
    except (OSError, ValueError) as err:
        sys.exit(f'{path}: invalid coverage profile: {err}')
    print(f'{path}: {covered}/{total} statements ({100 * covered / total:.4f}%), minimum {THRESHOLD}%')
    sys.exit(100 * covered < THRESHOLD * total)
