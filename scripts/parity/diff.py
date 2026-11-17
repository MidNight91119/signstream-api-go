# Compares the answers saved by compare.sh. Numbers may differ by 1e-9.
import json, os, sys
os.chdir(sys.argv[1])
names = sorted(f[len('body.8788.'):] for f in os.listdir('.') if f.startswith('body.8788.'))
def close(a, b):
    if isinstance(a, bool) or isinstance(b, bool): return a == b
    if isinstance(a, (int, float)) and isinstance(b, (int, float)): return abs(a - b) < 1e-9
    if isinstance(a, list): return isinstance(b, list) and len(a) == len(b) and all(close(x, y) for x, y in zip(a, b))
    if isinstance(a, dict): return isinstance(b, dict) and a.keys() == b.keys() and all(close(a[k], b[k]) for k in a)
    return a == b
def head(port, n):
    lines = open(f'hdr.{port}.{n}').read().splitlines()
    h = {}
    for line in lines[1:]:
        if ':' in line:
            k, v = line.split(':', 1); h[k.lower()] = v.strip()
    return lines[0].split()[1], h
fails = 0
for n in names:
    a, b = open(f'body.8788.{n}', 'rb').read(), open(f'body.8789.{n}', 'rb').read()
    (sa, ha), (sb, hb) = head(8788, n), head(8789, n)
    notes = []
    if sa != sb: notes.append(f'status {sa} vs {sb}')
    try:
        if not close(json.loads(a), json.loads(b)): notes.append('json body')
    except ValueError:
        if a != b: notes.append('raw body')
    for k in ['access-control-allow-origin', 'content-disposition']:
        if ha.get(k) != hb.get(k): notes.append(f'{k}: {ha.get(k)} vs {hb.get(k)}')
    ct = lambda h: (h.get('content-type') or '').split(';')[0]
    if ct(ha) != ct(hb): notes.append(f'content-type {ct(ha)} vs {ct(hb)}')
    print(('SAME ' if not notes else 'DIFF ') + n.ljust(16), sa, ' '.join(notes))
    if notes:
        fails += 1
        print('   bun:', a[:300]); print('    go:', b[:300])
t = json.load(open('body.8789.track'))
print('\ntrack:', t['status'], len(t['segments']), 'segments,', sum(len(s['signs']) for s in t['segments']), 'signs')
print('FAILURES', fails, 'of', len(names))
