#!/usr/bin/env python3
"""Bounded read-only HTTP load for local mock endpoints. No model/API requests."""
import argparse,concurrent.futures,statistics,time,urllib.request,urllib.parse
p=argparse.ArgumentParser();p.add_argument('url');p.add_argument('--requests',type=int,default=100);p.add_argument('--workers',type=int,default=10);a=p.parse_args()
assert urllib.parse.urlparse(a.url).hostname in ('localhost','127.0.0.1','::1'),'Local mock only'
assert 1<=a.requests<=100000 and 1<=a.workers<=1000
errors=[]
def call(_):
 start=time.perf_counter()
 try:
  with urllib.request.urlopen(a.url,timeout=10) as r:r.read()
 except Exception as e:errors.append(type(e).__name__)
 return time.perf_counter()-start
start=time.perf_counter()
with concurrent.futures.ThreadPoolExecutor(a.workers) as ex:lat=sorted(ex.map(call,range(a.requests)))
print({'requests':len(lat),'errors':len(errors),'rps':len(lat)/(time.perf_counter()-start),'p50_s':statistics.median(lat),'p95_s':lat[min(len(lat)-1,int(len(lat)*.95))],'p99_s':lat[min(len(lat)-1,int(len(lat)*.99))]})
if errors:raise SystemExit(1)
