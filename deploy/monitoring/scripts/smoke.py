#!/usr/bin/env python3
"""Read-only checks of a running stack through private or tunneled URLs."""
import argparse,json,urllib.parse,urllib.request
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
 # An exporter can return HTTP 200 while failing to collect its dependency.
 jobs={t['labels'].get('job') for t in targets}
 checks={'postgres':'pg_up','redis':'redis_up','blackbox':'probe_success',
         'node':'count(node_cpu_seconds_total)',
         'cadvisor':'count(container_memory_working_set_bytes{name!=""})'}
 for job,query in checks.items():
  if job not in jobs:continue
  url=a.prometheus.rstrip('/')+'/api/v1/query?'+urllib.parse.urlencode({'query':query})
  with urllib.request.urlopen(url,timeout=10) as r:d=json.load(r)
  samples=d['data']['result']
  assert samples and all(float(s['value'][1])>0 for s in samples),(job,'missing or unhealthy metrics',samples)
  print(job,'collection OK')
