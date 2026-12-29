#!/usr/bin/env python3
"""Validate deployment model with temporary placeholder secrets, without starting containers."""
import os,tempfile,subprocess,json,shutil
from pathlib import Path
root=Path(__file__).resolve().parents[3];base=root/'deploy/monitoring'
compose = [os.environ['DOCKER_COMPOSE']] if os.environ.get('DOCKER_COMPOSE') else [shutil.which('docker') or 'docker', 'compose']
with tempfile.TemporaryDirectory(prefix='sub2api-compose-config-') as tmp:
 env=os.environ.copy();env.update({'PG_EXPORTER_URI':'postgres:5432/sub2api?sslmode=disable','POSTGRES_PASSWORD':'validation-placeholder','GRAFANA_PASSWORD_FILE':tmp+'/grafana','PG_PASSWORD_FILE':tmp+'/pg','REDIS_PASSWORD_FILE':tmp+'/redis'})
 for n in ['grafana','pg','redis']:Path(tmp,n).write_text('validation-placeholder')
 configs=[('base',['-f',str(base/'docker-compose.yml')]),('host',['-f',str(base/'docker-compose.yml'),'--profile','host']),('attach',['-p','validation-original-project','-f',str(root/'deploy/docker-compose.yml'),'-f',str(base/'docker-compose.attach.yml')])]
 for name,args in configs:
  out=subprocess.run([*compose,*args,'config','--format','json'],env=env,text=True,capture_output=True)
  if out.returncode:raise RuntimeError(name+': '+out.stderr)
  d=json.loads(out.stdout)
  if name=='attach':
   for n in ['sub2api','postgres','redis']:assert len(d['services'][n]['networks'])==2,d['services'][n]['networks']
   for n in ['postgres','redis']:assert d['volumes'][n+'_data']['name']=='validation-original-project_'+n+'_data'
   assert all(p['target']!=9091 for p in d['services']['sub2api'].get('ports',[]))
   print('attach networks:',d['services']['sub2api']['networks'])
  else:
   assert not any('postgres_data' in x or 'redis_data' in x for x in d.get('volumes',{}))
   assert d['networks']['monitoring']['external']
   for n,svc in d['services'].items():
    for mount in svc.get('volumes',[]):
     if mount['type']=='bind' and n not in ['node-exporter','cadvisor']:assert Path(mount['source']).exists(),mount
  print(name,'PASS',len(d['services']),'services',len(d.get('volumes',{})),'volumes')
