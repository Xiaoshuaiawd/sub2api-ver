#!/usr/bin/env python3
"""Ask an actual Prometheus to parse/evaluate every dashboard expression.
An empty vector is accepted but reported; this does not prove metric availability.
"""
import argparse,json,urllib.parse,urllib.request
from pathlib import Path
p=argparse.ArgumentParser();p.add_argument('--prometheus',required=True);a=p.parse_args();count=empty=0
for f in sorted((Path(__file__).resolve().parents[1]/'grafana/dashboards').glob('*.json')):
 panels = json.loads(f.read_text())['panels']
 for panel in panels + [child for row in panels for child in row.get('panels', [])]:
  for t in panel.get('targets',[]):
   q=t['expr'].replace('$__rate_interval','5m').replace('$cluster','.*').replace('$instance','.*')
   url=a.prometheus.rstrip('/')+'/api/v1/query?'+urllib.parse.urlencode({'query':q})
   with urllib.request.urlopen(url,timeout=15) as r:d=json.load(r)
   assert d['status']=='success',(f,panel['title'],d)
   count+=1;empty+=not bool(d['data']['result'])
print(f'PASS: {count} expressions evaluated; {empty} empty vectors (availability unverified)')
