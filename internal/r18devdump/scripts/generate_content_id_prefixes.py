#!/usr/bin/env python3
"""Generate content_id_prefixes.tsv.gz from an r18.dev database dump.

Usage:
    python3 generate_content_id_prefixes.py <dump.sql> <output.tsv.gz>

Download the dump from: https://r18.dev/dumps/latest
It redirects to an S3 URL like: https://r18dotdev.s3.eu-west-1.wasabisys.com/dumps/r18dotdev_dump_YYYY-MM-DD.sql.gz

Steps:
    1. curl -Lo r18dev_dump.sql.gz "https://r18.dev/dumps/latest"
    2. gunzip r18dev_dump.sql.gz
    3. python3 generate_content_id_prefixes.py r18dev_dump.sql ../content_id_prefixes.tsv.gz
"""

import gzip
import pathlib
import re
import sys
from collections import defaultdict


def extract_videos(sql_path):
    """Extract (content_id, dvd_id) pairs from the COPY block for derived_video."""
    rows = []
    in_copy = False
    with open(sql_path) as f:
        for line in f:
            line = line.rstrip('\n')
            if line.startswith('COPY public.derived_video '):
                in_copy = True
                continue
            if in_copy:
                if line == '\\.':
                    break
                parts = line.split('\t')
                if len(parts) >= 2:
                    rows.append((parts[0], parts[1]))
    return rows


def main():
    if len(sys.argv) != 3:
        print(f"Usage: {sys.argv[0]} <dump.sql> <output.tsv.gz>")
        sys.exit(1)

    sql_path = sys.argv[1]
    output_path = sys.argv[2]

    rows = extract_videos(sql_path)
    print(f"Extracted {len(rows)} video entries")

    content_id_pattern = re.compile(r'^(?:(\d+)|([a-z])_(\d+))?([a-z]+)(\d+)$')

    def prefix_from_match(m):
        if m.group(1) is not None:
            return m.group(1)
        if m.group(2) is not None:
            return m.group(2) + '_' + m.group(3)
        return ''

    series_prefixes = defaultdict(set)
    for cid, _did in rows:
        m = content_id_pattern.match(cid)
        if not m:
            continue
        prefix = prefix_from_match(m)
        series = m.group(4)
        series_prefixes[series].add(prefix)

    def prefix_sort_key(p):
        if p == '':
            return (0, 0, '')
        if p.isdigit():
            return (1, len(p), int(p))
        return (2, len(p), p)

    lines = []
    for series in sorted(series_prefixes.keys()):
        prefixes = sorted(series_prefixes[series], key=prefix_sort_key)
        lines.append(f"{series}\t{','.join(prefixes)}\n")

    payload = ''.join(lines).encode('utf-8')
    compressed = gzip.compress(payload, compresslevel=9, mtime=0)
    pathlib.Path(output_path).write_bytes(compressed)
    print(f"Wrote {len(series_prefixes)} series ({len(compressed)} bytes) to {output_path}")


if __name__ == '__main__':
    main()
