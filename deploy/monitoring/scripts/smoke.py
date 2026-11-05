#!/usr/bin/env python3
"""Read-only checks of an already running stack, via localhost Grafana proxy."""
import argparse,json,urllib.request
p=argparse.ArgumentParser();p.add_argument('--metrics',default='http://127.0.0.1:9091');p.add_argument('--prometheus',help='Private/tunnel URL, never publish to public internet');a=p.parse_args()
for path in ['/livez','/readyz','/metrics']:
 with urllib.request.urlopen(a.metrics+path,timeout=5) as r:
  body=r.read();assert r.status==200
  if path=='/metrics':assert b'sub2api_build_info' in body
  print(path,'OK',len(body),'bytes')
if a.prometheus:
 with urllib.request.urlopen(a.prometheus+'/api/v1/targets',timeout=10) as r:d=json.load(r)
 targets=d['data']['activeTargets'];assert targets,'No active targets'
 bad=[(t['labels'].get('job'),t['scrapeUrl'],t['lastError']) for t in targets if t['health']!='up']
 if bad:raise SystemExit(str(bad))
 print(len(targets),'targets UP')
