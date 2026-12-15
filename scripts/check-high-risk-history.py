#!/usr/bin/env python3
"""Narrow high-risk history gate; ordinary historical identity/hosts are allowed.

Inspect the complete reachable graph, never contact endpoints or print secrets.
The public-tree gate separately checks the current tracked source. This is not
an exhaustive credential detector: unfamiliar hits still require classification.
"""
import base64
import re
import subprocess
import sys

def git(*args):
    return subprocess.check_output(['git',*args])

if git('rev-parse','--is-shallow-repository').strip()!=b'false':
    sys.exit('high-risk-history: complete history required (shallow input)')

invite=re.compile(rb'joingroup\?code=([^&\s"\x27<>`]+)')
key=re.compile(rb'(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,}|npm_[A-Za-z0-9]{30,}|LTAI[A-Za-z0-9]{16,}|AKIA[A-Z0-9]{16})')
pem=re.compile(rb'-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----\s+[A-Za-z0-9+/=\r\n]{64,}-----END (?:[A-Z0-9 ]+ )?PRIVATE KEY-----')
records=git('rev-list','--objects','HEAD').splitlines()
batch=subprocess.Popen(['git','cat-file','--batch'],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
hits=[]
try:
    for rec in records:
        sha,_,path=rec.partition(b' ')
        batch.stdin.write(sha+b'\n');batch.stdin.flush()
        h=batch.stdout.readline().split();raw=batch.stdout.read(int(h[2]));batch.stdout.read(1)
        if h[1]==b'commit':
            raw=raw.split(b'\n\n',1)[1];path=b'[commit message]'
        elif h[1]!=b'blob':
            continue
        kinds=[]
        for m in invite.finditer(raw):
            value=m[1].rstrip(b')];\\')
            parts=value.split(b',')
            if len(parts)==3 and re.fullmatch(rb'v\d+',parts[0]) and re.fullmatch(rb'k\d+',parts[1]):
                try:
                    if len(base64.b64decode(parts[2],validate=True))>=16:
                        kinds.append('signed group invitation')
                except ValueError:
                    pass
        for m in key.finditer(raw):
            # Repeated-character documentation placeholders are not credentials.
            if len(set(m[0].split(b'_',1)[-1]))>4:
                kinds.append('credential-shaped token')
        if pem.search(raw):
            kinds.append('complete private key')
        for kind in sorted(set(kinds)):
            hits.append((kind,sha.decode(),path.decode(errors='replace')))
finally:
    batch.terminate()
for kind,sha,path in hits:
    print(f'high-risk-history: {kind}: object={sha} path={path}',file=sys.stderr)
if hits:
    sys.exit(1)
print('high-risk-history: no configured high-risk material in reachable objects; ordinary historical identity and hosts are not blockers')
