#!/usr/bin/env python3
"""Static checks plus real promtool checks; never claims a live deployment check."""
import json,os,re,shutil,subprocess,sys
from pathlib import Path
base=Path(__file__).resolve().parents[1]
try:
 import yaml
except ImportError:
 sys.exit('Install PyYAML in a venv: python3 -m pip install PyYAML')
for p in base.rglob('*.yml'):
 if 'secrets' not in p.parts: yaml.safe_load(p.read_text())
boards = sorted((base/'grafana/dashboards').glob('*.json'))
assert len(boards) == 3
catalog_source="\n".join(p.read_text() for p in (base.parents[1]/'backend/internal/observability').glob('*.go'))
metric_names=set(re.findall(r'Name:\s*"(sub2api_[^"]+)"',catalog_source))
metric_names.update('sub2api_'+n for n in re.findall(r'define\("([^"]+)"',catalog_source))
metric_names.update(['sub2api_usage_queue_depth','sub2api_usage_queue_capacity','sub2api_usage_workers','sub2api_build_info','sub2api_metrics_label_overflow_total'])
uids = set()
for p in boards:
    dashboard = json.loads(p.read_text())
    assert dashboard['uid'] not in uids, p
    uids.add(dashboard['uid'])
    ids = set()
    panels = dashboard['panels']
    for panel in panels + [child for row in panels for child in row.get('panels', [])]:
        assert panel['id'] not in ids, (p, panel['id'])
        ids.add(panel['id'])
        if panel['type'] == 'row':
            assert panel['collapsed'] and panel['panels'], (p, panel['title'])
        for target in panel.get('targets', []):
            expr = target['expr']
            for name in re.findall(r'\bsub2api_[a-zA-Z0-9_]+', expr):
                assert name.removesuffix('_bucket') in metric_names, (p, name)
            assert not re.search(r'\b(user_id|request_id|order_id|api_key)\b', expr)
c=yaml.safe_load((base/'docker-compose.yml').read_text())
for n,v in c['services'].items():
 assert '@sha256:' in v['image'],n
 assert not v.get('ports') or n=='grafana',n
assert c['services']['grafana']['ports'][0].startswith('${GRAFANA_BIND:-127.0.0.1}')
pt=os.getenv('PROMTOOL') or shutil.which('promtool')
if not pt: sys.exit('Static validation passed; promtool required (set PROMTOOL).')
for args in [('check','config','prometheus.yml'),('check','rules','rules/recording.yml','rules/alerts.yml'),('test','rules','tests/alerts.test.yml')]:
 subprocess.run([pt,*args],cwd=base/'prometheus',check=True)
print(f'PASS: YAML, {len(boards)} dashboards, secret/port/image policy, Prometheus config/rules/tests')
